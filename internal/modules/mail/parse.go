package mail

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"mime"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset" // non UTF-8 charsets
	gomail "github.com/emersion/go-message/mail"
)

// parsed is what the store keeps of a message.
type parsed struct {
	subject     string
	from        Addr
	to, cc      []Addr
	date        time.Time
	messageID   string
	inReplyTo   string
	refs        []string
	snippet     string
	text        string // plain text for the search index
	attachments bool
	itip        string // METHOD of a calendar part (REQUEST, REPLY, CANCEL, …)
}

func (p *parsed) addrText() string {
	var b strings.Builder
	for _, a := range append(append([]Addr{p.from}, p.to...), p.cc...) {
		b.WriteString(a.Name + " " + a.Email + " ")
	}
	return b.String()
}

const maxIndexText = 256 << 10

func readMessage(raw []byte) (*message.Entity, error) {
	e, err := message.Read(bytes.NewReader(raw))
	if err != nil && e == nil {
		return nil, err
	}
	// Unknown charsets or encodings still give a usable entity.
	return e, nil
}

func addrList(h gomail.Header, key string) []Addr {
	list, err := h.AddressList(key)
	out := []Addr{}
	if err != nil {
		// Fall back to the raw value, so broken headers still show something.
		if v := strings.TrimSpace(h.Get(key)); v != "" {
			for _, part := range strings.Split(v, ",") {
				if a, err := mail.ParseAddress(strings.TrimSpace(part)); err == nil {
					out = append(out, Addr{a.Name, a.Address})
				}
			}
		}
		return out
	}
	for _, a := range list {
		out = append(out, Addr{a.Name, a.Address})
	}
	return out
}

var msgIDRe = regexp.MustCompile(`<[^<>\s]+>`)

func msgIDs(v string) []string {
	return msgIDRe.FindAllString(v, -1)
}

func firstMsgID(v string) string {
	if ids := msgIDs(v); len(ids) > 0 {
		return ids[0]
	}
	return strings.TrimSpace(v)
}

// parseMessage reads the headers and text of a message.
func parseMessage(raw []byte) *parsed {
	p := &parsed{date: time.Now()}
	e, err := readMessage(raw)
	if err != nil {
		p.subject = "(unreadable message)"
		return p
	}
	h := gomail.Header{Header: e.Header}
	if s, err := h.Subject(); err == nil {
		p.subject = s
	} else {
		p.subject = h.Get("Subject")
	}
	p.subject = cleanLine(p.subject)
	if from := addrList(h, "From"); len(from) > 0 {
		p.from = from[0]
	}
	p.to = addrList(h, "To")
	p.cc = addrList(h, "Cc")
	if d, err := h.Date(); err == nil && !d.IsZero() {
		p.date = d
	}
	p.messageID = firstMsgID(h.Get("Message-Id"))
	if p.messageID != "" && !strings.HasPrefix(p.messageID, "<") {
		p.messageID = "<" + p.messageID + ">"
	}
	p.inReplyTo = firstMsgID(h.Get("In-Reply-To"))
	p.refs = msgIDs(h.Get("References"))
	if len(p.refs) > 50 {
		p.refs = p.refs[len(p.refs)-50:]
	}
	text, htm := "", ""
	e.Walk(func(path []int, part *message.Entity, err error) error {
		if err != nil || part.MultipartReader() != nil {
			return nil
		}
		ct, _, _ := part.Header.ContentType()
		if p.itip == "" && isCalendar(part, ct) {
			if data, _ := io.ReadAll(io.LimitReader(part.Body, maxICS)); len(data) > 0 {
				p.itip = icsMethod(data)
			}
		}
		if isAttachment(part) {
			p.attachments = true
			return nil
		}
		switch ct {
		case "text/plain":
			if text == "" {
				text = readText(part)
			}
		case "text/html":
			if htm == "" {
				htm = readText(part)
			}
		}
		return nil
	})
	if text == "" && htm != "" {
		text = htmlToText(htm)
	}
	if len(text) > maxIndexText {
		text = text[:maxIndexText]
	}
	p.text = text
	p.snippet = snippet(text)
	return p
}

func cleanLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

func isAttachment(e *message.Entity) bool {
	disp, params, _ := e.Header.ContentDisposition()
	if disp == "attachment" {
		return true
	}
	ct, ctParams, _ := e.Header.ContentType()
	if strings.HasPrefix(ct, "multipart/") {
		return false
	}
	if disp == "inline" && (ct == "text/plain" || ct == "text/html") && params["filename"] == "" {
		return false
	}
	if ct == "text/plain" || ct == "text/html" {
		return params["filename"] != "" || ctParams["name"] != ""
	}
	if ct == "text/calendar" && disp != "attachment" && params["filename"] == "" && ctParams["name"] == "" {
		return false // the invitation part of an invitation email
	}
	// Inline pictures referenced from HTML (Content-ID) are not attachments.
	if e.Header.Get("Content-Id") != "" && disp != "attachment" && strings.HasPrefix(ct, "image/") {
		return false
	}
	return ct != "" && ct != "text/enriched"
}

const maxTextPart = 2 << 20

func readText(e *message.Entity) string {
	b, _ := io.ReadAll(io.LimitReader(e.Body, maxTextPart))
	if !utf8.Valid(b) {
		b = bytes.ToValidUTF8(b, []byte("�"))
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

var (
	reTags    = regexp.MustCompile(`(?is)<(script|style|head)[^>]*>.*?</(script|style|head)>|<[^>]*>`)
	reBlock   = regexp.MustCompile(`(?i)<(br|/p|/div|/tr|/li|/h[1-6])[^>]*>`)
	reSpaces  = regexp.MustCompile(`[ \t\x{a0}]+`)
	reNewline = regexp.MustCompile(`\n\s*\n\s*\n+`)
)

func htmlToText(s string) string {
	s = reBlock.ReplaceAllString(s, "\n$0")
	s = reTags.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = reSpaces.ReplaceAllString(s, " ")
	s = reNewline.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func snippet(text string) string {
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ">") {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(line)
		if b.Len() > 300 {
			break
		}
	}
	s := reSpaces.ReplaceAllString(b.String(), " ")
	if len(s) > 200 {
		cut := 200
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

// --- full view for the reader ---

// Part is an attachment (or inline picture) of a message.
type Part struct {
	Path   string `json:"part"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Size   int64  `json:"size"`
	CID    string `json:"cid,omitempty"`
	Inline bool   `json:"inline,omitempty"`
}

// View is a message as shown in the reader.
type View struct {
	Text        string `json:"text"`
	HasHTML     bool   `json:"hasHtml"`
	RemoteImgs  bool   `json:"remoteImages"`
	Images      bool   `json:"images"` // remote or embedded pictures (or fonts): hidden until the reader asks
	Attachments []Part `json:"attachments"`
	ReplyTo     []Addr `json:"replyTo,omitempty"`
	ListUnsub   string `json:"listUnsubscribe,omitempty"`
	html        string
	cids        map[string]string // content id -> part path
}

func pathString(path []int) string {
	if len(path) == 0 {
		return "0"
	}
	s := make([]string, len(path))
	for i, p := range path {
		s[i] = strconv.Itoa(p + 1)
	}
	return strings.Join(s, ".")
}

func partName(e *message.Entity, ct string, n int) string {
	_, params, _ := e.Header.ContentDisposition()
	name := params["filename"]
	if name == "" {
		_, cp, _ := e.Header.ContentType()
		name = cp["name"]
	}
	if name == "" {
		ext := ""
		if exts, _ := mime.ExtensionsByType(ct); len(exts) > 0 {
			ext = exts[0]
		}
		if ct == "message/rfc822" {
			ext = ".eml"
		}
		name = fmt.Sprintf("attachment-%d%s", n, ext)
	}
	return cleanFileName(name)
}

func cleanFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, ". ")
	if name == "" {
		name = "attachment"
	}
	if len(name) > 200 {
		name = name[:200]
	}
	return name
}

// reEmbedded finds pictures or fonts that come with the message itself.
var reEmbedded = regexp.MustCompile(`(?i)cid:|data:\s*(image|font|application)/`)

var reRemote = regexp.MustCompile(`(?i)(src|background)\s*=\s*["']?\s*(https?:)?//|url\(\s*["']?\s*(https?:)?//`)

// viewMessage builds the reader view.
func viewMessage(raw []byte) *View {
	v := &View{Attachments: []Part{}, cids: map[string]string{}}
	e, err := readMessage(raw)
	if err != nil {
		v.Text = "(This message could not be read.)"
		return v
	}
	h := gomail.Header{Header: e.Header}
	v.ReplyTo = addrList(h, "Reply-To")
	if lu := h.Get("List-Unsubscribe"); lu != "" {
		for _, u := range regexp.MustCompile(`<([^>]+)>`).FindAllStringSubmatch(lu, -1) {
			if strings.HasPrefix(u[1], "https://") || strings.HasPrefix(u[1], "mailto:") {
				v.ListUnsub = u[1]
				break
			}
		}
	}
	n := 0
	e.Walk(func(path []int, part *message.Entity, err error) error {
		if err != nil || part.MultipartReader() != nil {
			return nil
		}
		ct, _, _ := part.Header.ContentType()
		if ct == "" {
			ct = "text/plain"
		}
		attach := isAttachment(part)
		if !attach && ct == "text/plain" && v.Text == "" {
			v.Text = readText(part)
			return nil
		}
		if !attach && ct == "text/html" && v.html == "" {
			v.html = readText(part)
			return nil
		}
		if !attach && (ct == "text/plain" || ct == "text/html") {
			return nil // alternative parts we already have
		}
		if !attach && ct == "text/calendar" {
			return nil // the invitation itself: shown as a card, not as a file
		}
		n++
		data, _ := io.ReadAll(part.Body)
		p := Part{Path: pathString(path), Type: ct, Size: int64(len(data)), Name: partName(part, ct, n)}
		if cid := strings.Trim(part.Header.Get("Content-Id"), "<> "); cid != "" {
			p.CID = cid
			v.cids[cid] = p.Path
			disp, _, _ := part.Header.ContentDisposition()
			p.Inline = disp != "attachment" && strings.HasPrefix(ct, "image/")
		}
		v.Attachments = append(v.Attachments, p)
		return nil
	})
	v.HasHTML = strings.TrimSpace(v.html) != ""
	if v.Text == "" && v.HasHTML {
		v.Text = htmlToText(v.html)
	}
	if v.HasHTML {
		v.RemoteImgs = reRemote.MatchString(v.html)
		v.Images = v.RemoteImgs || reEmbedded.MatchString(v.html)
	}
	return v
}

// partData returns the decoded content of the part at path ("1.2").
func partData(raw []byte, want string) (*Part, []byte, error) {
	e, err := readMessage(raw)
	if err != nil {
		return nil, nil, err
	}
	var found *Part
	var data []byte
	n := 0
	e.Walk(func(path []int, part *message.Entity, err error) error {
		if err != nil || part.MultipartReader() != nil || found != nil {
			return nil
		}
		ct, _, _ := part.Header.ContentType()
		if ct == "" {
			ct = "text/plain"
		}
		attach := isAttachment(part)
		if attach || !(ct == "text/plain" || ct == "text/html" || ct == "text/calendar") {
			n++
		}
		if pathString(path) != want {
			return nil
		}
		data, _ = io.ReadAll(part.Body)
		found = &Part{Path: want, Type: ct, Size: int64(len(data)), Name: partName(part, ct, n)}
		return nil
	})
	if found == nil {
		return nil, nil, errNotFound
	}
	return found, data, nil
}

// inlineHTML returns the HTML body with cid: references replaced by data:
// URLs (up to a total size), ready for the sandboxed frame.
func inlineHTML(raw []byte, v *View) string {
	if !v.HasHTML {
		return ""
	}
	budget := 8 << 20
	re := regexp.MustCompile(`(?i)cid:([^"'\s)>]+)`)
	cache := map[string]string{}
	return re.ReplaceAllStringFunc(v.html, func(m string) string {
		cid := m[4:]
		if u, ok := cache[cid]; ok {
			return u
		}
		path, ok := v.cids[cid]
		if !ok {
			return m
		}
		p, data, err := partData(raw, path)
		if err != nil || len(data) > budget || !strings.HasPrefix(p.Type, "image/") || p.Type == "image/svg+xml" {
			return m
		}
		budget -= len(data)
		u := "data:" + p.Type + ";base64," + base64.StdEncoding.EncodeToString(data)
		cache[cid] = u
		return u
	})
}

func gomailHeader(e *message.Entity) gomail.Header { return gomail.Header{Header: e.Header} }

// --- calendar parts (invitations) ---

const maxICS = 1 << 20

var reMethod = regexp.MustCompile(`(?im)^METHOD:\s*([A-Za-z-]+)\s*$`)

func isCalendar(e *message.Entity, ct string) bool {
	if ct == "text/calendar" || ct == "application/ics" {
		return true
	}
	_, params, _ := e.Header.ContentDisposition()
	_, cp, _ := e.Header.ContentType()
	name := strings.ToLower(params["filename"] + cp["name"])
	return strings.HasSuffix(name, ".ics") && (ct == "application/octet-stream" || strings.HasPrefix(ct, "text/"))
}

// icsMethod returns the METHOD of calendar data ("" without one: a plain
// .ics file, not a scheduling message).
func icsMethod(data []byte) string {
	if m := reMethod.FindSubmatch(data); m != nil {
		return strings.ToUpper(string(m[1]))
	}
	return ""
}

// calendarPart returns the scheduling message (iTIP) of an email: the
// first calendar part with a METHOD, preferring text/calendar.
func calendarPart(raw []byte) []byte {
	e, err := readMessage(raw)
	if err != nil {
		return nil
	}
	var found, fallback []byte
	e.Walk(func(path []int, part *message.Entity, err error) error {
		if err != nil || found != nil || part.MultipartReader() != nil {
			return nil
		}
		ct, _, _ := part.Header.ContentType()
		if !isCalendar(part, ct) {
			return nil
		}
		data, _ := io.ReadAll(io.LimitReader(part.Body, maxICS))
		if icsMethod(data) == "" {
			return nil
		}
		if ct == "text/calendar" {
			found = data
		} else if fallback == nil {
			fallback = data
		}
		return nil
	})
	if found != nil {
		return found
	}
	return fallback
}
