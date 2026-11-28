package mail

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"talanor/internal/server"
)

// The junk filter decides per recipient where an incoming message goes.
// The checks of the message itself (auth.go: SPF, DKIM, DMARC, block
// lists) give a score; each recipient's own lists then add to it:
//
//   - senders the recipient blocked (+10) or allowed (−10),
//   - senders in the recipient's contacts or that the recipient wrote to
//     before (−5),
//   - the learned filter (bayes.go), trained by moving mail into and out
//     of Junk.
//
// Allowed senders and contacts only count when SPF or DKIM confirm the
// From domain (verdict.Aligned): otherwise anyone could claim to be a
// friend. Blocking needs no proof. At the Junk threshold (setting
// mail.junk_score, default 4) the message goes to Junk. Every message
// keeps its reasons (spam_why), shown as "Why is this in Junk?".

// spamWhy is what the reader shows about the spam check of a message.
type spamWhy struct {
	Score     float64  `json:"score"`
	Threshold float64  `json:"threshold"`
	Junk      bool     `json:"junk"`
	Reasons   []reason `json:"reasons"`
}

// junkScore is the score from which mail goes to Junk.
func (m *Module) junkScore() float64 {
	if m.fixed {
		if m.opts.JunkScore > 0 {
			return m.opts.JunkScore
		}
		return defaultJunkScore
	}
	if f, err := strconv.ParseFloat(strings.TrimSpace(m.h.Setting("junk_score")), 64); err == nil && f > 0 {
		return f
	}
	return defaultJunkScore
}

// greylisting tells whether unknown senders are asked to retry.
func (m *Module) greylisting() bool {
	if m.fixed {
		return m.opts.Greylist
	}
	return m.h.SettingBool("greylist")
}

// judge decides for one recipient. toks are the message's tokens for the
// learned filter (computed once per message).
func (m *Module) judge(u *server.User, v *verdict, from string, toks []string) spamWhy {
	w := spamWhy{Score: v.Score, Threshold: m.junkScore(), Reasons: append([]reason(nil), v.Reasons...)}
	add := func(p float64, text string) {
		w.Score += p
		w.Reasons = append(w.Reasons, reason{text, p})
	}
	from = strings.ToLower(strings.TrimSpace(from))
	listed := false
	if from != "" {
		if pat, action := m.st.senderRule(u.ID, from); action == "block" {
			add(10, "You blocked "+describePattern(pat))
			listed = true
		} else if action == "allow" {
			listed = true
			if v.Aligned {
				add(-10, "You allowed "+describePattern(pat))
			} else {
				add(0, "You allowed "+describePattern(pat)+", but the sender could not be confirmed")
			}
		}
	}
	if !listed && from != "" {
		if known := m.knownSender(u, from); known != "" {
			if v.Aligned {
				add(-5, known)
			} else {
				add(0, known+", but the sender could not be confirmed")
			}
		}
	}
	if p, ok := m.bayes.classify(m.st, u.ID, toks); ok {
		pct := strconv.Itoa(int(p*100+0.5)) + "%"
		switch {
		case p >= 0.9:
			add(4, "Looks like the mail you marked as spam ("+pct+")")
		case p >= 0.75:
			add(2, "Somewhat like the mail you marked as spam ("+pct+")")
		case p <= 0.1:
			add(-2, "Looks like your other mail (spam likelihood "+pct+")")
		default:
			add(0, "The learned filter is undecided ("+pct+")")
		}
	}
	w.Score = math.Round(w.Score*10) / 10
	w.Junk = w.Score >= w.Threshold
	return w
}

func describePattern(p string) string {
	if strings.Contains(p, "@") {
		return p
	}
	return "everyone at " + p
}

// knownSender says why addr is known to u ("" when it is not): a contact
// or someone u wrote to.
func (m *Module) knownSender(u *server.User, addr string) string {
	if list, err := m.h.ContactEmails(u); err == nil {
		for _, c := range list {
			if strings.EqualFold(strings.TrimSpace(c.Email), addr) {
				return "The sender is in your contacts"
			}
		}
	}
	if m.st.wroteTo(u.ID, addr) {
		return "You have written to this address before"
	}
	return ""
}

// --- store: allowed and blocked senders, correspondents ---

// normPattern checks and normalises an address or domain of a sender rule.
func normPattern(p string) (string, error) {
	p = strings.ToLower(strings.TrimSpace(p))
	p = strings.TrimPrefix(p, "@")
	p = strings.TrimSuffix(p, ".")
	if p == "" || len(p) > 254 || strings.ContainsAny(p, " \t\r\n<>,;\"'()") {
		return "", errInvalid
	}
	if local, dom, ok := strings.Cut(p, "@"); ok {
		if local == "" || dom == "" || strings.Contains(dom, "@") || !strings.Contains(dom, ".") {
			return "", errInvalid
		}
		return p, nil
	}
	if !strings.Contains(p, ".") {
		return "", errInvalid
	}
	return p, nil
}

type senderRule struct {
	Pattern string `json:"pattern"`
	Action  string `json:"action"` // allow, block
	Created int64  `json:"created"`
}

func (st *store) senderRules(uid int64) ([]senderRule, error) {
	rows, err := st.db.Query(`SELECT pattern, action, created FROM mail_senders WHERE user_id=? ORDER BY pattern`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []senderRule{}
	for rows.Next() {
		var r senderRule
		if err := rows.Scan(&r.Pattern, &r.Action, &r.Created); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// setSenderRule stores a rule; action "" removes it.
func (st *store) setSenderRule(uid int64, pattern, action string) error {
	if action == "" {
		_, err := st.db.Exec(`DELETE FROM mail_senders WHERE user_id=? AND pattern=?`, uid, pattern)
		return err
	}
	if action != "allow" && action != "block" {
		return errInvalid
	}
	var n int
	st.db.QueryRow(`SELECT COUNT(*) FROM mail_senders WHERE user_id=?`, uid).Scan(&n)
	if n >= 5000 {
		return uerr("You have too many allowed and blocked senders.")
	}
	_, err := st.db.Exec(`INSERT INTO mail_senders(user_id, pattern, action, created) VALUES(?, ?, ?, ?)
		ON CONFLICT(user_id, pattern) DO UPDATE SET action=excluded.action, created=excluded.created`,
		uid, pattern, action, time.Now().Unix())
	return err
}

// senderRule finds the most specific rule for an address: the address
// itself, then its domain, then parent domains (a rule for example.com
// covers news.example.com).
func (st *store) senderRule(uid int64, addr string) (pattern, action string) {
	cands := []string{addr}
	for d := domainOf(addr); d != ""; {
		cands = append(cands, d)
		_, rest, ok := strings.Cut(d, ".")
		if !ok || !strings.Contains(rest, ".") {
			break
		}
		d = rest
	}
	for _, c := range cands {
		if err := st.db.QueryRow(`SELECT action FROM mail_senders WHERE user_id=? AND pattern=?`, uid, c).Scan(&action); err == nil {
			return c, action
		}
	}
	return "", ""
}

// wroteTo tells whether a message in u's Sent mailbox went to addr.
func (st *store) wroteTo(uid int64, addr string) bool {
	b, _ := json.Marshal(addr)
	needle := `"email":` + strings.ToLower(string(b))
	var one int
	err := st.db.QueryRow(`SELECT 1 FROM mail_messages m JOIN mail_mailboxes b ON b.id=m.mailbox_id
		WHERE m.user_id=? AND b.special='sent' AND (instr(lower(m.to_json), ?) > 0 OR instr(lower(m.cc_json), ?) > 0) LIMIT 1`,
		uid, needle, needle).Scan(&one)
	return err == nil
}

// whyOf returns the stored spam check of a message (nil: none, e.g. sent
// or appended mail).
func (st *store) whyOf(id int64) *spamWhy {
	var s string
	if st.db.QueryRow(`SELECT spam_why FROM mail_messages WHERE id=?`, id).Scan(&s) != nil || s == "" {
		return nil
	}
	w := &spamWhy{}
	if json.Unmarshal([]byte(s), w) != nil {
		return nil
	}
	return w
}

// --- learning from the user's moves ---

// learnMoves trains the filter after the user moved messages (web client
// or IMAP MOVE): into Junk means spam, out of Junk (not to Trash) means
// good mail. from maps message ids to their previous mailbox.
func (m *Module) learnMoves(u *server.User, moved []*Summary, from map[int64]int64) {
	if len(moved) == 0 {
		return
	}
	specials := map[int64]string{}
	sp := func(id int64) string {
		if s, ok := specials[id]; ok {
			return s
		}
		s, _ := m.st.mailbox(u.ID, id)
		specials[id] = s
		return s
	}
	var spam, ham []*Summary
	for _, s := range moved {
		src, dst := sp(from[s.ID]), sp(s.Mailbox)
		switch {
		case dst == boxJunk && src != boxJunk:
			spam = append(spam, s)
		case src == boxJunk && dst != boxJunk && dst != boxTrash:
			ham = append(ham, s)
		}
	}
	m.learnAll(u, spam, true)
	m.learnAll(u, ham, false)
}

// learnCopies trains on IMAP COPY (clients without MOVE copy, then
// expunge): a copy into Junk is spam, a copy out of Junk is good mail.
func (m *Module) learnCopies(u *server.User, copies []*Summary, srcSpecial string) {
	if len(copies) == 0 {
		return
	}
	dst, _ := m.st.mailbox(u.ID, copies[0].Mailbox)
	switch {
	case dst == boxJunk && srcSpecial != boxJunk:
		m.learnAll(u, copies, true)
	case srcSpecial == boxJunk && dst != boxJunk && dst != boxTrash:
		m.learnAll(u, copies, false)
	}
}

const maxLearnBatch = 500

func (m *Module) learnAll(u *server.User, msgs []*Summary, spam bool) {
	if len(msgs) > maxLearnBatch {
		msgs = msgs[:maxLearnBatch]
	}
	n := 0
	for _, s := range msgs {
		raw, err := m.st.readBlob(u.ID, s.blob)
		if err != nil {
			continue
		}
		if err := m.bayes.train(m.st, u.ID, s.ID, tokenize(raw), spam); err != nil {
			m.h.Logf("junk filter: learning message %d: %v", s.ID, err)
			continue
		}
		n++
	}
	if spam && n > 0 {
		m.bootstrapHam(u)
	}
}

// bootstrapHam teaches the filter what good mail looks like when the user
// marks spam for the first time: read messages in Inbox and Archive that
// came from outside, at least a day old (up to 200). Without some good
// mail the filter cannot tell anything apart.
func (m *Module) bootstrapHam(u *server.User) {
	var done, ham int
	m.st.db.QueryRow(`SELECT bootstrapped, ham FROM mail_bayes_users WHERE user_id=?`, u.ID).Scan(&done, &ham)
	if done != 0 {
		return
	}
	m.st.db.Exec(`INSERT INTO mail_bayes_users(user_id, bootstrapped) VALUES(?, 1)
		ON CONFLICT(user_id) DO UPDATE SET bootstrapped=1`, u.ID)
	if ham >= minTrained*5 {
		return
	}
	rows, err := m.st.db.Query(`SELECT `+summaryColsM+` FROM mail_messages m JOIN mail_mailboxes b ON b.id=m.mailbox_id
		WHERE m.user_id=? AND b.special IN ('inbox', 'archive') AND m.seen=1 AND m.learned=0 AND m.auth<>''
		AND m.received < ? ORDER BY m.received DESC LIMIT 200`, u.ID, time.Now().Add(-24*time.Hour).Unix())
	if err != nil {
		return
	}
	var list []*Summary
	for rows.Next() {
		if s, err := scanSummary(rows); err == nil {
			list = append(list, s)
		}
	}
	rows.Close()
	for _, s := range list {
		if raw, err := m.st.readBlob(u.ID, s.blob); err == nil {
			m.bayes.train(m.st, u.ID, s.ID, tokenize(raw), false)
		}
	}
}

// summaryColsM are summaryCols for a query that joins mailboxes (m.).
var summaryColsM = func() string {
	parts := strings.Split(summaryCols, ",")
	for i, p := range parts {
		parts[i] = "m." + strings.TrimSpace(p)
	}
	return strings.Join(parts, ", ")
}()

// --- API: GET junk, POST junk {pattern, action} / {reset: true} ---

type filterInfo struct {
	Rules     []senderRule `json:"rules"`
	Spam      int          `json:"spam"` // messages learned
	Ham       int          `json:"ham"`
	Active    bool         `json:"active"` // enough learned to be used
	Needed    int          `json:"needed"`
	Threshold float64      `json:"threshold"`
	Greylist  bool         `json:"greylist"`
}

func (m *Module) junkInfo(u *server.User) (*filterInfo, error) {
	rules, err := m.st.senderRules(u.ID)
	if err != nil {
		return nil, err
	}
	fi := &filterInfo{Rules: rules, Needed: minTrained, Threshold: m.junkScore(), Greylist: m.greylisting()}
	m.st.db.QueryRow(`SELECT spam, ham FROM mail_bayes_users WHERE user_id=?`, u.ID).Scan(&fi.Spam, &fi.Ham)
	fi.Active = fi.Spam >= minTrained && fi.Ham >= minTrained
	return fi, nil
}

func (m *Module) serveJunk(w http.ResponseWriter, u *server.User, pattern, action string, reset bool) {
	switch {
	case reset:
		if err := m.bayes.reset(m.st, u.ID); err != nil {
			m.fail(w, err)
			return
		}
	case pattern != "":
		p, err := normPattern(pattern)
		if err != nil {
			m.fail(w, uerr("Enter an address like name@example.com or a domain like example.com."))
			return
		}
		if err := m.st.setSenderRule(u.ID, p, action); err != nil {
			if errors.Is(err, errInvalid) {
				m.fail(w, uerr("Unknown action."))
				return
			}
			m.fail(w, err)
			return
		}
	}
	fi, err := m.junkInfo(u)
	if err != nil {
		m.fail(w, err)
		return
	}
	sort.SliceStable(fi.Rules, func(i, j int) bool { return fi.Rules[i].Action < fi.Rules[j].Action })
	writeJSON(w, http.StatusOK, fi)
}
