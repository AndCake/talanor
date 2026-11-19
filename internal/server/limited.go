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
		if s.IsAdmin(u) {
			return append(append([]NavItem(nil), s.nav...), NavItem{Title: "Administration", Path: "/settings/admin", ID: "admin", Icon: iconAdmin})
		}
		return s.nav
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
