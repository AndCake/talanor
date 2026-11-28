package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

var nativePreviewMimes = map[string]bool{
	"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true,
	"image/bmp": true, "image/tiff": true,
}

const maxPreviewSource = 200 << 20

func (s *Server) canPreview(fi *fileInfo) bool {
	if fi.IsDir || fi.Size == 0 || fi.Size > maxPreviewSource {
		return false
	}
	if nativePreviewMimes[fi.Mime] {
		return true
	}
	if s.ffmpeg != "" && (strings.HasPrefix(fi.Mime, "video/") || fi.Mime == "image/heic" || fi.Mime == "image/heif") {
		return true
	}
	return false
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	ai := s.requireAuth(w, r)
	if ai == nil {
		return
	}
	s.previewFromQuery(w, r, s.userView(ai.user))
}

// previewFromQuery serves ?fileId= or ?file= previews within a view.
func (s *Server) previewFromQuery(w http.ResponseWriter, r *http.Request, v *view) {
	q := r.URL.Query()
	var (
		n   *node
		err error
	)
	if id := q.Get("fileId"); id != "" {
		fid, perr := strconv.ParseInt(id, 10, 64)
		if perr != nil {
			http.Error(w, "invalid fileId", http.StatusBadRequest)
			return
		}
		n, err = v.nodeByID(fid)
	} else if f := q.Get("file"); f != "" {
		rel, ok := cleanRel(f)
		if !ok {
			http.Error(w, "invalid file", http.StatusBadRequest)
			return
		}
		n, err = v.stat(rel)
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	if n == nil {
		http.Error(w, "No preview available", http.StatusNotFound)
		return
	}
	x, _ := strconv.Atoi(q.Get("x"))
	y, _ := strconv.Atoi(q.Get("y"))
	crop := q.Get("a") != "1" && q.Get("a") != "true"
	if q.Get("mode") == "cover" {
		crop = true
	}
	s.servePreview(w, r, n.owner, n.fi, x, y, crop)
}

// /index.php/apps/files/api/v1/thumbnail/{x}/{y}/{path}
func (s *Server) handleLegacyThumbnail(w http.ResponseWriter, r *http.Request, rest string) {
	ai := s.requireAuth(w, r)
	if ai == nil {
		return
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) != 3 {
		http.NotFound(w, r)
		return
	}
	x, _ := strconv.Atoi(parts[0])
	y, _ := strconv.Atoi(parts[1])
	rel, ok := cleanRel(parts[2])
	if !ok {
		http.NotFound(w, r)
		return
	}
	n, err := s.userView(ai.user).stat(rel)
	if err != nil || n == nil {
		http.Error(w, "No preview available", http.StatusNotFound)
		return
	}
	s.servePreview(w, r, n.owner, n.fi, x, y, true)
}

func (s *Server) previewDir(u *User, id int64) string {
	return filepath.Join(s.userDir(u), "previews", strconv.FormatInt(id, 10))
}

func (s *Server) removePreviews(u *User, id int64) {
	os.RemoveAll(s.previewDir(u, id))
}

func (s *Server) servePreview(w http.ResponseWriter, r *http.Request, u *User, fi *fileInfo, x, y int, crop bool) {
	if fi == nil || !s.canPreview(fi) {
		http.Error(w, "No preview available", http.StatusNotFound)
		return
	}
	if x <= 0 {
		x = 256
	}
	if y <= 0 {
		y = x
	}
	x, y = min(x, 2048), min(y, 2048)

	etag := fmt.Sprintf(`"%s-%d-%d-%t"`, fi.Etag, x, y, crop)
	if etagMatches(r.Header.Get("If-None-Match"), strings.Trim(etag, `"`)) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	dir := s.previewDir(u, fi.ID)
	name := fmt.Sprintf("%s-%dx%d-%t", fi.Etag, x, y, crop)
	var cached string
	for _, ext := range []string{".jpg", ".png"} {
		if _, err := os.Stat(filepath.Join(dir, name+ext)); err == nil {
			cached = filepath.Join(dir, name+ext)
		}
	}
	if cached == "" {
		data, ext, err := s.generatePreview(u, fi, x, y, crop)
		if err != nil {
			s.log.Printf("preview %s/%s: %v", u.Username, fi.Path, err)
			http.Error(w, "No preview available", http.StatusNotFound)
			return
		}
		// Drop previews of older versions of this file.
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if !strings.HasPrefix(e.Name(), fi.Etag+"-") {
					os.Remove(filepath.Join(dir, e.Name()))
				}
			}
		}
		os.MkdirAll(dir, 0o750)
		cached = filepath.Join(dir, name+ext)
		if err := os.WriteFile(cached, data, 0o640); err != nil {
			w.Header().Set("Content-Type", mimeFor(cached, false))
			w.Write(data)
			return
		}
	}
	w.Header().Set("Content-Type", mimeFor(cached, false))
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, cached)
}

func (s *Server) generatePreview(u *User, fi *fileInfo, x, y int, crop bool) ([]byte, string, error) {
	s.previewSem <- struct{}{}
	defer func() { <-s.previewSem }()

	abs := s.absPath(u, fi.Path)
	var (
		img         image.Image
		orientation = 1
		err         error
	)
	if nativePreviewMimes[fi.Mime] {
		img, orientation, err = decodeImageFile(abs)
	} else {
		img, err = s.ffmpegFrame(abs, strings.HasPrefix(fi.Mime, "video/"))
	}
	if err != nil {
		return nil, "", err
	}
	img = applyOrientation(img, orientation)
	img = scaleImage(img, x, y, crop)

	var buf bytes.Buffer
	if fi.Mime == "image/png" || fi.Mime == "image/gif" {
		err = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, img)
		return buf.Bytes(), ".png", err
	}
	err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85})
	return buf.Bytes(), ".jpg", err
}

func decodeImageFile(path string) (image.Image, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 1, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return nil, 1, err
	}
	if cfg.Width*cfg.Height > 150_000_000 {
		return nil, 1, errors.New("image too large")
	}
	f.Seek(0, io.SeekStart)
	img, format, err := image.Decode(f)
	if err != nil {
		return nil, 1, err
	}
	orientation := 1
	if format == "jpeg" {
		f.Seek(0, io.SeekStart)
		orientation = jpegOrientation(f)
	}
	return img, orientation, nil
}

// ffmpegFrame extracts a still image from videos or HEIC files.
func (s *Server) ffmpegFrame(path string, video bool) (image.Image, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := []string{"-v", "error"}
	if video {
		args = append(args, "-ss", "1")
	}
	args = append(args, "-i", path, "-frames:v", "1",
		"-vf", "scale=w=1024:h=1024:force_original_aspect_ratio=decrease", "-f", "image2pipe", "-c:v", "png", "-")
	out, err := exec.CommandContext(ctx, s.ffmpeg, args...).Output()
	if (err != nil || len(out) == 0) && video {
		// Very short videos: retry from the first frame.
		args[3] = "0"
		out, err = exec.CommandContext(ctx, s.ffmpeg, args...).Output()
	}
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: %w", err)
	}
	img, _, err := image.Decode(bytes.NewReader(out))
	return img, err
}

// scaleImage fits the image into w×h (keeping the aspect ratio), or fills
// w×h and crops the overflow when crop is set. Images are never upscaled.
func scaleImage(src image.Image, w, h int, crop bool) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw == 0 || sh == 0 {
		return src
	}
	srcRect := b
	var dw, dh int
	if crop {
		// Crop the source to the target aspect ratio first.
		if sw*h > sh*w {
			cw := sh * w / h
			off := (sw - cw) / 2
			srcRect = image.Rect(b.Min.X+off, b.Min.Y, b.Min.X+off+cw, b.Max.Y)
		} else {
			ch := sw * h / w
			off := (sh - ch) / 2
			srcRect = image.Rect(b.Min.X, b.Min.Y+off, b.Max.X, b.Min.Y+off+ch)
		}
		dw, dh = w, h
		if srcRect.Dx() < w {
			dw, dh = srcRect.Dx(), srcRect.Dy()
		}
	} else {
		scale := min(float64(w)/float64(sw), float64(h)/float64(sh), 1)
		dw, dh = max(1, int(float64(sw)*scale+0.5)), max(1, int(float64(sh)*scale+0.5))
	}
	// Two step scaling: fast reduction first, then a high quality pass.
	if srcRect.Dx() > dw*3 && srcRect.Dy() > dh*3 {
		mid := image.NewRGBA(image.Rect(0, 0, dw*2, dh*2))
		draw.ApproxBiLinear.Scale(mid, mid.Bounds(), src, srcRect, draw.Src, nil)
		src, srcRect = mid, mid.Bounds()
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, srcRect, draw.Src, nil)
	return dst
}

// jpegOrientation reads the EXIF orientation tag (1 when absent).
func jpegOrientation(r io.Reader) int {
	br := io.LimitReader(r, 256<<10)
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil || hdr != [2]byte{0xFF, 0xD8} {
		return 1
	}
	for {
		var m [4]byte
		if _, err := io.ReadFull(br, m[:]); err != nil || m[0] != 0xFF {
			return 1
		}
		size := int(binary.BigEndian.Uint16(m[2:])) - 2
		if size < 0 {
			return 1
		}
		seg := make([]byte, size)
		if _, err := io.ReadFull(br, seg); err != nil {
			return 1
		}
		if m[1] == 0xE1 && len(seg) > 14 && string(seg[:6]) == "Exif\x00\x00" {
			return exifOrientation(seg[6:])
		}
		if m[1] == 0xDA { // start of scan: no EXIF before image data
			return 1
		}
	}
}

func exifOrientation(t []byte) int {
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	off := int(bo.Uint32(t[4:8]))
	if off+2 > len(t) {
		return 1
	}
	n := int(bo.Uint16(t[off:]))
	for i := 0; i < n; i++ {
		e := off + 2 + i*12
		if e+12 > len(t) {
			return 1
		}
		if bo.Uint16(t[e:]) == 0x0112 {
			v := int(bo.Uint16(t[e+8:]))
			if v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

func applyOrientation(img image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var dst *image.RGBA
	if o >= 5 {
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
	} else {
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := img.At(b.Min.X+x, b.Min.Y+y)
			var dx, dy int
			switch o {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			dst.Set(dx, dy, c)
		}
	}
	return dst
}

// --- avatars and logo ---

func (s *Server) handleAvatar(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) < 2 {
		http.NotFound(w, r)
		return
	}
	name := parts[0]
	size, _ := strconv.Atoi(parts[1])
	if size <= 0 {
		size = 64
	}
	size = min(size, 1024)
	display := name
	if u, err := s.UserByName(name); err == nil {
		display = u.DisplayName
	}
	img := renderAvatar(display, size)
	var buf bytes.Buffer
	png.Encode(&buf, img)
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("X-NC-IsCustomAvatar", "0")
	w.Write(buf.Bytes())
}

func renderAvatar(name string, size int) image.Image {
	h := md5Hex([]byte(name))
	r, _ := strconv.ParseUint(h[0:2], 16, 8)
	g, _ := strconv.ParseUint(h[2:4], 16, 8)
	b, _ := strconv.ParseUint(h[4:6], 16, 8)
	// Keep colors in a pleasant mid range.
	bg := color.RGBA{uint8(60 + r%140), uint8(60 + g%140), uint8(60 + b%140), 255}
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(img, img.Bounds(), &image.Uniform{bg}, image.Point{}, draw.Src)

	letter := "?"
	for _, c := range strings.ToUpper(strings.TrimSpace(name)) {
		letter = string(c)
		break
	}
	// Render the letter with the built-in bitmap font, then scale it up.
	face := basicfont.Face7x13
	glyph := image.NewRGBA(image.Rect(0, 0, 7, 13))
	d := &font.Drawer{Dst: glyph, Src: image.White, Face: face, Dot: fixed.P(0, 11)}
	d.DrawString(letter)
	gh := size / 2
	gw := gh * 7 / 13
	dst := image.Rect((size-gw)/2, (size-gh)/2, (size-gw)/2+gw, (size-gh)/2+gh)
	draw.NearestNeighbor.Scale(img, dst, glyph, glyph.Bounds(), draw.Over, nil)
	return img
}

// logoSVG is the Talanor mark for the Nextcloud apps' header (theming).
const logoSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="#F5A623" d="M12 2 22 20h-4.5L12 9.5 6.5 20H2z"/><path fill="#FFC25C" d="M12 9.5 15 15.5H9z"/></svg>`

// faviconSVG is the mark on a deep blue tile, for browser tabs.
const faviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="7" fill="#131D31"/><rect x=".5" y=".5" width="31" height="31" rx="6.5" fill="none" stroke="#F5A623" stroke-opacity=".35"/><path fill="#F5A623" d="M16 5.5 26 23.5h-4.5L16 13 10.5 23.5H6z"/><path fill="#FFC25C" d="M16 13 19 19H13z"/></svg>`

func (s *Server) handleLogo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	if strings.HasSuffix(r.URL.Path, "/favicon.ico") {
		io.WriteString(w, faviconSVG)
		return
	}
	io.WriteString(w, logoSVG)
}
