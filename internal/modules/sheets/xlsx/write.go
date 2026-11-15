package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// builtinFormats are Excel's predefined number formats (ids < 164).
var builtinFormats = map[int]string{
	0: "General", 1: "0", 2: "0.00", 3: "#,##0", 4: "#,##0.00", 9: "0%", 10: "0.00%", 11: "0.00E+00",
	12: "# ?/?", 13: "# ??/??", 14: "yyyy-mm-dd", 15: "d-mmm-yy", 16: "d-mmm", 17: "mmm-yy",
	18: "h:mm AM/PM", 19: "h:mm:ss AM/PM", 20: "h:mm", 21: "h:mm:ss", 22: "yyyy-mm-dd h:mm",
	37: "#,##0 ;(#,##0)", 38: "#,##0 ;[Red](#,##0)", 39: "#,##0.00;(#,##0.00)", 40: "#,##0.00;[Red](#,##0.00)",
	45: "mm:ss", 46: "[h]:mm:ss", 47: "mmss.0", 48: "##0.0E+0", 49: "@",
}

// Format 14 is the locale's short date in Excel; we show it as ISO dates
// and write dates with an explicit code instead.
var builtinIDs = func() map[string]int {
	m := map[string]int{}
	for id, code := range builtinFormats {
		if id != 14 && id != 22 {
			m[code] = id
		}
	}
	return m
}()

var (
	numberRe  = regexp.MustCompile(`^[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?$`)
	percentRe = regexp.MustCompile(`^[-+]?(\d+\.?\d*|\.\d+)%$`)
	colorRe   = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	borderSet = map[string]bool{"thin": true, "medium": true, "thick": true, "dashed": true, "dotted": true, "double": true, "hair": true}
)

// literal interprets a raw cell input the way the browser does.
func literal(raw string) (kind string, num float64, text string) {
	if strings.HasPrefix(raw, "'") {
		return "s", 0, raw[1:]
	}
	t := strings.TrimSpace(raw)
	if numberRe.MatchString(t) {
		f, err := strconv.ParseFloat(t, 64)
		if err == nil {
			return "n", f, ""
		}
	}
	if percentRe.MatchString(t) {
		f, err := strconv.ParseFloat(strings.TrimSuffix(t, "%"), 64)
		if err == nil {
			return "p", f / 100, ""
		}
	}
	switch strings.ToUpper(t) {
	case "TRUE":
		return "b", 1, ""
	case "FALSE":
		return "b", 0, ""
	}
	return "s", 0, raw
}

func fmtNum(f float64) string {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return "0"
	}
	if a := math.Abs(f); a != 0 && (a < 1e-6 || a >= 1e15) {
		return strconv.FormatFloat(f, 'E', -1, 64)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func esc(s string) string {
	var b bytes.Buffer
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
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteRune(r)
		case r < 0x20 || r == 0xFFFE || r == 0xFFFF:
			// not allowed in XML 1.0
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func argb(color string) string {
	return "FF" + strings.ToUpper(strings.TrimPrefix(color, "#"))
}

// styleTable collects the distinct fonts, fills, borders and formats.
type styleTable struct {
	fonts, fills, borders []string
	fontIdx, fillIdx      map[string]int
	borderIdx, xfIdx      map[string]int
	numFmts               map[string]int
	xfs                   []string
}

func newStyleTable() *styleTable {
	t := &styleTable{fontIdx: map[string]int{}, fillIdx: map[string]int{}, borderIdx: map[string]int{}, xfIdx: map[string]int{}, numFmts: map[string]int{}}
	t.font(&Style{})
	t.fills = []string{`<fill><patternFill patternType="none"/></fill>`, `<fill><patternFill patternType="gray125"/></fill>`}
	t.border(&Style{})
	t.xf(&Style{})
	return t
}

func (t *styleTable) font(s *Style) int {
	var b strings.Builder
	b.WriteString("<font>")
	if s.Bold {
		b.WriteString("<b/>")
	}
	if s.Italic {
		b.WriteString("<i/>")
	}
	if s.Strike {
		b.WriteString("<strike/>")
	}
	if s.Underline {
		b.WriteString("<u/>")
	}
	size := s.FontSize
	if size <= 0 || size > 409 {
		size = 11
	}
	fmt.Fprintf(&b, `<sz val="%s"/>`, fmtNum(size))
	if colorRe.MatchString(s.Color) {
		fmt.Fprintf(&b, `<color rgb="%s"/>`, argb(s.Color))
	}
	name := s.FontName
	if name == "" || len(name) > 64 {
		name = "Calibri"
	}
	fmt.Fprintf(&b, `<name val="%s"/><family val="2"/></font>`, esc(name))
	return index(&t.fonts, t.fontIdx, b.String())
}

func (t *styleTable) fill(s *Style) int {
	if !colorRe.MatchString(s.Fill) {
		return 0
	}
	x := fmt.Sprintf(`<fill><patternFill patternType="solid"><fgColor rgb="%s"/><bgColor indexed="64"/></patternFill></fill>`, argb(s.Fill))
	return index(&t.fills, t.fillIdx, x)
}

func (t *styleTable) border(s *Style) int {
	side := func(tag, style string) string {
		if !borderSet[style] {
			return "<" + tag + "/>"
		}
		color := `<color auto="1"/>`
		if colorRe.MatchString(s.BorderClr) {
			color = `<color rgb="` + argb(s.BorderClr) + `"/>`
		}
		return `<` + tag + ` style="` + style + `">` + color + `</` + tag + `>`
	}
	x := "<border>" + side("left", s.BorderL) + side("right", s.BorderR) + side("top", s.BorderT) + side("bottom", s.BorderB) + "<diagonal/></border>"
	return index(&t.borders, t.borderIdx, x)
}

func (t *styleTable) numFmt(code string) int {
	if code == "" || code == "General" {
		return 0
	}
	if id, ok := builtinIDs[code]; ok {
		return id
	}
	if id, ok := t.numFmts[code]; ok {
		return id
	}
	id := 164 + len(t.numFmts)
	t.numFmts[code] = id
	return id
}

func (t *styleTable) xf(s *Style) int {
	var b strings.Builder
	nf, font, fill, border := t.numFmt(s.NumFmt), t.font(s), t.fill(s), t.border(s)
	fmt.Fprintf(&b, `<xf numFmtId="%d" fontId="%d" fillId="%d" borderId="%d" xfId="0"`, nf, font, fill, border)
	if nf != 0 {
		b.WriteString(` applyNumberFormat="1"`)
	}
	if font != 0 {
		b.WriteString(` applyFont="1"`)
	}
	if fill != 0 {
		b.WriteString(` applyFill="1"`)
	}
	if border != 0 {
		b.WriteString(` applyBorder="1"`)
	}
	ha := map[string]bool{"left": true, "center": true, "right": true}[s.HAlign]
	va := map[string]bool{"top": true, "center": true, "bottom": true}[s.VAlign]
	if ha || va || s.Wrap {
		b.WriteString(` applyAlignment="1"><alignment`)
		if ha {
			b.WriteString(` horizontal="` + s.HAlign + `"`)
		}
		if va {
			b.WriteString(` vertical="` + s.VAlign + `"`)
		}
		if s.Wrap {
			b.WriteString(` wrapText="1"`)
		}
		b.WriteString(`/></xf>`)
	} else {
		b.WriteString(`/>`)
	}
	return index(&t.xfs, t.xfIdx, b.String())
}

func index(list *[]string, idx map[string]int, x string) int {
	if i, ok := idx[x]; ok {
		return i
	}
	idx[x] = len(*list)
	*list = append(*list, x)
	return idx[x]
}

func (t *styleTable) xml() string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	if len(t.numFmts) > 0 {
		codes := make([]string, 0, len(t.numFmts))
		for c := range t.numFmts {
			codes = append(codes, c)
		}
		sort.Slice(codes, func(i, j int) bool { return t.numFmts[codes[i]] < t.numFmts[codes[j]] })
		fmt.Fprintf(&b, `<numFmts count="%d">`, len(codes))
		for _, c := range codes {
			fmt.Fprintf(&b, `<numFmt numFmtId="%d" formatCode="%s"/>`, t.numFmts[c], esc(c))
		}
		b.WriteString(`</numFmts>`)
	}
	list := func(tag string, items []string) {
		fmt.Fprintf(&b, `<%s count="%d">%s</%s>`, tag, len(items), strings.Join(items, ""), tag)
	}
	list("fonts", t.fonts)
	list("fills", t.fills)
	list("borders", t.borders)
	b.WriteString(`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>`)
	list("cellXfs", t.xfs)
	b.WriteString(`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>`)
	b.WriteString(`</styleSheet>`)
	return b.String()
}

type strTable struct {
	list []string
	idx  map[string]int
}

func (s *strTable) add(v string) int {
	if i, ok := s.idx[v]; ok {
		return i
	}
	s.idx[v] = len(s.list)
	s.list = append(s.list, v)
	return s.idx[v]
}

// Encode writes a workbook as an .xlsx file.
func Encode(wb *Workbook) ([]byte, error) {
	if wb == nil || len(wb.Sheets) == 0 {
		wb = Empty()
	}
	if len(wb.Sheets) > maxSheets {
		return nil, errors.New("too many sheets")
	}
	styles := newStyleTable()
	strs := &strTable{idx: map[string]int{}}
	taken := map[string]bool{}
	total := 0
	var sheetXML []string
	var names []string
	for i, sh := range wb.Sheets {
		total += len(sh.Cells)
		if total > MaxCells {
			return nil, fmt.Errorf("the spreadsheet has more than %d cells", MaxCells)
		}
		names = append(names, validSheetName(sh.Name, taken, i+1))
		x, err := encodeSheet(sh, i == 0, styles, strs)
		if err != nil {
			return nil, err
		}
		sheetXML = append(sheetXML, x)
	}

	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	add := func(name, content string) error {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return err
	}
	const head = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
	var ct strings.Builder
	ct.WriteString(head + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
		`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>` +
		`<Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>`)
	for i := range sheetXML {
		fmt.Fprintf(&ct, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i+1)
	}
	ct.WriteString(`</Types>`)

	var wbx, rels strings.Builder
	wbx.WriteString(head + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		`<bookViews><workbookView/></bookViews><sheets>`)
	rels.WriteString(head + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for i, n := range names {
		fmt.Fprintf(&wbx, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, esc(n), i+1, i+1)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i+1, i+1)
	}
	// Other programs recalculate on open (our cached values may come from
	// functions they compute differently).
	wbx.WriteString(`</sheets><calcPr calcId="191029" fullCalcOnLoad="1"/></workbook>`)
	n := len(names)
	fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, n+1)
	fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>`, n+2)
	rels.WriteString(`</Relationships>`)

	var ss strings.Builder
	fmt.Fprintf(&ss, head+`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="%d" uniqueCount="%d">`, len(strs.list), len(strs.list))
	for _, s := range strs.list {
		space := ""
		if strings.TrimSpace(s) != s || strings.ContainsAny(s, "\n\t") {
			space = ` xml:space="preserve"`
		}
		fmt.Fprintf(&ss, `<si><t%s>%s</t></si>`, space, esc(s))
	}
	ss.WriteString(`</sst>`)

	files := []struct{ name, content string }{
		{"[Content_Types].xml", ct.String()},
		{"_rels/.rels", head + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`},
		{"xl/workbook.xml", wbx.String()},
		{"xl/_rels/workbook.xml.rels", rels.String()},
		{"xl/styles.xml", styles.xml()},
		{"xl/sharedStrings.xml", ss.String()},
	}
	for i, x := range sheetXML {
		files = append(files, struct{ name, content string }{fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), x})
	}
	for _, f := range files {
		if err := add(f.name, f.content); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type cellOut struct {
	c     int
	style int
	xml   string
}

func encodeSheet(sh *Sheet, first bool, styles *styleTable, strs *strTable) (string, error) {
	rows := map[int][]cellOut{}
	maxR, maxC := 0, 0
	seen := map[string]bool{}
	note := func(r, c int) {
		if r > maxR {
			maxR = r
		}
		if c > maxC {
			maxC = c
		}
	}
	cellStyle := func(k string, extra string) int {
		st := sh.Styles[k]
		if st.empty() && extra == "" {
			return 0
		}
		s := Style{}
		if st != nil {
			s = *st
		}
		if s.NumFmt == "" && extra != "" {
			s.NumFmt = extra
		}
		return styles.xf(&s)
	}
	for k, raw := range sh.Cells {
		r, c, ok := ParseKey(k)
		if !ok || raw == "" {
			continue
		}
		seen[k] = true
		note(r, c)
		ref := CellRef(r, c)
		var x string
		style := 0
		if strings.HasPrefix(raw, "=") && len(raw) > 1 {
			style = cellStyle(k, "")
			f := `<f>` + esc(raw[1:]) + `</f>`
			switch v := sh.Values[k].(type) {
			case float64:
				x = fmt.Sprintf(`<c r="%s"%s>%s<v>%s</v></c>`, ref, sAttr(style), f, fmtNum(v))
			case string:
				x = fmt.Sprintf(`<c r="%s"%s t="str">%s<v>%s</v></c>`, ref, sAttr(style), f, esc(v))
			case bool:
				x = fmt.Sprintf(`<c r="%s"%s t="b">%s<v>%s</v></c>`, ref, sAttr(style), f, map[bool]string{true: "1", false: "0"}[v])
			case map[string]any:
				e, _ := v["e"].(string)
				if !strings.HasPrefix(e, "#") {
					e = "#VALUE!"
				}
				x = fmt.Sprintf(`<c r="%s"%s t="e">%s<v>%s</v></c>`, ref, sAttr(style), f, esc(e))
			default:
				x = fmt.Sprintf(`<c r="%s"%s>%s</c>`, ref, sAttr(style), f)
			}
		} else {
			kind, num, text := literal(raw)
			switch kind {
			case "n":
				style = cellStyle(k, "")
				x = fmt.Sprintf(`<c r="%s"%s><v>%s</v></c>`, ref, sAttr(style), fmtNum(num))
			case "p":
				style = cellStyle(k, "0%")
				x = fmt.Sprintf(`<c r="%s"%s><v>%s</v></c>`, ref, sAttr(style), fmtNum(num))
			case "b":
				style = cellStyle(k, "")
				x = fmt.Sprintf(`<c r="%s"%s t="b"><v>%d</v></c>`, ref, sAttr(style), int(num))
			default:
				style = cellStyle(k, "")
				x = fmt.Sprintf(`<c r="%s"%s t="s"><v>%d</v></c>`, ref, sAttr(style), strs.add(text))
			}
		}
		rows[r] = append(rows[r], cellOut{c, style, x})
	}
	// Formatted empty cells.
	for k, st := range sh.Styles {
		if seen[k] || st.empty() {
			continue
		}
		r, c, ok := ParseKey(k)
		if !ok {
			continue
		}
		note(r, c)
		style := styles.xf(st)
		rows[r] = append(rows[r], cellOut{c, style, fmt.Sprintf(`<c r="%s"%s/>`, CellRef(r, c), sAttr(style))})
	}
	heights := map[int]int{}
	for k, h := range sh.Rows {
		r, err := strconv.Atoi(k)
		if err == nil && r >= 0 && r < MaxRows && h > 0 && h <= 2000 {
			heights[r] = h
			if _, ok := rows[r]; !ok {
				rows[r] = nil
			}
		}
	}

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`)
	fmt.Fprintf(&b, `<dimension ref="A1:%s"/>`, CellRef(maxR, maxC))
	b.WriteString(`<sheetViews><sheetView workbookViewId="0"`)
	if first {
		b.WriteString(` tabSelected="1"`)
	}
	fr, fc := clamp(sh.FreezeRows, 0, 1000), clamp(sh.FreezeCols, 0, 200)
	if fr > 0 || fc > 0 {
		pane := "bottomRight"
		if fc == 0 {
			pane = "bottomLeft"
		} else if fr == 0 {
			pane = "topRight"
		}
		b.WriteString(`><pane`)
		if fc > 0 {
			fmt.Fprintf(&b, ` xSplit="%d"`, fc)
		}
		if fr > 0 {
			fmt.Fprintf(&b, ` ySplit="%d"`, fr)
		}
		fmt.Fprintf(&b, ` topLeftCell="%s" activePane="%s" state="frozen"/><selection pane="%s"/></sheetView></sheetViews>`, CellRef(fr, fc), pane, pane)
	} else {
		b.WriteString(`/></sheetViews>`)
	}
	b.WriteString(`<sheetFormatPr defaultRowHeight="15"/>`)
	if len(sh.Cols) > 0 {
		var cols []int
		widths := map[int]int{}
		for k, w := range sh.Cols {
			c, err := strconv.Atoi(k)
			if err == nil && c >= 0 && c < MaxCols && w > 0 && w <= 3000 {
				cols = append(cols, c)
				widths[c] = w
			}
		}
		sort.Ints(cols)
		if len(cols) > 0 {
			b.WriteString(`<cols>`)
			for _, c := range cols {
				// Excel widths are in characters of the default font (7 px each, plus 5 px padding).
				width := math.Round(float64(widths[c]-5)/7*256) / 256
				if width < 0 {
					width = 0
				}
				fmt.Fprintf(&b, `<col min="%d" max="%d" width="%s" customWidth="1"/>`, c+1, c+1, fmtNum(width))
			}
			b.WriteString(`</cols>`)
		}
	}
	b.WriteString(`<sheetData>`)
	rowNums := make([]int, 0, len(rows))
	for r := range rows {
		rowNums = append(rowNums, r)
	}
	sort.Ints(rowNums)
	for _, r := range rowNums {
		cells := rows[r]
		sort.Slice(cells, func(i, j int) bool { return cells[i].c < cells[j].c })
		fmt.Fprintf(&b, `<row r="%d"`, r+1)
		if h, ok := heights[r]; ok {
			fmt.Fprintf(&b, ` ht="%s" customHeight="1"`, fmtNum(math.Round(float64(h)*0.75*4)/4))
		}
		b.WriteString(`>`)
		for _, c := range cells {
			b.WriteString(c.xml)
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData>`)
	var merges []string
	for _, m := range sh.Merges {
		if mm, ok := parseMerge(m); ok && (mm.R1 != mm.R2 || mm.C1 != mm.C2) {
			merges = append(merges, CellRef(mm.R1, mm.C1)+":"+CellRef(mm.R2, mm.C2))
		}
	}
	if len(merges) > 0 {
		fmt.Fprintf(&b, `<mergeCells count="%d">`, len(merges))
		for _, m := range merges {
			fmt.Fprintf(&b, `<mergeCell ref="%s"/>`, m)
		}
		b.WriteString(`</mergeCells>`)
	}
	b.WriteString(`<pageMargins left="0.7" right="0.7" top="0.75" bottom="0.75" header="0.3" footer="0.3"/></worksheet>`)
	return b.String(), nil
}

func sAttr(style int) string {
	if style == 0 {
		return ""
	}
	return ` s="` + strconv.Itoa(style) + `"`
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// DecodeJSON parses the editor's JSON model.
func DecodeJSON(data []byte) (*Workbook, error) {
	var wb Workbook
	if err := json.Unmarshal(data, &wb); err != nil {
		return nil, fmt.Errorf("invalid spreadsheet data: %w", err)
	}
	if len(wb.Sheets) == 0 {
		return nil, errors.New("the spreadsheet has no sheets")
	}
	for _, s := range wb.Sheets {
		if s == nil {
			return nil, errors.New("invalid sheet")
		}
		if s.Cells == nil {
			s.Cells = map[string]string{}
		}
	}
	return &wb, nil
}
