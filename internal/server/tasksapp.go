package server

import (
	"bytes"
	"crypto/md5"
	"embed"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

// The board app is static (no user data in its files), so the service
// worker can cache it and it starts offline. User data comes from the API.

//go:embed webassets/tasks
var tasksAssets embed.FS

const tasksCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
	"manifest-src 'self'; worker-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"

var tasksVersion = sync.OnceValue(func() string {
	h := md5.New()
	entries, _ := tasksAssets.ReadDir("webassets/tasks")
	for _, e := range entries {
		data, _ := tasksAssets.ReadFile("webassets/tasks/" + e.Name())
		h.Write([]byte(e.Name()))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
})

var tasksIcons sync.Map // size → PNG

func tasksIcon(size int) []byte {
	if v, ok := tasksIcons.Load(size); ok {
		return v.([]byte)
	}
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	bg := color.RGBA{0x13, 0x1d, 0x31, 0xff}   // the app bar's deep blue
	fg := color.RGBA{0xf5, 0xa6, 0x23, 0xff}   // amber
	soft := color.RGBA{0xe8, 0xec, 0xf4, 0x9c} // pale, translucent
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.Set(x, y, bg)
		}
	}
	// Three columns of cards inside the maskable safe zone (inner 60%).
	u := float64(size) / 100
	rect := func(x0, y0, x1, y1 float64, c color.RGBA) {
		r := int(1.5 * u)
		for y := int(y0 * u); y < int(y1*u); y++ {
			for x := int(x0 * u); x < int(x1*u); x++ {
				dx := min(x-int(x0*u), int(x1*u)-1-x)
				dy := min(y-int(y0*u), int(y1*u)-1-y)
				if dx < r && dy < r && (r-dx)*(r-dx)+(r-dy)*(r-dy) > r*r {
					continue
				}
				img.Set(x, y, c)
			}
		}
	}
	for i, cards := range []int{3, 2, 1} {
		x := 25 + float64(i)*17.5
		for j := 0; j < cards; j++ {
			y := 27 + float64(j)*16
			c := fg
			if j > 0 {
				c = soft
			}
			rect(x, y, x+15, y+13, c)
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	tasksIcons.Store(size, b.Bytes())
	return b.Bytes()
}

func (s *Server) handleTasksApp(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var data []byte
	ct := ""
	switch {
	case name == "" || name == "index.html":
		name, ct = "index.html", "text/html; charset=utf-8"
	case name == "manifest.webmanifest":
		ct = "application/manifest+json"
	case strings.HasPrefix(name, "icon-") && strings.HasSuffix(name, ".png"):
		size, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "icon-"), ".png"))
		if err != nil || (size != 180 && size != 192 && size != 512) {
			http.NotFound(w, r)
			return
		}
		data, ct = tasksIcon(size), "image/png"
	case strings.HasSuffix(name, ".mjs") || strings.HasSuffix(name, ".js"):
		ct = "text/javascript; charset=utf-8"
	case strings.HasSuffix(name, ".css"):
		ct = "text/css; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	if data == nil {
		var err error
		if data, err = tasksAssets.ReadFile("webassets/tasks/" + path.Base(name)); err != nil || strings.Contains(name, "/") {
			http.NotFound(w, r)
			return
		}
		nav := string(navLinks(s.prefix, "tasks", s.nav))
		// The server name and app bar are part of the cached files, so they
		// count for the service worker's cache version too.
		data = bytes.ReplaceAll(data, []byte("__VERSION__"), []byte(tasksVersion()+"-"+md5Hex([]byte(s.name() + "\x00" + nav))[:6]))
		if name == "manifest.webmanifest" {
			js, _ := json.Marshal(s.name())
			data = bytes.ReplaceAll(data, []byte("__SERVER__"), js[1:len(js)-1])
		} else {
			data = bytes.ReplaceAll(data, []byte("__SERVER__"), []byte(htmlEscaper.Replace(s.name())))
		}
		data = bytes.ReplaceAll(data, []byte("__NAV__"), []byte(nav))
	}
	etag := md5Hex(data)[:16]
	w.Header().Set("ETag", `"`+etag+`"`)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", tasksCSP)
	w.Header().Set("Referrer-Policy", "same-origin")
	if name == "sw.js" {
		// Allow the worker to control the whole app path.
		w.Header().Set("Service-Worker-Allowed", path.Dir(r.URL.Path)+"/")
	}
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Write(data)
}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;", `\`, "")
