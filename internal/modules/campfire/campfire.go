// Package campfire is the Campfire module: room based group chat with
// history, Markdown, @mentions, avatars, presence, invite links (QR codes)
// for chat-only members, and Web Push notifications, as an installable
// web app (PWA).
//
// Live updates use one Server-Sent Events stream per browser tab; all
// changes are plain POST requests (see api.go).
package campfire

import (
	"bytes"
	"context"
	"crypto/md5"
	"embed"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/vector"

	"talanor/internal/server"
)

//go:embed assets
var assets embed.FS

const (
	appPath = "/apps/campfire/"
	csp     = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self'; " +
		"manifest-src 'self'; worker-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"
)

// IconSVG is the app bar icon (a speech bubble).
const IconSVG = `<path d="M6 4.5h12a2.5 2.5 0 0 1 2.5 2.5v7.5a2.5 2.5 0 0 1-2.5 2.5h-7.5l-4.5 3.5V17A2.5 2.5 0 0 1 3.5 14.5V7A2.5 2.5 0 0 1 6 4.5z"/><path d="M8.5 10.75h.01M12 10.75h.01M15.5 10.75h.01" stroke-width="2.6"/>`

// Module is the Campfire module.
type Module struct {
	h      *server.Host
	st     *store
	hub    *hub
	push   *pusher
	typing typingState
	sfu    *sfu
	opts   Options
	fixed  bool // options given to New (tests), not from the settings
}

// New returns the Campfire module. Without options it takes them from the
// administration's settings (section "campfire") at startup.
func New(opts ...Options) server.Module {
	m := &Module{}
	if len(opts) > 0 {
		m.opts, m.fixed = opts[0], true
	}
	return m
}

func (m *Module) Info() server.ModuleInfo {
	return server.ModuleInfo{ID: "campfire", Name: "Chat",
		Description: "Group chat with rooms, mentions, notifications and voice huddles; invite links for chat-only members"}
}

func (m *Module) Init(h *server.Host) error {
	if err := h.Migrate(schema...); err != nil {
		return err
	}
	m.h, m.st, m.hub = h, &store{db: h.DB()}, newHub()
	m.addSettings()
	if !m.fixed {
		m.opts = optionsFromSettings(h)
	}
	m.sfu = newSFU(m, m.opts)
	m.hub.onGone = m.sfu.clientGone
	if err := m.st.ensureDefaultRoom(); err != nil {
		return err
	}
	var err error
	if m.push, err = newPusher(m.st, h.Logf); err != nil {
		return err
	}
	m.hub.onPresence = func(uid int64, state string) {
		m.hub.send(nil, "presence", map[string]any{"user": uid, "state": state}, nil)
	}
	h.Every(time.Hour, func(context.Context) { m.pruneFiles() })
	m.startEmail()
	h.OpenToMembers()
	h.AddNav(server.NavItem{Title: "Chat", Icon: IconSVG, Path: appPath, Order: 50})
	m.addDashboard(h)
	h.Handle("/apps/campfire", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, h.URL(appPath), http.StatusMovedPermanently)
	})
	h.HandlePrefix(appPath+"api/", m.serveAPI)
	h.HandlePrefix(appPath+"join/", m.serveJoin)
	h.HandlePrefix(appPath, m.serveApp)
	h.Events().Subscribe(server.EventUserCreated, func(ev server.Event) {
		if u, ok := ev.Data.(*server.User); ok {
			m.hub.send(nil, "user", m.userInfo(u), nil)
		}
	})
	h.Events().Subscribe(server.EventUserDeleted, func(ev server.Event) {
		m.hub.kick(ev.UserID)
		m.hub.send(nil, "user-removed", map[string]any{"id": ev.UserID}, nil)
	})
	// Notifications of the server (reminders, shares) go to the devices
	// where chat notifications are on, also while the chat is open.
	h.Events().Subscribe(server.EventNotification, func(ev server.Event) {
		n, ok := ev.Data.(*server.Notification)
		if !ok {
			return
		}
		m.push.notify(ev.UserID, map[string]any{"title": n.Subject, "body": n.Message,
			"url": h.NotificationURL(n), "tag": "n" + strconv.FormatInt(n.ID, 10), "always": true})
	})
	return nil
}

// --- the app (static files) ---

var assetVersion = sync.OnceValue(func() string {
	h := md5.New()
	entries, _ := assets.ReadDir("assets")
	for _, e := range entries {
		data, _ := assets.ReadFile("assets/" + e.Name())
		h.Write([]byte(e.Name()))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
})

// version names the app's files as served (they include the server name);
// open apps compare it with their own to notice an update.
func (m *Module) version() string {
	return assetVersion() + "-" + md5Hex(m.h.ServerName())[:6]
}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")

func (m *Module) serveApp(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if name == "" || name == "index.html" {
		// The page itself holds no user data (the app loads it from the
		// API), but logged out visitors go to the login page first.
		if m.h.RequireSession(w, r) == nil {
			return
		}
		name = "index.html"
	}
	var data []byte
	ct := ""
	switch {
	case strings.HasPrefix(name, "icon-") && strings.HasSuffix(name, ".png"):
		size, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "icon-"), ".png"))
		if err != nil || (size != 32 && size != 180 && size != 192 && size != 512) {
			http.NotFound(w, r)
			return
		}
		data, ct = appIcon(size), "image/png"
	case strings.Contains(name, "/"):
		http.NotFound(w, r)
		return
	default:
		var err error
		if data, err = assets.ReadFile("assets/" + path.Base(name)); err != nil {
			http.NotFound(w, r)
			return
		}
		data = bytes.ReplaceAll(data, []byte("__VERSION__"), []byte(m.version()))
		if name == "manifest.webmanifest" {
			js, _ := json.Marshal(m.h.ServerName())
			data = bytes.ReplaceAll(data, []byte("__SERVER__"), js[1:len(js)-1])
		} else {
			data = bytes.ReplaceAll(data, []byte("__SERVER__"), []byte(htmlEscaper.Replace(m.h.ServerName())))
		}
		switch path.Ext(name) {
		case ".html":
			ct = "text/html; charset=utf-8"
		case ".webmanifest":
			ct = "application/manifest+json"
		case ".mjs", ".js":
			ct = "text/javascript; charset=utf-8"
		case ".css":
			ct = "text/css; charset=utf-8"
		case ".svg":
			ct = "image/svg+xml"
		default:
			http.NotFound(w, r)
			return
		}
	}
	etag := md5Hex(string(data))[:16]
	hd := w.Header()
	hd.Set("ETag", `"`+etag+`"`)
	hd.Set("Cache-Control", "no-cache")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", csp)
	hd.Set("Referrer-Policy", "same-origin")
	if name == "sw.js" {
		hd.Set("Service-Worker-Allowed", path.Dir(r.URL.Path)+"/")
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && strings.Contains(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	hd.Set("Content-Type", ct)
	w.Write(data)
}

func md5Hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// --- icon: an amber speech bubble with three dots on the deep blue ---

var icons sync.Map // size -> PNG

func appIcon(size int) []byte {
	if v, ok := icons.Load(size); ok {
		return v.([]byte)
	}
	s := float32(size)
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	blue := image.NewUniform(color.RGBA{0x13, 0x1d, 0x31, 0xff}) // the app bar's deep blue
	bg := vector.NewRasterizer(size, size)
	rr := s * 0.22
	if size >= 512 {
		rr = 0 // maskable: the platform rounds the corners
	}
	roundRect(bg, 0, 0, s, s, rr)
	bg.Draw(img, img.Bounds(), blue, image.Point{})
	u := s / 24
	if size >= 512 {
		u = s * 0.7 / 24 // keep the bubble inside the maskable safe zone
	}
	off := (s - 24*u) / 2
	p := func(x, y float32) (float32, float32) { return off + x*u, off + y*u }
	// The bubble: a rounded box and its tail (drawn the same way round, so
	// they fill as one shape).
	bubble := vector.NewRasterizer(size, size)
	x0, y0 := p(3.5, 4.25)
	x1, y1 := p(20.5, 15.75)
	roundRect(bubble, x0, y0, x1, y1, 3.2*u)
	bubble.MoveTo(p(6.5, 14))
	bubble.LineTo(p(11.5, 14))
	bubble.LineTo(p(6, 19.75))
	bubble.ClosePath()
	bubble.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{0xf5, 0xa6, 0x23, 0xff}), image.Point{})
	dots := vector.NewRasterizer(size, size)
	for _, cx := range []float32{8.25, 12, 15.75} {
		ax, ay := p(cx-1.35, 10-1.35)
		bx, by := p(cx+1.35, 10+1.35)
		roundRect(dots, ax, ay, bx, by, 1.35*u)
	}
	dots.Draw(img, img.Bounds(), blue, image.Point{})
	var buf bytes.Buffer
	png.Encode(&buf, img)
	icons.Store(size, buf.Bytes())
	return buf.Bytes()
}

func roundRect(z *vector.Rasterizer, x0, y0, x1, y1, r float32) {
	const k = 0.5523 // circle approximation
	z.MoveTo(x0+r, y0)
	z.LineTo(x1-r, y0)
	z.CubeTo(x1-r+r*k, y0, x1, y0+r-r*k, x1, y0+r)
	z.LineTo(x1, y1-r)
	z.CubeTo(x1, y1-r+r*k, x1-r+r*k, y1, x1-r, y1)
	z.LineTo(x0+r, y1)
	z.CubeTo(x0+r-r*k, y1, x0, y1-r+r*k, x0, y1-r)
	z.LineTo(x0, y0+r)
	z.CubeTo(x0, y0+r-r*k, x0+r-r*k, y0, x0+r, y0)
	z.ClosePath()
}

// pageHTML is used for the server-rendered invite pages.
func pageHTML(s string) template.HTML { return template.HTML(s) }
