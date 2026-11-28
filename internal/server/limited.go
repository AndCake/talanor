package server

import (
	"context"
	"net/http"
	"strings"
)

// Limited accounts (User.Limited) may only use the web login, their account
// page and the modules that called Host.OpenToMembers. The router marks
// every other request, and web sessions and credential checks of limited
// accounts fail for marked requests. Doing this once in the router keeps
// individual handlers unaware of limited accounts.

type ctxLimitedBlocked struct{}

// limitedCorePaths are the core pages a limited account may use.
var limitedCorePaths = map[string]bool{
	"/": true, "/login": true, "/login/forgot": true, "/logout": true,
	"/settings/user": true, "/settings/personal": true, "/settings": true,
	"/favicon.ico": true, "/204": true, "/status.php": true, "/core/img/logo/logo.svg": true,
	"/core/theme.css": true, "/core/theme.js": true,
}

func (s *Server) limitedPathOK(p string) bool {
	if limitedCorePaths[p] || strings.HasPrefix(p, "/login/reset/") || strings.HasPrefix(p, "/apps/theming/") {
		return true
	}
	if _, mod := s.moduleRoute(p); mod != "" {
		return s.memberModules[mod]
	}
	return false
}

// markLimited flags requests limited accounts may not make.
func (s *Server) markLimited(r *http.Request, p string) *http.Request {
	if s.limitedPathOK(p) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), ctxLimitedBlocked{}, true))
}

func limitedBlocked(r *http.Request) bool {
	return r != nil && r.Context().Value(ctxLimitedBlocked{}) != nil
}

// limitedDenied tells whether u may not authenticate this request: limited
// accounts never use HTTP basic auth and only reach their own pages.
func limitedDenied(r *http.Request, u *User, basicAuth bool) bool {
	return u.Limited && (basicAuth || limitedBlocked(r))
}

// navFor is the app bar of u.
func (s *Server) navFor(u *User) []NavItem {
	if u == nil || !u.Limited {
		out := s.nav
		if s.IsAdmin(u) {
			out = append(append([]NavItem(nil), s.nav...), NavItem{Title: "Administration", Path: "/settings/admin", ID: "admin", Icon: iconAdmin})
		}
		return s.withBadges(u, out)
	}
	var out []NavItem
	for _, n := range s.nav {
		if s.memberModules[n.module] {
			out = append(out, n)
		}
	}
	return out
}

// memberHome is where a limited account lands.
func (s *Server) memberHome() string {
	for _, n := range s.nav {
		if s.memberModules[n.module] {
			return s.prefix + "/index.php" + n.Path
		}
	}
	return s.prefix + "/index.php/settings/user"
}

type navBadge struct {
	id    string
	count func(uid int64) int
}

// withBadges returns items with the counts of u's badges filled in (a
// copy when there is any).
func (s *Server) withBadges(u *User, items []NavItem) []NavItem {
	if u == nil || len(s.navBadges) == 0 {
		return items
	}
	var out []NavItem
	for i, n := range items {
		for _, b := range s.navBadges {
			if n.ID != b.id {
				continue
			}
			if c := b.count(u.ID); c > 0 {
				if out == nil {
					out = append([]NavItem(nil), items...)
				}
				out[i].Count = c
			}
		}
	}
	if out == nil {
		return items
	}
	return out
}
