package mail

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"time"

	gomessage "github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
	"github.com/emersion/go-message/textproto"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"talanor/internal/server"
)

// SMTP submission: mail programs send through the server (port 465/587 on
// the public side, through the same relay as IMAP). A message goes the
// way the web client's messages go: a copy to Sent, local recipients get
// it directly, the others through the outbox and the smarthost. Mail
// programs usually also save their own copy to Sent over IMAP; when that
// copy arrives (same Message-ID, within an hour) it replaces ours, so there
// is one copy and it keeps the Bcc line.

const (
	submitPerHour        = 200 // messages per account
	submitConnsPerMinute = 60  // per client address
	submitDedupWindow    = time.Hour
	authSubmission       = "submission" // mail_messages.auth of our Sent copies
)

func (m *Module) runSubmission(ctx context.Context) {
	logf := prefixLogf(m.h.Logf, "submission: ")
	ml, err := m.openListeners(logf, m.opts.SubmitListen, m.opts.SubmitTLS)
	if err != nil {
		logf("%v", err)
		return
	}
	var servers []*smtp.Server
	for _, l := range ml.listeners {
		srv := smtp.NewServer(&submitBackend{m: m})
		srv.Domain = m.opts.Hostname
		srv.MaxMessageBytes = m.opts.MaxSize
		srv.MaxRecipients = maxRecipients
		srv.ReadTimeout = 5 * time.Minute
		srv.WriteTimeout = 2 * time.Minute
		srv.EnableSMTPUTF8 = true
		srv.ErrorLog = plainLogger{logf}
		srv.TLSConfig = ml.starttls
		srv.AllowInsecureAuth = l.insecureAuth
		servers = append(servers, srv)
		ml.serve(ctx, logf, func() error {
			if err := srv.Serve(l.l); !errors.Is(err, smtp.ErrServerClosed) {
				return err
			}
			return nil
		})
	}
	m.listenMu.Lock()
	m.submitAddr = ml.addr()
	m.listenMu.Unlock()
	close(m.submitReady)
	logf("mail programs send on %s (%s, proxy protocol: %v)", ml.addr(), ml.mode, m.opts.ProxyProtocol)
	<-ctx.Done()
	for _, s := range servers {
		s.Close()
	}
	ml.close()
	ml.wg.Wait()
}

// SubmitAddr waits until the submission listener runs and returns its address.
func (m *Module) SubmitAddr(timeout time.Duration) string {
	select {
	case <-m.submitReady:
	case <-time.After(timeout):
		return ""
	}
	m.listenMu.Lock()
	defer m.listenMu.Unlock()
	return m.submitAddr.String()
}

// plainLogger adapts a log function for go-smtp and go-imap.
type plainLogger struct{ logf func(string, ...any) }

func (l plainLogger) Printf(format string, v ...any) { l.logf(format, v...) }
func (l plainLogger) Println(v ...any)               { l.logf("%s", strings.TrimSpace(fmt.Sprintln(v...))) }

type submitBackend struct{ m *Module }

func (b *submitBackend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	ip, _ := netip.AddrFromSlice(clientIP(c.Conn().RemoteAddr()))
	ip = ip.Unmap()
	if !b.m.rate.allow("submit-conn:"+ip.String(), submitConnsPerMinute, time.Minute) {
		return nil, &smtp.SMTPError{Code: 421, EnhancedCode: smtp.EnhancedCode{4, 7, 0}, Message: "Too many connections, try again later"}
	}
	return &submitSession{m: b.m, ip: ip}, nil
}

type submitSession struct {
	m      *Module
	ip     netip.Addr
	u      *server.User
	from   string
	local  []*server.User
	remote []string
	rcpts  []string
}

var (
	errSubmitAuth = &smtp.SMTPError{Code: 535, EnhancedCode: smtp.EnhancedCode{5, 7, 8}, Message: "Authentication failed"}
	errSubmit2FA  = &smtp.SMTPError{Code: 535, EnhancedCode: smtp.EnhancedCode{5, 7, 8}, Message: "Two-factor authentication is on: use an app password"}
)

func (s *submitSession) AuthMechanisms() []string { return []string{sasl.Plain, sasl.Login} }

func (s *submitSession) Auth(mech string) (sasl.Server, error) {
	switch mech {
	case sasl.Plain:
		return sasl.NewPlainServer(func(identity, username, password string) error {
			if identity != "" && identity != username {
				return errSubmitAuth
			}
			return s.login(username, password)
		}), nil
	case sasl.Login:
		return &loginServer{auth: s.login}, nil
	}
	return nil, smtp.ErrAuthUnknownMechanism
}

func (s *submitSession) login(username, password string) error {
	username = strings.TrimSpace(username)
	if local, domain, ok := strings.Cut(username, "@"); ok && strings.EqualFold(domain, s.m.opts.Domain) {
		username = local
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	u, err := s.m.h.CheckLogin(ctx, s.ip, username, password)
	if errors.Is(err, server.ErrNeeds2FA) {
		return errSubmit2FA
	}
	if err != nil {
		return errSubmitAuth
	}
	s.u = u
	return nil
}

// loginServer is the server side of AUTH LOGIN (still used by Outlook
// and older programs), which go-sasl only has as a client.
type loginServer struct {
	auth  func(username, password string) error
	state int
	user  string
}

func (l *loginServer) Next(resp []byte) ([]byte, bool, error) {
	switch l.state {
	case 0:
		if len(resp) > 0 { // initial response: the user name
			l.user, l.state = string(resp), 2
			return []byte("Password:"), false, nil
		}
		l.state = 1
		return []byte("Username:"), false, nil
	case 1:
		l.user, l.state = string(resp), 2
		return []byte("Password:"), false, nil
	case 2:
		l.state = 3
		return nil, true, l.auth(l.user, string(resp))
	}
	return nil, false, errors.New("unexpected response")
}

func (s *submitSession) Reset() {
	s.from, s.local, s.remote, s.rcpts = "", nil, nil, nil
}

func (s *submitSession) Logout() error { return nil }

func (s *submitSession) mayUse(addr string) bool {
	for _, a := range s.m.addresses(s.u) {
		if strings.EqualFold(a, addr) {
			return true
		}
	}
	return false
}

func (s *submitSession) Mail(from string, opts *smtp.MailOptions) error {
	s.Reset()
	if s.u == nil {
		return smtp.ErrAuthRequired
	}
	if opts != nil && opts.Size > s.m.opts.MaxSize {
		return smtp.ErrDataTooLarge
	}
	if !s.mayUse(from) {
		return &smtp.SMTPError{Code: 553, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "You cannot send from " + from}
	}
	if !s.m.rate.allow("submit:"+strconv.FormatInt(s.u.ID, 10), submitPerHour, time.Hour) {
		return &smtp.SMTPError{Code: 450, EnhancedCode: smtp.EnhancedCode{4, 7, 0}, Message: "Too many messages, try again later"}
	}
	s.from = strings.ToLower(from)
	return nil
}

func (s *submitSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	if s.u == nil {
		return smtp.ErrAuthRequired
	}
	if s.from == "" {
		return &smtp.SMTPError{Code: 503, EnhancedCode: smtp.EnhancedCode{5, 5, 1}, Message: "MAIL first"}
	}
	if len(s.rcpts) >= maxRecipients {
		return &smtp.SMTPError{Code: 452, EnhancedCode: smtp.EnhancedCode{4, 5, 3}, Message: "Too many recipients"}
	}
	ru, err := s.m.resolve(to)
	switch {
	case err == nil:
		for _, x := range s.local {
			if x.ID == ru.ID {
				s.rcpts = append(s.rcpts, to)
				return nil
			}
		}
		s.local = append(s.local, ru)
	case errors.Is(err, errNotLocal):
		if !s.m.h.MailConfigured() {
			return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "Sending to other domains is not set up on this server"}
		}
		s.remote = append(s.remote, to)
	default:
		return errNoMailbox
	}
	s.rcpts = append(s.rcpts, to)
	return nil
}

func (s *submitSession) Data(r io.Reader) error {
	if s.u == nil {
		return smtp.ErrAuthRequired
	}
	raw, err := io.ReadAll(io.LimitReader(r, s.m.opts.MaxSize+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > s.m.opts.MaxSize {
		return smtp.ErrDataTooLarge
	}
	wire, people, subject, err := s.prepare(raw)
	if err != nil {
		return err
	}
	u := s.u
	if _, err := s.m.deliver(u, boxSent, wire, deliverOpts{seen: true, auth: authSubmission}); err != nil {
		if errors.Is(err, errQuota) {
			return &smtp.SMTPError{Code: 552, EnhancedCode: smtp.EnhancedCode{5, 2, 2}, Message: "Your storage is full"}
		}
		s.m.h.Logf("submission: Sent copy for %s: %v", u.Username, err)
		return errTemp
	}
	for _, ru := range s.local {
		if _, err := s.m.deliver(ru, boxInbox, wire, deliverOpts{auth: "local"}); err != nil {
			s.m.h.Logf("local delivery to %s: %v", ru.Username, err)
			s.m.bounce(u, subject, []string{ru.Username + "@" + s.m.opts.Domain}, "The mailbox is full or not available.")
		}
	}
	if len(s.remote) > 0 {
		if err := s.m.st.queue(u.ID, s.from, s.remote, wire, subject); err != nil {
			return errTemp
		}
		s.m.kickOutbox()
	}
	for _, a := range people {
		s.m.collect(u, a.Name, a.Address)
	}
	return nil
}

// prepare checks the From line and makes the message ready to go out: no
// Bcc line, Date and Message-ID added when missing.
func (s *submitSession) prepare(raw []byte) (wire []byte, people []*mail.Address, subject string, err error) {
	br := bufio.NewReader(bytes.NewReader(raw))
	th, err := textproto.ReadHeader(br)
	if err != nil {
		return nil, nil, "", &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "The message header cannot be read"}
	}
	body, _ := io.ReadAll(br)
	h := mail.Header{Header: gomessage.Header{Header: th}}
	from, _ := h.AddressList("From")
	if len(from) == 0 {
		return nil, nil, "", &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "The message has no From line"}
	}
	for _, a := range from {
		if !s.mayUse(a.Address) {
			return nil, nil, "", &smtp.SMTPError{Code: 553, EnhancedCode: smtp.EnhancedCode{5, 7, 1}, Message: "You cannot send as " + a.Address}
		}
	}
	for _, k := range []string{"To", "Cc", "Bcc"} {
		list, _ := h.AddressList(k)
		people = append(people, list...)
	}
	subject, _ = h.Subject()
	h.Del("Bcc")
	if !h.Has("Date") {
		h.SetDate(time.Now())
	}
	if !h.Has("Message-Id") {
		h.Set("Message-Id", "<"+randID(16)+"@"+s.m.opts.Domain+">")
	}
	var out bytes.Buffer
	if err := textproto.WriteHeader(&out, h.Header.Header); err != nil {
		return nil, nil, "", err
	}
	out.Write(body)
	return out.Bytes(), people, subject, nil
}

// replaceSubmitted drops our Sent copies of a message that a mail program
// now saves itself (see the top of this file).
func (m *Module) replaceSubmitted(u *server.User, box int64, messageID string) {
	if messageID == "" {
		return
	}
	rows, err := m.st.db.Query(`SELECT id FROM mail_messages WHERE user_id=? AND mailbox_id=? AND message_id=? AND auth=? AND received>=?`,
		u.ID, box, messageID, authSubmission, time.Now().Add(-submitDedupWindow).Unix())
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) > 0 {
		m.st.remove(u.ID, ids)
	}
}
