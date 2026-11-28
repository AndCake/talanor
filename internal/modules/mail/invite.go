package mail

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	gomail "github.com/emersion/go-message/mail"

	"talanor/internal/server"
)

// Calendar invitations: the calendar (core) decides what to send when an
// event with guests changes (server.EventCalendarITIP); this sends it as
// an invitation email that calendar programs understand (text/calendar
// with METHOD, plus an .ics attachment). Incoming invitations are handed to
// the calendar on delivery (deliver.go); the web client shows them with
// their state and answers them through the API below.

func (m *Module) initInvites() {
	m.h.AddAddresses(m.addresses)
	m.h.Events().Subscribe(server.EventCalendarITIP, func(ev server.Event) {
		it, ok := ev.Data.(*server.ITIP)
		if !ok {
			return
		}
		u, err := m.h.UserByID(ev.UserID)
		if err != nil {
			return
		}
		if err := m.sendITIP(u, it); err != nil {
			m.h.Logf("invitation %s %q from %s: %v", it.Method, it.Summary, u.Username, err)
		}
	})
}

func when(it *server.ITIP) string {
	if it.Start.IsZero() {
		return ""
	}
	if it.AllDay {
		return it.Start.UTC().Format("Mon, 2 Jan 2006")
	}
	return it.Start.Format("Mon, 2 Jan 2006 15:04 MST")
}

func itipSubject(it *server.ITIP) string {
	title := it.Summary
	if title == "" {
		title = "(no title)"
	}
	if w := when(it); w != "" {
		title += " @ " + w
	}
	switch it.Method {
	case "REQUEST":
		if it.Updated {
			return "Updated invitation: " + title
		}
		return "Invitation: " + title
	case "CANCEL":
		if it.Occurrence {
			return "Cancelled occurrence: " + title
		}
		return "Cancelled: " + title
	case "REPLY":
		switch it.PartStat {
		case "ACCEPTED":
			return "Accepted: " + title
		case "TENTATIVE":
			return "Tentatively accepted: " + title
		case "DECLINED":
			return "Declined: " + title
		}
		return "Answer: " + title
	}
	return title
}

func itipText(name string, it *server.ITIP) string {
	var b strings.Builder
	details := func() {
		b.WriteString("    " + it.Summary + "\n")
		if w := when(it); w != "" {
			b.WriteString("    When:  " + w + "\n")
		}
		if it.Location != "" {
			b.WriteString("    Where: " + it.Location + "\n")
		}
	}
	switch it.Method {
	case "REQUEST":
		if it.Updated {
			fmt.Fprintf(&b, "%s changed this event:\n\n", name)
		} else {
			fmt.Fprintf(&b, "%s invites you to:\n\n", name)
		}
		details()
		if it.Description != "" {
			b.WriteString("\n" + it.Description + "\n")
		}
		b.WriteString("\nAnswer with the buttons of your mail or calendar program (or open the attached invite.ics).\n")
	case "CANCEL":
		fmt.Fprintf(&b, "%s cancelled this event:\n\n", name)
		details()
	case "REPLY":
		verb := map[string]string{"ACCEPTED": "accepted", "TENTATIVE": "tentatively accepted", "DECLINED": "declined"}[it.PartStat]
		if verb == "" {
			verb = "answered"
		}
		fmt.Fprintf(&b, "%s has %s the invitation to:\n\n", name, verb)
		details()
	}
	return strings.ReplaceAll(b.String(), "\n", "\r\n")
}

// buildITIP builds the invitation email.
func (m *Module) buildITIP(u *server.User, from string, to []string, it *server.ITIP) ([]byte, error) {
	var h gomail.Header
	h.SetDate(time.Now())
	h.SetAddressList("From", []*gomail.Address{{Name: u.DisplayName, Address: from}})
	var list []*gomail.Address
	for _, a := range to {
		list = append(list, &gomail.Address{Address: a})
	}
	h.SetAddressList("To", list)
	h.SetSubject(itipSubject(it))
	h.Set("Message-Id", "<"+randID(16)+"@"+m.opts.Domain+">")
	h.Set("MIME-Version", "1.0")
	h.Set("User-Agent", "talanor mail")
	var buf bytes.Buffer
	mw, err := gomail.CreateWriter(&buf, h)
	if err != nil {
		return nil, err
	}
	alt, err := mw.CreateInline()
	if err != nil {
		return nil, err
	}
	var th gomail.InlineHeader
	th.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
	th.Set("Content-Transfer-Encoding", "quoted-printable")
	w, err := alt.CreatePart(th)
	if err != nil {
		return nil, err
	}
	name := u.DisplayName
	if name == "" {
		name = from
	}
	io.WriteString(w, itipText(name, it))
	w.Close()
	var ch gomail.InlineHeader
	ch.SetContentType("text/calendar", map[string]string{"charset": "utf-8", "method": it.Method})
	ch.Set("Content-Transfer-Encoding", "quoted-printable")
	w, err = alt.CreatePart(ch)
	if err != nil {
		return nil, err
	}
	io.WriteString(w, it.ICS)
	w.Close()
	alt.Close()
	var ah gomail.AttachmentHeader
	ah.SetContentType("application/ics", map[string]string{"name": "invite.ics"})
	ah.SetFilename("invite.ics")
	ah.Set("Content-Transfer-Encoding", "base64")
	w, err = mw.CreateAttachment(ah)
	if err != nil {
		return nil, err
	}
	io.WriteString(w, it.ICS)
	w.Close()
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// sendITIP delivers a scheduling message: directly to people on this
// server, through the smarthost to others. It is not kept in Sent.
func (m *Module) sendITIP(u *server.User, it *server.ITIP) error {
	addrs := m.addresses(u)
	from := ""
	for _, a := range addrs {
		if strings.EqualFold(a, it.From) {
			from = a
		}
	}
	if from == "" && len(addrs) > 0 {
		from = addrs[0]
	}
	if from == "" {
		return errors.New("the user has no mail address")
	}
	raw, err := m.buildITIP(u, from, it.To, it)
	if err != nil {
		return err
	}
	if it.Method == "REQUEST" {
		for _, r := range it.To {
			m.collect(u, "", r)
		}
	}
	var remote []string
	for _, r := range it.To {
		ru, err := m.resolve(r)
		switch {
		case err == nil:
			if _, err := m.deliver(ru, boxInbox, raw, deliverOpts{auth: "local"}); err != nil {
				m.h.Logf("invitation to %s: %v", ru.Username, err)
			}
		case errors.Is(err, errNotLocal):
			remote = append(remote, r)
		default:
			m.h.Logf("invitation: there is no mailbox %s", r)
		}
	}
	if len(remote) == 0 {
		return nil
	}
	if !m.h.MailConfigured() {
		return errors.New("no SMTP server for outgoing mail; not sent to " + strings.Join(remote, ", "))
	}
	if err := m.st.queue(u.ID, from, remote, raw, itipSubject(it)); err != nil {
		return err
	}
	m.kickOutbox()
	return nil
}

// --- API: invitations in the web client ---

func (m *Module) messageICS(u *server.User, id int64) (*Summary, []byte, error) {
	s, raw, err := m.loadRaw(u, id)
	if err != nil {
		return nil, nil, err
	}
	ics := calendarPart(raw)
	if ics == nil {
		return nil, nil, errNotFound
	}
	return s, ics, nil
}

func (m *Module) getInvite(w http.ResponseWriter, u *server.User, id int64) {
	s, ics, err := m.messageICS(u, id)
	if err != nil {
		m.fail(w, err)
		return
	}
	inv, err := m.h.Calendar(u).Inspect(ics, s.From.Email)
	if err != nil {
		m.fail(w, uerr("The invitation could not be read: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

func (m *Module) rsvp(w http.ResponseWriter, u *server.User, id int64, status string) {
	s, ics, err := m.messageICS(u, id)
	if err != nil {
		m.fail(w, err)
		return
	}
	inv, err := m.h.Calendar(u).Respond(ics, s.From.Email, status)
	if err != nil {
		m.fail(w, uerr("%s", strings.ToUpper(err.Error()[:1])+err.Error()[1:]+"."))
		return
	}
	writeJSON(w, http.StatusOK, inv)
}
