package mail

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"path"
	"strings"
	"time"

	gomail "github.com/emersion/go-message/mail"

	"talanor/internal/server"
)

// composeReq is a message written in the web client (sent or saved as draft).
type composeReq struct {
	Draft       int64       `json:"draft"` // the draft this replaces
	From        string      `json:"from"`
	To          string      `json:"to"`
	Cc          string      `json:"cc"`
	Bcc         string      `json:"bcc"`
	Subject     string      `json:"subject"`
	Text        string      `json:"text"`
	InReplyTo   string      `json:"inReplyTo"`
	References  string      `json:"references"`
	Attachments []attachRef `json:"attachments"`
}

// attachRef names an attachment: a fresh upload, a file from Files or a
// part of a stored message (forwarding, reopened drafts).
type attachRef struct {
	Upload  string `json:"upload,omitempty"`
	File    string `json:"file,omitempty"`
	Message int64  `json:"message,omitempty"`
	Part    string `json:"part,omitempty"`
}

type userError struct{ msg string }

func (e userError) Error() string { return e.msg }

func uerr(format string, a ...any) error { return userError{fmt.Sprintf(format, a...)} }

const maxRecipients = 100

func parseAddrs(field, s string) ([]*mail.Address, error) {
	s = strings.TrimSpace(strings.Trim(strings.TrimSpace(s), ",;"))
	if s == "" {
		return nil, nil
	}
	s = strings.ReplaceAll(s, ";", ",")
	list, err := mail.ParseAddressList(s)
	if err != nil {
		// Bare lists like "a@x, b@y" with odd spacing: try one by one.
		list = nil
		for _, part := range strings.Split(s, ",") {
			if part = strings.TrimSpace(part); part == "" {
				continue
			}
			a, err := mail.ParseAddress(part)
			if err != nil {
				return nil, uerr("%s: %q is not a valid address.", field, part)
			}
			list = append(list, a)
		}
	}
	for _, a := range list {
		if !strings.Contains(a.Address, "@") || strings.ContainsAny(a.Address, " \r\n<>") {
			return nil, uerr("%s: %q is not a valid address.", field, a.Address)
		}
	}
	return list, nil
}

type built struct {
	stored   []byte // with Bcc (Sent, Drafts)
	wire     []byte // as sent
	from     string
	rcpts    []string
	subject  string
	msgID    string
	replyIDs []string
	people   []*mail.Address // all recipients, with names
}

type attachment struct {
	name, typ string
	data      []byte
}

// build turns a compose request into MIME messages.
func (m *Module) build(u *server.User, req *composeReq, draft bool) (*built, error) {
	from := strings.ToLower(strings.TrimSpace(req.From))
	ok := false
	for _, a := range m.addresses(u) {
		if a == from {
			ok = true
		}
	}
	if !ok {
		return nil, uerr("You cannot send from %q.", req.From)
	}
	to, err := parseAddrs("To", req.To)
	if err != nil {
		return nil, err
	}
	cc, err := parseAddrs("Cc", req.Cc)
	if err != nil {
		return nil, err
	}
	bcc, err := parseAddrs("Bcc", req.Bcc)
	if err != nil {
		return nil, err
	}
	b := &built{from: from, subject: cleanLine(req.Subject)}
	seen := map[string]bool{}
	for _, list := range [][]*mail.Address{to, cc, bcc} {
		for _, a := range list {
			k := strings.ToLower(a.Address)
			if !seen[k] {
				seen[k] = true
				b.rcpts = append(b.rcpts, a.Address)
				b.people = append(b.people, a)
			}
		}
	}
	if !draft && len(b.rcpts) == 0 {
		return nil, uerr("Add at least one recipient.")
	}
	if len(b.rcpts) > maxRecipients {
		return nil, uerr("Too many recipients (at most %d).", maxRecipients)
	}
	var atts []attachment
	total := len(req.Text)
	for _, ref := range req.Attachments {
		a, err := m.loadAttachment(u, ref)
		if err != nil {
			return nil, err
		}
		total += len(a.data)
		if int64(total)*4/3 > m.opts.MaxSize {
			return nil, uerr("The attachments are too big (at most %d MB in total).", m.opts.MaxSize>>20)
		}
		atts = append(atts, a)
	}
	b.msgID = "<" + randID(16) + "@" + m.opts.Domain + ">"
	b.replyIDs = msgIDs(req.InReplyTo)
	date := time.Now()
	write := func(withBcc bool) ([]byte, error) {
		var h gomail.Header
		h.SetDate(date)
		h.SetAddressList("From", []*gomail.Address{{Name: u.DisplayName, Address: from}})
		if len(to) > 0 {
			h.SetAddressList("To", conv(to))
		}
		if len(cc) > 0 {
			h.SetAddressList("Cc", conv(cc))
		}
		if withBcc && len(bcc) > 0 {
			h.SetAddressList("Bcc", conv(bcc))
		}
		h.SetSubject(b.subject)
		h.Set("Message-Id", b.msgID)
		if len(b.replyIDs) > 0 {
			h.Set("In-Reply-To", b.replyIDs[0])
			refs := msgIDs(req.References)
			if len(refs) > 20 {
				refs = append(refs[:1], refs[len(refs)-19:]...)
			}
			h.Set("References", strings.Join(refs, " "))
		}
		h.Set("MIME-Version", "1.0")
		h.Set("User-Agent", "talanor mail")
		text := strings.ReplaceAll(strings.ReplaceAll(req.Text, "\r\n", "\n"), "\n", "\r\n")
		var buf bytes.Buffer
		if len(atts) == 0 {
			h.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
			h.Set("Content-Transfer-Encoding", "quoted-printable")
			w, err := gomail.CreateSingleInlineWriter(&buf, h)
			if err != nil {
				return nil, err
			}
			io.WriteString(w, text)
			if err := w.Close(); err != nil {
				return nil, err
			}
			return buf.Bytes(), nil
		}
		mw, err := gomail.CreateWriter(&buf, h)
		if err != nil {
			return nil, err
		}
		var th gomail.InlineHeader
		th.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
		th.Set("Content-Transfer-Encoding", "quoted-printable")
		tw, err := mw.CreateSingleInline(th)
		if err != nil {
			return nil, err
		}
		io.WriteString(tw, text)
		tw.Close()
		for _, a := range atts {
			var ah gomail.AttachmentHeader
			ah.SetContentType(a.typ, nil)
			ah.SetFilename(a.name)
			ah.Set("Content-Transfer-Encoding", "base64")
			aw, err := mw.CreateAttachment(ah)
			if err != nil {
				return nil, err
			}
			aw.Write(a.data)
			aw.Close()
		}
		if err := mw.Close(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	if b.stored, err = write(true); err != nil {
		return nil, err
	}
	if len(bcc) == 0 {
		b.wire = b.stored
	} else if b.wire, err = write(false); err != nil {
		return nil, err
	}
	return b, nil
}

func conv(list []*mail.Address) []*gomail.Address {
	out := make([]*gomail.Address, len(list))
	for i, a := range list {
		out[i] = &gomail.Address{Name: a.Name, Address: a.Address}
	}
	return out
}

func typeByName(name string) string {
	if t := mime.TypeByExtension(strings.ToLower(path.Ext(name))); t != "" {
		if i := strings.IndexByte(t, ';'); i > 0 {
			t = t[:i]
		}
		return t
	}
	return "application/octet-stream"
}

func (m *Module) loadAttachment(u *server.User, ref attachRef) (attachment, error) {
	switch {
	case ref.Upload != "":
		name, typ, data, err := m.st.upload(u.ID, ref.Upload)
		if err != nil {
			return attachment{}, uerr("An attachment is no longer available; please add it again.")
		}
		return attachment{name, typ, data}, nil
	case ref.File != "":
		f, data, err := m.h.Files(u).ReadPath(ref.File, m.opts.MaxSize)
		if err != nil || f.IsDir {
			return attachment{}, uerr("%s cannot be attached.", path.Base(ref.File))
		}
		return attachment{f.Name, typeByName(f.Name), data}, nil
	case ref.Message != 0:
		s, err := m.st.get(u.ID, ref.Message)
		if err != nil {
			return attachment{}, uerr("An attachment is no longer available.")
		}
		raw, err := m.st.readBlob(u.ID, s.blob)
		if err != nil {
			return attachment{}, err
		}
		p, data, err := partData(raw, ref.Part)
		if err != nil {
			return attachment{}, uerr("An attachment is no longer available.")
		}
		return attachment{p.Name, p.Type, data}, nil
	}
	return attachment{}, errInvalid
}

// send stores the message in Sent, delivers it to local recipients and
// queues it for the others.
func (m *Module) send(u *server.User, req *composeReq) (*Summary, error) {
	b, err := m.build(u, req, false)
	if err != nil {
		return nil, err
	}
	var local []*server.User
	var remote []string
	seenUser := map[int64]bool{}
	for _, r := range b.rcpts {
		ru, err := m.resolve(r)
		switch {
		case err == nil:
			if !seenUser[ru.ID] {
				seenUser[ru.ID] = true
				local = append(local, ru)
			}
		case errors.Is(err, errNotLocal):
			remote = append(remote, r)
		default:
			return nil, uerr("There is no mailbox %s.", r)
		}
	}
	if len(remote) > 0 && !m.h.MailConfigured() {
		return nil, uerr("Sending to other domains is not set up on this server (no SMTP server configured).")
	}
	sent, err := m.deliver(u, boxSent, b.stored, deliverOpts{seen: true})
	if err != nil {
		if errors.Is(err, errQuota) {
			return nil, uerr("Your storage is full.")
		}
		return nil, err
	}
	for _, ru := range local {
		if _, err := m.deliver(ru, boxInbox, b.wire, deliverOpts{auth: "local"}); err != nil {
			m.h.Logf("local delivery to %s: %v", ru.Username, err)
			m.bounce(u, b.subject, []string{ru.Username + "@" + m.opts.Domain}, "The mailbox is full or not available.")
		}
	}
	if len(remote) > 0 {
		if err := m.st.queue(u.ID, b.from, remote, b.wire, b.subject); err != nil {
			return nil, err
		}
		m.kickOutbox()
	}
	// The answered message(s).
	for _, id := range b.replyIDs {
		rows, err := m.st.db.Query(`SELECT id FROM mail_messages WHERE user_id=? AND message_id=?`, u.ID, id)
		if err != nil {
			continue
		}
		var ids []int64
		for rows.Next() {
			var x int64
			rows.Scan(&x)
			ids = append(ids, x)
		}
		rows.Close()
		yes := true
		if changed, err := m.st.setFlags(u.ID, ids, nil, nil, &yes); err == nil {
			for _, c := range changed {
				m.hub.send(u.ID, "changed", c)
			}
		}
	}
	if req.Draft != 0 {
		m.dropDraft(u, req.Draft)
	}
	for _, a := range b.people {
		m.collect(u, a.Name, a.Address)
	}
	return sent, nil
}

// saveDraft stores the message in Drafts, replacing the previous version.
func (m *Module) saveDraft(u *server.User, req *composeReq) (*Summary, error) {
	b, err := m.build(u, req, true)
	if err != nil {
		return nil, err
	}
	s, err := m.deliver(u, boxDrafts, b.stored, deliverOpts{seen: true, draft: true})
	if err != nil {
		if errors.Is(err, errQuota) {
			return nil, uerr("Your storage is full.")
		}
		return nil, err
	}
	if req.Draft != 0 {
		m.dropDraft(u, req.Draft)
	}
	return s, nil
}

func (m *Module) dropDraft(u *server.User, id int64) {
	s, err := m.st.get(u.ID, id)
	if err != nil || !s.Draft {
		return
	}
	if gone, err := m.st.remove(u.ID, []int64{id}); err == nil {
		for _, g := range gone {
			m.hub.send(u.ID, "removed", map[string]any{"id": g.ID, "mailbox": g.Mailbox})
		}
	}
}

// bounce puts a delivery failure notice into the sender's Inbox.
func (m *Module) bounce(u *server.User, subject string, rcpts []string, reason string) {
	var h gomail.Header
	h.SetDate(time.Now())
	h.SetAddressList("From", []*gomail.Address{{Name: "Mail Delivery System", Address: "mailer-daemon@" + m.opts.Domain}})
	if p := m.primaryAddress(u); p != "" {
		h.SetAddressList("To", []*gomail.Address{{Name: u.DisplayName, Address: p}})
	}
	h.SetSubject("Undelivered: " + subject)
	h.Set("Message-Id", "<"+randID(16)+"@"+m.opts.Domain+">")
	h.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
	h.Set("Content-Transfer-Encoding", "quoted-printable")
	var buf bytes.Buffer
	w, err := gomail.CreateSingleInlineWriter(&buf, h)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "Your message %q could not be delivered to:\r\n\r\n", subject)
	for _, r := range rcpts {
		fmt.Fprintf(w, "    %s\r\n", r)
	}
	fmt.Fprintf(w, "\r\nReason:\r\n\r\n    %s\r\n\r\nThe message is in your Sent folder.\r\n", strings.ReplaceAll(reason, "\n", "\r\n    "))
	w.Close()
	if _, err := m.deliver(u, boxInbox, buf.Bytes(), deliverOpts{auth: "local"}); err != nil {
		m.h.Logf("bounce for %s: %v", u.Username, err)
	}
}

// collect adds a recipient the user wrote to to their contacts ("Collected
// contacts"), unless they are known already or it is one of the user's own
// addresses.
func (m *Module) collect(u *server.User, name, email string) {
	for _, a := range m.addresses(u) {
		if strings.EqualFold(a, email) {
			return
		}
	}
	if added, err := m.h.CollectContact(u, name, email); err != nil {
		m.h.Logf("collecting contact %s for %s: %v", email, u.Username, err)
	} else if added {
		m.hub.send(u.ID, "contact", map[string]any{"email": email})
	}
}
