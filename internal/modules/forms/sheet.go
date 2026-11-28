package forms

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"talanor/internal/modules/sheets/xlsx"
	"talanor/internal/server"
)

// Responses are appended to an .xlsx file of the form's owner: one row per
// response below a header row (Submitted, [User,] one column per question,
// matched by the question text, new questions get new columns at the end).
// The file is read, extended and written back, so other sheets, formatting
// and formulas stay. Files with features the workbook model cannot keep
// (charts, pivot tables, …) are never overwritten: the responses wait in the
// database and the form shows why.

const maxFile = 64 << 20

// excelTime is t as an Excel serial date in loc.
func excelTime(t time.Time, loc *time.Location) float64 {
	t = t.In(loc)
	wall := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	return float64(wall.Sub(time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC))) / float64(24*time.Hour)
}

// textCell keeps an answer as text: a leading apostrophe stops "007",
// "TRUE" or "=1+1" from being read as a number, boolean or formula.
func textCell(v string) string {
	if v == "" {
		return ""
	}
	return "'" + v
}

type pending struct {
	id      int64
	created time.Time
	user    string
	answers Answers
}

// appendRows adds the responses to the workbook (nil = new file).
func appendRows(wb *xlsx.Workbook, sheetName string, f *form, rows []pending, loc *time.Location) (*xlsx.Workbook, error) {
	if wb == nil {
		wb = &xlsx.Workbook{}
	}
	if sheetName == "" {
		sheetName = "Responses"
	}
	var sh *xlsx.Sheet
	for _, s := range wb.Sheets {
		if strings.EqualFold(s.Name, sheetName) {
			sh = s
		}
	}
	if sh == nil {
		sh = &xlsx.Sheet{Name: sheetName}
		wb.Sheets = append(wb.Sheets, sh)
	}
	if sh.Cells == nil {
		sh.Cells = map[string]string{}
	}
	if sh.Styles == nil {
		sh.Styles = map[string]*xlsx.Style{}
	}
	if sh.Cols == nil {
		sh.Cols = map[string]int{}
	}

	// Columns by header text.
	cols := map[string]int{}
	maxRow, maxCol := 0, -1
	for k, v := range sh.Cells {
		r, c, ok := xlsx.ParseKey(k)
		if !ok || v == "" {
			continue
		}
		if r > maxRow {
			maxRow = r
		}
		if r == 0 {
			if c > maxCol {
				maxCol = c
			}
			h := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(v, "'")))
			if _, dup := cols[h]; !dup {
				cols[h] = c
			}
		}
	}
	empty := len(sh.Cells) == 0
	col := func(header string, width int) int {
		h := strings.ToLower(strings.TrimSpace(header))
		if c, ok := cols[h]; ok {
			return c
		}
		maxCol++
		cols[h] = maxCol
		k := xlsx.Key(0, maxCol)
		sh.Cells[k] = textCell(header)
		sh.Styles[k] = &xlsx.Style{Bold: true}
		sh.Cols[strconv.Itoa(maxCol)] = width
		return maxCol
	}
	cSubmitted := col("Submitted", 140)
	cUser := -1
	if f.Access == "users" {
		cUser = col("User", 110)
	}
	qs := f.Def.Questions()
	qcols := make([]int, len(qs))
	for i := range qs {
		qcols[i] = col(headerName(qs, i), 180)
	}
	if empty {
		sh.FreezeRows = 1
	}
	r := maxRow + 1
	for _, p := range rows {
		k := xlsx.Key(r, cSubmitted)
		sh.Cells[k] = strconv.FormatFloat(excelTime(p.created, loc), 'f', 6, 64)
		sh.Styles[k] = &xlsx.Style{NumFmt: "yyyy-mm-dd hh:mm"}
		if cUser >= 0 {
			sh.Cells[xlsx.Key(r, cUser)] = textCell(p.user)
		}
		for i, q := range qs {
			v := q.cell(p.answers[q.ID])
			if v == "" {
				continue
			}
			if q.Type == "number" || q.Type == "scale" {
				if n, err := strconv.ParseFloat(strings.ReplaceAll(v, ",", "."), 64); err == nil {
					sh.Cells[xlsx.Key(r, qcols[i])] = strconv.FormatFloat(n, 'f', -1, 64)
					continue
				}
			}
			sh.Cells[xlsx.Key(r, qcols[i])] = textCell(v)
		}
		r++
	}
	return wb, nil
}

// headerName is the column header of question i: its text, numbered when
// an earlier question has the same text.
func headerName(qs []Question, i int) string {
	name, n := qs[i].Label, 1
	for j := 0; j < i; j++ {
		if strings.EqualFold(qs[j].Label, qs[i].Label) {
			n++
		}
	}
	if n > 1 {
		name += " (" + strconv.Itoa(n) + ")"
	}
	return name
}

// writeResponses appends the responses to the form's file, creating it when
// needed. It returns the file it wrote.
func (m *Module) writeResponses(owner *server.User, f *form, rows []pending) (*server.FileRef, error) {
	files := m.h.Files(owner)
	var ref *server.FileRef
	if f.FileID != 0 {
		if r, err := files.ByID(f.FileID); err == nil && r.Path == f.Target {
			ref = r
		}
	}
	if ref == nil {
		ref, _ = files.Stat(f.Target)
	}
	var wb *xlsx.Workbook
	if ref != nil {
		if !ref.CanWrite {
			return nil, errors.New("the file " + f.Target + " can't be changed (read-only share)")
		}
		data, err := files.Read(ref, maxFile)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %v", f.Target, err)
		}
		var unsupported xlsx.Unsupported
		if wb, unsupported, err = xlsx.Decode(data); err != nil {
			return nil, fmt.Errorf("%s: %v", f.Target, err)
		}
		if len(unsupported) > 0 {
			return nil, fmt.Errorf("%s has %s, which would be lost; choose another file for the responses", f.Target, strings.Join(unsupported, ", "))
		}
	}
	wb, err := appendRows(wb, f.Sheet, f, rows, m.h.UserTimezone(owner))
	if err != nil {
		return nil, err
	}
	data, err := xlsx.Encode(wb)
	if err != nil {
		return nil, err
	}
	if ref != nil {
		return files.Write(ref, data, "forms")
	}
	return files.Create(path.Dir(f.Target), path.Base(f.Target), data, true)
}

// cleanTarget checks the path of the results file.
func cleanTarget(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("please choose a file for the responses")
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = path.Clean(p)
	if !strings.HasSuffix(strings.ToLower(p), ".xlsx") {
		p += ".xlsx"
	}
	if strings.Contains(p, "\\") || len(p) > 1000 || path.Base(p) == ".xlsx" {
		return "", errors.New("this is not a valid file path")
	}
	return p, nil
}
