package server

import (
	"html/template"
	"strconv"
	"strings"
)

// markSVG is the Talanor mark: an amber chevron around a small triangle
// (app bar, login pages, favicon; colours come from theme.css).
const markSVG = `<svg class="t-mark" viewBox="0 0 24 24" aria-hidden="true"><path class="t-mark-o" d="M12 2 22 20h-4.5L12 9.5 6.5 20H2z"/><path class="t-mark-i" d="M12 9.5 15 15.5H9z"/></svg>`

// emblemHTML is the mark at the centre of slowly turning orbits, above the
// login and setup forms.
const emblemHTML = `<div class="t-emblem" aria-hidden="true"><svg viewBox="0 0 148 148">` +
	`<circle class="t-orbit" cx="74" cy="74" r="66" stroke-dasharray="1 5.91"/>` +
	`<g class="t-ring"><circle class="t-orbit" cx="74" cy="74" r="73"/><circle class="t-sat b" cx="74" cy="1" r="2"/></g>` +
	`<g class="t-ring r2"><circle class="t-orbit a" cx="74" cy="74" r="54"/><circle class="t-sat" cx="128" cy="74" r="2.6"/></g>` +
	`<g class="t-ring r3"><circle class="t-orbit" cx="74" cy="74" r="38"/><circle class="t-sat" cx="47.1" cy="47.1" r="1.6"/></g>` +
	`</svg><div class="t-core">` + markSVG + `</div></div>`

// App bar icons: inner markup of 24×24 SVGs drawn with a 1.8px stroke.
const (
	iconApp       = `<rect x="4" y="4" width="6.5" height="6.5" rx="1.5"/><rect x="13.5" y="4" width="6.5" height="6.5" rx="1.5"/><rect x="4" y="13.5" width="6.5" height="6.5" rx="1.5"/><rect x="13.5" y="13.5" width="6.5" height="6.5" rx="1.5"/>`
	iconFiles     = `<path d="M3 7.5A2.5 2.5 0 0 1 5.5 5H9l2 2.5h7.5A2.5 2.5 0 0 1 21 10v7.5a2.5 2.5 0 0 1-2.5 2.5h-13A2.5 2.5 0 0 1 3 17.5z"/>`
	iconCalendar  = `<rect x="3.5" y="5" width="17" height="15.5" rx="2.5"/><path d="M3.5 10h17M8 3v4M16 3v4"/><path d="M8 14h.01M12 14h.01M16 14h.01M8 17h.01M12 17h.01"/>`
	iconContacts  = `<circle cx="12" cy="8.5" r="3.8"/><path d="M4.5 20.5c.6-3.6 3.7-5.8 7.5-5.8s6.9 2.2 7.5 5.8"/>`
	iconTasks     = `<rect x="3.5" y="3.5" width="17" height="17" rx="3"/><path d="m8 12.2 2.8 2.8L16.2 9"/>`
	iconAdmin     = `<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/>`
	iconPhotos    = `<rect x="3" y="4.5" width="18" height="15" rx="2.5"/><circle cx="8.5" cy="9.5" r="1.8"/><path d="m3.5 17 5-5 4 4 3-3 5 5"/>`
	iconBell      = `<path d="M6 16.5V11a6 6 0 0 1 12 0v5.5l1.5 2h-15z"/><path d="M10 21a2.2 2.2 0 0 0 4 0"/>`
	iconSearch    = `<circle cx="11" cy="11" r="6.5"/><path d="m16 16 4.5 4.5"/>`
	iconVault     = `<path d="M12 3l7.5 3v5.5c0 4.6-3.2 8.4-7.5 9.5-4.3-1.1-7.5-4.9-7.5-9.5V6z"/><circle cx="12" cy="11" r="2"/><path d="M12 13v3"/>`
	iconPasswords = `<rect x="4.5" y="10.5" width="15" height="10" rx="2.5"/><path d="M8 10.5V7.5a4 4 0 0 1 8 0v3"/><path d="M12 14.5v2"/>`
)

// navLinks renders the app bar links: an icon each, with the title shown
// below it on hover or keyboard focus (on every device).
func navLinks(prefix, active string, items []NavItem) template.HTML {
	var b strings.Builder
	for _, n := range items {
		title := template.HTMLEscapeString(n.Title)
		b.WriteString(`<a href="` + template.HTMLEscapeString(prefix+"/index.php"+n.Path) + `" aria-label="` + title + `"`)
		var cls []string
		if n.ID == active {
			cls = append(cls, "on")
		}
		if n.End {
			cls = append(cls, "end")
		}
		if len(cls) > 0 {
			b.WriteString(` class="` + strings.Join(cls, " ") + `"`)
		}
		if n.ID == active {
			b.WriteString(` aria-current="page"`)
		}
		icon := n.Icon
		if icon == "" {
			icon = iconApp
		}
		b.WriteString(`><svg viewBox="0 0 24 24" aria-hidden="true">` + icon + `</svg><span class="lbl" aria-hidden="true">` + title + "</span>")
		if n.Count > 0 {
			c := strconv.Itoa(n.Count)
			if n.Count > 99 {
				c = "99+"
			}
			b.WriteString(`<span class="cnt" aria-hidden="true">` + c + `</span><span class="vh"> (` + c + ` new)</span>`)
		}
		b.WriteString("</a>\n")
	}
	return template.HTML(b.String())
}
