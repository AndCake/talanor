// Package xlsx converts between Office Open XML spreadsheets (.xlsx) and
// the workbook model edited in the browser.
//
// The model is deliberately small: cell contents as typed ("12", "text",
// "=SUM(A1:A3)"; a leading apostrophe forces text), the values computed by
// the browser (written as cached results so other programs and previews
// show them without recalculating), cell styles, column widths, row
// heights, merged cells and frozen panes, for any number of sheets.
//
// Reading reports features the model cannot hold (charts, pivot tables,
// macros, …), so the caller can refuse to overwrite such files.
package xlsx

import (
	"fmt"
	"strconv"
	"strings"
)

// Workbook is the editor's model of a spreadsheet file.
type Workbook struct {
	Sheets []*Sheet `json:"sheets"`
}

// Sheet is one tab.
type Sheet struct {
	Name   string            `json:"name"`
	Cells  map[string]string `json:"cells"`            // "row:col" (0-based) -> raw input
	Values map[string]any    `json:"values,omitempty"` // computed results: float64, string, bool or {"e": "#DIV/0!"}
	Styles map[string]*Style `json:"styles,omitempty"`
	Cols   map[string]int    `json:"cols,omitempty"`   // column index -> width in CSS pixels
	Rows   map[string]int    `json:"rows,omitempty"`   // row index -> height in CSS pixels
	Merges []string          `json:"merges,omitempty"` // "r1:c1:r2:c2"
	// Frozen rows / columns at the top / left.
	FreezeRows int `json:"freezeRows,omitempty"`
	FreezeCols int `json:"freezeCols,omitempty"`
}

// Style is the formatting of a cell. Zero values mean "default".
type Style struct {
	Bold      bool    `json:"b,omitempty"`
	Italic    bool    `json:"i,omitempty"`
	Underline bool    `json:"u,omitempty"`
	Strike    bool    `json:"s,omitempty"`
	Color     string  `json:"fc,omitempty"` // "#rrggbb"
	Fill      string  `json:"bg,omitempty"` // "#rrggbb"
	HAlign    string  `json:"ha,omitempty"` // left, center, right
	VAlign    string  `json:"va,omitempty"` // top, center, bottom
	Wrap      bool    `json:"wrap,omitempty"`
	NumFmt    string  `json:"nf,omitempty"` // Excel number format code ("0.00", "yyyy-mm-dd")
	FontSize  float64 `json:"fs,omitempty"` // points
	FontName  string  `json:"fn,omitempty"`
	BorderT   string  `json:"bt,omitempty"` // thin, medium, thick, dashed, dotted, double
	BorderR   string  `json:"br,omitempty"`
	BorderB   string  `json:"bb,omitempty"`
	BorderL   string  `json:"bl,omitempty"`
	BorderClr string  `json:"bc,omitempty"` // "#rrggbb" for all borders
}

func (s *Style) empty() bool { return s == nil || *s == Style{} }

// Limits protecting the server from huge or hostile files.
const (
	MaxCells  = 500000
	MaxRows   = 1048576
	MaxCols   = 16384
	maxSheets = 200
)

// Key returns the model key of a cell.
func Key(r, c int) string { return strconv.Itoa(r) + ":" + strconv.Itoa(c) }

// ParseKey splits a model key.
func ParseKey(k string) (r, c int, ok bool) {
	a, b, found := strings.Cut(k, ":")
	if !found {
		return 0, 0, false
	}
	r, err1 := strconv.Atoi(a)
	c, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil || r < 0 || c < 0 || r >= MaxRows || c >= MaxCols {
		return 0, 0, false
	}
	return r, c, true
}

// ColName returns the letters of a column (0 -> "A").
func ColName(c int) string {
	s := ""
	for c++; c > 0; c = (c - 1) / 26 {
		s = string(rune('A'+(c-1)%26)) + s
	}
	return s
}

// CellRef returns "A1" style references.
func CellRef(r, c int) string { return ColName(c) + strconv.Itoa(r+1) }

// ParseRef parses "A1" / "$A$1" (0-based result).
func ParseRef(ref string) (r, c int, ok bool) {
	ref = strings.ReplaceAll(ref, "$", "")
	i := 0
	for i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z' || i < len(ref) && ref[i] >= 'a' && ref[i] <= 'z' {
		i++
	}
	if i == 0 || i > 3 || i == len(ref) {
		return 0, 0, false
	}
	for _, ch := range strings.ToUpper(ref[:i]) {
		c = c*26 + int(ch-'A'+1)
	}
	n, err := strconv.Atoi(ref[i:])
	if err != nil || n < 1 || n > MaxRows || c > MaxCols {
		return 0, 0, false
	}
	return n - 1, c - 1, true
}

// Merge is a merged range.
type Merge struct{ R1, C1, R2, C2 int }

func parseMerge(s string) (Merge, bool) {
	p := strings.Split(s, ":")
	if len(p) != 4 {
		return Merge{}, false
	}
	var n [4]int
	for i, x := range p {
		v, err := strconv.Atoi(x)
		if err != nil || v < 0 {
			return Merge{}, false
		}
		n[i] = v
	}
	m := Merge{n[0], n[1], n[2], n[3]}
	if m.R2 < m.R1 || m.C2 < m.C1 || m.R2 >= MaxRows || m.C2 >= MaxCols {
		return Merge{}, false
	}
	return m, true
}

func (m Merge) String() string { return fmt.Sprintf("%d:%d:%d:%d", m.R1, m.C1, m.R2, m.C2) }

// validSheetName makes a name Excel accepts: 1–31 characters, none of []:*?/\.
func validSheetName(name string, taken map[string]bool, n int) string {
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`[]:*?/\`, r) || r < 32 {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	name = strings.Trim(name, "'")
	if r := []rune(name); len(r) > 31 {
		name = string(r[:31])
	}
	if name == "" {
		name = fmt.Sprintf("Sheet%d", n)
	}
	base := name
	for i := 2; taken[strings.ToLower(name)]; i++ {
		suffix := fmt.Sprintf(" (%d)", i)
		r := []rune(base)
		if len(r)+len(suffix) > 31 {
			r = r[:31-len(suffix)]
		}
		name = string(r) + suffix
	}
	taken[strings.ToLower(name)] = true
	return name
}

// Empty returns a workbook with one empty sheet.
func Empty() *Workbook {
	return &Workbook{Sheets: []*Sheet{{Name: "Sheet1", Cells: map[string]string{}}}}
}
