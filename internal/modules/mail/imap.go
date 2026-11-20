package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	gomessage "github.com/emersion/go-message"
	"github.com/emersion/go-message/textproto"

	"gonext/internal/server"
)

// IMAP access for mail programs, on the same storage as the web client.
//
// Every connection keeps its own view of the selected mailbox: the UIDs it
// has been told about (their positions are the sequence numbers) and the
// mailbox modseq that view reflects. Whoever changes mail (the web client,
// SMTP delivery, another IMAP connection, the hourly cleanup) only touches
// the database; a connection finds the differences when it polls (after
// commands, and in IDLE when the hub signals a change or every 30
// seconds) and reports them as EXPUNGE, EXISTS and FETCH FLAGS.

const (
	imapDelim          = '/'
	imapConnsPerMinute = 60 // per client address
	imapConnsPerUser   = 20 // open sessions per account
	imapIdlePoll       = 30 * time.Second
	maxKeywords        = 50
)

var imapCaps = imap.CapSet{
	imap.CapIMAP4rev1:   {},
	imap.CapNamespace:   {},
	imap.CapUIDPlus:     {},
	imap.CapESearch:     {},
	imap.CapSearchRes:   {},
	imap.CapListStatus:  {},
	imap.CapMove:        {},
	imap.CapStatusSize:  {},
	imap.CapBinary:      {},
	imap.CapChildren:    {},
	imap.CapSpecialUse:  {},
	imap.CapLiteralPlus: {},
}

func (m *Module) runIMAP(ctx context.Context) {
	logf := prefixLogf(m.h.Logf, "imap: ")
	ml, err := m.openListeners(logf, m.opts.IMAPListen, m.opts.IMAPTLS)
	if err != nil {
		logf("%v", err)
		return
	}
	var servers []*imapserver.Server
	for _, l := range ml.listeners {
		srv := imapserver.New(&imapserver.Options{
			NewSession:   m.newIMAPSession,
			Caps:         imapCaps,
			Logger:       plainLogger{logf},
			TLSConfig:    ml.starttls,
			InsecureAuth: l.insecureAuth,
		})
		servers = append(servers, srv)
		ml.serve(ctx, logf, func() error { return srv.Serve(l.l) })
	}
	m.listenMu.Lock()
	m.imapAddr = ml.addr()
	m.listenMu.Unlock()
	close(m.imapReady)
	logf("mail programs read mail on %s (%s, proxy protocol: %v)", ml.addr(), ml.mode, m.opts.ProxyProtocol)
	<-ctx.Done()
	for _, s := range servers {
		s.Close()
	}
	ml.close()
	ml.wg.Wait()
}

// mailListeners are the listeners of a service for mail programs (IMAP,
// submission). Without implicit TLS there are two: connections relayed by
// a trusted proxy (which terminates TLS) or from this machine may log in
// without TLS (insecureAuth); everyone else has to use STARTTLS first.
type mailListeners struct {
	base      net.Listener
	listeners []struct {
		l            net.Listener
		insecureAuth bool
	}
	starttls *tls.Config // nil with implicit TLS or without a certificate
	mode     string
	wg       sync.WaitGroup
}

func (m *Module) openListeners(logf func(string, ...any), addr string, implicitTLS bool) (*mailListeners, error) {
	var tlsConf *tls.Config
	if m.opts.TLSCert != "" {
		cr := &certReloader{cert: m.opts.TLSCert, key: m.opts.TLSKey}
		if _, err := cr.get(nil); err != nil {
			logf("no TLS: %v", err)
		} else {
			tlsConf = &tls.Config{GetCertificate: cr.get, MinVersion: tls.VersionTLS12}
		}
	}
	if implicitTLS && tlsConf == nil {
		return nil, errors.New("TLS needs the certificate (Administration → Mail); not listening")
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if m.opts.ProxyProtocol {
		l = newProxyListener(l, m.h.TrustedProxy, 10*time.Second, logf)
	}
	ml := &mailListeners{base: l}
	add := func(x net.Listener, insecure bool) {
		ml.listeners = append(ml.listeners, struct {
			l            net.Listener
			insecureAuth bool
		}{x, insecure})
	}
	if implicitTLS {
		ml.mode = "TLS"
		add(tls.NewListener(l, tlsConf), false)
		return ml, nil
	}
	ml.starttls, ml.mode = tlsConf, "STARTTLS"
	if tlsConf == nil {
		ml.mode = "no TLS"
	}
	relayed, direct := splitListener(l, m.relayedConn)
	add(relayed, true)
	add(direct, false)
	return ml, nil
}

func (ml *mailListeners) addr() net.Addr { return ml.base.Addr() }
func (ml *mailListeners) close()         { ml.base.Close() }

func (ml *mailListeners) serve(ctx context.Context, logf func(string, ...any), fn func() error) {
	ml.wg.Add(1)
	go func() {
		defer ml.wg.Done()
		if err := fn(); err != nil && ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
			logf("%v", err)
		}
	}()
}

// IMAPAddr waits until the IMAP listener runs and returns its address.
func (m *Module) IMAPAddr(timeout time.Duration) net.Addr {
	select {
	case <-m.imapReady:
	case <-time.After(timeout):
		return nil
	}
	m.listenMu.Lock()
	defer m.listenMu.Unlock()
	return m.imapAddr
}

// relayedConn tells whether a connection's TCP peer is this machine or a
// trusted proxy (the relay), as opposed to a client connecting directly.
func (m *Module) relayedConn(c net.Conn) bool {
	peer := c.RemoteAddr()
	if pc, ok := c.(*proxiedConn); ok {
		peer = pc.Conn.RemoteAddr()
	}
	t, ok := peer.(*net.TCPAddr)
	if !ok {
		return false
	}
	a := t.AddrPort().Addr().Unmap()
	return a.IsLoopback() || m.h.TrustedProxy(a)
}

// splitListener hands out the connections of l on two listeners,
// depending on match.
func splitListener(l net.Listener, match func(net.Conn) bool) (yes, no net.Listener) {
	done := make(chan struct{})
	var once sync.Once
	stop := func() { once.Do(func() { close(done); l.Close() }) }
	y := &chanListener{addr: l.Addr(), conns: make(chan net.Conn), done: done, stop: stop}
	n := &chanListener{addr: l.Addr(), conns: make(chan net.Conn), done: done, stop: stop}
	go func() {
		defer stop()
		for {
			c, err := l.Accept()
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					time.Sleep(50 * time.Millisecond)
					continue
				}
				return
			}
			target := n
			if match(c) {
				target = y
			}
			select {
			case target.conns <- c:
			case <-done:
				c.Close()
				return
			}
		}
	}()
	return y, n
}

type chanListener struct {
	addr  net.Addr
	conns chan net.Conn
	done  chan struct{}
	stop  func()
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error   { l.stop(); return nil }
func (l *chanListener) Addr() net.Addr { return l.addr }

// --- sessions ---

func (m *Module) newIMAPSession(c *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
	ip, _ := netip.AddrFromSlice(clientIP(c.NetConn().RemoteAddr()))
	ip = ip.Unmap()
	if !m.rate.allow("imap:"+ip.String(), imapConnsPerMinute, time.Minute) {
		return nil, nil, &imap.Error{Type: imap.StatusResponseTypeBye, Code: imap.ResponseCodeUnavailable, Text: "Too many connections, try again later"}
	}
	return &imapSession{m: m, st: m.st, ip: ip}, nil, nil
}

type imapSession struct {
	m   *Module
	st  *store
	ip  netip.Addr
	u   *server.User
	sel *imapView
}

// imapView is the client's view of the selected mailbox.
type imapView struct {
	id          int64
	readOnly    bool
	uidValidity uint32
	uids        []imap.UID // sequence number i+1 is uids[i]
	maxUID      imap.UID   // highest UID the client was told about
	modseq      int64      // mailbox modseq the view reflects
	own         map[int64]bool
	gone        bool // expunged messages not yet reported
	searchRes   imap.UIDSet
}

func (s *imapSession) Close() error {
	if s.u != nil {
		s.m.listenMu.Lock()
		if s.m.imapConns[s.u.ID]--; s.m.imapConns[s.u.ID] <= 0 {
			delete(s.m.imapConns, s.u.ID)
		}
		s.m.listenMu.Unlock()
	}
	return nil
}

func (s *imapSession) Login(username, password string) error {
	username = strings.TrimSpace(username)
	if local, domain, ok := strings.Cut(username, "@"); ok && strings.EqualFold(domain, s.m.opts.Domain) {
		username = local
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	u, err := s.m.h.CheckLogin(ctx, s.ip, username, password)
	if errors.Is(err, server.ErrNeeds2FA) {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthenticationFailed,
			Text: "Two-factor authentication is on: use an app password"}
	}
	if err != nil {
		return imapserver.ErrAuthFailed
	}
	s.m.listenMu.Lock()
	full := s.m.imapConns[u.ID] >= imapConnsPerUser
	if !full {
		s.m.imapConns[u.ID]++
	}
	s.m.listenMu.Unlock()
	if full {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeLimit, Text: "Too many open connections"}
	}
	s.u = u
	return s.st.ensureMailboxes(u.ID)
}

// changed tells the web client (and IMAP connections in IDLE).
func (s *imapSession) changed() { s.m.hub.send(s.u.ID, "mailboxes", nil) }

// --- mailboxes ---

type imapBox struct {
	id          int64
	name        string
	special     string
	uidValidity uint32
	uidNext     imap.UID
	modseq      int64
	subscribed  bool
}

const imapBoxCols = `id, name, special, uidvalidity, uidnext, modseq, subscribed`

func scanBox(row interface{ Scan(...any) error }) (*imapBox, error) {
	b := &imapBox{}
	err := row.Scan(&b.id, &b.name, &b.special, &b.uidValidity, &b.uidNext, &b.modseq, &b.subscribed)
	return b, err
}

var errNoIMAPBox = &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeNonExistent, Text: "No such mailbox"}

// box finds a mailbox by its IMAP name (INBOX in any case).
func (s *imapSession) box(name string) (*imapBox, error) {
	var b *imapBox
	var err error
	if strings.EqualFold(name, "INBOX") {
		b, err = scanBox(s.st.db.QueryRow(`SELECT `+imapBoxCols+` FROM mail_mailboxes WHERE user_id=? AND special=?`, s.u.ID, boxInbox))
	} else {
		b, err = scanBox(s.st.db.QueryRow(`SELECT `+imapBoxCols+` FROM mail_mailboxes WHERE user_id=? AND name=?`, s.u.ID, name))
	}
	if err == sql.ErrNoRows {
		return nil, errNoIMAPBox
	}
	return b, err
}

func (b *imapBox) imapName() string {
	if b.special == boxInbox {
		return "INBOX"
	}
	return b.name
}

func (s *imapSession) Namespace() (*imap.NamespaceData, error) {
	return &imap.NamespaceData{Personal: []imap.NamespaceDescriptor{{Prefix: "", Delim: imapDelim}}}, nil
}

func (s *imapSession) List(w *imapserver.ListWriter, ref string, patterns []string, options *imap.ListOptions) error {
	if len(patterns) == 0 {
		return w.WriteList(&imap.ListData{Attrs: []imap.MailboxAttr{imap.MailboxAttrNoSelect}, Delim: imapDelim})
	}
	boxes, err := s.st.mailboxes(s.u.ID) // standard mailboxes first
	if err != nil {
		return err
	}
	for _, mb := range boxes {
		b, err := scanBox(s.st.db.QueryRow(`SELECT `+imapBoxCols+` FROM mail_mailboxes WHERE id=?`, mb.ID))
		if err != nil {
			continue
		}
		name := b.imapName()
		match := false
		for _, p := range patterns {
			if imapserver.MatchList(name, imapDelim, ref, p) {
				match = true
				break
			}
		}
		if !match || options.SelectSubscribed && !b.subscribed || options.SelectSpecialUse && b.special == "" || options.SelectSpecialUse && b.special == boxInbox {
			continue
		}
		data := &imap.ListData{Mailbox: name, Delim: imapDelim, Attrs: []imap.MailboxAttr{imap.MailboxAttrHasNoChildren}}
		if attr := specialAttr(b.special); attr != "" {
			data.Attrs = append(data.Attrs, attr)
		}
		if b.subscribed && (options.ReturnSubscribed || options.SelectSubscribed) {
			data.Attrs = append(data.Attrs, imap.MailboxAttrSubscribed)
		}
		if options.ReturnStatus != nil {
			if data.Status, err = s.status(b, options.ReturnStatus); err != nil {
				return err
			}
		}
		if err := w.WriteList(data); err != nil {
			return err
		}
	}
	return nil
}

func specialAttr(special string) imap.MailboxAttr {
	switch special {
	case boxDrafts:
		return imap.MailboxAttrDrafts
	case boxSent:
		return imap.MailboxAttrSent
	case boxArchive:
		return imap.MailboxAttrArchive
	case boxJunk:
		return imap.MailboxAttrJunk
	case boxTrash:
		return imap.MailboxAttrTrash
	}
	return ""
}

func (s *imapSession) Status(name string, options *imap.StatusOptions) (*imap.StatusData, error) {
	b, err := s.box(name)
	if err != nil {
		return nil, err
	}
	return s.status(b, options)
}

func (s *imapSession) status(b *imapBox, options *imap.StatusOptions) (*imap.StatusData, error) {
	var total, unseen, deleted uint32
	var size int64
	if err := s.st.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(seen=0), 0), COALESCE(SUM(deleted), 0), COALESCE(SUM(size), 0)
		FROM mail_messages WHERE mailbox_id=?`, b.id).Scan(&total, &unseen, &deleted, &size); err != nil {
		return nil, err
	}
	data := &imap.StatusData{Mailbox: b.imapName()}
	if options.NumMessages {
		data.NumMessages = &total
	}
	if options.UIDNext {
		data.UIDNext = b.uidNext
	}
	if options.UIDValidity {
		data.UIDValidity = b.uidValidity
	}
	if options.NumUnseen {
		data.NumUnseen = &unseen
	}
	if options.NumDeleted {
		data.NumDeleted = &deleted
	}
	if options.Size {
		data.Size = &size
	}
	if options.NumRecent {
		var zero uint32
		data.NumRecent = &zero
	}
	if options.AppendLimit {
		lim := s.AppendLimit()
		data.AppendLimit = &lim
	}
	return data, nil
}

func (s *imapSession) Create(name string, _ *imap.CreateOptions) error {
	name = strings.TrimSuffix(name, string(imapDelim))
	if _, err := s.box(name); err == nil {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAlreadyExists, Text: "Mailbox exists already"}
	}
	if strings.ContainsRune(name, imapDelim) {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "Folders inside folders are not supported"}
	}
	if _, err := s.st.createMailbox(s.u.ID, name); err != nil {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "That name cannot be used"}
	}
	s.changed()
	return nil
}

func (s *imapSession) Delete(name string) error {
	b, err := s.box(name)
	if err != nil {
		return err
	}
	if b.special != "" {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "Standard mailboxes cannot be deleted"}
	}
	// Like in the web client, the messages go to Trash.
	if err := s.st.deleteMailbox(s.u.ID, b.id); err != nil {
		return err
	}
	s.changed()
	return nil
}

func (s *imapSession) Rename(oldName, newName string, _ *imap.RenameOptions) error {
	b, err := s.box(oldName)
	if err != nil {
		return err
	}
	newName = strings.TrimSuffix(newName, string(imapDelim))
	if b.special != "" {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "Standard mailboxes cannot be renamed"}
	}
	if _, err := s.box(newName); err == nil {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAlreadyExists, Text: "Mailbox exists already"}
	}
	if strings.ContainsRune(newName, imapDelim) {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "Folders inside folders are not supported"}
	}
	if err := s.st.renameMailbox(s.u.ID, b.id, newName); err != nil {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "That name cannot be used"}
	}
	s.changed()
	return nil
}

func (s *imapSession) Subscribe(name string) error   { return s.subscribe(name, true) }
func (s *imapSession) Unsubscribe(name string) error { return s.subscribe(name, false) }

func (s *imapSession) subscribe(name string, on bool) error {
	b, err := s.box(name)
	if err != nil {
		return err
	}
	_, err = s.st.db.Exec(`UPDATE mail_mailboxes SET subscribed=? WHERE id=?`, on, b.id)
	return err
}

// --- selecting and keeping the view up to date ---

func (s *imapSession) Select(name string, options *imap.SelectOptions) (*imap.SelectData, error) {
	s.sel = nil
	b, err := s.box(name)
	if err != nil {
		return nil, err
	}
	v := &imapView{id: b.id, readOnly: options.ReadOnly, uidValidity: b.uidValidity, own: map[int64]bool{}}
	tx, err := s.st.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := tx.QueryRow(`SELECT modseq, uidnext FROM mail_mailboxes WHERE id=?`, b.id).Scan(&v.modseq, &b.uidNext); err != nil {
		return nil, err
	}
	if v.uids, err = loadUIDs(tx, b.id); err != nil {
		return nil, err
	}
	if n := len(v.uids); n > 0 {
		v.maxUID = v.uids[n-1]
	}
	var firstUnseen sql.NullInt64
	tx.QueryRow(`SELECT MIN(uid) FROM mail_messages WHERE mailbox_id=? AND seen=0`, b.id).Scan(&firstUnseen)
	flags := []imap.Flag{imap.FlagSeen, imap.FlagAnswered, imap.FlagFlagged, imap.FlagDeleted, imap.FlagDraft}
	rows, err := tx.Query(`SELECT DISTINCT keywords FROM mail_messages WHERE mailbox_id=? AND keywords<>''`, b.id)
	if err != nil {
		return nil, err
	}
	seenKW := map[string]bool{}
	for rows.Next() {
		var kw string
		rows.Scan(&kw)
		for _, k := range strings.Fields(kw) {
			if !seenKW[strings.ToLower(k)] {
				seenKW[strings.ToLower(k)] = true
				flags = append(flags, imap.Flag(k))
			}
		}
	}
	rows.Close()
	s.sel = v
	data := &imap.SelectData{
		Flags:       flags,
		NumMessages: uint32(len(v.uids)),
		UIDNext:     b.uidNext,
		UIDValidity: b.uidValidity,
	}
	if !v.readOnly {
		data.PermanentFlags = append(append([]imap.Flag{}, flags...), imap.FlagWildcard)
	}
	if firstUnseen.Valid {
		data.FirstUnseenSeqNum = v.seqOf(imap.UID(firstUnseen.Int64))
	}
	return data, nil
}

func loadUIDs(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, box int64) ([]imap.UID, error) {
	rows, err := q.Query(`SELECT uid FROM mail_messages WHERE mailbox_id=? ORDER BY uid`, box)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []imap.UID
	for rows.Next() {
		var u imap.UID
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// seqOf returns the sequence number of uid in the view (0: not there).
func (v *imapView) seqOf(uid imap.UID) uint32 {
	i := sort.Search(len(v.uids), func(i int) bool { return v.uids[i] >= uid })
	if i < len(v.uids) && v.uids[i] == uid {
		return uint32(i + 1)
	}
	return 0
}

func (s *imapSession) Unselect() error {
	s.sel = nil
	return nil
}

func (s *imapSession) Poll(w *imapserver.UpdateWriter, allowExpunge bool) error {
	return s.sync(w, allowExpunge)
}

// sync reports what changed in the selected mailbox since the view was
// last brought up to date.
func (s *imapSession) sync(w *imapserver.UpdateWriter, allowExpunge bool) error {
	v := s.sel
	if v == nil {
		return nil
	}
	tx, err := s.st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var modseq int64
	err = tx.QueryRow(`SELECT modseq FROM mail_mailboxes WHERE id=? AND user_id=?`, v.id, s.u.ID).Scan(&modseq)
	if err == sql.ErrNoRows {
		modseq = v.modseq + 1 // the mailbox was deleted: everything is gone
	} else if err != nil {
		return err
	}
	if modseq == v.modseq && !(v.gone && allowExpunge) {
		return nil
	}
	cur, err := loadUIDs(tx, v.id)
	if err != nil {
		return err
	}
	present := make(map[imap.UID]bool, len(cur))
	for _, u := range cur {
		present[u] = true
	}
	// Expunged messages, highest sequence number first so the others
	// keep their numbers while we go.
	v.gone = false
	for i := len(v.uids) - 1; i >= 0; i-- {
		if present[v.uids[i]] {
			continue
		}
		if !allowExpunge {
			v.gone = true
			break
		}
		if err := w.WriteExpunge(uint32(i + 1)); err != nil {
			return err
		}
		v.uids = append(v.uids[:i], v.uids[i+1:]...)
	}
	// New messages (UIDs only grow).
	oldMax := v.maxUID
	added := false
	for _, u := range cur {
		if u > oldMax {
			v.uids = append(v.uids, u)
			v.maxUID = u
			added = true
		}
	}
	if added {
		if err := w.WriteNumMessages(uint32(len(v.uids))); err != nil {
			return err
		}
	}
	// Flags changed by others.
	rows, err := tx.Query(`SELECT `+imsgCols+` FROM mail_messages WHERE mailbox_id=? AND modseq>? AND uid<=?`, v.id, v.modseq, oldMax)
	if err != nil {
		return err
	}
	var changed []*imsg
	for rows.Next() {
		x, err := scanImsg(rows)
		if err != nil {
			rows.Close()
			return err
		}
		if !v.own[x.modseq] {
			changed = append(changed, x)
		}
	}
	rows.Close()
	sort.Slice(changed, func(i, j int) bool { return changed[i].uid < changed[j].uid })
	for _, x := range changed {
		if seq := v.seqOf(x.uid); seq != 0 {
			if err := w.WriteMessageFlags(seq, x.uid, x.flags()); err != nil {
				return err
			}
		}
	}
	v.modseq = modseq
	clear(v.own)
	return nil
}

func (s *imapSession) Idle(w *imapserver.UpdateWriter, stop <-chan struct{}) error {
	ch := s.m.hub.watch(s.u.ID)
	defer s.m.hub.unwatch(s.u.ID, ch)
	t := time.NewTicker(imapIdlePoll) // changes nobody announced (cleanup)
	defer t.Stop()
	if err := s.sync(w, true); err != nil {
		return err
	}
	for {
		select {
		case <-stop:
			return nil
		case <-ch:
		case <-t.C:
		}
		if err := s.sync(w, true); err != nil {
			return err
		}
	}
}

// --- messages ---

// imsg is a message as IMAP needs it.
type imsg struct {
	id       int64
	uid      imap.UID
	modseq   int64
	blob     string
	size     int64
	received int64
	date     int64
	seen     bool
	answered bool
	flagged  bool
	draft    bool
	deleted  bool
	keywords string
}

const imsgCols = `id, uid, modseq, blob, size, received, date, seen, answered, flagged, draft, deleted, keywords`

func scanImsg(row interface{ Scan(...any) error }) (*imsg, error) {
	x := &imsg{}
	err := row.Scan(&x.id, &x.uid, &x.modseq, &x.blob, &x.size, &x.received, &x.date,
		&x.seen, &x.answered, &x.flagged, &x.draft, &x.deleted, &x.keywords)
	return x, err
}

func (x *imsg) flags() []imap.Flag {
	out := []imap.Flag{}
	for _, f := range []struct {
		on   bool
		flag imap.Flag
	}{{x.seen, imap.FlagSeen}, {x.answered, imap.FlagAnswered}, {x.flagged, imap.FlagFlagged}, {x.draft, imap.FlagDraft}, {x.deleted, imap.FlagDeleted}} {
		if f.on {
			out = append(out, f.flag)
		}
	}
	for _, k := range strings.Fields(x.keywords) {
		out = append(out, imap.Flag(k))
	}
	return out
}

func validKeyword(k string) bool {
	if k == "" || len(k) > 64 || k[0] == '\\' {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`(){%*"\]`, c) >= 0 {
			return false
		}
	}
	return true
}

// apply changes the flags of x; it reports whether anything changed.
func (x *imsg) apply(op imap.StoreFlagsOp, flags []imap.Flag) bool {
	before := *x
	kws := strings.Fields(x.keywords)
	if op == imap.StoreFlagsSet {
		x.seen, x.answered, x.flagged, x.draft, x.deleted = false, false, false, false, false
		kws = nil
	}
	on := op != imap.StoreFlagsDel
	for _, f := range flags {
		switch strings.ToLower(string(f)) {
		case `\seen`:
			x.seen = on
		case `\answered`:
			x.answered = on
		case `\flagged`:
			x.flagged = on
		case `\draft`:
			x.draft = on
		case `\deleted`:
			x.deleted = on
		default:
			k := string(f)
			if !validKeyword(k) {
				continue
			}
			idx := -1
			for i, have := range kws {
				if strings.EqualFold(have, k) {
					idx = i
					break
				}
			}
			if on && idx < 0 && len(kws) < maxKeywords {
				kws = append(kws, k)
			} else if !on && idx >= 0 {
				kws = append(kws[:idx], kws[idx+1:]...)
			}
		}
	}
	x.keywords = strings.Join(kws, " ")
	return x.seen != before.seen || x.answered != before.answered || x.flagged != before.flagged ||
		x.draft != before.draft || x.deleted != before.deleted || x.keywords != before.keywords
}

// staticSet turns "*" (and "$") in a set into numbers of the view. The
// set is copied: the caller's one stays as it is.
func (v *imapView) staticSet(set imap.NumSet) imap.NumSet {
	if imap.IsSearchRes(set) {
		return append(imap.UIDSet(nil), v.searchRes...)
	}
	fix := func(start, stop *uint32, max uint32) {
		dyn := *start == 0 || *stop == 0
		if *start == 0 {
			*start = max
		}
		if *stop == 0 {
			*stop = max
		}
		if dyn && *start > *stop {
			*start, *stop = *stop, *start
		}
	}
	switch set := set.(type) {
	case imap.SeqSet:
		out := append(imap.SeqSet(nil), set...)
		for i := range out {
			fix(&out[i].Start, &out[i].Stop, uint32(len(v.uids)))
		}
		return out
	case imap.UIDSet:
		out := append(imap.UIDSet(nil), set...)
		for i := range out {
			fix((*uint32)(&out[i].Start), (*uint32)(&out[i].Stop), uint32(v.maxUID))
		}
		return out
	}
	return set
}

// targets resolves a sequence or UID set into sequence numbers of the
// view, in ascending order.
func (v *imapView) targets(set imap.NumSet) []uint32 {
	var out []uint32
	switch set := v.staticSet(set).(type) {
	case imap.SeqSet:
		for i := range v.uids {
			if set.Contains(uint32(i + 1)) {
				out = append(out, uint32(i+1))
			}
		}
	case imap.UIDSet:
		for i, u := range v.uids {
			if set.Contains(u) {
				out = append(out, uint32(i+1))
			}
		}
	}
	return out
}

// load reads the messages at the given sequence numbers (messages expunged
// meanwhile are missing from the map).
func (s *imapSession) load(seqs []uint32) (map[imap.UID]*imsg, error) {
	out := map[imap.UID]*imsg{}
	if len(seqs) == 0 {
		return out, nil
	}
	v := s.sel
	lo, hi := v.uids[seqs[0]-1], v.uids[seqs[len(seqs)-1]-1]
	rows, err := s.st.db.Query(`SELECT `+imsgCols+` FROM mail_messages WHERE mailbox_id=? AND uid BETWEEN ? AND ?`, v.id, lo, hi)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	want := make(map[imap.UID]bool, len(seqs))
	for _, q := range seqs {
		want[v.uids[q-1]] = true
	}
	for rows.Next() {
		x, err := scanImsg(rows)
		if err != nil {
			return nil, err
		}
		if want[x.uid] {
			out[x.uid] = x
		}
	}
	return out, rows.Err()
}

func (s *imapSession) raw(x *imsg) []byte {
	b, err := s.st.readBlob(s.u.ID, x.blob)
	if err != nil {
		s.m.h.Logf("imap: message %d of %s: %v", x.id, s.u.Username, err)
	}
	return b
}

func (s *imapSession) header(x *imsg) textproto.Header {
	p, err := s.st.blobPath(s.u.ID, x.blob)
	if err == nil {
		var f *os.File
		if f, err = os.Open(p); err == nil {
			defer f.Close()
			var h textproto.Header
			if h, err = textproto.ReadHeader(bufio.NewReader(f)); err == nil {
				return h
			}
		}
	}
	s.m.h.Logf("imap: message %d of %s: %v", x.id, s.u.Username, err)
	return textproto.Header{}
}

var errReadOnly = &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "The mailbox is open read-only"}

// setFlags stores changed flags (one modseq per message), remembering the
// modseqs as the session's own.
func (s *imapSession) setFlags(msgs []*imsg) error {
	if len(msgs) == 0 {
		return nil
	}
	tx, err := s.st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var mods []int64
	for _, x := range msgs {
		var modseq int64
		if err := tx.QueryRow(`UPDATE mail_mailboxes SET modseq=modseq+1 WHERE id=? RETURNING modseq`, s.sel.id).Scan(&modseq); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE mail_messages SET seen=?, answered=?, flagged=?, draft=?, deleted=?, keywords=?, modseq=? WHERE id=?`,
			x.seen, x.answered, x.flagged, x.draft, x.deleted, x.keywords, modseq, x.id); err != nil {
			return err
		}
		x.modseq = modseq
		mods = append(mods, modseq)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, m := range mods {
		s.sel.own[m] = true
	}
	s.changed()
	return nil
}

func (s *imapSession) Fetch(w *imapserver.FetchWriter, numSet imap.NumSet, options *imap.FetchOptions) error {
	v := s.sel
	seqs := v.targets(numSet)
	msgs, err := s.load(seqs)
	if err != nil {
		return err
	}
	// Reading a body without .PEEK sets \Seen.
	markSeen := false
	for _, bs := range options.BodySection {
		markSeen = markSeen || !bs.Peek
	}
	for _, bs := range options.BinarySection {
		markSeen = markSeen || !bs.Peek
	}
	seenNow := map[imap.UID]bool{}
	if markSeen && !v.readOnly {
		var upd []*imsg
		for _, x := range msgs {
			if !x.seen {
				x.seen = true
				upd = append(upd, x)
				seenNow[x.uid] = true
			}
		}
		if err := s.setFlags(upd); err != nil {
			return err
		}
	}
	needRaw := options.BodyStructure != nil || len(options.BodySection) > 0 || len(options.BinarySection) > 0 || len(options.BinarySectionSize) > 0
	for _, seq := range seqs {
		x := msgs[v.uids[seq-1]]
		if x == nil {
			continue // expunged meanwhile
		}
		var raw []byte
		if needRaw {
			raw = s.raw(x)
		}
		rw := w.CreateMessage(seq)
		rw.WriteUID(x.uid)
		if options.Flags || seenNow[x.uid] {
			rw.WriteFlags(x.flags())
		}
		if options.InternalDate {
			rw.WriteInternalDate(time.Unix(x.received, 0))
		}
		if options.RFC822Size {
			rw.WriteRFC822Size(x.size)
		}
		if options.Envelope {
			var h textproto.Header
			if raw != nil {
				h, _ = textproto.ReadHeader(bufio.NewReader(bytes.NewReader(raw)))
			} else {
				h = s.header(x)
			}
			rw.WriteEnvelope(imapserver.ExtractEnvelope(h))
		}
		if options.BodyStructure != nil {
			rw.WriteBodyStructure(imapserver.ExtractBodyStructure(bytes.NewReader(raw)))
		}
		for _, bs := range options.BodySection {
			b := imapserver.ExtractBodySection(bytes.NewReader(raw), bs)
			if err := writeLiteral(rw.WriteBodySection(bs, int64(len(b))), b); err != nil {
				return err
			}
		}
		for _, bs := range options.BinarySection {
			b := imapserver.ExtractBinarySection(bytes.NewReader(raw), bs)
			if err := writeLiteral(rw.WriteBinarySection(bs, int64(len(b))), b); err != nil {
				return err
			}
		}
		for _, bs := range options.BinarySectionSize {
			rw.WriteBinarySectionSize(bs, imapserver.ExtractBinarySectionSize(bytes.NewReader(raw), bs))
		}
		if err := rw.Close(); err != nil {
			return err
		}
	}
	return nil
}

func writeLiteral(wc io.WriteCloser, b []byte) error {
	_, err := wc.Write(b)
	if cerr := wc.Close(); err == nil {
		err = cerr
	}
	return err
}

func (s *imapSession) Store(w *imapserver.FetchWriter, numSet imap.NumSet, flags *imap.StoreFlags, _ *imap.StoreOptions) error {
	v := s.sel
	if v.readOnly {
		return errReadOnly
	}
	seqs := v.targets(numSet)
	msgs, err := s.load(seqs)
	if err != nil {
		return err
	}
	var upd []*imsg
	for _, x := range msgs {
		if x.apply(flags.Op, flags.Flags) {
			upd = append(upd, x)
		}
	}
	if err := s.setFlags(upd); err != nil {
		return err
	}
	if flags.Silent {
		return nil
	}
	for _, seq := range seqs {
		x := msgs[v.uids[seq-1]]
		if x == nil {
			continue
		}
		rw := w.CreateMessage(seq)
		rw.WriteUID(x.uid)
		rw.WriteFlags(x.flags())
		if err := rw.Close(); err != nil {
			return err
		}
	}
	return nil
}

func (s *imapSession) Expunge(w *imapserver.ExpungeWriter, uids *imap.UIDSet) error {
	v := s.sel
	if v.readOnly {
		return errReadOnly
	}
	rows, err := s.st.db.Query(`SELECT id, uid FROM mail_messages WHERE mailbox_id=? AND deleted=1`, v.id)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		var uid imap.UID
		rows.Scan(&id, &uid)
		if uids == nil || uids.Contains(uid) {
			ids = append(ids, id)
		}
	}
	rows.Close()
	gone, err := s.st.remove(s.u.ID, ids)
	if err != nil {
		return err
	}
	if len(gone) == 0 {
		return nil
	}
	removed := map[imap.UID]bool{}
	for _, g := range gone {
		removed[imap.UID(g.UID)] = true
	}
	for i := len(v.uids) - 1; i >= 0; i-- {
		if removed[v.uids[i]] {
			if err := w.WriteExpunge(uint32(i + 1)); err != nil {
				return err
			}
			v.uids = append(v.uids[:i], v.uids[i+1:]...)
		}
	}
	s.changed()
	return nil
}

// target finds the mailbox for COPY, MOVE and APPEND.
func (s *imapSession) target(name string) (*imapBox, error) {
	b, err := s.box(name)
	if err == errNoIMAPBox {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeTryCreate, Text: "No such mailbox"}
	}
	return b, err
}

var errOverQuota = &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeOverQuota, Text: "Not enough storage space"}

// add stores a new message in a mailbox.
func (s *imapSession) add(box int64, raw []byte, n newMessage) (*Summary, error) {
	if free := s.m.h.QuotaAvailable(s.u); free >= 0 && int64(len(raw)) > free {
		return nil, errOverQuota
	}
	blob, err := s.st.writeBlob(s.u.ID, raw)
	if err != nil {
		return nil, err
	}
	n.user, n.mailbox, n.blob, n.size, n.p = s.u.ID, box, blob, int64(len(raw)), parseMessage(raw)
	sum, err := s.st.insert(n)
	if err != nil {
		s.st.removeBlob(s.u.ID, blob)
		return nil, err
	}
	return sum, nil
}

func (s *imapSession) Copy(numSet imap.NumSet, dest string) (*imap.CopyData, error) {
	b, err := s.target(dest)
	if err != nil {
		return nil, err
	}
	v := s.sel
	seqs := v.targets(numSet)
	msgs, err := s.load(seqs)
	if err != nil {
		return nil, err
	}
	data := &imap.CopyData{UIDValidity: b.uidValidity}
	var copies []*Summary
	for _, seq := range seqs {
		x := msgs[v.uids[seq-1]]
		if x == nil {
			continue
		}
		raw := s.raw(x)
		if raw == nil {
			continue
		}
		sum, err := s.add(b.id, raw, newMessage{seen: x.seen, draft: x.draft, flagged: x.flagged, answered: x.answered,
			deleted: x.deleted, keywords: x.keywords, received: x.received})
		if err != nil {
			return nil, err
		}
		data.SourceUIDs.AddNum(x.uid)
		data.DestUIDs.AddNum(imap.UID(sum.UID))
		copies = append(copies, sum)
	}
	srcSpecial, _ := s.st.mailbox(s.u.ID, v.id)
	s.m.learnCopies(s.u, copies, srcSpecial)
	s.changed()
	return data, nil
}

func (s *imapSession) Move(w *imapserver.MoveWriter, numSet imap.NumSet, dest string) error {
	v := s.sel
	if v.readOnly {
		return errReadOnly
	}
	b, err := s.target(dest)
	if err != nil {
		return err
	}
	if b.id == v.id {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "The message is in that mailbox already"}
	}
	seqs := v.targets(numSet)
	msgs, err := s.load(seqs)
	if err != nil {
		return err
	}
	var ids []int64
	srcUID := map[int64]imap.UID{}
	for _, seq := range seqs {
		if x := msgs[v.uids[seq-1]]; x != nil {
			ids = append(ids, x.id)
			srcUID[x.id] = x.uid
		}
	}
	moved, err := s.st.move(s.u.ID, ids, b.id)
	if err != nil {
		return err
	}
	from := map[int64]int64{}
	for _, id := range ids {
		from[id] = v.id
	}
	s.m.learnMoves(s.u, moved, from)
	if len(moved) == 0 {
		return nil
	}
	data := &imap.CopyData{UIDValidity: b.uidValidity}
	removed := map[imap.UID]bool{}
	for _, m := range moved {
		data.SourceUIDs.AddNum(srcUID[m.ID])
		data.DestUIDs.AddNum(imap.UID(m.UID))
		removed[srcUID[m.ID]] = true
	}
	if err := w.WriteCopyData(data); err != nil {
		return err
	}
	for i := len(v.uids) - 1; i >= 0; i-- {
		if removed[v.uids[i]] {
			if err := w.WriteExpunge(uint32(i + 1)); err != nil {
				return err
			}
			v.uids = append(v.uids[:i], v.uids[i+1:]...)
		}
	}
	s.changed()
	return nil
}

func (s *imapSession) AppendLimit() uint32 {
	if s.m.opts.MaxSize > 0 && s.m.opts.MaxSize < 1<<32 {
		return uint32(s.m.opts.MaxSize)
	}
	return 25 << 20
}

func (s *imapSession) Append(mailbox string, r imap.LiteralReader, options *imap.AppendOptions) (*imap.AppendData, error) {
	b, err := s.target(mailbox)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(r, int64(s.AppendLimit())+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > int64(s.AppendLimit()) {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeTooBig, Text: "The message is too large"}
	}
	if b.special == boxSent {
		s.m.replaceSubmitted(s.u, b.id, parseMessage(raw).messageID)
	}
	x := &imsg{}
	x.apply(imap.StoreFlagsSet, options.Flags)
	n := newMessage{seen: x.seen, draft: x.draft, flagged: x.flagged, answered: x.answered, deleted: x.deleted, keywords: x.keywords}
	if !options.Time.IsZero() {
		n.received = options.Time.Unix()
	}
	sum, err := s.add(b.id, raw, n)
	if err != nil {
		return nil, err
	}
	s.changed()
	return &imap.AppendData{UID: imap.UID(sum.UID), UIDValidity: b.uidValidity}, nil
}

// --- search ---

func (s *imapSession) Search(kind imapserver.NumKind, criteria *imap.SearchCriteria, options *imap.SearchOptions) (*imap.SearchData, error) {
	v := s.sel
	all := make([]uint32, len(v.uids))
	for i := range all {
		all[i] = uint32(i + 1)
	}
	msgs, err := s.load(all)
	if err != nil {
		return nil, err
	}
	c := s.staticCriteria(criteria)
	data := &imap.SearchData{}
	var seqSet imap.SeqSet
	var uidSet imap.UIDSet
	for _, seq := range all {
		x := msgs[v.uids[seq-1]]
		if x == nil {
			continue
		}
		it := &searchItem{s: s, x: x, seq: seq}
		if !it.match(c) {
			continue
		}
		uidSet.AddNum(x.uid)
		num := uint32(x.uid)
		if kind == imapserver.NumKindSeq {
			seqSet.AddNum(seq)
			num = seq
		}
		if data.Min == 0 || num < data.Min {
			data.Min = num
		}
		if num > data.Max {
			data.Max = num
		}
		data.Count++
	}
	if kind == imapserver.NumKindSeq {
		data.All = seqSet
	} else {
		data.All = uidSet
	}
	if options.ReturnSave {
		v.searchRes = uidSet
	}
	return data, nil
}

// staticCriteria copies the criteria with "*" and "$" resolved.
func (s *imapSession) staticCriteria(c *imap.SearchCriteria) *imap.SearchCriteria {
	out := *c
	out.SeqNum, out.UID = nil, nil
	for _, set := range c.SeqNum {
		switch st := s.sel.staticSet(set).(type) {
		case imap.SeqSet:
			out.SeqNum = append(out.SeqNum, st)
		case imap.UIDSet: // $
			out.UID = append(out.UID, st)
		}
	}
	for _, set := range c.UID {
		out.UID = append(out.UID, s.sel.staticSet(set).(imap.UIDSet))
	}
	out.Not = nil
	for i := range c.Not {
		out.Not = append(out.Not, *s.staticCriteria(&c.Not[i]))
	}
	out.Or = nil
	for i := range c.Or {
		out.Or = append(out.Or, [2]imap.SearchCriteria{*s.staticCriteria(&c.Or[i][0]), *s.staticCriteria(&c.Or[i][1])})
	}
	return &out
}

// searchItem is a message being matched; its file is read only when a
// criterion needs it.
type searchItem struct {
	s      *imapSession
	x      *imsg
	seq    uint32
	data   []byte
	loaded bool
}

func (it *searchItem) bytes() []byte {
	if !it.loaded {
		it.data, it.loaded = it.s.raw(it.x), true
	}
	return it.data
}

func (it *searchItem) entity() *gomessage.Entity {
	e, _ := gomessage.Read(bytes.NewReader(it.bytes()))
	if e == nil {
		e, _ = gomessage.New(gomessage.Header{}, bytes.NewReader(nil))
	}
	return e
}

func (it *searchItem) match(c *imap.SearchCriteria) bool {
	x := it.x
	for _, set := range c.SeqNum {
		if !set.Contains(it.seq) {
			return false
		}
	}
	for _, set := range c.UID {
		if !set.Contains(x.uid) {
			return false
		}
	}
	if !matchDate(time.Unix(x.received, 0), c.Since, c.Before) {
		return false
	}
	if (!c.SentSince.IsZero() || !c.SentBefore.IsZero()) && !matchDate(time.Unix(x.date, 0), c.SentSince, c.SentBefore) {
		return false
	}
	has := map[string]bool{}
	for _, f := range x.flags() {
		has[strings.ToLower(string(f))] = true
	}
	for _, f := range c.Flag {
		if !has[strings.ToLower(string(f))] {
			return false
		}
	}
	for _, f := range c.NotFlag {
		if has[strings.ToLower(string(f))] {
			return false
		}
	}
	if c.Larger != 0 && x.size <= c.Larger || c.Smaller != 0 && x.size >= c.Smaller {
		return false
	}
	if len(c.Header) > 0 {
		h := it.entity().Header
		for _, hc := range c.Header {
			if !matchHeaderFields(h.FieldsByKey(hc.Key), hc.Value) {
				return false
			}
		}
	}
	for _, text := range c.Text {
		if !matchEntity(it.entity(), text, true) {
			return false
		}
	}
	for _, body := range c.Body {
		if !matchEntity(it.entity(), body, false) {
			return false
		}
	}
	for i := range c.Not {
		if it.match(&c.Not[i]) {
			return false
		}
	}
	for i := range c.Or {
		if !it.match(&c.Or[i][0]) && !it.match(&c.Or[i][1]) {
			return false
		}
	}
	return true
}

// The matching below follows go-imap's imapmemserver (MIT licence).

func matchDate(t, since, before time.Time) bool {
	// Dates without time and zone (RFC 3501).
	t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	if !since.IsZero() && t.Before(since) {
		return false
	}
	if !before.IsZero() && !t.Before(before) {
		return false
	}
	return true
}

func matchHeaderFields(fields gomessage.HeaderFields, pattern string) bool {
	if pattern == "" {
		return fields.Len() > 0
	}
	pattern = strings.ToLower(pattern)
	for fields.Next() {
		v, _ := fields.Text()
		if strings.Contains(strings.ToLower(v), pattern) {
			return true
		}
	}
	return false
}

func matchEntity(e *gomessage.Entity, pattern string, includeHeader bool) bool {
	if pattern == "" {
		return true
	}
	if includeHeader && matchHeaderFields(e.Header.Fields(), pattern) {
		return true
	}
	if mr := e.MultipartReader(); mr != nil {
		for {
			part, err := mr.NextPart()
			if err != nil {
				return false
			}
			if matchEntity(part, pattern, includeHeader) {
				return true
			}
		}
	}
	t, _, err := e.Header.ContentType()
	if err != nil && t == "" {
		t = "text/plain"
	}
	if !strings.HasPrefix(t, "text/") && !strings.HasPrefix(t, "message/") {
		return false
	}
	b, err := io.ReadAll(io.LimitReader(e.Body, 10<<20))
	if err != nil {
		return false
	}
	return bytes.Contains(bytes.ToLower(b), bytes.ToLower([]byte(pattern)))
}

// --- connection details for the web client ---

func imapHostPort(addr string) (string, int, error) { return hostPort(addr, 993) }

func hostPort(addr string, defPort int) (string, int, error) {
	addr = strings.TrimSpace(addr)
	host, port := addr, strconv.Itoa(defPort)
	if h, p, err := net.SplitHostPort(addr); err == nil {
		host, port = h, p
	}
	n, err := strconv.Atoi(port)
	if err != nil || n <= 0 || n > 65535 || host == "" || strings.ContainsAny(host, " /@") {
		return "", 0, errors.New("invalid address")
	}
	return host, n, nil
}

// imapInfo is what a user enters in a mail program (nil without IMAP).
func (m *Module) imapInfo(u *server.User) map[string]any {
	if m.opts.IMAPListen == "" || u.Limited {
		return nil
	}
	addr := m.opts.IMAPPublic
	if !m.fixed {
		addr = m.h.Setting("imap_public") // read live: no restart needed
	}
	host, port, err := imapHostPort(addr)
	if addr == "" || err != nil {
		host, port = m.opts.Hostname, 993
	}
	security := "SSL/TLS"
	if port == 143 {
		security = "STARTTLS"
	}
	var smtpInfo map[string]any
	if m.opts.SubmitListen != "" {
		saddr := m.opts.SubmitPublic
		if !m.fixed {
			saddr = m.h.Setting("submit_public")
		}
		shost, sport, err := hostPort(saddr, 465)
		if saddr == "" || err != nil {
			shost, sport = m.opts.Hostname, 465
		}
		ssec := "SSL/TLS"
		if sport == 587 || sport == 25 {
			ssec = "STARTTLS"
		}
		smtpInfo = map[string]any{"host": shost, "port": sport, "security": ssec, "remote": m.h.MailConfigured()}
	}
	return map[string]any{
		"smtp": smtpInfo,
		"host": host, "port": port, "security": security,
		"username": u.Username, "email": u.Username + "@" + m.opts.Domain,
		"twoFactor": m.h.TwoFactorEnabled(u),
		"devices":   m.h.URL("/settings/user#devices"),
	}
}
