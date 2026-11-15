package docx

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"image"
	"math"
	"regexp"
	"strings"
)

const (
	nsW   = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`
	nsR   = `xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	nsWP  = `xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing"`
	nsA   = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"`
	nsPic = `xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"`
	head  = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
	emuPx = 9525 // EMU per CSS pixel
)

var hexColor = regexp.MustCompile(`^#?([0-9a-fA-F]{6})$`)

func color6(s string) string {
	if m := hexColor.FindStringSubmatch(s); m != nil {
		return strings.ToUpper(m[1])
	}
	return ""
}

func esc(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '"':
			b.WriteString("&quot;")
		case r < 0x20 && r != '\t' && r != '\n' && r != '\r', r == 0xFFFE, r == 0xFFFF:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

type writer struct {
	page    Page
	media   Media
	body    strings.Builder
	rels    []string
	parts   map[string][]byte // word/media/... -> data
	exts    map[string]bool
	images  map[string]string // media id -> relationship id
	links   map[string]string // url -> relationship id
	nums    []string          // <w:num> elements
	nodes   int
	drawing int
}

func (w *writer) rel(typ, target, mode string) string {
	id := fmt.Sprintf("rId%d", len(w.rels)+10)
	x := fmt.Sprintf(`<Relationship Id="%s" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/%s" Target="%s"`, id, typ, esc(target))
	if mode != "" {
		x += ` TargetMode="` + mode + `"`
	}
	w.rels = append(w.rels, x+"/>")
	return id
}

// Encode writes the document as a .docx file, embedding its pictures.
func Encode(d *Document, media Media) ([]byte, error) {
	if d == nil || d.Doc == nil {
		d = Empty()
	}
	w := &writer{page: d.Page, media: media, parts: map[string][]byte{}, exts: map[string]bool{}, images: map[string]string{}, links: map[string]string{}}
	if w.page.Width == 0 {
		w.page = DefaultPage()
	}
	if err := w.blocks(d.Doc.Content, ctx{}); err != nil {
		return nil, err
	}
	p := w.page
	fmt.Fprintf(&w.body, `<w:sectPr><w:pgSz w:w="%d" w:h="%d"/><w:pgMar w:top="%d" w:right="%d" w:bottom="%d" w:left="%d" w:header="708" w:footer="708" w:gutter="0"/></w:sectPr>`,
		p.Width, p.Height, p.Margins[0], p.Margins[1], p.Margins[2], p.Margins[3])

	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	add := func(name string, data []byte) error {
		f, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		return err
	}
	var ct strings.Builder
	ct.WriteString(head + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>`)
	for ext := range map[string]string{"png": "", "jpeg": "", "gif": ""} {
		if w.exts[ext] {
			fmt.Fprintf(&ct, `<Default Extension="%s" ContentType="image/%s"/>`, ext, ext)
		}
	}
	ct.WriteString(`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
		`<Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>` +
		`<Override PartName="/word/numbering.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.numbering+xml"/>` +
		`<Override PartName="/word/settings.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.settings+xml"/></Types>`)
	docRels := head + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>` +
		`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/numbering" Target="numbering.xml"/>` +
		`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/settings" Target="settings.xml"/>` +
		strings.Join(w.rels, "") + `</Relationships>`
	document := head + `<w:document ` + nsW + ` ` + nsR + ` ` + nsWP + ` ` + nsA + ` ` + nsPic + `><w:body>` + w.body.String() + `</w:body></w:document>`
	files := []struct {
		name string
		data []byte
	}{
		{"[Content_Types].xml", []byte(ct.String())},
		{"_rels/.rels", []byte(head + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`)},
		{"word/document.xml", []byte(document)},
		{"word/_rels/document.xml.rels", []byte(docRels)},
		{"word/styles.xml", []byte(stylesXML(w.page))},
		{"word/numbering.xml", []byte(w.numberingXML())},
		{"word/settings.xml", []byte(head + `<w:settings ` + nsW + `><w:defaultTabStop w:val="708"/><w:compat><w:compatSetting w:name="compatibilityMode" w:uri="http://schemas.microsoft.com/office/word" w:val="15"/></w:compat></w:settings>`)},
	}
	for _, f := range files {
		if err := add(f.name, f.data); err != nil {
			return nil, err
		}
	}
	for name, data := range w.parts {
		if err := add(name, data); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ctx is where a block is written.
type ctx struct {
	quote  bool
	list   *listCtx
	indent int // twips, for paragraphs continuing a list item
}

type listCtx struct {
	numID   int
	ordered bool
	level   int
}

func (w *writer) count() error {
	w.nodes++
	if w.nodes > maxNodes {
		return errors.New("the document is too large")
	}
	return nil
}

func (w *writer) blocks(nodes []*Node, c ctx) error {
	for _, n := range nodes {
		if err := w.block(n, c); err != nil {
			return err
		}
	}
	// Table cells (and the body) must end with a paragraph in Word.
	if len(nodes) > 0 && nodes[len(nodes)-1].Type == "table" {
		w.body.WriteString(`<w:p/>`)
	}
	return nil
}

func (w *writer) block(n *Node, c ctx) error {
	if err := w.count(); err != nil {
		return err
	}
	switch n.Type {
	case "paragraph", "heading":
		return w.paragraph(n, c, nil)
	case "blockquote":
		c.quote = true
		return w.blocks(n.Content, c)
	case "code_block":
		w.body.WriteString(`<w:p><w:pPr><w:pStyle w:val="Code"/></w:pPr>`)
		lines := strings.Split(textOf(n), "\n")
		for i, l := range lines {
			if i > 0 {
				w.body.WriteString(`<w:r><w:br/></w:r>`)
			}
			if l != "" {
				fmt.Fprintf(&w.body, `<w:r><w:t xml:space="preserve">%s</w:t></w:r>`, esc(l))
			}
		}
		w.body.WriteString(`</w:p>`)
	case "horizontal_rule":
		w.body.WriteString(`<w:p><w:pPr><w:pBdr><w:bottom w:val="single" w:sz="6" w:space="1" w:color="auto"/></w:pBdr></w:pPr></w:p>`)
	case "page_break":
		w.body.WriteString(`<w:p><w:r><w:br w:type="page"/></w:r></w:p>`)
	case "bullet_list", "ordered_list":
		ordered := n.Type == "ordered_list"
		level := 0
		if c.list != nil {
			level = c.list.level + 1
		}
		if level > 8 {
			level = 8
		}
		lc := &listCtx{ordered: ordered, level: level}
		if c.list != nil && c.list.ordered == ordered && !ordered {
			lc.numID = c.list.numID // nested bullets continue the same list
		} else {
			start := 1
			if ordered && n.num("order") > 1 {
				start = int(n.num("order"))
			}
			lc.numID = w.newNum(ordered, level, start)
		}
		for _, item := range n.Content {
			if item.Type != "list_item" {
				continue
			}
			for i, child := range item.Content {
				ic := ctx{quote: c.quote, list: lc}
				if child.Type == "paragraph" || child.Type == "heading" {
					if i == 0 {
						if err := w.paragraph(child, ic, lc); err != nil {
							return err
						}
						continue
					}
					ic.indent = 720 * (level + 1)
				}
				if err := w.block(child, ic); err != nil {
					return err
				}
			}
		}
	case "table":
		return w.table(n)
	default:
		// Unknown blocks: keep their text.
		if t := textOf(n); t != "" {
			fmt.Fprintf(&w.body, `<w:p><w:r><w:t xml:space="preserve">%s</w:t></w:r></w:p>`, esc(t))
		}
	}
	return nil
}

func textOf(n *Node) string {
	if n.Type == "text" {
		return n.Text
	}
	var b strings.Builder
	for _, c := range n.Content {
		b.WriteString(textOf(c))
	}
	return b.String()
}

func (w *writer) newNum(ordered bool, level, start int) int {
	id := len(w.nums) + 1
	abstract := 0
	if ordered {
		abstract = 1
	}
	x := fmt.Sprintf(`<w:num w:numId="%d"><w:abstractNumId w:val="%d"/>`, id, abstract)
	if ordered {
		x += fmt.Sprintf(`<w:lvlOverride w:ilvl="%d"><w:startOverride w:val="%d"/></w:lvlOverride>`, level, start)
	}
	w.nums = append(w.nums, x+`</w:num>`)
	return id
}

func (w *writer) paragraph(n *Node, c ctx, list *listCtx) error {
	w.body.WriteString(`<w:p>`)
	var ppr strings.Builder
	switch {
	case n.Type == "heading":
		level := int(n.num("level"))
		if level < 1 || level > 6 {
			level = 1
		}
		fmt.Fprintf(&ppr, `<w:pStyle w:val="Heading%d"/>`, level)
	case c.quote:
		ppr.WriteString(`<w:pStyle w:val="Quote"/>`)
	case list != nil || c.indent > 0:
		ppr.WriteString(`<w:pStyle w:val="ListParagraph"/>`)
	}
	if list != nil {
		fmt.Fprintf(&ppr, `<w:numPr><w:ilvl w:val="%d"/><w:numId w:val="%d"/></w:numPr>`, list.level, list.numID)
	} else if c.indent > 0 {
		fmt.Fprintf(&ppr, `<w:ind w:left="%d"/>`, c.indent)
	}
	switch n.str("align") {
	case "center":
		ppr.WriteString(`<w:jc w:val="center"/>`)
	case "right":
		ppr.WriteString(`<w:jc w:val="right"/>`)
	case "justify":
		ppr.WriteString(`<w:jc w:val="both"/>`)
	}
	if ppr.Len() > 0 {
		w.body.WriteString(`<w:pPr>` + ppr.String() + `</w:pPr>`)
	}
	if err := w.inline(n.Content); err != nil {
		return err
	}
	w.body.WriteString(`</w:p>`)
	return nil
}

func (w *writer) inline(nodes []*Node) error {
	for _, n := range nodes {
		if err := w.count(); err != nil {
			return err
		}
		var link string
		for _, m := range n.Marks {
			if m.Type == "link" {
				link = m.str("href")
			}
		}
		if link != "" {
			id, ok := w.links[link]
			if !ok {
				id = w.rel("hyperlink", link, "External")
				w.links[link] = id
			}
			fmt.Fprintf(&w.body, `<w:hyperlink r:id="%s">`, id)
		}
		switch n.Type {
		case "text":
			fmt.Fprintf(&w.body, `<w:r>%s`, runProps(n.Marks, link != ""))
			parts := strings.Split(n.Text, "\t")
			for i, p := range parts {
				if i > 0 {
					w.body.WriteString(`<w:tab/>`)
				}
				if p != "" {
					fmt.Fprintf(&w.body, `<w:t xml:space="preserve">%s</w:t>`, esc(p))
				}
			}
			w.body.WriteString(`</w:r>`)
		case "hard_break":
			w.body.WriteString(`<w:r><w:br/></w:r>`)
		case "image":
			if err := w.image(n); err != nil {
				return err
			}
		}
		if link != "" {
			w.body.WriteString(`</w:hyperlink>`)
		}
	}
	return nil
}

func runProps(marks []*Mark, link bool) string {
	var b strings.Builder
	if link {
		b.WriteString(`<w:rStyle w:val="Hyperlink"/>`)
	}
	var code bool
	for _, m := range marks {
		switch m.Type {
		case "font":
			if f := m.str("family"); f != "" && len(f) < 64 {
				fmt.Fprintf(&b, `<w:rFonts w:ascii="%s" w:hAnsi="%s" w:cs="%s"/>`, esc(f), esc(f), esc(f))
			}
		case "code":
			code = true
			b.WriteString(`<w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:cs="Consolas"/>`)
		}
	}
	for _, m := range marks {
		switch m.Type {
		case "strong":
			b.WriteString(`<w:b/>`)
		case "em":
			b.WriteString(`<w:i/>`)
		case "strike":
			b.WriteString(`<w:strike/>`)
		}
	}
	for _, m := range marks {
		if m.Type == "color" {
			if c := color6(m.str("color")); c != "" {
				fmt.Fprintf(&b, `<w:color w:val="%s"/>`, c)
			}
		}
	}
	for _, m := range marks {
		if m.Type == "font_size" {
			if s := m.num("size"); s > 0 && s < 400 {
				fmt.Fprintf(&b, `<w:sz w:val="%d"/><w:szCs w:val="%d"/>`, int(math.Round(s*2)), int(math.Round(s*2)))
			}
		}
	}
	for _, m := range marks {
		if m.Type == "underline" {
			b.WriteString(`<w:u w:val="single"/>`)
		}
	}
	hl := ""
	for _, m := range marks {
		if m.Type == "highlight" {
			hl = color6(m.str("color"))
		}
	}
	if hl == "" && code {
		hl = "F2F2F2"
	}
	if hl != "" {
		fmt.Fprintf(&b, `<w:shd w:val="clear" w:color="auto" w:fill="%s"/>`, hl)
	}
	for _, m := range marks {
		switch m.Type {
		case "sup":
			b.WriteString(`<w:vertAlign w:val="superscript"/>`)
		case "sub":
			b.WriteString(`<w:vertAlign w:val="subscript"/>`)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return `<w:rPr>` + b.String() + `</w:rPr>`
}

func (w *writer) image(n *Node) error {
	src := n.str("src")
	id, ok := strings.CutPrefix(src, "media:")
	if !ok || w.media == nil {
		return nil // external or broken pictures are left out of the file
	}
	mime, data, err := w.media.Get(id)
	if err != nil {
		return err
	}
	ext := map[string]string{"image/png": "png", "image/jpeg": "jpeg", "image/gif": "gif"}[mime]
	if ext == "" {
		return fmt.Errorf("unsupported picture type %s", mime)
	}
	rid, ok := w.images[id]
	if !ok {
		name := fmt.Sprintf("word/media/image%d.%s", len(w.images)+1, ext)
		w.parts[name] = data
		w.exts[ext] = true
		rid = w.rel("image", strings.TrimPrefix(name, "word/"), "")
		w.images[id] = rid
	}
	width, height := n.num("width"), n.num("height")
	if width <= 0 || height <= 0 {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err == nil && cfg.Width > 0 {
			width, height = float64(cfg.Width), float64(cfg.Height)
			if max := float64(w.page.TextWidthPx()); width > max {
				height = height * max / width
				width = max
			}
		} else {
			width, height = 300, 200
		}
	}
	cx, cy := int64(width*emuPx), int64(height*emuPx)
	w.drawing++
	alt := esc(n.str("alt"))
	var crop string
	if c, ok := n.attr("crop").(map[string]any); ok {
		get := func(k string) int {
			f, _ := c[k].(float64)
			if f < 0 || f > 0.99 {
				return 0
			}
			return int(math.Round(f * 100000))
		}
		if l, t, r, b := get("l"), get("t"), get("r"), get("b"); l+t+r+b > 0 {
			crop = fmt.Sprintf(`<a:srcRect l="%d" t="%d" r="%d" b="%d"/>`, l, t, r, b)
		}
	}
	fmt.Fprintf(&w.body, `<w:r><w:drawing><wp:inline distT="0" distB="0" distL="0" distR="0"><wp:extent cx="%d" cy="%d"/><wp:docPr id="%d" name="Picture %d" descr="%s"/>`+
		`<wp:cNvGraphicFramePr><a:graphicFrameLocks noChangeAspect="1"/></wp:cNvGraphicFramePr>`+
		`<a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:pic>`+
		`<pic:nvPicPr><pic:cNvPr id="%d" name="Picture %d" descr="%s"/><pic:cNvPicPr/></pic:nvPicPr>`+
		`<pic:blipFill><a:blip r:embed="%s"/>%s<a:stretch><a:fillRect/></a:stretch></pic:blipFill>`+
		`<pic:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></pic:spPr>`+
		`</pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r>`,
		cx, cy, w.drawing, w.drawing, alt, w.drawing, w.drawing, alt, rid, crop, cx, cy)
	return nil
}

// --- tables ---

type gridCell struct {
	node       *Node
	start      bool // first row of the cell
	col, span  int
	header     bool
	background string
}

func (w *writer) table(t *Node) error {
	rows := [][]*gridCell{}
	occupied := map[[2]int]*gridCell{}
	ncols := 0
	for r, row := range t.Content {
		var cells []*gridCell
		col := 0
		for _, cell := range row.Content {
			for occupied[[2]int{r, col}] != nil {
				col++
			}
			span := int(cell.num("colspan"))
			if span < 1 {
				span = 1
			}
			rs := int(cell.num("rowspan"))
			if rs < 1 {
				rs = 1
			}
			gc := &gridCell{node: cell, start: true, col: col, span: span, header: cell.Type == "table_header", background: color6(cell.str("background"))}
			for dr := 0; dr < rs; dr++ {
				for dc := 0; dc < span; dc++ {
					if dr == 0 {
						occupied[[2]int{r, col + dc}] = gc
					} else {
						occupied[[2]int{r + dr, col + dc}] = &gridCell{node: cell, col: col, span: span}
					}
				}
			}
			cells = append(cells, gc)
			col += span
		}
		if col > ncols {
			ncols = col
		}
		rows = append(rows, cells)
	}
	if ncols == 0 {
		return nil
	}
	// Column widths: from the editor (px), else equal parts of the text width.
	widths := make([]int, ncols)
	total := w.page.TextWidthPx() * 15
	for _, row := range rows {
		for _, gc := range row {
			if cw, ok := gc.node.attr("colwidth").([]any); ok {
				for i, v := range cw {
					if f, ok := v.(float64); ok && f > 0 && gc.col+i < ncols {
						widths[gc.col+i] = int(f * 15)
					}
				}
			}
		}
	}
	for i := range widths {
		if widths[i] == 0 {
			widths[i] = total / ncols
		}
	}
	w.body.WriteString(`<w:tbl><w:tblPr><w:tblStyle w:val="TableGrid"/><w:tblW w:w="0" w:type="auto"/><w:tblLook w:val="04A0" w:firstRow="1" w:lastRow="0" w:firstColumn="1" w:lastColumn="0" w:noHBand="0" w:noVBand="1"/></w:tblPr><w:tblGrid>`)
	for _, wd := range widths {
		fmt.Fprintf(&w.body, `<w:gridCol w:w="%d"/>`, wd)
	}
	w.body.WriteString(`</w:tblGrid>`)
	for r := range rows {
		header := len(rows[r]) > 0
		for _, c := range rows[r] {
			header = header && c.header
		}
		w.body.WriteString(`<w:tr>`)
		if header {
			w.body.WriteString(`<w:trPr><w:tblHeader/></w:trPr>`)
		}
		for col := 0; col < ncols; {
			gc := occupied[[2]int{r, col}]
			if gc == nil { // ragged row: fill up
				fmt.Fprintf(&w.body, `<w:tc><w:tcPr><w:tcW w:w="%d" w:type="dxa"/></w:tcPr><w:p/></w:tc>`, widths[col])
				col++
				continue
			}
			wd := 0
			for i := 0; i < gc.span && col+i < ncols; i++ {
				wd += widths[col+i]
			}
			fmt.Fprintf(&w.body, `<w:tc><w:tcPr><w:tcW w:w="%d" w:type="dxa"/>`, wd)
			if gc.span > 1 {
				fmt.Fprintf(&w.body, `<w:gridSpan w:val="%d"/>`, gc.span)
			}
			rs := int(gc.node.num("rowspan"))
			if rs > 1 {
				if gc.start {
					w.body.WriteString(`<w:vMerge w:val="restart"/>`)
				} else {
					w.body.WriteString(`<w:vMerge/>`)
				}
			}
			if gc.background != "" && gc.start {
				fmt.Fprintf(&w.body, `<w:shd w:val="clear" w:color="auto" w:fill="%s"/>`, gc.background)
			}
			w.body.WriteString(`</w:tcPr>`)
			if gc.start && len(gc.node.Content) > 0 {
				if err := w.blocks(gc.node.Content, ctx{}); err != nil {
					return err
				}
			} else {
				w.body.WriteString(`<w:p/>`)
			}
			w.body.WriteString(`</w:tc>`)
			col += gc.span
		}
		w.body.WriteString(`</w:tr>`)
	}
	w.body.WriteString(`</w:tbl>`)
	return nil
}

// --- styles and numbering ---

func stylesXML(p Page) string {
	font := esc(p.Font)
	size := int(math.Round(p.FontSize * 2))
	var b strings.Builder
	b.WriteString(head + `<w:styles ` + nsW + `>`)
	fmt.Fprintf(&b, `<w:docDefaults><w:rPrDefault><w:rPr><w:rFonts w:ascii="%s" w:hAnsi="%s" w:eastAsia="%s" w:cs="%s"/><w:sz w:val="%d"/><w:szCs w:val="%d"/><w:lang w:val="en-US"/></w:rPr></w:rPrDefault>`+
		`<w:pPrDefault><w:pPr><w:spacing w:after="160" w:line="276" w:lineRule="auto"/></w:pPr></w:pPrDefault></w:docDefaults>`, font, font, font, font, size, size)
	b.WriteString(`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/><w:qFormat/></w:style>`)
	sizes := []int{40, 32, 28, 24, 22, 22}
	for i, sz := range sizes {
		fmt.Fprintf(&b, `<w:style w:type="paragraph" w:styleId="Heading%d"><w:name w:val="heading %d"/><w:basedOn w:val="Normal"/><w:next w:val="Normal"/><w:uiPriority w:val="9"/><w:qFormat/>`+
			`<w:pPr><w:keepNext/><w:keepLines/><w:spacing w:before="%d" w:after="80"/><w:outlineLvl w:val="%d"/></w:pPr><w:rPr><w:b/><w:color w:val="1F3864"/><w:sz w:val="%d"/><w:szCs w:val="%d"/></w:rPr></w:style>`,
			i+1, i+1, 360-i*40, i, sz, sz)
	}
	b.WriteString(`<w:style w:type="paragraph" w:styleId="Quote"><w:name w:val="Quote"/><w:basedOn w:val="Normal"/><w:qFormat/><w:pPr><w:ind w:left="567" w:right="567"/><w:pBdr><w:left w:val="single" w:sz="18" w:space="8" w:color="BFBFBF"/></w:pBdr></w:pPr><w:rPr><w:i/><w:color w:val="404040"/></w:rPr></w:style>`)
	b.WriteString(`<w:style w:type="paragraph" w:styleId="Code"><w:name w:val="Code"/><w:basedOn w:val="Normal"/><w:qFormat/><w:pPr><w:shd w:val="clear" w:color="auto" w:fill="F2F2F2"/><w:spacing w:after="160" w:line="240" w:lineRule="auto"/></w:pPr><w:rPr><w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:cs="Consolas"/><w:sz w:val="20"/></w:rPr></w:style>`)
	b.WriteString(`<w:style w:type="paragraph" w:styleId="ListParagraph"><w:name w:val="List Paragraph"/><w:basedOn w:val="Normal"/><w:qFormat/><w:pPr><w:ind w:left="720"/><w:contextualSpacing/></w:pPr></w:style>`)
	b.WriteString(`<w:style w:type="character" w:default="1" w:styleId="DefaultParagraphFont"><w:name w:val="Default Paragraph Font"/><w:uiPriority w:val="1"/><w:semiHidden/></w:style>`)
	b.WriteString(`<w:style w:type="character" w:styleId="Hyperlink"><w:name w:val="Hyperlink"/><w:rPr><w:color w:val="0563C1"/><w:u w:val="single"/></w:rPr></w:style>`)
	b.WriteString(`<w:style w:type="table" w:default="1" w:styleId="TableNormal"><w:name w:val="Normal Table"/><w:tblPr><w:tblInd w:w="0" w:type="dxa"/><w:tblCellMar><w:top w:w="0" w:type="dxa"/><w:left w:w="108" w:type="dxa"/><w:bottom w:w="0" w:type="dxa"/><w:right w:w="108" w:type="dxa"/></w:tblCellMar></w:tblPr></w:style>`)
	b.WriteString(`<w:style w:type="table" w:styleId="TableGrid"><w:name w:val="Table Grid"/><w:basedOn w:val="TableNormal"/><w:pPr><w:spacing w:after="0" w:line="240" w:lineRule="auto"/></w:pPr><w:tblPr><w:tblBorders>` +
		`<w:top w:val="single" w:sz="4" w:space="0" w:color="auto"/><w:left w:val="single" w:sz="4" w:space="0" w:color="auto"/><w:bottom w:val="single" w:sz="4" w:space="0" w:color="auto"/><w:right w:val="single" w:sz="4" w:space="0" w:color="auto"/>` +
		`<w:insideH w:val="single" w:sz="4" w:space="0" w:color="auto"/><w:insideV w:val="single" w:sz="4" w:space="0" w:color="auto"/></w:tblBorders></w:tblPr></w:style>`)
	b.WriteString(`</w:styles>`)
	return b.String()
}

func (w *writer) numberingXML() string {
	var b strings.Builder
	b.WriteString(head + `<w:numbering ` + nsW + `>`)
	bullets := []string{"•", "◦", "▪"}
	b.WriteString(`<w:abstractNum w:abstractNumId="0"><w:multiLevelType w:val="hybridMultilevel"/>`)
	for l := 0; l < 9; l++ {
		fmt.Fprintf(&b, `<w:lvl w:ilvl="%d"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="%s"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="%d" w:hanging="360"/></w:pPr></w:lvl>`,
			l, bullets[l%3], 720*(l+1))
	}
	b.WriteString(`</w:abstractNum>`)
	formats := []string{"decimal", "lowerLetter", "lowerRoman"}
	b.WriteString(`<w:abstractNum w:abstractNumId="1"><w:multiLevelType w:val="hybridMultilevel"/>`)
	for l := 0; l < 9; l++ {
		fmt.Fprintf(&b, `<w:lvl w:ilvl="%d"><w:start w:val="1"/><w:numFmt w:val="%s"/><w:lvlText w:val="%%%d."/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="%d" w:hanging="360"/></w:pPr></w:lvl>`,
			l, formats[l%3], l+1, 720*(l+1))
	}
	b.WriteString(`</w:abstractNum>`)
	for _, n := range w.nums {
		b.WriteString(n)
	}
	b.WriteString(`</w:numbering>`)
	return b.String()
}
