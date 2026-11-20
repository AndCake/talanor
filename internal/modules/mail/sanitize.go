package mail

import (
	"bytes"
	"html"
	"net/url"
	"strings"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Sanitizing HTML mail.
//
// The frame that shows a message already has a strict CSP (no scripts, no
// forms, no remote content unless "Show pictures"). Some things are out of
// a CSP's reach, though: <meta http-equiv="refresh"> navigates the frame to
// any address, <link rel="dns-prefetch"> leaks a DNS lookup, links with
// target="_self" replace the message with a page of the sender's choice.
// So the HTML is also parsed and rendered again with only what a message
// needs: the CSP stays as a second line of defence.

// dropElements are removed together with their content. Names are lower
// case (SVG names like animateMotion are compared lower cased).
var dropElements = map[string]bool{
	// navigation, prefetching, document metadata
	"meta": true, "link": true, "base": true, "title": true,
	// scripts and embedded documents or plugins
	"script": true, "iframe": true, "frame": true, "frameset": true,
	"object": true, "embed": true, "applet": true, "param": true,
	"portal": true, "fencedframe": true, "template": true,
	// fallback content of the above
	"noembed": true, "noframes": true,
	// SVG animations can rewrite attributes such as href
	"animate": true, "animatemotion": true, "animatetransform": true,
	"set": true, "discard": true, "handler": true, "listener": true,
}

// unwrapElements are removed but their content stays. The frame runs no
// scripts, so the browser shows <noscript> content as markup: it is parsed
// that way here too and then sanitized like the rest.
var unwrapElements = map[string]bool{"noscript": true}

// preElements render their content as raw text; they become <pre> so the
// text is escaped when rendered again.
var preElements = map[string]bool{"xmp": true, "plaintext": true, "listing": true}

// dropAttrs are removed from every element (plus all on* handlers).
var dropAttrs = map[string]bool{
	"ping": true, "srcdoc": true, "formaction": true, "formtarget": true,
	"action": true, "target": true, "download": true, "autofocus": true,
	"http-equiv": true, "attributionsrc": true, "popovertarget": true,
}

// linkSchemes may be opened from a message (in a new tab).
var linkSchemes = map[string]bool{"http": true, "https": true, "mailto": true, "tel": true}

// sanitizeHTML returns a complete document for the message frame: the
// head is ours (charset, links open in a new tab, base style), the body is
// the message without anything that loads, navigates or runs by itself.
func sanitizeHTML(src, css string) string {
	doc, err := xhtml.ParseWithOptions(strings.NewReader(src), xhtml.ParseOptionEnableScripting(false))
	if err != nil {
		return "<!doctype html><html><head><meta charset=\"utf-8\"></head><body><pre>" +
			html.EscapeString(htmlToText(src)) + "</pre></body></html>"
	}
	clean(doc)
	head := find(doc, atom.Head)
	if head != nil {
		ours := []*xhtml.Node{
			element(atom.Meta, "charset", "utf-8"),
			element(atom.Base, "target", "_blank"),
			element(atom.Style),
		}
		ours[2].AppendChild(&xhtml.Node{Type: xhtml.TextNode, Data: css})
		for i := len(ours) - 1; i >= 0; i-- {
			head.InsertBefore(ours[i], head.FirstChild)
		}
	}
	var b bytes.Buffer
	b.WriteString("<!doctype html>")
	if err := xhtml.Render(&b, doc); err != nil {
		return "<!doctype html><html><head><meta charset=\"utf-8\"></head><body><pre>" +
			html.EscapeString(htmlToText(src)) + "</pre></body></html>"
	}
	return b.String()
}

func element(a atom.Atom, kv ...string) *xhtml.Node {
	n := &xhtml.Node{Type: xhtml.ElementNode, DataAtom: a, Data: a.String()}
	for i := 0; i+1 < len(kv); i += 2 {
		n.Attr = append(n.Attr, xhtml.Attribute{Key: kv[i], Val: kv[i+1]})
	}
	return n
}

func find(n *xhtml.Node, a atom.Atom) *xhtml.Node {
	if n.Type == xhtml.ElementNode && n.DataAtom == a && n.Namespace == "" {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := find(c, a); f != nil {
			return f
		}
	}
	return nil
}

// clean sanitizes the children of n in place.
func clean(n *xhtml.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch c.Type {
		case xhtml.CommentNode, xhtml.DoctypeNode:
			n.RemoveChild(c)
		case xhtml.ElementNode:
			name := strings.ToLower(c.Data)
			switch {
			case dropElements[name]:
				n.RemoveChild(c)
			case unwrapElements[name]:
				// Move the children up in front of c, then clean them there.
				first := c.FirstChild
				for gc := c.FirstChild; gc != nil; {
					gnext := gc.NextSibling
					c.RemoveChild(gc)
					n.InsertBefore(gc, c)
					gc = gnext
				}
				n.RemoveChild(c)
				if first != nil {
					next = first
				}
			default:
				if preElements[name] && c.Namespace == "" {
					c.Data, c.DataAtom = "pre", atom.Pre
				}
				cleanAttrs(c, name)
				clean(c)
			}
		}
		c = next
	}
}

func cleanAttrs(n *xhtml.Node, name string) {
	isLink := (name == "a" || name == "area") && n.Namespace != "math"
	attrs := n.Attr[:0]
	external := false
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		if strings.HasPrefix(key, "on") || dropAttrs[key] {
			continue
		}
		if key == "href" {
			switch {
			case isLink:
				ok, ext := linkTarget(a.Val)
				if !ok {
					continue
				}
				external = external || ext
			case n.Namespace == "svg" && (name == "image" || name == "feimage"):
				// a picture: the CSP's img-src decides
			case n.Namespace == "svg" && name == "use":
				if !strings.HasPrefix(strings.TrimSpace(a.Val), "#") {
					continue // only shapes of this message
				}
			default:
				continue // MathML and others: no clickable navigation
			}
		}
		if key == "rel" && isLink {
			continue // set below
		}
		attrs = append(attrs, a)
	}
	n.Attr = attrs
	if external {
		n.Attr = append(n.Attr,
			xhtml.Attribute{Key: "target", Val: "_blank"},
			xhtml.Attribute{Key: "rel", Val: "noopener noreferrer"})
	}
}

// linkTarget reports whether a link may stay and whether it leaves the
// message (opened in a new tab) rather than jumping within it.
func linkTarget(v string) (ok, external bool) {
	// Browsers ignore whitespace and control characters in URLs
	// ("java\tscript:"); so does this check.
	v = strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f {
			return -1
		}
		return r
	}, v)
	if strings.HasPrefix(v, "#") {
		return true, false
	}
	u, err := url.Parse(v)
	if err != nil || !linkSchemes[strings.ToLower(u.Scheme)] {
		return false, false
	}
	return true, true
}
