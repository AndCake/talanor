package pptx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"

	"talanor/internal/collab"
)

// Unsupported lists features the editor would lose (human readable).
type Unsupported []string

const (
	maxPart  = 128 << 20
	maxNodes = 2_000_000
	nsRel    = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
)

// --- a small XML tree ---

type el struct {
	Name xml.Name
	Attr []xml.Attr
	Kids []*el
	Text string
}

func parseTree(data []byte) (*el, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	root := &el{}
	stack := []*el{root}
	count := 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			count++
			if count > maxNodes {
				return nil, errors.New("the presentation is too large")
			}
			e := &el{Name: t.Name, Attr: t.Attr}
			top := stack[len(stack)-1]
			top.Kids = append(top.Kids, e)
			stack = append(stack, e)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if top := stack[len(stack)-1]; top.Name.Local == "t" {
				top.Text += string(t)
			}
		}
	}
	if len(root.Kids) == 0 {
		return nil, errors.New("empty XML")
	}
	return root.Kids[0], nil
}

func (e *el) a(local string) string {
	if e == nil {
		return ""
	}
	for _, at := range e.Attr {
		if at.Name.Local == local && at.Name.Space != nsRel {
			return at.Value
		}
	}
	return ""
}

func (e *el) has(local string) bool {
	if e == nil {
		return false
	}
	for _, at := range e.Attr {
		if at.Name.Local == local {
			return true
		}
	}
	return false
}

func (e *el) rid(local string) string {
	if e == nil {
		return ""
	}
	for _, at := range e.Attr {
		if at.Name.Local == local && at.Name.Space == nsRel {
			return at.Value
		}
	}
	return ""
}

func (e *el) c(local string) *el {
	if e == nil {
		return nil
	}
	for _, k := range e.Kids {
		if k.Name.Local == local {
			return k
		}
	}
	return nil
}

func (e *el) cs(local string) []*el {
	if e == nil {
		return nil
	}
	var out []*el
	for _, k := range e.Kids {
		if k.Name.Local == local {
			out = append(out, k)
		}
	}
	return out
}

func (e *el) find(local string) *el {
	if e == nil {
		return nil
	}
	for _, k := range e.Kids {
		if k.Name.Local == local {
			return k
		}
		if f := k.find(local); f != nil {
			return f
		}
	}
	return nil
}

func atoi(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// --- package ---

type rel struct{ Type, Target, Mode string }

type pkg struct {
	files map[string]*zip.File
}

func (p *pkg) read(name string) ([]byte, error) {
	f := p.files[strings.TrimPrefix(name, "/")]
	if f == nil {
		return nil, fmt.Errorf("missing part %s", name)
	}
	if f.UncompressedSize64 > maxPart {
		return nil, errors.New("the file is too large")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maxPart+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxPart {
		return nil, errors.New("the file is too large")
	}
	return b, nil
}

func (p *pkg) tree(name string) (*el, error) {
	b, err := p.read(name)
	if err != nil {
		return nil, err
	}
	return parseTree(b)
}

// rels returns the relationships of a part, targets resolved to part names.
func (p *pkg) rels(part string) map[string]rel {
	out := map[string]rel{}
	t, err := p.tree(path.Join(path.Dir(part), "_rels", path.Base(part)+".rels"))
	if err != nil {
		return out
	}
	for _, r := range t.cs("Relationship") {
		target := r.a("Target")
		if r.a("TargetMode") != "External" {
			if strings.HasPrefix(target, "/") {
				target = strings.TrimPrefix(target, "/")
			} else {
				target = path.Clean(path.Join(path.Dir(part), target))
			}
		}
		out[r.a("Id")] = rel{Type: r.a("Type"), Target: target, Mode: r.a("TargetMode")}
	}
	return out
}

func relOfType(rels map[string]rel, suffix string) (rel, bool) {
	for _, r := range rels {
		if strings.HasSuffix(r.Type, suffix) {
			return r, true
		}
	}
	return rel{}, false
}

// --- colours ---

type theme struct {
	colors       map[string]string // dk1, lt1, accent1, … -> RRGGBB
	major, minor string
}

func parseTheme(t *el) *theme {
	th := &theme{colors: map[string]string{
		"dk1": "000000", "lt1": "FFFFFF", "dk2": "44546A", "lt2": "E7E6E6", "accent1": "4472C4", "accent2": "ED7D31",
		"accent3": "A5A5A5", "accent4": "FFC000", "accent5": "5B9BD5", "accent6": "70AD47", "hlink": "0563C1", "folHlink": "954F72",
	}, major: "Calibri Light", minor: "Calibri"}
	if t == nil {
		return th
	}
	if cs := t.find("clrScheme"); cs != nil {
		for _, k := range cs.Kids {
			if s := k.c("srgbClr"); s != nil {
				th.colors[k.Name.Local] = strings.ToUpper(s.a("val"))
			} else if s := k.c("sysClr"); s != nil && s.a("lastClr") != "" {
				th.colors[k.Name.Local] = strings.ToUpper(s.a("lastClr"))
			}
		}
	}
	if f := t.find("majorFont").c("latin").a("typeface"); f != "" {
		th.major = f
	}
	if f := t.find("minorFont").c("latin").a("typeface"); f != "" {
		th.minor = f
	}
	return th
}

var presetColors = map[string]string{"black": "000000", "white": "FFFFFF", "red": "FF0000", "green": "008000", "blue": "0000FF", "yellow": "FFFF00", "gray": "808080", "grey": "808080", "orange": "FFA500"}

// color resolves a colour choice element (srgbClr, schemeClr, …) inside c.
func (r *reader) color(c *el, clrMap map[string]string, ph string) string {
	if c == nil {
		return ""
	}
	for _, k := range c.Kids {
		var base string
		switch k.Name.Local {
		case "srgbClr":
			base = strings.ToUpper(k.a("val"))
		case "sysClr":
			base = strings.ToUpper(k.a("lastClr"))
		case "prstClr":
			base = presetColors[k.a("val")]
		case "scrgbClr":
			pc := func(s string) float64 { return float64(atoi(s)) / 100000 }
			base = fmt.Sprintf("%02X%02X%02X", to255(pc(k.a("r"))), to255(pc(k.a("g"))), to255(pc(k.a("b"))))
		case "schemeClr":
			name := k.a("val")
			if name == "phClr" {
				name = ph
			}
			if m, ok := clrMap[name]; ok {
				name = m
			}
			base = r.theme.colors[name]
		default:
			continue
		}
		if len(base) != 6 {
			return ""
		}
		return "#" + strings.ToLower(applyMods(base, k))
	}
	return ""
}

func to255(f float64) int { return int(math.Round(math.Max(0, math.Min(1, f)) * 255)) }

// applyMods applies lumMod/lumOff/tint/shade the way Office does.
func applyMods(rgb string, k *el) string {
	v, err := strconv.ParseUint(rgb, 16, 32)
	if err != nil {
		return rgb
	}
	r, g, b := float64(v>>16&255)/255, float64(v>>8&255)/255, float64(v&255)/255
	for _, m := range k.Kids {
		val := float64(atoi(m.a("val"))) / 100000
		switch m.Name.Local {
		case "tint":
			r, g, b = r+(1-r)*(1-val), g+(1-g)*(1-val), b+(1-b)*(1-val)
		case "shade":
			r, g, b = r*val, g*val, b*val
		case "lumMod", "lumOff":
			h, s, l := toHSL(r, g, b)
			if m.Name.Local == "lumMod" {
				l *= val
			} else {
				l += val
			}
			r, g, b = fromHSL(h, s, math.Max(0, math.Min(1, l)))
		}
	}
	return fmt.Sprintf("%02X%02X%02X", to255(r), to255(g), to255(b))
}

func toHSL(r, g, b float64) (h, s, l float64) {
	mx, mn := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	l = (mx + mn) / 2
	if mx == mn {
		return 0, 0, l
	}
	d := mx - mn
	if l > 0.5 {
		s = d / (2 - mx - mn)
	} else {
		s = d / (mx + mn)
	}
	switch mx {
	case r:
		h = (g - b) / d
		if g < b {
			h += 6
		}
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	return h / 6, s, l
}

func fromHSL(h, s, l float64) (float64, float64, float64) {
	if s == 0 {
		return l, l, l
	}
	hue := func(p, q, t float64) float64 {
		if t < 0 {
			t++
		}
		if t > 1 {
			t--
		}
		switch {
		case t < 1.0/6:
			return p + (q-p)*6*t
		case t < 0.5:
			return q
		case t < 2.0/3:
			return p + (q-p)*(2.0/3-t)*6
		}
		return p
	}
	var q float64
	if l < 0.5 {
		q = l * (1 + s)
	} else {
		q = l + s - l*s
	}
	p := 2*l - q
	return hue(p, q, h+1.0/3), hue(p, q, h), hue(p, q, h-1.0/3)
}

// --- text styles ---

// lvlStyle is what a list style level sets.
type lvlStyle struct {
	size        float64 // pt
	color       *el     // the colour choice element
	font        string
	b, i, u, st *bool
	algn        string
	bullet      string // "bullet" | "number" | "none" | ""
}

func bp(v bool) *bool { return &v }

func readLvl(p *el) lvlStyle {
	var s lvlStyle
	if p == nil {
		return s
	}
	s.algn = p.a("algn")
	switch {
	case p.c("buNone") != nil:
		s.bullet = "none"
	case p.c("buAutoNum") != nil:
		s.bullet = "number"
	case p.c("buChar") != nil || p.c("buBlip") != nil:
		s.bullet = "bullet"
	}
	readRPr(p.c("defRPr"), &s)
	return s
}

func readRPr(rp *el, s *lvlStyle) {
	if rp == nil {
		return
	}
	if v := rp.a("sz"); v != "" {
		s.size = float64(atoi(v)) / 100
	}
	if rp.has("b") {
		s.b = bp(rp.a("b") == "1" || rp.a("b") == "true")
	}
	if rp.has("i") {
		s.i = bp(rp.a("i") == "1" || rp.a("i") == "true")
	}
	if rp.has("u") {
		s.u = bp(rp.a("u") != "none")
	}
	if rp.has("strike") {
		s.st = bp(rp.a("strike") != "noStrike")
	}
	if f := rp.c("solidFill"); f != nil {
		s.color = f
	}
	if f := rp.c("latin").a("typeface"); f != "" {
		s.font = f
	}
}

func (s lvlStyle) over(o lvlStyle) lvlStyle {
	if o.size != 0 {
		s.size = o.size
	}
	if o.color != nil {
		s.color = o.color
	}
	if o.font != "" {
		s.font = o.font
	}
	for _, p := range []struct{ dst, src **bool }{{&s.b, &o.b}, {&s.i, &o.i}, {&s.u, &o.u}, {&s.st, &o.st}} {
		if *p.src != nil {
			*p.dst = *p.src
		}
	}
	if o.algn != "" {
		s.algn = o.algn
	}
	if o.bullet != "" {
		s.bullet = o.bullet
	}
	return s
}

// listStyle is a list style element (lstStyle, titleStyle, …) by level.
type listStyle [9]lvlStyle

func readList(l *el) listStyle {
	var ls listStyle
	if l == nil {
		return ls
	}
	for i := 0; i < 9; i++ {
		ls[i] = readLvl(l.c("lvl" + strconv.Itoa(i+1) + "pPr"))
	}
	return ls
}

func (a listStyle) over(b listStyle) listStyle {
	for i := range a {
		a[i] = a[i].over(b[i])
	}
	return a
}

// --- reading ---

type reader struct {
	pkg     *pkg
	media   Media
	unsup   map[string]bool
	theme   *theme
	images  map[string]string // part -> media id
	nodes   int
	nextID  int
	defText listStyle // presentation defaultTextStyle
}

func (r *reader) flag(f string) { r.unsup[f] = true }

// master / layout information used by slides.
type base struct {
	clrMap      map[string]string
	phs         []*el // placeholder shapes
	bg          *el
	bgClrMap    map[string]string
	title, body listStyle
	other       listStyle
}

func phInfo(sp *el) (typ string, idx string, ok bool) {
	ph := sp.c("nvSpPr").c("nvPr").c("ph")
	if ph == nil {
		ph = sp.c("nvPicPr").c("nvPr").c("ph")
	}
	if ph == nil {
		return "", "", false
	}
	typ = ph.a("type")
	if typ == "" {
		typ = "body"
	}
	return typ, ph.a("idx"), true
}

func matchPh(list []*el, typ, idx string) *el {
	norm := func(t string) string {
		switch t {
		case "ctrTitle":
			return "title"
		case "subTitle", "obj":
			return "body"
		}
		return t
	}
	if idx != "" {
		for _, sp := range list {
			if _, i, _ := phInfo(sp); i == idx {
				return sp
			}
		}
	}
	for _, sp := range list {
		if t, _, _ := phInfo(sp); norm(t) == norm(typ) {
			return sp
		}
	}
	return nil
}

func readClrMap(e *el) map[string]string {
	m := map[string]string{"bg1": "lt1", "tx1": "dk1", "bg2": "lt2", "tx2": "dk2"}
	if e == nil {
		return m
	}
	for _, a := range e.Attr {
		m[a.Name.Local] = a.Value
	}
	return m
}

func placeholders(tree *el) []*el {
	var out []*el
	for _, k := range tree.find("spTree").Kids {
		if k.Name.Local == "sp" || k.Name.Local == "pic" {
			if _, _, ok := phInfo(k); ok {
				out = append(out, k)
			}
		}
	}
	return out
}

// designElements tells whether a master or layout draws something on
// every slide (logos, shapes, text) that is not a placeholder.
func designElements(tree *el) bool {
	for _, k := range tree.find("spTree").Kids {
		switch k.Name.Local {
		case "pic", "graphicFrame", "grpSp", "cxnSp":
			return true
		case "sp":
			if _, _, ok := phInfo(k); ok {
				continue
			}
			sp := k.c("spPr")
			visible := sp.c("solidFill") != nil || sp.c("gradFill") != nil || sp.c("blipFill") != nil ||
				(sp.c("ln") != nil && sp.c("ln").c("noFill") == nil) || strings.TrimSpace(textOf(k.c("txBody"))) != ""
			if k.c("style") != nil && sp.c("noFill") == nil {
				visible = true
			}
			if visible {
				return true
			}
		}
	}
	return false
}

func textOf(e *el) string {
	if e == nil {
		return ""
	}
	s := e.Text
	for _, k := range e.Kids {
		s += textOf(k)
	}
	return s
}

// Decode reads a .pptx file. Pictures go into media.
func Decode(data []byte, media Media) (*Presentation, Unsupported, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, errors.New("this is not a .pptx file")
	}
	p := &pkg{files: map[string]*zip.File{}}
	for _, f := range z.File {
		p.files[strings.TrimPrefix(f.Name, "/")] = f
	}
	r := &reader{pkg: p, media: media, unsup: map[string]bool{}, images: map[string]string{}}
	presPath := "ppt/presentation.xml"
	if rr, ok := relOfType(p.rels(""), "/officeDocument"); ok {
		presPath = rr.Target
	}
	// Package relationships live in _rels/.rels.
	if t, err := p.tree("_rels/.rels"); err == nil {
		for _, x := range t.cs("Relationship") {
			if strings.HasSuffix(x.a("Type"), "/officeDocument") {
				presPath = strings.TrimPrefix(x.a("Target"), "/")
			}
		}
	}
	pres, err := p.tree(presPath)
	if err != nil {
		return nil, nil, errors.New("this is not a .pptx file")
	}
	presRels := p.rels(presPath)
	var themeTree *el
	if tr, ok := relOfType(presRels, "/theme"); ok {
		themeTree, _ = p.tree(tr.Target)
	}
	r.theme = parseTheme(themeTree)
	r.defText = readList(pres.c("defaultTextStyle"))
	out := &Presentation{Width: 1280, Height: 720, Font: r.theme.minor}
	if sz := pres.c("sldSz"); sz != nil {
		if cx, cy := atoi(sz.a("cx")), atoi(sz.a("cy")); cx > 0 && cy > 0 {
			out.Width, out.Height = math.Round(float64(cx)/emuPx), math.Round(float64(cy)/emuPx)
		}
	}
	bases := map[string]*base{}
	for _, sid := range pres.c("sldIdLst").cs("sldId") {
		rl, ok := presRels[sid.rid("id")]
		if !ok {
			continue
		}
		s, err := r.slide(rl.Target, bases)
		if err != nil {
			return nil, nil, err
		}
		if s != nil {
			out.Slides = append(out.Slides, s)
		}
		if len(out.Slides) > maxSlides {
			return nil, nil, errors.New("the presentation has too many slides")
		}
	}
	if len(out.Slides) == 0 {
		out.Slides = New("").Slides
	}
	var list Unsupported
	for f := range r.unsup {
		list = append(list, f)
	}
	sort.Strings(list)
	return out, list, nil
}

func (r *reader) loadBase(part string, cache map[string]*base, parent *base) *base {
	if b, ok := cache[part]; ok {
		return b
	}
	b := &base{clrMap: map[string]string{}}
	if parent != nil {
		*b = *parent
	}
	t, err := r.pkg.tree(part)
	if err != nil {
		cache[part] = b
		return b
	}
	if cm := t.c("clrMap"); cm != nil {
		b.clrMap = readClrMap(cm)
	} else if parent == nil {
		b.clrMap = readClrMap(nil)
	}
	if o := t.c("clrMapOvr").c("overrideClrMapping"); o != nil {
		b.clrMap = readClrMap(o)
	}
	if bg := t.c("cSld").c("bg"); bg != nil {
		b.bg, b.bgClrMap = bg, b.clrMap
	}
	b.phs = placeholders(t)
	if ts := t.c("txStyles"); ts != nil {
		b.title = readList(ts.c("titleStyle"))
		b.body = readList(ts.c("bodyStyle"))
		b.other = readList(ts.c("otherStyle"))
	}
	if designElements(t) {
		r.flag("design elements of the slide master or layout (logos, shapes)")
	}
	cache[part] = b
	return b
}

func (r *reader) slide(part string, cache map[string]*base) (*Slide, error) {
	t, err := r.pkg.tree(part)
	if err != nil {
		return nil, err
	}
	rels := r.pkg.rels(part)
	var layout, master *base
	if lr, ok := relOfType(rels, "/slideLayout"); ok {
		lrels := r.pkg.rels(lr.Target)
		if mr, ok := relOfType(lrels, "/slideMaster"); ok {
			master = r.loadBase(mr.Target, cache, nil)
		}
		layout = r.loadBase(lr.Target, cache, master)
	}
	if layout == nil {
		layout = &base{clrMap: readClrMap(nil)}
	}
	if master == nil {
		master = layout
	}
	clr := layout.clrMap
	if o := t.c("clrMapOvr").c("overrideClrMapping"); o != nil {
		clr = readClrMap(o)
	}
	if t.a("show") == "0" {
		r.flag("hidden slides")
	}
	if t.c("transition") != nil {
		r.flag("slide transitions")
	}
	if tm := t.c("timing"); tm != nil && (tm.find("anim") != nil || tm.find("animEffect") != nil || tm.find("set") != nil || tm.find("animMotion") != nil) {
		r.flag("animations")
	}
	for _, x := range rels {
		switch {
		case strings.HasSuffix(x.Type, "/comments"), strings.Contains(x.Type, "/comments"):
			r.flag("comments")
		case strings.HasSuffix(x.Type, "/video"), strings.HasSuffix(x.Type, "/audio"), strings.HasSuffix(x.Type, "/media"):
			r.flag("video or audio")
		}
	}
	r.nextID++
	s := &Slide{ID: fmt.Sprintf("s%d", r.nextID), Elements: []*Element{}}
	// Background: the slide's own, or the layout's / master's.
	bg, bgClr, bgRels := t.c("cSld").c("bg"), clr, rels
	if bg == nil {
		bg, bgClr = layout.bg, layout.bgClrMap
		bgRels = nil // pictures in inherited backgrounds are looked up below
	}
	if bg != nil {
		s.Background = r.background(bg, bgClr, bgRels, part, cache)
	}
	if err := r.shapes(t.find("spTree"), s, clr, rels, layout, master, transform{1, 1, 0, 0}); err != nil {
		return nil, err
	}
	if nr, ok := relOfType(rels, "/notesSlide"); ok {
		if nt, err := r.pkg.tree(nr.Target); err == nil {
			for _, sp := range nt.find("spTree").cs("sp") {
				if typ, _, ok := phInfo(sp); ok && typ == "body" {
					var lines []string
					for _, p := range sp.c("txBody").cs("p") {
						lines = append(lines, textOf(p))
					}
					s.Notes = strings.TrimRight(strings.Join(lines, "\n"), "\n")
				}
			}
		}
	}
	return s, nil
}

func (r *reader) background(bg *el, clr map[string]string, rels map[string]rel, slidePart string, cache map[string]*base) *Background {
	if pr := bg.c("bgPr"); pr != nil {
		switch {
		case pr.c("solidFill") != nil:
			return &Background{Color: r.color(pr.c("solidFill"), clr, "")}
		case pr.c("blipFill") != nil:
			if rels == nil {
				r.flag("pictures in the slide master background")
				return nil
			}
			if id := r.picture(pr.c("blipFill").c("blip").rid("embed"), rels); id != "" {
				return &Background{Image: "media:" + id}
			}
		case pr.c("gradFill") != nil:
			r.flag("gradient backgrounds")
			if gs := pr.c("gradFill").find("gs"); gs != nil {
				return &Background{Color: r.color(gs, clr, "")}
			}
		case pr.c("pattFill") != nil:
			r.flag("patterned backgrounds")
		}
		return nil
	}
	if ref := bg.c("bgRef"); ref != nil {
		// Theme background styles: plain ones are a solid fill in the given colour.
		return &Background{Color: r.color(ref, clr, "")}
	}
	return nil
}

func (r *reader) picture(rid string, rels map[string]rel) string {
	rl, ok := rels[rid]
	if !ok || rl.Mode == "External" {
		if rid != "" {
			r.flag("linked pictures")
		}
		return ""
	}
	if id, ok := r.images[rl.Target]; ok {
		return id
	}
	data, err := r.pkg.read(rl.Target)
	if err != nil {
		return ""
	}
	img, err := collab.NormalizeImage(data)
	if err != nil {
		r.flag("pictures in formats the editor cannot show")
		return ""
	}
	if r.media == nil {
		return ""
	}
	id, err := r.media.Put(img.Mime, img.Data)
	if err != nil {
		return ""
	}
	r.images[rl.Target] = id
	return id
}

// transform maps child coordinates of groups to the slide.
type transform struct{ sx, sy, dx, dy float64 }

func (tf transform) apply(x, y, w, h float64) (float64, float64, float64, float64) {
	return x*tf.sx + tf.dx, y*tf.sy + tf.dy, w * tf.sx, h * tf.sy
}

type xfrmVals struct {
	x, y, w, h, rot float64
	ok              bool
	flipH, flipV    bool
}

func readXfrm(x *el) xfrmVals {
	if x == nil || x.c("off") == nil || x.c("ext") == nil {
		return xfrmVals{}
	}
	return xfrmVals{
		x: float64(atoi(x.c("off").a("x"))) / emuPx, y: float64(atoi(x.c("off").a("y"))) / emuPx,
		w: float64(atoi(x.c("ext").a("cx"))) / emuPx, h: float64(atoi(x.c("ext").a("cy"))) / emuPx,
		rot: float64(atoi(x.a("rot"))) / 60000, ok: true, flipH: x.a("flipH") == "1", flipV: x.a("flipV") == "1",
	}
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

func (r *reader) shapes(tree *el, s *Slide, clr map[string]string, rels map[string]rel, layout, master *base, tf transform) error {
	for _, k := range tree.Kids {
		r.nodes++
		if r.nodes > maxNodes || len(s.Elements) > maxElems {
			return errors.New("the presentation is too large")
		}
		switch k.Name.Local {
		case "sp":
			if e := r.shape(k, clr, rels, layout, master, tf); e != nil {
				s.Elements = append(s.Elements, e)
			}
		case "pic":
			if e := r.pic(k, rels, layout, master, tf); e != nil {
				s.Elements = append(s.Elements, e)
			}
		case "grpSp":
			gx := k.c("grpSpPr").c("xfrm")
			v := readXfrm(gx)
			if v.rot != 0 || v.flipH || v.flipV {
				r.flag("rotated or flipped groups")
			}
			chOff, chExt := gx.c("chOff"), gx.c("chExt")
			inner := tf
			if v.ok && chOff != nil && chExt != nil {
				cw, ch := float64(atoi(chExt.a("cx")))/emuPx, float64(atoi(chExt.a("cy")))/emuPx
				sx, sy := 1.0, 1.0
				if cw > 0 {
					sx = v.w / cw
				}
				if ch > 0 {
					sy = v.h / ch
				}
				cx, cy := float64(atoi(chOff.a("x")))/emuPx, float64(atoi(chOff.a("y")))/emuPx
				// child -> group: x' = v.x + (x - cx)*sx; then the outer transform.
				g := transform{sx, sy, v.x - cx*sx, v.y - cy*sy}
				inner = transform{tf.sx * g.sx, tf.sy * g.sy, tf.sx*g.dx + tf.dx, tf.sy*g.dy + tf.dy}
			}
			if err := r.shapes(k, s, clr, rels, layout, master, inner); err != nil {
				return err
			}
		case "graphicFrame":
			uri := k.find("graphicData").a("uri")
			switch {
			case strings.Contains(uri, "/table"):
				r.flag("tables")
			case strings.Contains(uri, "/chart"):
				r.flag("charts")
			case strings.Contains(uri, "/diagram"):
				r.flag("SmartArt")
			default:
				r.flag("embedded objects")
			}
		case "cxnSp":
			r.flag("lines and arrows")
		case "AlternateContent":
			r.flag("content from newer PowerPoint versions")
		case "contentPart":
			r.flag("ink drawings")
		}
	}
	return nil
}

func (r *reader) geometry(k *el, spPr *el, layout, master *base, tf transform) (xfrmVals, *el, *el) {
	v := readXfrm(spPr.c("xfrm"))
	var lph, mph *el
	if typ, idx, ok := phInfo(k); ok {
		lph = matchPh(layout.phs, typ, idx)
		mph = matchPh(master.phs, typ, idx)
		if !v.ok {
			for _, src := range []*el{lph, mph} {
				if src != nil {
					if v = readXfrm(src.c("spPr").c("xfrm")); v.ok {
						break
					}
				}
			}
		}
	}
	if v.ok {
		v.x, v.y, v.w, v.h = tf.apply(v.x, v.y, v.w, v.h)
	}
	if v.flipH || v.flipV {
		r.flag("flipped shapes or pictures")
	}
	return v, lph, mph
}

func (r *reader) newElement(typ string, v xfrmVals) *Element {
	r.nextID++
	rot := math.Mod(v.rot, 360)
	return &Element{ID: fmt.Sprintf("e%d", r.nextID), Type: typ, X: round2(v.x), Y: round2(v.y), W: round2(v.w), H: round2(v.h), Rot: round2(rot)}
}

func (r *reader) pic(k *el, rels map[string]rel, layout, master *base, tf transform) *Element {
	nv := k.c("nvPicPr").c("nvPr")
	if nv.c("videoFile") != nil || nv.c("audioFile") != nil || nv.find("media") != nil {
		r.flag("video or audio")
		return nil
	}
	v, _, _ := r.geometry(k, k.c("spPr"), layout, master, tf)
	if !v.ok {
		return nil
	}
	id := r.picture(k.c("blipFill").c("blip").rid("embed"), rels)
	if id == "" {
		return nil
	}
	if g := k.c("spPr").c("prstGeom"); g != nil && g.a("prst") != "rect" {
		r.flag("pictures with shaped outlines")
	}
	e := r.newElement("image", v)
	e.Src, e.Alt = "media:"+id, k.c("nvPicPr").c("cNvPr").a("descr")
	if sr := k.c("blipFill").c("srcRect"); sr != nil {
		pc := func(n string) float64 {
			f := float64(atoi(sr.a(n))) / 100000
			if f < 0 || f > 0.99 {
				return 0
			}
			return f
		}
		if c := (&Crop{pc("l"), pc("t"), pc("r"), pc("b")}); c.L+c.T+c.R+c.B > 0 {
			e.Crop = c
		}
	}
	return e
}

func (r *reader) shape(k *el, clr map[string]string, rels map[string]rel, layout, master *base, tf transform) *Element {
	spPr := k.c("spPr")
	if spPr.c("custGeom") != nil {
		r.flag("shapes other than rectangles")
		return nil
	}
	if g := spPr.c("prstGeom"); g != nil && g.a("prst") != "rect" {
		r.flag("shapes other than rectangles")
		return nil
	}
	typ, _, isPh := phInfo(k)
	if isPh && (typ == "sldNum" || typ == "dt" || typ == "ftr") {
		if strings.TrimSpace(textOf(k.c("txBody"))) != "" {
			r.flag("slide numbers, dates or footers")
		}
		return nil
	}
	v, lph, mph := r.geometry(k, spPr, layout, master, tf)
	if !v.ok {
		return nil
	}
	e := r.newElement("text", v)
	style := k.c("style")
	switch {
	case spPr.c("solidFill") != nil:
		e.Fill = r.color(spPr.c("solidFill"), clr, "")
	case spPr.c("gradFill") != nil:
		r.flag("gradient fills")
	case spPr.c("blipFill") != nil:
		r.flag("shapes filled with pictures")
	case spPr.c("pattFill") != nil:
		r.flag("patterned fills")
	case spPr.c("noFill") == nil && style != nil && atoi(style.c("fillRef").a("idx")) > 0:
		e.Fill = r.color(style.c("fillRef"), clr, "")
	}
	if ln := spPr.c("ln"); ln != nil && ln.c("noFill") == nil {
		if f := ln.c("solidFill"); f != nil {
			e.Line = r.color(f, clr, "")
		} else if style != nil && atoi(style.c("lnRef").a("idx")) > 0 {
			e.Line = r.color(style.c("lnRef"), clr, "")
		}
		if w := atoi(ln.a("w")); w > 0 {
			e.LineWidth = round2(float64(w) / emuPx)
		}
		if ln.c("prstDash") != nil && ln.c("prstDash").a("val") != "solid" {
			r.flag("dashed outlines")
		}
	} else if ln == nil && style != nil && atoi(style.c("lnRef").a("idx")) > 0 && !k.c("nvSpPr").c("cNvSpPr").has("txBox") {
		e.Line = r.color(style.c("lnRef"), clr, "")
		e.LineWidth = 1
	}
	// Text: the inheritance chain for this shape.
	var ls listStyle
	switch {
	case !isPh:
		ls = r.defText.over(master.other) // text boxes
	case typ == "title" || typ == "ctrTitle":
		ls = master.title
	case typ == "body" || typ == "subTitle" || typ == "obj":
		ls = master.body
	default:
		ls = master.other
	}
	anchor := ""
	for _, src := range []*el{mph, lph} {
		if src != nil {
			ls = ls.over(readList(src.c("txBody").c("lstStyle")))
			if a := src.c("txBody").c("bodyPr").a("anchor"); a != "" {
				anchor = a
			}
		}
	}
	body := k.c("txBody")
	ls = ls.over(readList(body.c("lstStyle")))
	if a := body.c("bodyPr").a("anchor"); a != "" {
		anchor = a
	}
	e.VAlign = map[string]string{"ctr": "middle", "b": "bottom"}[anchor]
	scale := 1.0
	if af := body.c("bodyPr").c("normAutofit"); af != nil && af.a("fontScale") != "" {
		scale = float64(atoi(af.a("fontScale"))) / 100000
	}
	e.Text = r.text(body, ls, clr, rels, scale)
	if !isPh && e.Fill == "" && e.Line == "" && emptyText(e.Text) {
		return nil
	}
	return e
}

func emptyText(doc *Node) bool {
	for _, p := range doc.Content {
		if len(p.Content) > 0 {
			return false
		}
	}
	return true
}

func (r *reader) font(f string) string {
	switch {
	case strings.HasPrefix(f, "+mj"):
		return r.theme.major
	case strings.HasPrefix(f, "+mn"):
		return r.theme.minor
	}
	return f
}

func (r *reader) text(body *el, ls listStyle, clr map[string]string, rels map[string]rel, scale float64) *Node {
	doc := &Node{Type: "doc"}
	for _, p := range body.cs("p") {
		ppr := p.c("pPr")
		lvl := int(atoi(ppr.a("lvl")))
		if lvl < 0 || lvl > 8 {
			lvl = 0
		}
		st := ls[lvl].over(readLvl(ppr))
		attrs := map[string]any{"align": nil, "level": float64(lvl), "list": nil}
		switch st.algn {
		case "ctr":
			attrs["align"] = "center"
		case "r":
			attrs["align"] = "right"
		case "just", "dist":
			attrs["align"] = "justify"
		}
		switch st.bullet {
		case "bullet":
			attrs["list"] = "bullet"
		case "number":
			attrs["list"] = "number"
		}
		para := &Node{Type: "paragraph", Attrs: attrs}
		for _, k := range p.Kids {
			switch k.Name.Local {
			case "r", "fld":
				if k.Name.Local == "fld" {
					r.flag("fields (e.g. slide numbers)")
				}
				rs := st
				readRPr(k.c("rPr"), &rs)
				text := k.c("t").Text
				if text == "" {
					continue
				}
				para.Content = appendText(para.Content, text, r.marks(rs, k.c("rPr"), clr, rels, scale))
			case "br":
				para.Content = append(para.Content, &Node{Type: "hard_break"})
			}
		}
		doc.Content = append(doc.Content, para)
	}
	if len(doc.Content) == 0 {
		doc.Content = []*Node{{Type: "paragraph", Attrs: map[string]any{"align": nil, "level": 0.0, "list": nil}}}
	}
	return doc
}

func (r *reader) marks(s lvlStyle, rpr *el, clr map[string]string, rels map[string]rel, scale float64) []*Mark {
	var ms []*Mark
	if s.b != nil && *s.b {
		ms = append(ms, &Mark{Type: "strong"})
	}
	if s.i != nil && *s.i {
		ms = append(ms, &Mark{Type: "em"})
	}
	if s.u != nil && *s.u {
		ms = append(ms, &Mark{Type: "underline"})
	}
	if s.st != nil && *s.st {
		ms = append(ms, &Mark{Type: "strike"})
	}
	if c := r.color(s.color, clr, ""); c != "" && c != "#000000" {
		ms = append(ms, &Mark{Type: "color", Attrs: map[string]any{"color": c}})
	}
	size := s.size
	if size == 0 {
		size = 18
	}
	size = math.Round(size*scale*2) / 2
	ms = append(ms, &Mark{Type: "font_size", Attrs: map[string]any{"size": size}})
	if f := r.font(s.font); f != "" && !strings.EqualFold(f, r.theme.minor) {
		ms = append(ms, &Mark{Type: "font", Attrs: map[string]any{"family": f}})
	}
	if h := rpr.c("hlinkClick"); h != nil {
		if rl, ok := rels[h.rid("id")]; ok && rl.Mode == "External" {
			ms = append(ms, &Mark{Type: "link", Attrs: map[string]any{"href": rl.Target}})
		}
	}
	return ms
}

func sameMarks(a, b []*Mark) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || fmt.Sprint(a[i].Attrs) != fmt.Sprint(b[i].Attrs) {
			return false
		}
	}
	return true
}

func appendText(content []*Node, text string, marks []*Mark) []*Node {
	if n := len(content); n > 0 && content[n-1].Type == "text" && sameMarks(content[n-1].Marks, marks) {
		content[n-1].Text += text
		return content
	}
	return append(content, &Node{Type: "text", Text: text, Marks: marks})
}
