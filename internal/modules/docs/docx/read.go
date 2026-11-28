package docx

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
	maxPart = 128 << 20
	nsRel   = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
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
				return nil, errors.New("the document is too large")
			}
			e := &el{Name: t.Name, Attr: t.Attr}
			top := stack[len(stack)-1]
			top.Kids = append(top.Kids, e)
			stack = append(stack, e)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			top := stack[len(stack)-1]
			if top.Name.Local == "t" || top.Name.Local == "instrText" || top.Name.Local == "delText" {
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

// find returns the first descendant with the name.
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

// on reads a boolean property like <w:b/> or <w:b w:val="0"/>.
func on(e *el) bool {
	if e == nil {
		return false
	}
	v := e.a("val")
	return v != "0" && v != "false" && v != "none"
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// --- styles ---

type runStyle struct {
	b, i, u, s, sup, sub *bool
	color, hl, font      string
	size                 float64
}

func bp(v bool) *bool { return &v }

func readRunProps(rpr *el, rs *runStyle) {
	if rpr == nil {
		return
	}
	if e := rpr.c("b"); e != nil {
		rs.b = bp(on(e))
	}
	if e := rpr.c("i"); e != nil {
		rs.i = bp(on(e))
	}
	if e := rpr.c("u"); e != nil {
		rs.u = bp(on(e))
	}
	if e := rpr.c("strike"); e != nil {
		rs.s = bp(on(e))
	}
	if e := rpr.c("dstrike"); e != nil && on(e) {
		rs.s = bp(true)
	}
	if e := rpr.c("vertAlign"); e != nil {
		v := e.a("val")
		rs.sup, rs.sub = bp(v == "superscript"), bp(v == "subscript")
	}
	if e := rpr.c("color"); e != nil {
		if v := e.a("val"); v != "" && v != "auto" {
			rs.color = v
		}
	}
	if e := rpr.c("highlight"); e != nil {
		rs.hl = highlightColors[e.a("val")]
	}
	if e := rpr.c("shd"); e != nil {
		if f := e.a("fill"); color6(f) != "" && !strings.EqualFold(f, "FFFFFF") {
			rs.hl = f
		}
	}
	if e := rpr.c("sz"); e != nil {
		if n, err := strconv.ParseFloat(e.a("val"), 64); err == nil && n > 0 {
			rs.size = n / 2
		}
	}
	if e := rpr.c("rFonts"); e != nil {
		if f := e.a("ascii"); f != "" {
			rs.font = f
		} else if f := e.a("hAnsi"); f != "" {
			rs.font = f
		}
	}
}

// merge applies over on top of rs.
func (rs runStyle) merge(over runStyle) runStyle {
	for _, p := range []struct{ dst, src **bool }{{&rs.b, &over.b}, {&rs.i, &over.i}, {&rs.u, &over.u}, {&rs.s, &over.s}, {&rs.sup, &over.sup}, {&rs.sub, &over.sub}} {
		if *p.src != nil {
			*p.dst = *p.src
		}
	}
	if over.color != "" {
		rs.color = over.color
	}
	if over.hl != "" {
		rs.hl = over.hl
	}
	if over.size != 0 {
		rs.size = over.size
	}
	if over.font != "" {
		rs.font = over.font
	}
	return rs
}

var highlightColors = map[string]string{
	"yellow": "FFFF00", "green": "00FF00", "cyan": "00FFFF", "magenta": "FF00FF", "blue": "0000FF", "red": "FF0000",
	"darkBlue": "000080", "darkCyan": "008080", "darkGreen": "008000", "darkMagenta": "800080", "darkRed": "800000",
	"darkYellow": "808000", "darkGray": "808080", "lightGray": "C0C0C0", "black": "000000",
}

type style struct {
	id, name, basedOn, typ string
	run                    runStyle
	numID, ilvl            int
	hasNum                 bool
	outline                int // -1 = none
}

type styleSheet struct {
	byID        map[string]*style
	defaultFont string
	defaultSize float64
	defaultPara string
}

func parseStyles(data []byte, themeFont string) *styleSheet {
	ss := &styleSheet{byID: map[string]*style{}, defaultFont: "Calibri", defaultSize: 11}
	root, err := parseTree(data)
	if err != nil {
		return ss
	}
	if dd := root.c("docDefaults"); dd != nil {
		var rs runStyle
		readRunProps(dd.c("rPrDefault").c("rPr"), &rs)
		if rs.font != "" {
			ss.defaultFont = rs.font
		} else if themeFont != "" {
			ss.defaultFont = themeFont
		}
		if rs.size > 0 {
			ss.defaultSize = rs.size
		}
	}
	for _, s := range root.cs("style") {
		st := &style{id: s.a("styleId"), typ: s.a("type"), name: strings.ToLower(s.c("name").a("val")), basedOn: s.c("basedOn").a("val"), outline: -1}
		readRunProps(s.c("rPr"), &st.run)
		if ppr := s.c("pPr"); ppr != nil {
			if np := ppr.c("numPr"); np != nil {
				st.hasNum = true
				st.numID = atoi(np.c("numId").a("val"))
				st.ilvl = atoi(np.c("ilvl").a("val"))
			}
			if o := ppr.c("outlineLvl"); o != nil {
				st.outline = atoi(o.a("val"))
			}
		}
		ss.byID[st.id] = st
		if s.a("default") == "1" && st.typ == "paragraph" {
			ss.defaultPara = st.id
			if st.run.font != "" {
				ss.defaultFont = st.run.font
			}
			if st.run.size > 0 {
				ss.defaultSize = st.run.size
			}
		}
	}
	return ss
}

// chain returns a style and its ancestors, nearest first.
func (ss *styleSheet) chain(id string) []*style {
	var out []*style
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		seen[id] = true
		st := ss.byID[id]
		if st == nil {
			break
		}
		out = append(out, st)
		id = st.basedOn
	}
	return out
}

func (ss *styleSheet) runStyleOf(id string) runStyle {
	var rs runStyle
	ch := ss.chain(id)
	for i := len(ch) - 1; i >= 0; i-- {
		rs = rs.merge(ch[i].run)
	}
	return rs
}

// paraKind classifies a paragraph style: heading level, quote, code.
func (ss *styleSheet) paraKind(id string) (heading int, quote, code bool, num *style) {
	for _, st := range ss.chain(id) {
		n := st.name
		switch {
		case heading == 0 && strings.HasPrefix(n, "heading ") && len(n) == 9 && n[8] >= '1' && n[8] <= '9':
			heading = int(n[8] - '0')
		case heading == 0 && n == "title":
			heading = 1
		case heading == 0 && n == "subtitle":
			heading = 2
		case heading == 0 && st.outline >= 0 && st.outline < 6:
			heading = st.outline + 1
		}
		if strings.Contains(n, "quote") {
			quote = true
		}
		if n == "code" || strings.Contains(n, "source code") || n == "html preformatted" || n == "macro text" || n == "plain text" {
			code = true
		}
		if num == nil && st.hasNum {
			num = st
		}
	}
	if heading > 6 {
		heading = 6
	}
	return
}

// --- numbering ---

type numLevel struct {
	ordered bool
	start   int
}

type numbering struct {
	abstract map[string]map[int]numLevel // abstract id -> level -> def
	nums     map[int]string              // numId -> abstract id
	starts   map[int]map[int]int         // numId -> level -> start override
}

func parseNumbering(data []byte) *numbering {
	nb := &numbering{abstract: map[string]map[int]numLevel{}, nums: map[int]string{}, starts: map[int]map[int]int{}}
	root, err := parseTree(data)
	if err != nil {
		return nb
	}
	for _, a := range root.cs("abstractNum") {
		lv := map[int]numLevel{}
		for _, l := range a.cs("lvl") {
			f := l.c("numFmt").a("val")
			start := 1
			if s := l.c("start"); s != nil {
				start = atoi(s.a("val"))
			}
			lv[atoi(l.a("ilvl"))] = numLevel{ordered: f != "bullet" && f != "none" && f != "", start: start}
		}
		nb.abstract[a.a("abstractNumId")] = lv
	}
	for _, n := range root.cs("num") {
		id := atoi(n.a("numId"))
		nb.nums[id] = n.c("abstractNumId").a("val")
		for _, o := range n.cs("lvlOverride") {
			if so := o.c("startOverride"); so != nil {
				if nb.starts[id] == nil {
					nb.starts[id] = map[int]int{}
				}
				nb.starts[id][atoi(o.a("ilvl"))] = atoi(so.a("val"))
			}
		}
	}
	return nb
}

func (nb *numbering) level(numID, ilvl int) numLevel {
	lv := nb.abstract[nb.nums[numID]][ilvl]
	if lv.start == 0 {
		lv.start = 1
	}
	if s, ok := nb.starts[numID][ilvl]; ok {
		lv.start = s
	}
	return lv
}

// --- reading ---

type reader struct {
	files    map[string]*zip.File
	rels     map[string]rel
	styles   *styleSheet
	num      *numbering
	media    Media
	unsup    map[string]bool
	images   map[string]string // part -> media id
	nodes    int
	page     Page
	listSeen map[[2]int]int // (numId, ilvl) -> items so far (continued numbering)
}

type rel struct{ Type, Target, Mode string }

func (r *reader) read(name string) ([]byte, error) {
	f := r.files[strings.TrimPrefix(name, "/")]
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

func parseRels(data []byte) map[string]rel {
	out := map[string]rel{}
	root, err := parseTree(data)
	if err != nil {
		return out
	}
	for _, r := range root.cs("Relationship") {
		out[r.a("Id")] = rel{Type: r.a("Type"), Target: r.a("Target"), Mode: r.a("TargetMode")}
	}
	return out
}

func (r *reader) flag(f string) { r.unsup[f] = true }

// Decode reads a .docx file. Pictures go into media.
func Decode(data []byte, media Media) (*Document, Unsupported, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, errors.New("this is not a .docx file")
	}
	r := &reader{files: map[string]*zip.File{}, media: media, unsup: map[string]bool{}, images: map[string]string{}, listSeen: map[[2]int]int{}}
	for _, f := range z.File {
		r.files[strings.TrimPrefix(f.Name, "/")] = f
	}
	docPath := "word/document.xml"
	if b, err := r.read("_rels/.rels"); err == nil {
		for _, rl := range parseRels(b) {
			if strings.HasSuffix(rl.Type, "/officeDocument") {
				docPath = strings.TrimPrefix(rl.Target, "/")
			}
		}
	}
	docXML, err := r.read(docPath)
	if err != nil {
		return nil, nil, errors.New("this is not a .docx file")
	}
	dir := path.Dir(docPath)
	r.rels = map[string]rel{}
	if b, err := r.read(path.Join(dir, "_rels", path.Base(docPath)+".rels")); err == nil {
		for id, rl := range parseRels(b) {
			if rl.Mode != "External" && !strings.HasPrefix(rl.Target, "/") {
				rl.Target = path.Clean(path.Join(dir, rl.Target))
			}
			rl.Target = strings.TrimPrefix(rl.Target, "/")
			r.rels[id] = rl
		}
	}
	themeFont := ""
	for _, rl := range r.rels {
		if strings.HasSuffix(rl.Type, "/theme") {
			if b, err := r.read(rl.Target); err == nil {
				if t, err := parseTree(b); err == nil {
					themeFont = t.find("minorFont").c("latin").a("typeface")
				}
			}
		}
	}
	r.styles = &styleSheet{byID: map[string]*style{}, defaultFont: "Calibri", defaultSize: 11}
	r.num = &numbering{abstract: map[string]map[int]numLevel{}, nums: map[int]string{}, starts: map[int]map[int]int{}}
	for _, rl := range r.rels {
		switch {
		case strings.HasSuffix(rl.Type, "/styles"):
			if b, err := r.read(rl.Target); err == nil {
				r.styles = parseStyles(b, themeFont)
			}
		case strings.HasSuffix(rl.Type, "/numbering"):
			if b, err := r.read(rl.Target); err == nil {
				r.num = parseNumbering(b)
			}
		case strings.HasSuffix(rl.Type, "/comments"):
			// reported when the body references a comment
		}
	}
	root, err := parseTree(docXML)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the document: %w", err)
	}
	body := root.c("body")
	r.page = DefaultPage()
	r.page.Font, r.page.FontSize = r.styles.defaultFont, r.styles.defaultSize
	if sp := body.c("sectPr"); sp != nil {
		r.section(sp)
	}
	blocks, err := r.blocks(body.Kids)
	if err != nil {
		return nil, nil, err
	}
	if len(blocks) == 0 {
		blocks = []*Node{{Type: "paragraph"}}
	}
	var list Unsupported
	for f := range r.unsup {
		list = append(list, f)
	}
	sort.Strings(list)
	return &Document{Doc: &Node{Type: "doc", Content: blocks}, Page: r.page}, list, nil
}

func (r *reader) section(sp *el) {
	if pg := sp.c("pgSz"); pg != nil {
		if w, h := atoi(pg.a("w")), atoi(pg.a("h")); w > 2000 && h > 2000 && w < 50000 && h < 50000 {
			r.page.Width, r.page.Height = w, h
		}
	}
	if m := sp.c("pgMar"); m != nil {
		r.page.Margins = [4]int{abs(atoi(m.a("top"))), atoi(m.a("right")), abs(atoi(m.a("bottom"))), atoi(m.a("left"))}
	}
	if c := sp.c("cols"); c != nil && atoi(c.a("num")) > 1 {
		r.flag("columns")
	}
	for _, k := range sp.Kids {
		if k.Name.Local == "headerReference" || k.Name.Local == "footerReference" {
			if rl, ok := r.rels[k.rid("id")]; ok {
				if b, err := r.read(rl.Target); err == nil {
					if t, err := parseTree(b); err == nil && hasText(t) {
						r.flag("headers and footers")
					}
				}
			}
		}
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func hasText(e *el) bool {
	if strings.TrimSpace(e.Text) != "" || e.Name.Local == "drawing" || e.Name.Local == "fldSimple" || e.Name.Local == "fldChar" {
		return true
	}
	for _, k := range e.Kids {
		if hasText(k) {
			return true
		}
	}
	return false
}

// open lists while reading consecutive list paragraphs.
type openList struct {
	node    *Node
	numID   int
	ilvl    int
	ordered bool
}

func (r *reader) blocks(kids []*el) ([]*Node, error) {
	var out []*Node
	var lists []*openList
	var quote, code *Node
	closeAll := func() {
		lists = nil
		quote, code = nil, nil
	}
	for _, k := range kids {
		r.nodes++
		if r.nodes > maxNodes {
			return nil, errors.New("the document is too large")
		}
		switch k.Name.Local {
		case "p":
			pr := r.paragraph(k)
			if pr.numID != 0 {
				quote, code = nil, nil
				r.addListItem(&out, &lists, pr)
				continue
			}
			lists = nil
			for i, b := range pr.blocks {
				isPara := b.Type == "paragraph" && i == 0
				switch {
				case pr.code && isPara:
					quote = nil
					text := plain(b)
					if code == nil {
						code = &Node{Type: "code_block"}
						if text != "" {
							code.Content = []*Node{{Type: "text", Text: text}}
						}
						out = append(out, code)
					} else {
						if len(code.Content) == 0 {
							code.Content = []*Node{{Type: "text", Text: "\n" + text}}
						} else {
							code.Content[0].Text += "\n" + text
						}
					}
				case pr.quote && isPara:
					code = nil
					if quote == nil {
						quote = &Node{Type: "blockquote"}
						out = append(out, quote)
					}
					quote.Content = append(quote.Content, b)
				default:
					quote, code = nil, nil
					out = append(out, b)
				}
			}
		case "tbl":
			closeAll()
			t, err := r.table(k)
			if err != nil {
				return nil, err
			}
			if t != nil {
				out = append(out, t)
			}
		case "sdt":
			r.flag("content controls (e.g. a table of contents)")
			inner, err := r.blocks(k.c("sdtContent").Kids)
			if err != nil {
				return nil, err
			}
			closeAll()
			out = append(out, inner...)
		case "customXml", "smartTag":
			inner, err := r.blocks(k.Kids)
			if err != nil {
				return nil, err
			}
			out = append(out, inner...)
		case "sectPr", "bookmarkStart", "bookmarkEnd", "proofErr":
		case "altChunk":
			r.flag("embedded documents")
		case "ins", "del", "moveFrom", "moveTo":
			r.flag("tracked changes")
		case "oMathPara", "oMath":
			r.flag("equations")
		}
	}
	return out, nil
}

// plain is the text of a paragraph with hard breaks as new lines.
func plain(p *Node) string {
	var b strings.Builder
	for _, c := range p.Content {
		switch c.Type {
		case "text":
			b.WriteString(c.Text)
		case "hard_break":
			b.WriteString("\n")
		}
	}
	return b.String()
}

func (r *reader) addListItem(out *[]*Node, lists *[]*openList, pr paraResult) {
	lv := r.num.level(pr.numID, pr.ilvl)
	for len(*lists) > 0 && (*lists)[len(*lists)-1].ilvl > pr.ilvl {
		*lists = (*lists)[:len(*lists)-1]
	}
	var target *openList
	if n := len(*lists); n > 0 {
		top := (*lists)[n-1]
		if top.ilvl == pr.ilvl && top.ordered == lv.ordered && top.numID == pr.numID {
			target = top
		} else if top.ilvl == pr.ilvl {
			*lists = (*lists)[:n-1]
		}
	}
	key := [2]int{pr.numID, pr.ilvl}
	if target == nil {
		typ := "bullet_list"
		attrs := map[string]any{}
		if lv.ordered {
			typ = "ordered_list"
			attrs["order"] = float64(lv.start + r.listSeen[key])
		}
		node := &Node{Type: typ, Attrs: attrs}
		if n := len(*lists); n > 0 {
			parent := (*lists)[n-1].node
			last := parent.Content[len(parent.Content)-1]
			last.Content = append(last.Content, node)
		} else {
			*out = append(*out, node)
		}
		target = &openList{node: node, numID: pr.numID, ilvl: pr.ilvl, ordered: lv.ordered}
		*lists = append(*lists, target)
	}
	// Deeper levels restart when a higher level continues.
	for k := range r.listSeen {
		if k[0] == pr.numID && k[1] > pr.ilvl {
			delete(r.listSeen, k)
		}
	}
	r.listSeen[key]++
	item := &Node{Type: "list_item", Content: pr.blocks}
	if len(item.Content) == 0 || item.Content[0].Type != "paragraph" {
		item.Content = append([]*Node{{Type: "paragraph"}}, item.Content...)
	}
	target.node.Content = append(target.node.Content, item)
}

type paraResult struct {
	blocks      []*Node // usually one paragraph; page breaks split it
	numID, ilvl int
	quote, code bool
}

func (r *reader) paragraph(p *el) paraResult {
	ppr := p.c("pPr")
	styleID := ppr.c("pStyle").a("val")
	if styleID == "" {
		styleID = r.styles.defaultPara
	}
	heading, quote, code, numStyle := r.styles.paraKind(styleID)
	res := paraResult{quote: quote, code: code}
	if numStyle != nil {
		res.numID, res.ilvl = numStyle.numID, numStyle.ilvl
	}
	if np := ppr.c("numPr"); np != nil {
		if id := np.c("numId"); id != nil {
			res.numID = atoi(id.a("val"))
		}
		if l := np.c("ilvl"); l != nil {
			res.ilvl = atoi(l.a("val"))
		}
	}
	if res.numID != 0 && r.num.nums[res.numID] == "" {
		res.numID = 0 // numbering removed ("numId 0" or a missing definition)
	}
	if res.ilvl < 0 || res.ilvl > 8 {
		res.ilvl = 0
	}
	if o := ppr.c("outlineLvl"); o != nil && heading == 0 {
		if l := atoi(o.a("val")); l >= 0 && l < 6 {
			heading = l + 1
		}
	}
	if ppr.c("sectPr") != nil {
		r.flag("several sections")
	}
	attrs := map[string]any{}
	switch ppr.c("jc").a("val") {
	case "center":
		attrs["align"] = "center"
	case "right", "end":
		attrs["align"] = "right"
	case "both", "distribute":
		attrs["align"] = "justify"
	}
	newBlock := func() *Node {
		if heading > 0 && res.numID == 0 {
			a := map[string]any{"level": float64(heading)}
			if v, ok := attrs["align"]; ok {
				a["align"] = v
			}
			return &Node{Type: "heading", Attrs: a}
		}
		a := map[string]any{}
		for k, v := range attrs {
			a[k] = v
		}
		if len(a) == 0 {
			a = nil
		}
		return &Node{Type: "paragraph", Attrs: a}
	}
	cur := newBlock()
	res.blocks = []*Node{cur}
	pageBreak := func() {
		res.blocks = append(res.blocks, &Node{Type: "page_break"})
		cur = newBlock()
		res.blocks = append(res.blocks, cur)
	}
	r.inline(p.Kids, &cur, pageBreak, "", &fieldState{})
	// An empty paragraph with only a bottom border is a horizontal line.
	if len(res.blocks) == 1 && len(cur.Content) == 0 && ppr.c("pBdr").c("bottom") != nil && res.numID == 0 {
		res.blocks[0] = &Node{Type: "horizontal_rule"}
		return res
	}
	// Drop a trailing empty paragraph that only held a page break.
	if n := len(res.blocks); n > 2 && len(res.blocks[n-1].Content) == 0 && res.blocks[n-2].Type == "page_break" {
		res.blocks = res.blocks[:n-1]
	}
	if n := len(res.blocks); n > 1 && res.blocks[0].Type != "page_break" && len(res.blocks[0].Content) == 0 && res.blocks[1].Type == "page_break" {
		res.blocks = res.blocks[1:]
	}
	return res
}

type fieldState struct {
	depth   int
	inInstr []bool // per open field: still in the instruction part
}

func (f *fieldState) hidden() bool {
	for _, in := range f.inInstr {
		if in {
			return true
		}
	}
	return false
}

func (r *reader) inline(kids []*el, cur **Node, pageBreak func(), link string, fs *fieldState) {
	for _, k := range kids {
		switch k.Name.Local {
		case "r":
			r.run(k, cur, pageBreak, link, fs)
		case "hyperlink":
			href := ""
			if rl, ok := r.rels[k.rid("id")]; ok && rl.Mode == "External" {
				href = rl.Target
			}
			r.inline(k.Kids, cur, pageBreak, href, fs)
		case "fldSimple":
			r.flag("fields (e.g. page numbers or references)")
			r.inline(k.Kids, cur, pageBreak, link, fs)
		case "smartTag", "customXml", "dir", "bdo":
			r.inline(k.Kids, cur, pageBreak, link, fs)
		case "sdt":
			r.flag("content controls (e.g. a table of contents)")
			r.inline(k.c("sdtContent").Kids, cur, pageBreak, link, fs)
		case "ins", "del", "moveFrom", "moveTo":
			r.flag("tracked changes")
			if k.Name.Local == "ins" || k.Name.Local == "moveTo" {
				r.inline(k.Kids, cur, pageBreak, link, fs)
			}
		case "commentRangeStart", "commentRangeEnd":
			r.flag("comments")
		case "oMath", "oMathPara":
			r.flag("equations")
		}
	}
}

func (r *reader) marks(rpr *el, link string) []*Mark {
	rs := r.styles.runStyleOf(rpr.c("rStyle").a("val"))
	var direct runStyle
	readRunProps(rpr, &direct)
	rs = rs.merge(direct)
	var ms []*Mark
	if rs.b != nil && *rs.b {
		ms = append(ms, &Mark{Type: "strong"})
	}
	if rs.i != nil && *rs.i {
		ms = append(ms, &Mark{Type: "em"})
	}
	if rs.u != nil && *rs.u && link == "" {
		ms = append(ms, &Mark{Type: "underline"})
	}
	if rs.s != nil && *rs.s {
		ms = append(ms, &Mark{Type: "strike"})
	}
	if rs.sup != nil && *rs.sup {
		ms = append(ms, &Mark{Type: "sup"})
	} else if rs.sub != nil && *rs.sub {
		ms = append(ms, &Mark{Type: "sub"})
	}
	if c := color6(rs.color); c != "" && c != "000000" && !(link != "" && c == "0563C1") {
		ms = append(ms, &Mark{Type: "color", Attrs: map[string]any{"color": "#" + strings.ToLower(c)}})
	}
	monospace := strings.EqualFold(rs.font, "Consolas") || strings.EqualFold(rs.font, "Courier New")
	if c := color6(rs.hl); c != "" && !(monospace && c == "F2F2F2") {
		ms = append(ms, &Mark{Type: "highlight", Attrs: map[string]any{"color": "#" + strings.ToLower(c)}})
	}
	if rs.size > 0 && math.Abs(rs.size-r.styles.defaultSize) > 0.01 {
		ms = append(ms, &Mark{Type: "font_size", Attrs: map[string]any{"size": rs.size}})
	}
	if rs.font != "" && !strings.EqualFold(rs.font, r.styles.defaultFont) && !strings.HasPrefix(rs.font, "+") {
		if monospace {
			ms = append(ms, &Mark{Type: "code"})
		} else {
			ms = append(ms, &Mark{Type: "font", Attrs: map[string]any{"family": rs.font}})
		}
	}
	if link != "" {
		ms = append(ms, &Mark{Type: "link", Attrs: map[string]any{"href": link, "title": nil}})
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

func appendText(cur *Node, text string, marks []*Mark) {
	if text == "" {
		return
	}
	if n := len(cur.Content); n > 0 {
		last := cur.Content[n-1]
		if last.Type == "text" && sameMarks(last.Marks, marks) {
			last.Text += text
			return
		}
	}
	cur.Content = append(cur.Content, &Node{Type: "text", Text: text, Marks: marks})
}

func (r *reader) run(run *el, cur **Node, pageBreak func(), link string, fs *fieldState) {
	marks := r.marks(run.c("rPr"), link)
	for _, k := range run.Kids {
		switch k.Name.Local {
		case "fldChar":
			switch k.a("fldCharType") {
			case "begin":
				r.flag("fields (e.g. page numbers or references)")
				fs.inInstr = append(fs.inInstr, true)
			case "separate":
				if n := len(fs.inInstr); n > 0 {
					fs.inInstr[n-1] = false
				}
			case "end":
				if n := len(fs.inInstr); n > 0 {
					fs.inInstr = fs.inInstr[:n-1]
				}
			}
			continue
		}
		if fs.hidden() {
			continue
		}
		switch k.Name.Local {
		case "t":
			appendText(*cur, k.Text, marks)
		case "tab", "ptab":
			appendText(*cur, "\t", marks)
		case "noBreakHyphen":
			appendText(*cur, "‑", marks)
		case "br", "cr":
			if k.a("type") == "page" {
				pageBreak()
			} else if k.a("type") != "column" {
				(*cur).Content = append((*cur).Content, &Node{Type: "hard_break"})
			}
		case "drawing":
			if img := r.drawing(k); img != nil {
				if link != "" {
					img.Marks = []*Mark{{Type: "link", Attrs: map[string]any{"href": link, "title": nil}}}
				}
				(*cur).Content = append((*cur).Content, img)
			}
		case "pict":
			r.flag("old-style pictures or shapes")
		case "object":
			r.flag("embedded objects")
		case "footnoteReference", "endnoteReference":
			r.flag("footnotes")
		case "commentReference":
			r.flag("comments")
		case "AlternateContent":
			r.flag("text boxes or shapes")
		case "delText":
			r.flag("tracked changes")
		}
	}
}

func (r *reader) drawing(d *el) *Node {
	container := d.c("inline")
	if container == nil {
		container = d.c("anchor")
		if container == nil {
			return nil
		}
		r.flag("floating pictures or shapes")
	}
	gd := container.find("graphicData")
	uri := gd.a("uri")
	switch {
	case strings.Contains(uri, "/chart"):
		r.flag("charts")
		return nil
	case strings.Contains(uri, "/diagram"):
		r.flag("SmartArt")
		return nil
	case strings.Contains(uri, "wordprocessingShape") || strings.Contains(uri, "wordprocessingGroup") || strings.Contains(uri, "wordprocessingCanvas"):
		r.flag("text boxes or shapes")
		return nil
	case !strings.Contains(uri, "/picture"):
		r.flag("embedded objects")
		return nil
	}
	blip := gd.find("blip")
	rl, ok := r.rels[blip.rid("embed")]
	if !ok {
		if blip.rid("link") != "" {
			r.flag("linked pictures")
		}
		return nil
	}
	id, ok := r.images[rl.Target]
	if !ok {
		data, err := r.read(rl.Target)
		if err != nil {
			return nil
		}
		img, err := collab.NormalizeImage(data)
		if err != nil {
			r.flag("pictures in formats the editor cannot show")
			return nil
		}
		if r.media == nil {
			return nil
		}
		id, err = r.media.Put(img.Mime, img.Data)
		if err != nil {
			return nil
		}
		r.images[rl.Target] = id
	}
	attrs := map[string]any{"src": "media:" + id, "alt": container.c("docPr").a("descr"), "title": nil}
	if ext := container.c("extent"); ext != nil {
		if cx, cy := atoi(ext.a("cx")), atoi(ext.a("cy")); cx > 0 && cy > 0 {
			attrs["width"] = math.Round(float64(cx) / emuPx)
			attrs["height"] = math.Round(float64(cy) / emuPx)
		}
	}
	if sr := gd.find("srcRect"); sr != nil {
		get := func(k string) float64 {
			v := float64(atoi(sr.a(k))) / 100000
			if v < 0 || v > 0.99 {
				return 0
			}
			return v
		}
		if l, t, rr, b := get("l"), get("t"), get("r"), get("b"); l+t+rr+b > 0 {
			attrs["crop"] = map[string]any{"l": l, "t": t, "r": rr, "b": b}
		}
	}
	return &Node{Type: "image", Attrs: attrs}
}

func (r *reader) table(t *el) (*Node, error) {
	var gridPx []float64
	for _, g := range t.c("tblGrid").cs("gridCol") {
		gridPx = append(gridPx, math.Round(float64(atoi(g.a("w")))/15))
	}
	table := &Node{Type: "table"}
	open := map[int]*Node{} // grid column -> cell that may continue downwards
	for _, tr := range t.cs("tr") {
		header := tr.c("trPr").c("tblHeader") != nil && on(tr.c("trPr").c("tblHeader"))
		row := &Node{Type: "table_row"}
		col := 0
		if gb := tr.c("trPr").c("gridBefore"); gb != nil {
			col = atoi(gb.a("val"))
		}
		for _, tc := range tr.cs("tc") {
			pr := tc.c("tcPr")
			span := 1
			if gs := pr.c("gridSpan"); gs != nil && atoi(gs.a("val")) > 1 {
				span = atoi(gs.a("val"))
			}
			if vm := pr.c("vMerge"); vm != nil && vm.a("val") != "restart" {
				if above := open[col]; above != nil {
					above.Attrs["rowspan"] = above.Attrs["rowspan"].(float64) + 1
					col += span
					continue
				}
			}
			content, err := r.blocks(tc.Kids)
			if err != nil {
				return nil, err
			}
			if len(content) == 0 {
				content = []*Node{{Type: "paragraph"}}
			}
			typ := "table_cell"
			if header {
				typ = "table_header"
			}
			attrs := map[string]any{"colspan": float64(span), "rowspan": float64(1), "colwidth": nil, "background": nil}
			if col+span <= len(gridPx) {
				var cw []any
				for i := 0; i < span; i++ {
					cw = append(cw, gridPx[col+i])
				}
				attrs["colwidth"] = cw
			}
			if shd := pr.c("shd"); shd != nil {
				if f := color6(shd.a("fill")); f != "" && f != "FFFFFF" {
					attrs["background"] = "#" + strings.ToLower(f)
				}
			}
			cell := &Node{Type: typ, Attrs: attrs, Content: content}
			for i := 0; i < span; i++ {
				delete(open, col+i)
			}
			if vm := pr.c("vMerge"); vm != nil && vm.a("val") == "restart" {
				open[col] = cell
			}
			row.Content = append(row.Content, cell)
			col += span
		}
		table.Content = append(table.Content, row)
	}
	if len(table.Content) == 0 {
		return nil, nil
	}
	return table, nil
}
