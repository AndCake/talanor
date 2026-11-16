package server

import (
	"html/template"
	"strings"
)

// App bar icons: inner markup of 24×24 SVGs drawn with a 1.8px stroke.
const (
	iconApp       = `<rect x="4" y="4" width="6.5" height="6.5" rx="1.5"/><rect x="13.5" y="4" width="6.5" height="6.5" rx="1.5"/><rect x="4" y="13.5" width="6.5" height="6.5" rx="1.5"/><rect x="13.5" y="13.5" width="6.5" height="6.5" rx="1.5"/>`
	iconFiles     = `<path d="M3 7.5A2.5 2.5 0 0 1 5.5 5H9l2 2.5h7.5A2.5 2.5 0 0 1 21 10v7.5a2.5 2.5 0 0 1-2.5 2.5h-13A2.5 2.5 0 0 1 3 17.5z"/>`
	iconCalendar  = `<rect x="3.5" y="5" width="17" height="15.5" rx="2.5"/><path d="M3.5 10h17M8 3v4M16 3v4"/><path d="M8 14h.01M12 14h.01M16 14h.01M8 17h.01M12 17h.01"/>`
	iconContacts  = `<circle cx="12" cy="8.5" r="3.8"/><path d="M4.5 20.5c.6-3.6 3.7-5.8 7.5-5.8s6.9 2.2 7.5 5.8"/>`
	iconTasks     = `<rect x="3.5" y="3.5" width="17" height="17" rx="3"/><path d="m8 12.2 2.8 2.8L16.2 9"/>`
	iconPasswords = `<rect x="4.5" y="10.5" width="15" height="10" rx="2.5"/><path d="M8 10.5V7.5a4 4 0 0 1 8 0v3"/><path d="M12 14.5v2"/>`
)

// navLinks renders the app bar links: an icon each, with the title shown
// below it on hover (and always on touch screens).
func navLinks(prefix, active string, items []NavItem) template.HTML {
	var b strings.Builder
	for _, n := range items {
		title := template.HTMLEscapeString(n.Title)
		b.WriteString(`<a href="` + template.HTMLEscapeString(prefix+"/index.php"+n.Path) + `" aria-label="` + title + `"`)
		if n.ID == active {
			b.WriteString(` class="on" aria-current="page"`)
		}
		icon := n.Icon
		if icon == "" {
			icon = iconApp
		}
		b.WriteString(`><svg viewBox="0 0 24 24" aria-hidden="true">` + icon + `</svg><span class="lbl" aria-hidden="true">` + title + "</span></a>\n")
	}
	return template.HTML(b.String())
}
