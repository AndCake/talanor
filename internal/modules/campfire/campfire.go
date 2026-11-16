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

	"gonext/internal/server"
)

//go:embed assets
var assets embed.FS

const (
	appPath = "/apps/campfire/"
	csp     = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self'; " +
		"manifest-src 'self'; worker-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"
)

// IconSVG is the app bar icon (a flame).
const IconSVG = `<path d="M12 21.5a6.5 6.5 0 0 0 6.5-6.5c0-4.6-3.6-7-4.8-11.5-2.6 2-4.4 4.8-4.6 7.6-.8-.6-1.4-1.6-1.6-2.7C6.3 9.8 5.5 12 5.5 15a6.5 6.5 0 0 0 6.5 6.5z"/><path d="M12 21.5a2.7 2.7 0 0 0 2.7-2.7c0-1.9-1.5-2.9-2.7-4.8-1.2 1.9-2.7 2.9-2.7 4.8a2.7 2.7 0 0 0 2.7 2.7z"/>`

// Module is the Campfire module.
type Module struct {
	h      *server.Host
	st     *store
	hub    *hub
	push   *pusher
	typing typingState
	sfu    *sfu
	opts   Options
}

// New returns the Campfire module.
func New(opts ...Options) server.Module {
	m := &Module{}
	if len(opts) > 0 {
		m.opts = opts[0]
	}
	return m
}

func (m *Module) Info() server.ModuleInfo {
	return server.ModuleInfo{ID: "campfire", Name: "Campfire",
		Description: "Group chat with rooms, mentions, notifications and voice huddles; invite links for chat-only members"}
}

func (m *Module) Init(h *server.Host) error {
	if err := h.Migrate(schema...); err != nil {
		return err
	}
	m.h, m.st, m.hub = h, &store{db: h.DB()}, newHub()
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
	h.OpenToMembers()
	h.AddNav(server.NavItem{Title: "Chat", Icon: IconSVG, Path: appPath, Order: 50})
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

// --- icon: a white flame on the gonext blue ---

var icons sync.Map // size -> PNG

func appIcon(size int) []byte {
	if v, ok := icons.Load(size); ok {
		return v.([]byte)
	}
	s := float32(size)
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	bg := vector.NewRasterizer(size, size)
	rr := s * 0.22
	if size >= 512 {
		rr = 0 // maskable: the platform rounds the corners
	}
	roundRect(bg, 0, 0, s, s, rr)
	bg.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{0x00, 0x82, 0xc9, 0xff}), image.Point{})
	u := s / 24
	if size >= 512 {
		u = s * 0.7 / 24 // keep the flame inside the maskable safe zone
	}
	off := (s - 24*u) / 2
	flame := func(fill color.Color, pts func(z *vector.Rasterizer, p func(x, y float32) (float32, float32))) {
		z := vector.NewRasterizer(size, size)
		pts(z, func(x, y float32) (float32, float32) { return off + x*u, off + y*u })
		z.Draw(img, img.Bounds(), image.NewUniform(fill), image.Point{})
	}
	flame(color.RGBA{0xff, 0xff, 0xff, 0xff}, func(z *vector.Rasterizer, p func(x, y float32) (float32, float32)) {
		z.MoveTo(p(12, 21.5))
		cubic(z, p, 15.6, 21.5, 18.5, 18.6, 18.5, 15)
		cubic(z, p, 18.5, 10.4, 14.9, 8, 13.7, 3.5)
		cubic(z, p, 11.1, 5.5, 9.3, 8.3, 9.1, 11.1)
		cubic(z, p, 8.3, 10.5, 7.7, 9.5, 7.5, 8.4)
		cubic(z, p, 6.3, 9.8, 5.5, 12, 5.5, 15)
		cubic(z, p, 5.5, 18.6, 8.4, 21.5, 12, 21.5)
		z.ClosePath()
	})
	flame(color.RGBA{0x7f, 0xc4, 0xec, 0xff}, func(z *vector.Rasterizer, p func(x, y float32) (float32, float32)) {
		z.MoveTo(p(12, 21.5))
		cubic(z, p, 13.5, 21.5, 14.7, 20.3, 14.7, 18.8)
		cubic(z, p, 14.7, 16.9, 13.2, 15.9, 12, 14)
		cubic(z, p, 10.8, 15.9, 9.3, 16.9, 9.3, 18.8)
		cubic(z, p, 9.3, 20.3, 10.5, 21.5, 12, 21.5)
		z.ClosePath()
	})
	var buf bytes.Buffer
	png.Encode(&buf, img)
	icons.Store(size, buf.Bytes())
	return buf.Bytes()
}

func cubic(z *vector.Rasterizer, p func(x, y float32) (float32, float32), x1, y1, x2, y2, x3, y3 float32) {
	ax, ay := p(x1, y1)
	bx, by := p(x2, y2)
	cx, cy := p(x3, y3)
	z.CubeTo(ax, ay, bx, by, cx, cy)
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
