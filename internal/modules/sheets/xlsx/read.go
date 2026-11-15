package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Unsupported lists features of a file that the editor would lose when
// saving (human readable, e.g. "charts").
type Unsupported []string

const maxPart = 256 << 20 // uncompressed size of one part

// Decode reads an .xlsx file. The returned Unsupported lists features that
// would be lost by writing the workbook back.
func Decode(data []byte) (*Workbook, Unsupported, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, errors.New("this is not an .xlsx file")
	}
	files := map[string]*zip.File{}
	for _, f := range z.File {
		files[strings.TrimPrefix(f.Name, "/")] = f
	}
	read := func(name string) ([]byte, error) {
		f := files[strings.TrimPrefix(name, "/")]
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

	unsupported := map[string]bool{}
	for name := range files {
		low := strings.ToLower(name)
		switch {
		case strings.HasPrefix(low, "xl/charts/") || strings.HasPrefix(low, "xl/chartsheets/"):
			unsupported["charts"] = true
		case strings.HasPrefix(low, "xl/pivottables/") || strings.HasPrefix(low, "xl/pivotcache/"):
			unsupported["pivot tables"] = true
		case strings.HasSuffix(low, "vbaproject.bin"):
			unsupported["macros"] = true
		case strings.HasPrefix(low, "xl/tables/"):
			unsupported["tables"] = true
		case strings.HasPrefix(low, "xl/media/") || strings.HasPrefix(low, "xl/drawings/") && !strings.Contains(low, "vmldrawing"):
			unsupported["pictures or shapes"] = true
		case strings.HasPrefix(low, "xl/comments") || strings.HasPrefix(low, "xl/threadedcomments/"):
			unsupported["comments"] = true
		case strings.HasPrefix(low, "xl/externallinks/"):
			unsupported["links to other files"] = true
		}
	}

	// Workbook part and relationships.
	wbPath := "xl/workbook.xml"
	if b, err := read("_rels/.rels"); err == nil {
		for _, r := range parseRels(b) {
			if strings.HasSuffix(r.Type, "/officeDocument") {
				wbPath = strings.TrimPrefix(r.Target, "/")
			}
		}
	}
	wbXML, err := read(wbPath)
	if err != nil {
		return nil, nil, errors.New("this is not an .xlsx file")
	}
	wbDir := path.Dir(wbPath)
	relsPath := path.Join(wbDir, "_rels", path.Base(wbPath)+".rels")
	relsXML, _ := read(relsPath)
	rels := map[string]rel{}
	for _, r := range parseRels(relsXML) {
		rels[r.ID] = r
	}
	target := func(r rel) string {
		if strings.HasPrefix(r.Target, "/") {
			return strings.TrimPrefix(r.Target, "/")
		}
		return path.Clean(path.Join(wbDir, r.Target))
	}

	var wbDoc struct {
		Sheets []struct {
			Name  string `xml:"name,attr"`
			State string `xml:"state,attr"`
			RID   string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
		DefinedNames []struct {
			Name string `xml:"name,attr"`
		} `xml:"definedNames>definedName"`
	}
	if err := xml.Unmarshal(wbXML, &wbDoc); err != nil {
		return nil, nil, fmt.Errorf("reading the workbook: %w", err)
	}
	for _, d := range wbDoc.DefinedNames {
		if !strings.HasPrefix(d.Name, "_xlnm.") {
			unsupported["named ranges"] = true
		}
	}

	theme := defaultTheme
	strs := []string{}
	var st *styles
	for _, r := range rels {
		switch {
		case strings.HasSuffix(r.Type, "/sharedStrings"):
			if b, err := read(target(r)); err == nil {
				strs = parseSharedStrings(b)
			}
		case strings.HasSuffix(r.Type, "/theme"):
			if b, err := read(target(r)); err == nil {
				theme = parseTheme(b)
			}
		}
	}
	for _, r := range rels {
		if strings.HasSuffix(r.Type, "/styles") {
			if b, err := read(target(r)); err == nil {
				st = parseStyles(b, theme)
			}
		}
	}
	if st == nil {
		st = &styles{}
	}

	wb := &Workbook{}
	total := 0
	for _, s := range wbDoc.Sheets {
		r, ok := rels[s.RID]
		if !ok {
			continue
		}
		if !strings.HasSuffix(r.Type, "/worksheet") {
			unsupported["charts"] = true // chart sheets and the like
			continue
		}
		if s.State == "hidden" || s.State == "veryHidden" {
			unsupported["hidden sheets"] = true
		}
		b, err := read(target(r))
		if err != nil {
			return nil, nil, err
		}
		sh, feats, err := parseSheet(b, strs, st, MaxCells-total)
		if err != nil {
			return nil, nil, err
		}
		for _, f := range feats {
			unsupported[f] = true
		}
		total += len(sh.Cells)
		sh.Name = s.Name
		wb.Sheets = append(wb.Sheets, sh)
		if len(wb.Sheets) > maxSheets {
			return nil, nil, errors.New("the file has too many sheets")
		}
	}
	if len(wb.Sheets) == 0 {
		wb = Empty()
	}
	var list Unsupported
	for f := range unsupported {
		list = append(list, f)
	}
	sort.Strings(list)
	return wb, list, nil
}

type rel struct {
	ID     string `xml:"Id,attr"`
	Type   string `xml:"Type,attr"`
	Target string `xml:"Target,attr"`
	Mode   string `xml:"TargetMode,attr"`
}

func parseRels(b []byte) []rel {
	var doc struct {
		Rels []rel `xml:"Relationship"`
	}
	xml.Unmarshal(b, &doc)
	return doc.Rels
}

// --- shared strings ---

func parseSharedStrings(b []byte) []string {
	d := xml.NewDecoder(bytes.NewReader(b))
	var out []string
	var cur strings.Builder
	inSI, inT, inRPh := false, false, false
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "t":
				inT = true
			case "rPh": // phonetic hints are not part of the text
				inRPh = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				inSI = false
				out = append(out, cur.String())
			case "t":
				inT = false
			case "rPh":
				inRPh = false
			}
		case xml.CharData:
			if inSI && inT && !inRPh {
				cur.Write(t)
			}
		}
	}
	return out
}

// --- themes and colours ---

// Office default theme colours (lt1, dk1, lt2, dk2, accent1..6, hlink, folHlink).
var defaultTheme = []string{"FFFFFF", "000000", "E7E6E6", "44546A", "4472C4", "ED7D31", "A5A5A5", "FFC000", "5B9BD5", "70AD47", "0563C1", "954F72"}

func parseTheme(b []byte) []string {
	var doc struct {
		Scheme struct {
			Items []struct {
				XMLName xml.Name
				Srgb    struct {
					Val string `xml:"val,attr"`
				} `xml:"srgbClr"`
				Sys struct {
					Last string `xml:"lastClr,attr"`
				} `xml:"sysClr"`
			} `xml:",any"`
		} `xml:"themeElements>clrScheme"`
	}
	if xml.Unmarshal(b, &doc) != nil {
		return defaultTheme
	}
	byName := map[string]string{}
	for _, it := range doc.Scheme.Items {
		v := it.Srgb.Val
		if v == "" {
			v = it.Sys.Last
		}
		byName[it.XMLName.Local] = v
	}
	// Excel's theme index swaps the first two pairs.
	order := []string{"lt1", "dk1", "lt2", "dk2", "accent1", "accent2", "accent3", "accent4", "accent5", "accent6", "hlink", "folHlink"}
	out := make([]string, len(order))
	for i, n := range order {
		out[i] = byName[n]
		if out[i] == "" {
			out[i] = defaultTheme[i]
		}
	}
	return out
}

var indexedColors = []string{
	"000000", "FFFFFF", "FF0000", "00FF00", "0000FF", "FFFF00", "FF00FF", "00FFFF",
	"000000", "FFFFFF", "FF0000", "00FF00", "0000FF", "FFFF00", "FF00FF", "00FFFF",
	"800000", "008000", "000080", "808000", "800080", "008080", "C0C0C0", "808080",
	"9999FF", "993366", "FFFFCC", "CCFFFF", "660066", "FF8080", "0066CC", "CCCCFF",
	"000080", "FF00FF", "FFFF00", "00FFFF", "800080", "800000", "008080", "0000FF",
	"00CCFF", "CCFFFF", "CCFFCC", "FFFF99", "99CCFF", "FF99CC", "CC99FF", "FFCC99",
	"3366FF", "33CCCC", "99CC00", "FFCC00", "FF9900", "FF6600", "666699", "969696",
	"003366", "339966", "003300", "333300", "993300", "993366", "333399", "333333",
}

type xBorder struct {
	Style string  `xml:"style,attr"`
	Color *xColor `xml:"color"`
}

type xColor struct {
	RGB     string  `xml:"rgb,attr"`
	Theme   *int    `xml:"theme,attr"`
	Indexed *int    `xml:"indexed,attr"`
	Tint    float64 `xml:"tint,attr"`
	Auto    string  `xml:"auto,attr"`
}

func (c *xColor) hex(theme []string) string {
	if c == nil {
		return ""
	}
	var rgb string
	switch {
	case len(c.RGB) == 8:
		rgb = c.RGB[2:]
	case len(c.RGB) == 6:
		rgb = c.RGB
	case c.Theme != nil && *c.Theme >= 0 && *c.Theme < len(theme):
		rgb = theme[*c.Theme]
	case c.Indexed != nil && *c.Indexed >= 0 && *c.Indexed < len(indexedColors):
		rgb = indexedColors[*c.Indexed]
	default:
		return ""
	}
	if len(rgb) != 6 {
		return ""
	}
	if c.Tint != 0 {
		rgb = applyTint(rgb, c.Tint)
	}
	return "#" + strings.ToLower(rgb)
}

// applyTint lightens (tint > 0) or darkens (tint < 0) a colour the way
// Excel does, in HSL space.
func applyTint(rgb string, tint float64) string {
	v, err := strconv.ParseUint(rgb, 16, 32)
	if err != nil {
		return rgb
	}
	r, g, b := float64(v>>16&255)/255, float64(v>>8&255)/255, float64(v&255)/255
	mx, mn := math.Max(r, math.Max(g, b)), math.Min(r, math.Min(g, b))
	l := (mx + mn) / 2
	var h, s float64
	if mx != mn {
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
		h /= 6
	}
	if tint < 0 {
		l = l * (1 + tint)
	} else {
		l = l*(1-tint) + tint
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
	if s == 0 {
		r, g, b = l, l, l
	} else {
		var q float64
		if l < 0.5 {
			q = l * (1 + s)
		} else {
			q = l + s - l*s
		}
		p := 2*l - q
		r, g, b = hue(p, q, h+1.0/3), hue(p, q, h), hue(p, q, h-1.0/3)
	}
	to := func(x float64) uint64 { return uint64(math.Round(math.Max(0, math.Min(1, x)) * 255)) }
	return fmt.Sprintf("%02X%02X%02X", to(r), to(g), to(b))
}

// --- styles ---

type styles struct {
	xfs []*Style
}

func parseStyles(b []byte, theme []string) *styles {
	var doc struct {
		NumFmts []struct {
			ID   int    `xml:"numFmtId,attr"`
			Code string `xml:"formatCode,attr"`
		} `xml:"numFmts>numFmt"`
		Fonts []struct {
			B *struct {
				Val string `xml:"val,attr"`
			} `xml:"b"`
			I *struct {
				Val string `xml:"val,attr"`
			} `xml:"i"`
			U *struct {
				Val string `xml:"val,attr"`
			} `xml:"u"`
			Strike *struct {
				Val string `xml:"val,attr"`
			} `xml:"strike"`
			Sz struct {
				Val float64 `xml:"val,attr"`
			} `xml:"sz"`
			Color *xColor `xml:"color"`
			Name  struct {
				Val string `xml:"val,attr"`
			} `xml:"name"`
		} `xml:"fonts>font"`
		Fills []struct {
			Pattern struct {
				Type string  `xml:"patternType,attr"`
				Fg   *xColor `xml:"fgColor"`
			} `xml:"patternFill"`
		} `xml:"fills>fill"`
		Borders []struct {
			Left   xBorder `xml:"left"`
			Right  xBorder `xml:"right"`
			Top    xBorder `xml:"top"`
			Bottom xBorder `xml:"bottom"`
		} `xml:"borders>border"`
		Xfs []struct {
			NumFmt int `xml:"numFmtId,attr"`
			Font   int `xml:"fontId,attr"`
			Fill   int `xml:"fillId,attr"`
			Border int `xml:"borderId,attr"`
			Align  *struct {
				H    string `xml:"horizontal,attr"`
				V    string `xml:"vertical,attr"`
				Wrap string `xml:"wrapText,attr"`
			} `xml:"alignment"`
		} `xml:"cellXfs>xf"`
	}
	if xml.Unmarshal(b, &doc) != nil {
		return &styles{}
	}
	codes := map[int]string{}
	for id, c := range builtinFormats {
		codes[id] = c
	}
	for _, f := range doc.NumFmts {
		codes[f.ID] = f.Code
	}
	on := func(p *struct {
		Val string `xml:"val,attr"`
	}) bool {
		return p != nil && p.Val != "0" && p.Val != "false" && p.Val != "none"
	}
	defaultFont, defaultSize := "Calibri", 11.0
	if len(doc.Fonts) > 0 {
		if doc.Fonts[0].Name.Val != "" {
			defaultFont = doc.Fonts[0].Name.Val
		}
		if doc.Fonts[0].Sz.Val > 0 {
			defaultSize = doc.Fonts[0].Sz.Val
		}
	}
	st := &styles{}
	for _, x := range doc.Xfs {
		s := &Style{}
		if code := codes[x.NumFmt]; code != "" && code != "General" {
			s.NumFmt = code
		}
		if x.Font >= 0 && x.Font < len(doc.Fonts) {
			f := doc.Fonts[x.Font]
			s.Bold, s.Italic, s.Strike = on(f.B), on(f.I), on(f.Strike)
			s.Underline = f.U != nil && f.U.Val != "none"
			// The default text colour (black, or theme colour dk1) is not a style.
			if c := f.Color.hex(theme); c != "" && c != "#000000" && !(f.Color.Theme != nil && *f.Color.Theme == 1 && f.Color.Tint == 0) {
				s.Color = c
			}
			if f.Sz.Val > 0 && f.Sz.Val != defaultSize {
				s.FontSize = f.Sz.Val
			}
			if f.Name.Val != "" && f.Name.Val != defaultFont {
				s.FontName = f.Name.Val
			}
		}
		if x.Fill >= 0 && x.Fill < len(doc.Fills) {
			p := doc.Fills[x.Fill].Pattern
			if p.Type == "solid" {
				s.Fill = p.Fg.hex(theme)
			}
		}
		if x.Border >= 0 && x.Border < len(doc.Borders) {
			bd := doc.Borders[x.Border]
			norm := func(v string) string {
				switch v {
				case "", "none":
					return ""
				case "thin", "medium", "thick", "dashed", "dotted", "double", "hair":
					return v
				case "mediumDashed", "dashDot", "mediumDashDot", "dashDotDot", "mediumDashDotDot", "slantDashDot":
					return "dashed"
				}
				return "thin"
			}
			s.BorderL, s.BorderR, s.BorderT, s.BorderB = norm(bd.Left.Style), norm(bd.Right.Style), norm(bd.Top.Style), norm(bd.Bottom.Style)
			for _, c := range []*xColor{bd.Left.Color, bd.Right.Color, bd.Top.Color, bd.Bottom.Color} {
				if h := c.hex(theme); h != "" && h != "#000000" {
					s.BorderClr = h
					break
				}
			}
		}
		if a := x.Align; a != nil {
			switch a.H {
			case "left", "center", "right":
				s.HAlign = a.H
			case "centerContinuous":
				s.HAlign = "center"
			}
			switch a.V {
			case "top", "center":
				s.VAlign = a.V
			}
			s.Wrap = a.Wrap == "1" || a.Wrap == "true"
		}
		if s.empty() {
			s = nil
		}
		st.xfs = append(st.xfs, s)
	}
	return st
}

// --- worksheets ---

type xCell struct {
	R  string `xml:"r,attr"`
	S  int    `xml:"s,attr"`
	T  string `xml:"t,attr"`
	F  *xF    `xml:"f"`
	V  string `xml:"v"`
	Is *struct {
		T  string `xml:"t"`
		Rs []struct {
			T string `xml:"t"`
		} `xml:"r"`
	} `xml:"is"`
}

type xF struct {
	Text string `xml:",chardata"`
	T    string `xml:"t,attr"`
	Ref  string `xml:"ref,attr"`
	Si   string `xml:"si,attr"`
}

type sharedFormula struct {
	r, c int
	text string
}

func parseSheet(b []byte, strs []string, st *styles, budget int) (*Sheet, []string, error) {
	sh := &Sheet{Cells: map[string]string{}, Values: map[string]any{}, Styles: map[string]*Style{}, Cols: map[string]int{}, Rows: map[string]int{}}
	var feats []string
	shared := map[string]sharedFormula{}
	d := xml.NewDecoder(bytes.NewReader(b))
	row, col := -1, -1
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reading a sheet: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "pane":
			var p struct {
				X     float64 `xml:"xSplit,attr"`
				Y     float64 `xml:"ySplit,attr"`
				State string  `xml:"state,attr"`
			}
			d.DecodeElement(&p, &se)
			if p.State == "frozen" || p.State == "frozenSplit" {
				sh.FreezeRows, sh.FreezeCols = int(p.Y), int(p.X)
			}
		case "col":
			var c struct {
				Min, Max int
				Width    float64 `xml:"width,attr"`
				Custom   string  `xml:"customWidth,attr"`
			}
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "min":
					c.Min, _ = strconv.Atoi(a.Value)
				case "max":
					c.Max, _ = strconv.Atoi(a.Value)
				case "width":
					c.Width, _ = strconv.ParseFloat(a.Value, 64)
				}
			}
			if c.Min >= 1 && c.Max >= c.Min && c.Width > 0 {
				if c.Max-c.Min > 255 {
					c.Max = c.Min + 255 // "all remaining columns": only the first ones matter
				}
				px := int(math.Round(c.Width*7 + 5))
				if px != 100 {
					for i := c.Min; i <= c.Max && i <= MaxCols; i++ {
						sh.Cols[strconv.Itoa(i-1)] = px
					}
				}
			}
		case "row":
			row++
			col = -1
			var ht float64
			custom := false
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "r":
					if n, err := strconv.Atoi(a.Value); err == nil && n >= 1 {
						row = n - 1
					}
				case "ht":
					ht, _ = strconv.ParseFloat(a.Value, 64)
				case "customHeight":
					custom = a.Value == "1" || a.Value == "true"
				}
			}
			if custom && ht > 0 {
				sh.Rows[strconv.Itoa(row)] = int(math.Round(ht * 4 / 3))
			}
		case "c":
			var c xCell
			if err := d.DecodeElement(&c, &se); err != nil {
				return nil, nil, fmt.Errorf("reading a sheet: %w", err)
			}
			r, cc := row, col+1
			if c.R != "" {
				if pr, pc, ok := ParseRef(c.R); ok {
					r, cc = pr, pc
				}
			}
			col = cc
			if r < 0 || r >= MaxRows || cc >= MaxCols {
				continue
			}
			key := Key(r, cc)
			if c.S > 0 && c.S < len(st.xfs) && st.xfs[c.S] != nil {
				s := *st.xfs[c.S]
				sh.Styles[key] = &s
			}
			raw, val, ok := cellContent(&c, strs, r, cc, shared)
			if !ok {
				continue
			}
			if len(sh.Cells) >= budget {
				return nil, nil, fmt.Errorf("the spreadsheet has more than %d cells", MaxCells)
			}
			sh.Cells[key] = raw
			if val != nil {
				sh.Values[key] = val
			}
		case "mergeCell":
			for _, a := range se.Attr {
				if a.Name.Local == "ref" {
					x, y, ok := strings.Cut(a.Value, ":")
					r1, c1, ok1 := ParseRef(x)
					r2, c2, ok2 := ParseRef(y)
					if ok && ok1 && ok2 {
						sh.Merges = append(sh.Merges, Merge{min(r1, r2), min(c1, c2), max(r1, r2), max(c1, c2)}.String())
					}
				}
			}
		case "conditionalFormatting":
			feats = append(feats, "conditional formatting")
			d.Skip()
		case "dataValidations":
			feats = append(feats, "data validation")
			d.Skip()
		case "hyperlinks":
			feats = append(feats, "links")
			d.Skip()
		case "sheetProtection":
			feats = append(feats, "sheet protection")
		case "autoFilter":
			feats = append(feats, "filters")
			d.Skip()
		case "drawing", "legacyDrawing":
			// pictures / notes: reported from the package contents
		}
	}
	return sh, feats, nil
}

// cellContent turns a cell into the raw input and the cached value.
func cellContent(c *xCell, strs []string, r, col int, shared map[string]sharedFormula) (string, any, bool) {
	var value any
	text := ""
	switch c.T {
	case "s":
		i, err := strconv.Atoi(strings.TrimSpace(c.V))
		if err == nil && i >= 0 && i < len(strs) {
			text = strs[i]
		}
		value = text
	case "inlineStr":
		if c.Is != nil {
			text = c.Is.T
			for _, r := range c.Is.Rs {
				text += r.T
			}
		}
		value = text
	case "str":
		value = c.V
		text = c.V
	case "b":
		value = strings.TrimSpace(c.V) == "1"
	case "e":
		value = map[string]any{"e": strings.TrimSpace(c.V)}
	default: // number (also "n" and "d")
		if v := strings.TrimSpace(c.V); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				value = f
			} else if c.T == "d" {
				value = v
			}
		}
	}

	if c.F != nil {
		f := c.F.Text
		if c.F.T == "shared" && c.F.Si != "" {
			if strings.TrimSpace(f) != "" {
				shared[c.F.Si] = sharedFormula{r, col, f}
			} else if m, ok := shared[c.F.Si]; ok {
				f = ShiftRefs(m.text, r-m.r, col-m.c)
			}
		}
		if strings.TrimSpace(f) != "" {
			return "=" + strings.TrimPrefix(f, "="), value, true
		}
	}
	switch v := value.(type) {
	case nil:
		return "", nil, false
	case float64:
		return fmtNum(v), nil, true
	case bool:
		if v {
			return "TRUE", nil, true
		}
		return "FALSE", nil, true
	case map[string]any:
		e, _ := v["e"].(string)
		return "'" + e, nil, true
	}
	if text == "" {
		return "", nil, false
	}
	// Text that would otherwise be read as a number, boolean or formula.
	if kind, _, _ := literal(text); kind != "s" || strings.HasPrefix(text, "=") || strings.HasPrefix(text, "'") {
		return "'" + text, nil, true
	}
	return text, nil, true
}

var refRe = regexp.MustCompile(`(\$?)([A-Za-z]{1,3})(\$?)(\d{1,7})`)

// ShiftRefs moves the relative references of a formula by dr rows and dc
// columns (used to expand Excel's shared formulas). String literals and
// function names are left alone.
func ShiftRefs(f string, dr, dc int) string {
	var b strings.Builder
	inStr := false
	i := 0
	for i < len(f) {
		ch := f[i]
		if ch == '"' {
			inStr = !inStr
			b.WriteByte(ch)
			i++
			continue
		}
		if inStr {
			b.WriteByte(ch)
			i++
			continue
		}
		if ch == '\'' { // quoted sheet name
			j := strings.IndexByte(f[i+1:], '\'')
			if j < 0 {
				b.WriteString(f[i:])
				break
			}
			b.WriteString(f[i : i+j+2])
			i += j + 2
			continue
		}
		prevWord := i > 0 && (isWordChar(f[i-1]) || f[i-1] == '.')
		if !prevWord {
			if m := refRe.FindStringSubmatchIndex(f[i:]); m != nil && m[0] == 0 {
				end := i + m[1]
				if end < len(f) && (isWordChar(f[end]) || f[end] == '(' || f[end] == '!') {
					// part of a name, a function or a sheet name
				} else {
					s := f[i:end]
					sm := refRe.FindStringSubmatch(s)
					r, c, _ := ParseRef(sm[2] + sm[4])
					if sm[3] == "" {
						r += dr
					}
					if sm[1] == "" {
						c += dc
					}
					if r < 0 || c < 0 {
						b.WriteString("#REF!")
					} else {
						b.WriteString(sm[1] + ColName(c) + sm[3] + strconv.Itoa(r+1))
					}
					i = end
					continue
				}
			}
		}
		b.WriteByte(ch)
		i++
	}
	return b.String()
}

func isWordChar(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}
