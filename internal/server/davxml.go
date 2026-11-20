package server

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	nsDAV   = "DAV:"
	nsSabre = "http://sabredav.org/ns"
	nsOC    = "http://owncloud.org/ns"
	nsNC    = "http://nextcloud.org/ns"
	nsCal   = "urn:ietf:params:xml:ns:caldav"
	nsCS    = "http://calendarserver.org/ns/"
	nsCard  = "urn:ietf:params:xml:ns:carddav"
	nsApple = "http://apple.com/ns/ical/"
	nsOCS   = "http://open-collaboration-services.org/ns"
)

// The prefixes match the ones emitted by Nextcloud (sabre/dav). Some clients
// (notably the iOS app) match on the prefixed names, so they must not change.
var nsPrefixes = []struct{ ns, prefix string }{
	{nsDAV, "d"}, {nsSabre, "s"}, {nsOC, "oc"}, {nsNC, "nc"}, {nsCal, "cal"},
	{nsCS, "cs"}, {nsCard, "card"}, {nsApple, "x1"}, {nsOCS, "ocs"},
}

func prefixFor(ns string) (string, bool) {
	for _, p := range nsPrefixes {
		if p.ns == ns {
			return p.prefix, true
		}
	}
	return "", false
}

func dav(local string) xml.Name { return xml.Name{Space: nsDAV, Local: local} }
func oc(local string) xml.Name  { return xml.Name{Space: nsOC, Local: local} }
func nc(local string) xml.Name  { return xml.Name{Space: nsNC, Local: local} }

// --- tiny DOM for request bodies ---

type xmlNode struct {
	Name     xml.Name
	Attr     []xml.Attr
	Children []*xmlNode
	Text     string
}

func (n *xmlNode) is(ns, local string) bool {
	return n != nil && n.Name.Space == ns && n.Name.Local == local
}

func (n *xmlNode) child(ns, local string) *xmlNode {
	if n == nil {
		return nil
	}
	for _, c := range n.Children {
		if c.is(ns, local) {
			return c
		}
	}
	return nil
}

func (n *xmlNode) children(ns, local string) []*xmlNode {
	if n == nil {
		return nil
	}
	var out []*xmlNode
	for _, c := range n.Children {
		if c.is(ns, local) {
			out = append(out, c)
		}
	}
	return out
}

func (n *xmlNode) attr(local string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

func (n *xmlNode) text() string {
	if n == nil {
		return ""
	}
	return strings.TrimSpace(n.Text)
}

func parseXML(data []byte) (*xmlNode, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var (
		stack []*xmlNode
		root  *xmlNode
	)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &xmlNode{Name: t.Name, Attr: t.Attr}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.Children = append(p.Children, n)
			} else if root == nil {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].Text += string(t)
			}
		}
	}
	if root == nil {
		return nil, errors.New("empty XML document")
	}
	return root, nil
}

const maxXMLBody = 16 << 20

// parseXMLBody returns nil (and no error) for an empty body.
func parseXMLBody(r *http.Request) (*xmlNode, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxXMLBody))
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	return parseXML(data)
}

type propfindRequest struct {
	allProp  bool
	propName bool
	props    []xml.Name
}

func childNames(n *xmlNode) []xml.Name {
	if n == nil {
		return nil
	}
	out := make([]xml.Name, 0, len(n.Children))
	for _, c := range n.Children {
		out = append(out, c.Name)
	}
	return out
}

func parsePropfind(r *http.Request) (*propfindRequest, error) {
	root, err := parseXMLBody(r)
	if err != nil {
		return nil, err
	}
	return propfindFromNode(root)
}

func propfindFromNode(root *xmlNode) (*propfindRequest, error) {
	if root == nil {
		return &propfindRequest{allProp: true}, nil
	}
	if !root.is(nsDAV, "propfind") {
		return nil, errors.New("expected DAV:propfind")
	}
	switch {
	case root.child(nsDAV, "prop") != nil:
		return &propfindRequest{props: childNames(root.child(nsDAV, "prop"))}, nil
	case root.child(nsDAV, "propname") != nil:
		return &propfindRequest{propName: true}, nil
	default:
		return &propfindRequest{allProp: true, props: childNames(root.child(nsDAV, "include"))}, nil
	}
}

// --- multistatus responses ---

type davProp struct {
	Name  xml.Name
	Value string // raw (already escaped) XML content
}

type davResponse struct {
	Href     string
	Status   int // when set, the response carries only a status (e.g. 404)
	Props    []davProp
	NotFound []xml.Name
}

type multistatus struct {
	Responses []davResponse
	SyncToken string
}

// propGetter returns the raw XML value of a property, or false when the
// resource does not have that property.
type propGetter func(xml.Name) (string, bool)

func buildResponse(href string, pf *propfindRequest, get propGetter, allProps []xml.Name) davResponse {
	resp := davResponse{Href: href}
	if pf.propName {
		for _, n := range allProps {
			if _, ok := get(n); ok {
				resp.Props = append(resp.Props, davProp{Name: n})
			}
		}
		return resp
	}
	names := pf.props
	if pf.allProp {
		names = append(append([]xml.Name{}, allProps...), pf.props...)
	}
	seen := make(map[xml.Name]bool, len(names))
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		if v, ok := get(n); ok {
			resp.Props = append(resp.Props, davProp{Name: n, Value: v})
		} else if !pf.allProp || containsName(pf.props, n) {
			resp.NotFound = append(resp.NotFound, n)
		}
	}
	return resp
}

func containsName(list []xml.Name, n xml.Name) bool {
	for _, x := range list {
		if x == n {
			return true
		}
	}
	return false
}

func statusLine(code int) string {
	return fmt.Sprintf("HTTP/1.1 %d %s", code, http.StatusText(code))
}

func writeElem(b *strings.Builder, name xml.Name, value string) {
	if prefix, ok := prefixFor(name.Space); ok {
		tag := prefix + ":" + name.Local
		if value == "" {
			b.WriteString("<" + tag + "/>")
		} else {
			b.WriteString("<" + tag + ">" + value + "</" + tag + ">")
		}
		return
	}
	open := "<x:" + name.Local + ` xmlns:x="` + xmlEsc(name.Space) + `"`
	if name.Space == "" {
		open = "<" + name.Local + ` xmlns=""`
	}
	closeTag := "</x:" + name.Local + ">"
	if name.Space == "" {
		closeTag = "</" + name.Local + ">"
	}
	if value == "" {
		b.WriteString(open + "/>")
	} else {
		b.WriteString(open + ">" + value + closeTag)
	}
}

func xmlRoot(b *strings.Builder, tag string) {
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n<" + tag)
	for _, p := range nsPrefixes {
		b.WriteString(` xmlns:` + p.prefix + `="` + p.ns + `"`)
	}
	b.WriteString(">")
}

func (ms *multistatus) render() string {
	var b strings.Builder
	xmlRoot(&b, "d:multistatus")
	for _, resp := range ms.Responses {
		b.WriteString("<d:response><d:href>" + xmlEsc(resp.Href) + "</d:href>")
		if resp.Status != 0 {
			b.WriteString("<d:status>" + statusLine(resp.Status) + "</d:status>")
		} else {
			if len(resp.Props) > 0 || len(resp.NotFound) == 0 {
				b.WriteString("<d:propstat><d:prop>")
				for _, p := range resp.Props {
					writeElem(&b, p.Name, p.Value)
				}
				b.WriteString("</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat>")
			}
			if len(resp.NotFound) > 0 {
				b.WriteString("<d:propstat><d:prop>")
				for _, n := range resp.NotFound {
					writeElem(&b, n, "")
				}
				b.WriteString("</d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat>")
			}
		}
		b.WriteString("</d:response>")
	}
	if ms.SyncToken != "" {
		b.WriteString("<d:sync-token>" + xmlEsc(ms.SyncToken) + "</d:sync-token>")
	}
	b.WriteString("</d:multistatus>")
	return b.String()
}

func writeMultistatus(w http.ResponseWriter, ms *multistatus) {
	body := ms.render()
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	io.WriteString(w, body)
}

// writePropPatchResult answers a PROPPATCH with the same status for all props.
func writePropPatchResult(w http.ResponseWriter, href string, names []xml.Name, status int) {
	var b strings.Builder
	xmlRoot(&b, "d:multistatus")
	b.WriteString("<d:response><d:href>" + xmlEsc(href) + "</d:href><d:propstat><d:prop>")
	for _, n := range names {
		writeElem(&b, n, "")
	}
	b.WriteString("</d:prop><d:status>" + statusLine(status) + "</d:status></d:propstat></d:response></d:multistatus>")
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	io.WriteString(w, b.String())
}

// davError writes a sabre/dav style error document.
func davError(w http.ResponseWriter, code int, message string, condition ...xml.Name) {
	var b strings.Builder
	xmlRoot(&b, "d:error")
	for _, c := range condition {
		writeElem(&b, c, "")
	}
	b.WriteString("<s:exception>" + xmlEsc(http.StatusText(code)) + "</s:exception>")
	b.WriteString("<s:message>" + xmlEsc(message) + "</s:message></d:error>")
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(code)
	io.WriteString(w, b.String())
}

var xmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func xmlEsc(s string) string { return xmlEscaper.Replace(stripInvalidXML(s)) }

// stripInvalidXML removes characters that are not allowed in XML 1.0.
func stripInvalidXML(s string) string {
	ok := true
	for _, r := range s {
		if !isXMLChar(r) {
			ok = false
			break
		}
	}
	if ok {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isXMLChar(r) {
			return r
		}
		return -1
	}, s)
}

func isXMLChar(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D ||
		(r >= 0x20 && r <= 0xD7FF) || (r >= 0xE000 && r <= 0xFFFD) || (r >= 0x10000 && r <= 0x10FFFF)
}

func hrefElem(href string) string { return "<d:href>" + xmlEsc(href) + "</d:href>" }

// encodePath percent-encodes every segment of a slash separated path.
func encodePath(p string) string {
	if p == "" {
		return ""
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

const privilegeSet = `<d:privilege><d:read/></d:privilege>` +
	`<d:privilege><d:read-acl/></d:privilege>` +
	`<d:privilege><d:read-current-user-privilege-set/></d:privilege>` +
	`<d:privilege><d:write/></d:privilege>` +
	`<d:privilege><d:write-properties/></d:privilege>` +
	`<d:privilege><d:write-content/></d:privilege>` +
	`<d:privilege><d:bind/></d:privilege>` +
	`<d:privilege><d:unbind/></d:privilege>` +
	`<d:privilege><d:unlock/></d:privilege>` +
	`<d:privilege><d:all/></d:privilege>` +
	`<d:privilege><cal:read-free-busy/></d:privilege>`

func davOptions(w http.ResponseWriter) {
	w.Header().Set("DAV", "1, 3, extended-mkcol, access-control, calendar-access, calendar-auto-schedule, addressbook, nextcloud-checksum-update")
	w.Header().Set("MS-Author-Via", "DAV")
	w.Header().Set("Allow", "OPTIONS, GET, HEAD, DELETE, PROPFIND, PUT, PROPPATCH, COPY, MOVE, REPORT, MKCOL, MKCALENDAR, SEARCH")
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusOK)
}
