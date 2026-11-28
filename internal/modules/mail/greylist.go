package mail

import (
	"net"
	"strings"
	"time"

	"github.com/emersion/go-smtp"

	"talanor/internal/server"
)

// Greylisting: the first message of an unknown (client network, sender,
// recipient) combination is answered "try again later". Real mail servers
// retry after a few minutes and get through; most spam bots never retry.
// Known combinations pass for 35 days after their last message; a client
// network that passed three times passes without delay for 35 days (big
// providers send from many addresses). Senders the recipient knows (allowed,
// contacts, written to) are never delayed.

const (
	greyDelay    = time.Minute         // a retry must wait at least this long
	greyRetryWin = 24 * time.Hour      // ... and come within this time
	greyKeep     = 35 * 24 * time.Hour // passed combinations and networks
	greyNetPass  = 3                   // passes after which a network is trusted
)

var errGreylisted = &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 7, 1},
	Message: "Greylisted, please try again in a few minutes"}

// greyNet is the client's network: /24 for IPv4, /64 for IPv6.
func greyNet(ip net.IP) string {
	if ip4 := ip.To4(); ip4 != nil {
		return ip4.Mask(net.CIDRMask(24, 32)).String() + "/24"
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// greylist answers whether the message may be delivered now; false means
// the client should retry. Problems with the database let mail through.
func (m *Module) greylist(ip net.IP, from, rcpt string, u *server.User) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() {
		return true
	}
	from = strings.ToLower(from)
	if from != "" {
		if _, action := m.st.senderRule(u.ID, from); action == "allow" {
			return true
		}
		if m.knownSender(u, from) != "" {
			return true
		}
	}
	db := m.st.db
	now := time.Now()
	nw := greyNet(ip)
	var passes, last int64
	if db.QueryRow(`SELECT passes, last FROM mail_greylist_nets WHERE net=?`, nw).Scan(&passes, &last) == nil &&
		passes >= greyNetPass && now.Unix()-last < int64(greyKeep/time.Second) {
		return true
	}
	key := nw + "|" + from + "|" + strings.ToLower(rcpt)
	var first int64
	var passed bool
	err := db.QueryRow(`SELECT first, passed FROM mail_greylist WHERE key=?`, key).Scan(&first, &passed)
	switch {
	case err != nil: // new
		db.Exec(`INSERT OR REPLACE INTO mail_greylist(key, first, last, passed) VALUES(?, ?, ?, 0)`, key, now.Unix(), now.Unix())
		return false
	case passed:
		db.Exec(`UPDATE mail_greylist SET last=? WHERE key=?`, now.Unix(), key)
		return true
	case now.Sub(time.Unix(first, 0)) > greyRetryWin: // too late: start over
		db.Exec(`UPDATE mail_greylist SET first=?, last=? WHERE key=?`, now.Unix(), now.Unix(), key)
		return false
	case now.Sub(time.Unix(first, 0)) < greyDelay: // too early
		return false
	}
	db.Exec(`UPDATE mail_greylist SET passed=1, last=? WHERE key=?`, now.Unix(), key)
	db.Exec(`INSERT INTO mail_greylist_nets(net, passes, last) VALUES(?, 1, ?)
		ON CONFLICT(net) DO UPDATE SET passes=passes+1, last=excluded.last`, nw, now.Unix())
	return true
}

// cleanupGreylist drops combinations that never retried and old passes.
func (m *Module) cleanupGreylist() {
	now := time.Now()
	m.st.db.Exec(`DELETE FROM mail_greylist WHERE (passed=0 AND first<?) OR last<?`,
		now.Add(-greyRetryWin).Unix(), now.Add(-greyKeep).Unix())
	m.st.db.Exec(`DELETE FROM mail_greylist_nets WHERE last<?`, now.Add(-greyKeep).Unix())
}
