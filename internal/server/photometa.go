package server

// Photo metadata for the Photos app: when and where a photo or video was
// taken, read from EXIF (JPEG, PNG, TIFF and raw formats, HEIC/HEIF/AVIF)
// and QuickTime/MP4 atoms. Everything works on an io.ReaderAt and reads
// only the small pieces it needs, so large videos cost a few reads.

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// photoMeta is what the Photos app shows. Taken is the wall clock time at
// the place the picture was taken, stored as seconds since 1970 read as
// UTC (cameras record local time without a zone), 0 when unknown.
type photoMeta struct {
	Taken    int64
	Lat, Lon float64
	GPS      bool
}

const maxMetaRead = 4 << 20 // never read more than this for one piece of metadata

// readPhotoMeta reads the metadata of the file at path. tz converts UTC
// times (video headers) into local wall clock time.
func readPhotoMeta(path, mime string, tz *time.Location) photoMeta {
	f, err := os.Open(path)
	if err != nil {
		return photoMeta{}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return photoMeta{}
	}
	return photoMetaFrom(f, st.Size(), mime, tz)
}

func photoMetaFrom(r io.ReaderAt, size int64, mime string, tz *time.Location) photoMeta {
	var head [16]byte
	n, _ := r.ReadAt(head[:], 0)
	h := head[:n]
	switch {
	case bytes.HasPrefix(h, []byte{0xFF, 0xD8}):
		return jpegMeta(r, size)
	case bytes.HasPrefix(h, []byte("\x89PNG\r\n\x1a\n")):
		return pngMeta(r, size)
	case bytes.HasPrefix(h, []byte("II*\x00")), bytes.HasPrefix(h, []byte("MM\x00*")):
		b := readAtMost(r, 0, min(size, maxMetaRead))
		return parseTIFFMeta(b)
	case len(h) >= 8 && (string(h[4:8]) == "ftyp" || string(h[4:8]) == "moov" || string(h[4:8]) == "mdat" || string(h[4:8]) == "wide" || string(h[4:8]) == "free"):
		return isoMeta(r, size, tz)
	}
	_ = mime
	return photoMeta{}
}

func readAtMost(r io.ReaderAt, off, n int64) []byte {
	if n <= 0 || n > maxMetaRead {
		return nil
	}
	b := make([]byte, n)
	m, _ := r.ReadAt(b, off)
	return b[:m]
}

// --- JPEG and PNG ---

func jpegMeta(r io.ReaderAt, size int64) photoMeta {
	off := int64(2)
	for off+4 <= size {
		var m [4]byte
		if _, err := r.ReadAt(m[:], off); err != nil || m[0] != 0xFF {
			return photoMeta{}
		}
		if m[1] == 0xFF { // fill byte
			off++
			continue
		}
		if m[1] == 0xDA || m[1] == 0xD9 { // start of scan / end of image
			return photoMeta{}
		}
		segLen := int64(binary.BigEndian.Uint16(m[2:]))
		if segLen < 2 {
			return photoMeta{}
		}
		if m[1] == 0xE1 && segLen > 8 {
			seg := readAtMost(r, off+4, segLen-2)
			if bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
				return parseTIFFMeta(seg[6:])
			}
		}
		off += 2 + segLen
	}
	return photoMeta{}
}

func pngMeta(r io.ReaderAt, size int64) photoMeta {
	off := int64(8)
	for off+8 <= size {
		var c [8]byte
		if _, err := r.ReadAt(c[:], off); err != nil {
			return photoMeta{}
		}
		n := int64(binary.BigEndian.Uint32(c[:4]))
		switch string(c[4:8]) {
		case "eXIf":
			return parseTIFFMeta(readAtMost(r, off+8, n))
		case "IEND":
			return photoMeta{}
		}
		off += 12 + n
	}
	return photoMeta{}
}

// --- TIFF / EXIF ---

type tiffEntry struct {
	typ   uint16
	count uint32
	data  []byte
}

type tiffData struct {
	b  []byte
	bo binary.ByteOrder
}

var tiffTypeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 9: 4, 10: 8}

func (t tiffData) ifd(off int) map[uint16]tiffEntry {
	if off < 8 || off+2 > len(t.b) {
		return nil
	}
	n := int(t.bo.Uint16(t.b[off:]))
	out := make(map[uint16]tiffEntry, n)
	for i := 0; i < n && i < 1000; i++ {
		e := off + 2 + i*12
		if e+12 > len(t.b) {
			break
		}
		tag, typ, count := t.bo.Uint16(t.b[e:]), t.bo.Uint16(t.b[e+2:]), t.bo.Uint32(t.b[e+4:])
		sz, ok := tiffTypeSize[typ]
		if !ok || count > 1<<20 {
			continue
		}
		total := sz * int(count)
		var data []byte
		if total <= 4 {
			data = t.b[e+8 : e+8+total]
		} else {
			p := int(t.bo.Uint32(t.b[e+8:]))
			if p < 0 || p+total > len(t.b) {
				continue
			}
			data = t.b[p : p+total]
		}
		out[tag] = tiffEntry{typ: typ, count: count, data: data}
	}
	return out
}

func (t tiffData) uint(e tiffEntry) int {
	switch {
	case e.typ == 3 && len(e.data) >= 2:
		return int(t.bo.Uint16(e.data))
	case (e.typ == 4 || e.typ == 9) && len(e.data) >= 4:
		return int(t.bo.Uint32(e.data))
	}
	return -1
}

func (t tiffData) rationals(e tiffEntry) []float64 {
	if e.typ != 5 && e.typ != 10 {
		return nil
	}
	var out []float64
	for i := 0; i+8 <= len(e.data); i += 8 {
		num, den := float64(t.bo.Uint32(e.data[i:])), float64(t.bo.Uint32(e.data[i+4:]))
		if e.typ == 10 {
			num, den = float64(int32(t.bo.Uint32(e.data[i:]))), float64(int32(t.bo.Uint32(e.data[i+4:])))
		}
		if den == 0 {
			return nil
		}
		out = append(out, num/den)
	}
	return out
}

func tiffString(e tiffEntry) string {
	if e.typ != 2 && e.typ != 7 {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(e.data), "\x00"))
}

// parseTIFFMeta reads the date taken and the GPS position from a TIFF
// structure (the content of an EXIF block).
func parseTIFFMeta(b []byte) photoMeta {
	var m photoMeta
	if len(b) < 8 {
		return m
	}
	t := tiffData{b: b}
	switch string(b[:2]) {
	case "II":
		t.bo = binary.LittleEndian
	case "MM":
		t.bo = binary.BigEndian
	default:
		return m
	}
	ifd0 := t.ifd(int(t.bo.Uint32(b[4:8])))
	if ifd0 == nil {
		return m
	}
	var date string
	if p, ok := ifd0[0x8769]; ok {
		exif := t.ifd(t.uint(p))
		for _, tag := range []uint16{0x9003, 0x9004} { // DateTimeOriginal, DateTimeDigitized
			if s := tiffString(exif[tag]); s != "" {
				date = s
				break
			}
		}
	}
	if date == "" {
		date = tiffString(ifd0[0x0132]) // DateTime (last change)
	}
	m.Taken = exifTime(date)
	if p, ok := ifd0[0x8825]; ok {
		g := t.ifd(t.uint(p))
		lat, lon := t.rationals(g[2]), t.rationals(g[4])
		if len(lat) == 3 && len(lon) == 3 {
			la := lat[0] + lat[1]/60 + lat[2]/3600
			lo := lon[0] + lon[1]/60 + lon[2]/3600
			if strings.HasPrefix(tiffString(g[1]), "S") {
				la = -la
			}
			if strings.HasPrefix(tiffString(g[3]), "W") {
				lo = -lo
			}
			m.setGPS(la, lo)
		}
	}
	return m
}

func (m *photoMeta) setGPS(lat, lon float64) {
	if math.IsNaN(lat) || math.IsNaN(lon) || lat < -90 || lat > 90 || lon < -180 || lon > 180 || (lat == 0 && lon == 0) {
		return
	}
	m.Lat, m.Lon, m.GPS = lat, lon, true
}

// exifTime parses "2006:01:02 15:04:05" as wall clock time.
func exifTime(s string) int64 {
	if len(s) < 19 {
		return 0
	}
	t, err := time.Parse("2006:01:02 15:04:05", s[:19])
	if err != nil {
		t, err = time.Parse("2006-01-02 15:04:05", s[:19])
	}
	if err != nil || t.Year() < 1900 {
		return 0
	}
	return t.Unix()
}

// wallClock returns t's local time fields read as UTC.
func wallClock(t time.Time) int64 {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC).Unix()
}

// --- ISO base media files: HEIF/AVIF pictures, MP4/MOV videos ---

type isoBox struct {
	typ        string
	start, end int64 // content (after the header)
}

// isoBoxes lists the boxes between off and end.
func isoBoxes(r io.ReaderAt, off, end int64) []isoBox {
	var out []isoBox
	for off+8 <= end && len(out) < 10000 {
		var h [16]byte
		if _, err := r.ReadAt(h[:8], off); err != nil {
			break
		}
		size := int64(binary.BigEndian.Uint32(h[:4]))
		typ := string(h[4:8])
		hdr := int64(8)
		switch size {
		case 0:
			size = end - off
		case 1:
			if _, err := r.ReadAt(h[8:16], off+8); err != nil {
				return out
			}
			size, hdr = int64(binary.BigEndian.Uint64(h[8:16])), 16
		}
		if size < hdr || off+size > end {
			break
		}
		out = append(out, isoBox{typ: typ, start: off + hdr, end: off + size})
		off += size
	}
	return out
}

func findBox(boxes []isoBox, typ string) (isoBox, bool) {
	for _, b := range boxes {
		if b.typ == typ {
			return b, true
		}
	}
	return isoBox{}, false
}

func isoMeta(r io.ReaderAt, size int64, tz *time.Location) photoMeta {
	top := isoBoxes(r, 0, size)
	if meta, ok := findBox(top, "meta"); ok {
		if m, ok := heifExif(r, meta); ok {
			return m
		}
	}
	if moov, ok := findBox(top, "moov"); ok {
		return movieMeta(r, moov, tz)
	}
	return photoMeta{}
}

// heifExif finds the Exif item of a HEIF/AVIF picture.
func heifExif(r io.ReaderAt, meta isoBox) (photoMeta, bool) {
	kids := isoBoxes(r, meta.start+4, meta.end) // meta is a full box
	iinf, ok1 := findBox(kids, "iinf")
	iloc, ok2 := findBox(kids, "iloc")
	if !ok1 || !ok2 {
		return photoMeta{}, false
	}
	b := readAtMost(r, iinf.start, iinf.end-iinf.start)
	if len(b) < 6 {
		return photoMeta{}, false
	}
	hdr := 6
	if b[0] != 0 {
		hdr = 8
	}
	exifID := uint32(0)
	for _, e := range isoBoxes(bytes.NewReader(b), int64(hdr), int64(len(b))) {
		if e.typ != "infe" || e.end-e.start < 12 {
			continue
		}
		d := b[e.start:e.end]
		ver := d[0]
		var id uint32
		var typ string
		switch {
		case ver == 2 && len(d) >= 12:
			id, typ = uint32(binary.BigEndian.Uint16(d[4:])), string(d[8:12])
		case ver >= 3 && len(d) >= 14:
			id, typ = binary.BigEndian.Uint32(d[4:]), string(d[10:14])
		default:
			continue
		}
		if typ == "Exif" {
			exifID = id
			break
		}
	}
	if exifID == 0 {
		return photoMeta{}, false
	}
	off, n, ok := ilocExtent(readAtMost(r, iloc.start, iloc.end-iloc.start), exifID)
	if !ok || n < 10 {
		return photoMeta{}, false
	}
	d := readAtMost(r, off, n)
	if len(d) < 10 {
		return photoMeta{}, false
	}
	skip := int(binary.BigEndian.Uint32(d[:4]))
	if 4+skip > len(d) {
		return photoMeta{}, false
	}
	d = d[4+skip:]
	d = bytes.TrimPrefix(d, []byte("Exif\x00\x00"))
	return parseTIFFMeta(d), true
}

// ilocExtent returns the file offset and length of an item's first extent.
func ilocExtent(b []byte, item uint32) (int64, int64, bool) {
	p := 0
	need := func(n int) bool { return p+n <= len(b) }
	readN := func(n int) (uint64, bool) {
		if n == 0 {
			return 0, true
		}
		if !need(n) {
			return 0, false
		}
		var v uint64
		for i := 0; i < n; i++ {
			v = v<<8 | uint64(b[p+i])
		}
		p += n
		return v, true
	}
	if !need(6) {
		return 0, 0, false
	}
	ver := b[0]
	p = 4
	offSize, lenSize := int(b[p]>>4), int(b[p]&15)
	baseSize, idxSize := int(b[p+1]>>4), 0
	if ver == 1 || ver == 2 {
		idxSize = int(b[p+1] & 15)
	}
	p += 2
	cntSize := 2
	if ver == 2 {
		cntSize = 4
	}
	count, ok := readN(cntSize)
	if !ok {
		return 0, 0, false
	}
	for i := uint64(0); i < count && i < 100000; i++ {
		id, ok := readN(cntSize)
		if !ok {
			return 0, 0, false
		}
		method := uint64(0)
		if ver == 1 || ver == 2 {
			if method, ok = readN(2); !ok {
				return 0, 0, false
			}
			method &= 15
		}
		if _, ok = readN(2); !ok { // data reference index
			return 0, 0, false
		}
		base, ok := readN(baseSize)
		if !ok {
			return 0, 0, false
		}
		extents, ok := readN(2)
		if !ok {
			return 0, 0, false
		}
		var firstOff, firstLen uint64
		for j := uint64(0); j < extents; j++ {
			if _, ok = readN(idxSize); !ok {
				return 0, 0, false
			}
			eo, ok1 := readN(offSize)
			el, ok2 := readN(lenSize)
			if !ok1 || !ok2 {
				return 0, 0, false
			}
			if j == 0 {
				firstOff, firstLen = eo, el
			}
		}
		if uint32(id) == item {
			if method != 0 || extents == 0 {
				return 0, 0, false
			}
			return int64(base + firstOff), int64(firstLen), true
		}
	}
	return 0, 0, false
}

var iso6709 = regexp.MustCompile(`^([+-]\d+(?:\.\d+)?)([+-]\d+(?:\.\d+)?)`)

// parseISO6709 reads "+52.5200+013.4050+034.000/" (also the DDMM and
// DDMMSS forms).
func parseISO6709(s string) (float64, float64, bool) {
	m := iso6709.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, 0, false
	}
	conv := func(v string, degDigits int) (float64, bool) {
		sign := 1.0
		if v[0] == '-' {
			sign = -1
		}
		v = v[1:]
		intPart := v
		if i := strings.IndexByte(v, '.'); i >= 0 {
			intPart = v[:i]
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, false
		}
		switch len(intPart) - degDigits {
		case 0:
		case 2: // DDMM.mm
			d := math.Floor(f / 100)
			f = d + (f-d*100)/60
		case 4: // DDMMSS.ss
			d := math.Floor(f / 10000)
			mm := math.Floor((f - d*10000) / 100)
			f = d + mm/60 + (f-d*10000-mm*100)/3600
		default:
			return 0, false
		}
		return sign * f, true
	}
	lat, ok1 := conv(m[1], 2)
	lon, ok2 := conv(m[2], 3)
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return lat, lon, true
}

// movieMeta reads the creation time and location of a QuickTime/MP4 movie.
func movieMeta(r io.ReaderAt, moov isoBox, tz *time.Location) photoMeta {
	var m photoMeta
	kids := isoBoxes(r, moov.start, moov.end)
	var created int64
	if mvhd, ok := findBox(kids, "mvhd"); ok {
		d := readAtMost(r, mvhd.start, min(mvhd.end-mvhd.start, 32))
		var secs uint64
		switch {
		case len(d) >= 8 && d[0] == 0:
			secs = uint64(binary.BigEndian.Uint32(d[4:]))
		case len(d) >= 12 && d[0] == 1:
			secs = binary.BigEndian.Uint64(d[4:])
		}
		const epoch1904 = 2082844800
		if secs > epoch1904 {
			created = int64(secs - epoch1904)
		}
	}
	// Apple's keyed metadata: exact local time and location.
	var appleDate, appleLoc string
	if meta, ok := findBox(kids, "meta"); ok {
		appleDate, appleLoc = quicktimeKeys(r, meta)
	}
	if udta, ok := findBox(kids, "udta"); ok {
		for _, b := range isoBoxes(r, udta.start, udta.end) {
			switch b.typ {
			case "\xa9xyz":
				if d := readAtMost(r, b.start, min(b.end-b.start, 256)); len(d) > 4 && appleLoc == "" {
					appleLoc = string(d[4:])
				}
			case "meta":
				if appleDate == "" && appleLoc == "" {
					appleDate, appleLoc = quicktimeKeys(r, b)
				}
			}
		}
	}
	if appleLoc != "" {
		if lat, lon, ok := parseISO6709(appleLoc); ok {
			m.setGPS(lat, lon)
		}
	}
	if appleDate != "" {
		for _, layout := range []string{"2006-01-02T15:04:05-0700", "2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05"} {
			if t, err := time.Parse(layout, appleDate); err == nil {
				m.Taken = wallClock(t)
				return m
			}
		}
	}
	if created > 0 {
		if tz == nil {
			tz = time.UTC
		}
		m.Taken = wallClock(time.Unix(created, 0).In(tz))
	}
	return m
}

// quicktimeKeys reads com.apple.quicktime.creationdate and
// com.apple.quicktime.location.ISO6709 from a meta box (keys + ilst).
func quicktimeKeys(r io.ReaderAt, meta isoBox) (date, loc string) {
	start := meta.start
	var v [4]byte
	if _, err := r.ReadAt(v[:], start); err == nil && v == [4]byte{} {
		start += 4 // ISO full box (version + flags)
	}
	kids := isoBoxes(r, start, meta.end)
	keysBox, ok1 := findBox(kids, "keys")
	ilst, ok2 := findBox(kids, "ilst")
	if !ok1 || !ok2 {
		return "", ""
	}
	k := readAtMost(r, keysBox.start, keysBox.end-keysBox.start)
	if len(k) < 8 {
		return "", ""
	}
	names := map[uint32]string{}
	p, n := 8, binary.BigEndian.Uint32(k[4:8])
	for i := uint32(1); i <= n && p+8 <= len(k); i++ {
		sz := int(binary.BigEndian.Uint32(k[p:]))
		if sz < 8 || p+sz > len(k) {
			break
		}
		names[i] = string(k[p+8 : p+sz])
		p += sz
	}
	for _, it := range isoBoxes(r, ilst.start, ilst.end) {
		idx := binary.BigEndian.Uint32([]byte(it.typ))
		name := names[idx]
		if name != "com.apple.quicktime.creationdate" && name != "com.apple.quicktime.location.ISO6709" {
			continue
		}
		for _, d := range isoBoxes(r, it.start, it.end) {
			if d.typ != "data" {
				continue
			}
			b := readAtMost(r, d.start, min(d.end-d.start, 512))
			if len(b) <= 8 {
				continue
			}
			if name == "com.apple.quicktime.creationdate" {
				date = string(b[8:])
			} else {
				loc = string(b[8:])
			}
		}
	}
	return date, loc
}
