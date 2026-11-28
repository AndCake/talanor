package server

// Map tiles for the Photos app's "Places", fetched by the server and cached
// in data/cache/tiles. The browser asks only this server, so map providers
// see neither the users' addresses nor which places they look at, and the
// requests follow the OpenStreetMap tile usage policy: an identifying
// User-Agent and Referer, at most two connections at a time, and every tile
// cached at least seven days (longer when the provider says so) and
// revalidated with If-Modified-Since.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	tileMinFresh  = 7 * 24 * time.Hour
	tileCacheMax  = 512 << 20 // pruned to this size, oldest first
	maxTileBytes  = 2 << 20
	tileFailPause = time.Minute
)

type tileFetcher struct {
	sem    chan struct{} // at most two requests to the provider at a time
	mu     sync.Mutex
	flight map[string]*tileCall
	failed map[string]time.Time // recent failures: not asked again for a minute
	client *http.Client
}

type tileCall struct {
	done chan struct{}
	err  error
}

func newTileFetcher() *tileFetcher {
	return &tileFetcher{sem: make(chan struct{}, 2), flight: map[string]*tileCall{}, failed: map[string]time.Time{},
		client: &http.Client{Timeout: 20 * time.Second}}
}

func (s *Server) tileCacheDir() string { return filepath.Join(s.cfg.DataDir, "cache", "tiles") }

// tileSource returns the upstream URL of a tile.
func tileSource(template string, z, x, y int) string {
	sub := string("abc"[(x+y)%3])
	r := strings.NewReplacer("{s}", sub, "{z}", strconv.Itoa(z), "{x}", strconv.Itoa(x), "{y}", strconv.Itoa(y), "{r}", "")
	return r.Replace(template)
}

// handlePhotoTile serves /apps/photos/tiles/{z}/{x}/{y}.png to logged-in users.
func (s *Server) handlePhotoTile(w http.ResponseWriter, r *http.Request, rest string) {
	if s.webSessionFromRequest(r) == nil {
		http.Error(w, "not logged in", http.StatusUnauthorized)
		return
	}
	tmpl := s.Setting("photos.map_tiles")
	if tmpl == "" || validTileURL(tmpl) != nil {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(strings.TrimSuffix(rest, ".png"), "/")
	if len(parts) != 3 {
		http.NotFound(w, r)
		return
	}
	z, e1 := strconv.Atoi(parts[0])
	x, e2 := strconv.Atoi(parts[1])
	y, e3 := strconv.Atoi(parts[2])
	if e1 != nil || e2 != nil || e3 != nil || z < 0 || z > 19 || x < 0 || y < 0 || x >= 1<<z || y >= 1<<z {
		http.NotFound(w, r)
		return
	}
	sum := sha256.Sum256([]byte(tmpl))
	file := filepath.Join(s.tileCacheDir(), hex.EncodeToString(sum[:6]), strconv.Itoa(z), strconv.Itoa(x), strconv.Itoa(y)+".png")
	if err := s.tiles.ensure(r.Context(), file, tileSource(tmpl, z, x, y), s.tileUserAgent(r), s.baseURL(r)+"/"); err != nil {
		if _, serr := os.Stat(file); serr != nil {
			http.Error(w, "map tile not available", http.StatusBadGateway)
			return
		}
		// A stale copy is better than no map.
	}
	data, err := os.ReadFile(file)
	if err != nil {
		http.Error(w, "map tile not available", http.StatusBadGateway)
		return
	}
	ct := http.DetectContentType(data)
	if !strings.HasPrefix(ct, "image/") {
		http.Error(w, "map tile not available", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(data)
}

func (s *Server) tileUserAgent(r *http.Request) string {
	v := s.cfg.Version
	if v == "" {
		v = "dev"
	}
	return "talanor/" + v + " (self-hosted photo map; +" + s.baseURL(r) + ")"
}

// ensure makes sure file holds a fresh copy of src.
func (tf *tileFetcher) ensure(ctx context.Context, file, src, ua, referer string) error {
	st, statErr := os.Stat(file)
	if statErr == nil && time.Now().Before(tileFreshUntil(file, st.ModTime())) {
		return nil
	}
	tf.mu.Lock()
	if t, ok := tf.failed[src]; ok && time.Since(t) < tileFailPause {
		tf.mu.Unlock()
		return fmt.Errorf("recently failed")
	}
	if c := tf.flight[src]; c != nil {
		tf.mu.Unlock()
		select {
		case <-c.done:
			return c.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c := &tileCall{done: make(chan struct{})}
	tf.flight[src] = c
	tf.mu.Unlock()
	c.err = tf.fetch(ctx, file, src, ua, referer, statErr == nil, st)
	tf.mu.Lock()
	delete(tf.flight, src)
	if c.err != nil {
		tf.failed[src] = time.Now()
		for k, t := range tf.failed {
			if time.Since(t) > tileFailPause {
				delete(tf.failed, k)
			}
		}
	}
	tf.mu.Unlock()
	close(c.done)
	return c.err
}

func (tf *tileFetcher) fetch(ctx context.Context, file, src, ua, referer string, have bool, st os.FileInfo) error {
	select {
	case tf.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-tf.sem }()
	// Not tied to the browser: a tile asked for once is worth keeping.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, src, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Referer", referer)
	if have {
		req.Header.Set("If-Modified-Since", st.ModTime().UTC().Format(http.TimeFormat))
	}
	resp, err := tf.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	maxAge := tileMaxAge(resp.Header.Get("Cache-Control"))
	switch {
	case resp.StatusCode == http.StatusNotModified && have:
		now := time.Now()
		writeTileMeta(file, maxAge)
		return os.Chtimes(file, now, now)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("tile server: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTileBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxTileBytes || !strings.HasPrefix(http.DetectContentType(data), "image/") {
		return fmt.Errorf("tile server sent no picture")
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		return err
	}
	writeTileMeta(file, maxAge)
	return nil
}

// tileMaxAge reads max-age from a Cache-Control header (0 when missing).
func tileMaxAge(cc string) time.Duration {
	for _, p := range strings.Split(cc, ",") {
		p = strings.TrimSpace(strings.ToLower(p))
		if v, ok := strings.CutPrefix(p, "max-age="); ok {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				return time.Duration(n) * time.Second
			}
		}
	}
	return 0
}

// The provider's max-age, when longer than the minimum, is kept next to
// the tile.
func writeTileMeta(file string, maxAge time.Duration) {
	if maxAge > tileMinFresh {
		os.WriteFile(file+".age", []byte(strconv.FormatInt(int64(maxAge.Seconds()), 10)), 0o640)
	} else {
		os.Remove(file + ".age")
	}
}

func tileFreshUntil(file string, fetched time.Time) time.Time {
	d := tileMinFresh
	if b, err := os.ReadFile(file + ".age"); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil && time.Duration(n)*time.Second > d {
			d = time.Duration(n) * time.Second
		}
	}
	return fetched.Add(d)
}

// pruneTiles keeps the tile cache below its size, removing the tiles not
// fetched for the longest time first.
func (s *Server) pruneTiles() {
	type f struct {
		path string
		size int64
		mod  time.Time
	}
	var files []f
	var total int64
	filepath.WalkDir(s.tileCacheDir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".png") {
			return nil
		}
		if info, err := d.Info(); err == nil {
			files = append(files, f{p, info.Size(), info.ModTime()})
			total += info.Size()
		}
		return nil
	})
	if total <= tileCacheMax {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, x := range files {
		if total <= tileCacheMax*9/10 {
			break
		}
		os.Remove(x.path)
		os.Remove(x.path + ".age")
		total -= x.size
	}
}
