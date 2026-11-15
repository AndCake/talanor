package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"reflect"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	wb := &Workbook{Sheets: []*Sheet{
		{
			Name: "Budget",
			Cells: map[string]string{
				"0:0": "Item", "0:1": "Qty", "0:2": "Price", "0:3": "Total",
				"1:0": "Apples & <pears>", "1:1": "3", "1:2": "1.2", "1:3": "=B2*C2",
				"2:0": "'00123", "2:1": "TRUE", "2:2": "15%", "2:3": `=IF(B3,"yes","no")`,
				"3:0": "  spaced  ", "3:3": "=1/0",
			},
			Values: map[string]any{"1:3": 3.6, "2:3": "yes", "3:3": map[string]any{"e": "#DIV/0!"}},
			Styles: map[string]*Style{
				"0:0": {Bold: true, Fill: "#ddeeff", HAlign: "center", BorderB: "medium", BorderClr: "#112233"},
				"1:2": {NumFmt: "#,##0.00 €", Color: "#c00000", Italic: true},
				"4:4": {Fill: "#ffff00"}, // formatted empty cell
				"1:0": {Wrap: true, VAlign: "top", FontSize: 14, FontName: "Arial", Underline: true, Strike: true},
			},
			Cols:       map[string]int{"0": 180, "3": 75},
			Rows:       map[string]int{"0": 32},
			Merges:     []string{"5:0:5:3"},
			FreezeRows: 1,
		},
		{Name: "Notes/[x]", Cells: map[string]string{"0:0": "second sheet"}},
	}}
	data, err := Encode(wb)
	if err != nil {
		t.Fatal(err)
	}
	got, unsupported, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(unsupported) != 0 {
		t.Fatalf("unsupported: %v", unsupported)
	}
	if len(got.Sheets) != 2 || got.Sheets[1].Name != "Notesx" || got.Sheets[1].Cells["0:0"] != "second sheet" {
		t.Fatalf("sheets: %+v", got.Sheets[1])
	}
	s := got.Sheets[0]
	want := map[string]string{
		"0:0": "Item", "1:0": "Apples & <pears>", "1:1": "3", "1:2": "1.2", "1:3": "=B2*C2",
		"2:0": "'00123", "2:1": "TRUE", "2:2": "0.15", "2:3": `=IF(B3,"yes","no")`, "3:0": "  spaced  ", "3:3": "=1/0",
	}
	for k, v := range want {
		if s.Cells[k] != v {
			t.Errorf("cell %s: got %q, want %q", k, s.Cells[k], v)
		}
	}
	if s.Values["1:3"] != 3.6 || s.Values["2:3"] != "yes" || !reflect.DeepEqual(s.Values["3:3"], map[string]any{"e": "#DIV/0!"}) {
		t.Errorf("values: %v", s.Values)
	}
	if st := s.Styles["0:0"]; st == nil || !st.Bold || st.Fill != "#ddeeff" || st.HAlign != "center" || st.BorderB != "medium" || st.BorderClr != "#112233" {
		t.Errorf("header style: %+v", st)
	}
	if st := s.Styles["1:2"]; st == nil || st.NumFmt != "#,##0.00 €" || st.Color != "#c00000" || !st.Italic {
		t.Errorf("price style: %+v", st)
	}
	if st := s.Styles["1:0"]; st == nil || !st.Wrap || st.VAlign != "top" || st.FontSize != 14 || st.FontName != "Arial" || !st.Underline || !st.Strike {
		t.Errorf("text style: %+v", st)
	}
	if st := s.Styles["2:2"]; st == nil || st.NumFmt != "0%" {
		t.Errorf("percent input should get a percent format: %+v", st)
	}
	if st := s.Styles["4:4"]; st == nil || st.Fill != "#ffff00" {
		t.Errorf("empty formatted cell: %+v", st)
	}
	if s.Cols["0"] != 180 || s.Cols["3"] != 75 || s.Rows["0"] != 32 {
		t.Errorf("sizes: %v %v", s.Cols, s.Rows)
	}
	if !reflect.DeepEqual(s.Merges, []string{"5:0:5:3"}) || s.FreezeRows != 1 || s.FreezeCols != 0 {
		t.Errorf("merges/freeze: %v %d %d", s.Merges, s.FreezeRows, s.FreezeCols)
	}
}

func TestEmptyWorkbook(t *testing.T) {
	data, err := Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	wb, _, err := Decode(data)
	if err != nil || len(wb.Sheets) != 1 || wb.Sheets[0].Name != "Sheet1" {
		t.Fatalf("%v %+v", err, wb)
	}
}

// zipOf builds an .xlsx-like package from parts.
func zipOf(t *testing.T, parts map[string]string) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, content := range parts {
		w, _ := z.Create(name)
		w.Write([]byte(content))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A file the way Excel writes it: shared formulas, theme colours with tint,
// built-in date format, inline strings, absolute relationship targets.
func excelLike(extra map[string]string) map[string]string {
	parts := map[string]string{
		"_rels/.rels":     `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`,
		"xl/workbook.xml": `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Data" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="/xl/worksheets/sheet1.xml"/>
<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>
<Relationship Id="rId4" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="theme/theme1.xml"/></Relationships>`,
		"xl/sharedStrings.xml": `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>Name</t></si><si><r><t>Rich </t></r><r><rPr><b/></rPr><t>text</t></r></si><si><t>123</t></si></sst>`,
		"xl/theme/theme1.xml": `<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><a:themeElements><a:clrScheme name="x">
<a:dk1><a:sysClr val="windowText" lastClr="000000"/></a:dk1><a:lt1><a:sysClr val="window" lastClr="FFFFFF"/></a:lt1>
<a:dk2><a:srgbClr val="1F497D"/></a:dk2><a:lt2><a:srgbClr val="EEECE1"/></a:lt2><a:accent1><a:srgbClr val="4F81BD"/></a:accent1>
</a:clrScheme></a:themeElements></a:theme>`,
		"xl/styles.xml": `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
<fonts count="2"><font><sz val="11"/><color theme="1"/><name val="Calibri"/></font><font><b/><sz val="11"/><color theme="0"/><name val="Calibri"/></font></fonts>
<fills count="3"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill><fill><patternFill patternType="solid"><fgColor theme="4" tint="0.39997558519241921"/></patternFill></fill></fills>
<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>
<cellXfs count="3"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/><xf numFmtId="0" fontId="1" fillId="2" borderId="0" applyFont="1" applyFill="1"/><xf numFmtId="14" fontId="0" fillId="0" borderId="0" applyNumberFormat="1"/></cellXfs>
</styleSheet>`,
		"xl/worksheets/sheet1.xml": `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
<sheetViews><sheetView workbookViewId="0"><pane xSplit="1" ySplit="1" topLeftCell="B2" state="frozen"/></sheetView></sheetViews>
<cols><col min="1" max="1" width="20.7109375" customWidth="1"/><col min="3" max="16384" width="9.140625"/></cols>
<sheetData>
<row r="1"><c r="A1" s="1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c><c r="C1" t="s"><v>2</v></c></row>
<row r="2"><c r="A2"><v>10</v></c><c r="B2"><f t="shared" ref="B2:B4" si="0">A2*2+$A$2</f><v>30</v></c><c r="C2" s="2"><v>45000</v></c></row>
<row r="3"><c r="A3"><v>0.1</v></c><c r="B3"><f t="shared" si="0"/><v>10.2</v></c><c r="C3" t="inlineStr"><is><t>inline</t></is></c></row>
<row r="4" ht="30" customHeight="1"><c r="A4"><v>3.0000000000000004</v></c><c r="B4"><f t="shared" si="0"/><v>16</v></c><c r="D4" t="str"><f>"x"&amp;A2</f><v>x10</v></c></row>
</sheetData><mergeCells count="1"><mergeCell ref="E1:F2"/></mergeCells></worksheet>`,
	}
	for k, v := range extra {
		parts[k] = v
	}
	return parts
}

func TestDecodeExcelFile(t *testing.T) {
	wb, unsupported, err := Decode(zipOf(t, excelLike(nil)))
	if err != nil {
		t.Fatal(err)
	}
	if len(unsupported) != 0 {
		t.Fatalf("unsupported: %v", unsupported)
	}
	s := wb.Sheets[0]
	want := map[string]string{
		"0:0": "Name", "0:1": "Rich text", "0:2": "'123",
		"1:0": "10", "1:1": "=A2*2+$A$2", "1:2": "45000",
		"2:0": "0.1", "2:1": "=A3*2+$A$2", "2:2": "inline",
		"3:0": "3.0000000000000004", "3:1": "=A4*2+$A$2", "3:3": `="x"&A2`,
	}
	for k, v := range want {
		if s.Cells[k] != v {
			t.Errorf("cell %s: got %q, want %q", k, s.Cells[k], v)
		}
	}
	if s.Values["1:1"] != 30.0 || s.Values["3:3"] != "x10" {
		t.Errorf("cached values: %v", s.Values)
	}
	if st := s.Styles["0:0"]; st == nil || !st.Bold || st.Color != "#ffffff" || st.Fill != "#95b3d7" {
		t.Errorf("theme colours: %+v", st)
	}
	if st := s.Styles["1:2"]; st == nil || st.NumFmt != "yyyy-mm-dd" {
		t.Errorf("date format: %+v", st)
	}
	if s.FreezeRows != 1 || s.FreezeCols != 1 || s.Cols["0"] != 150 || s.Rows["3"] != 40 {
		t.Errorf("layout: freeze %d/%d cols %v rows %v", s.FreezeRows, s.FreezeCols, s.Cols, s.Rows)
	}
	if !reflect.DeepEqual(s.Merges, []string{"0:4:1:5"}) {
		t.Errorf("merges: %v", s.Merges)
	}
	// Model survives JSON (what the browser sends back).
	b, _ := json.Marshal(wb)
	back, err := DecodeJSON(b)
	if err != nil || back.Sheets[0].Cells["1:1"] != "=A2*2+$A$2" {
		t.Fatalf("json: %v", err)
	}
}

func TestUnsupportedFeatures(t *testing.T) {
	parts := excelLike(map[string]string{
		"xl/charts/chart1.xml":  `<c:chartSpace xmlns:c="x"/>`,
		"xl/vbaProject.bin":     "x",
		"xl/media/image1.png":   "x",
		"xl/pivotTables/p1.xml": "<x/>",
	})
	parts["xl/worksheets/sheet1.xml"] = strings.Replace(parts["xl/worksheets/sheet1.xml"], `</worksheet>`,
		`<conditionalFormatting sqref="A1"><cfRule type="cellIs"/></conditionalFormatting><dataValidations count="1"><dataValidation sqref="A1"/></dataValidations></worksheet>`, 1)
	_, unsupported, err := Decode(zipOf(t, parts))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(unsupported, ", ")
	for _, f := range []string{"charts", "conditional formatting", "data validation", "macros", "pictures or shapes", "pivot tables"} {
		if !strings.Contains(got, f) {
			t.Errorf("missing %q in %q", f, got)
		}
	}
}

func TestShiftRefs(t *testing.T) {
	cases := []struct {
		f      string
		dr, dc int
		want   string
	}{
		{"A2*2+$A$2", 1, 0, "A3*2+$A$2"},
		{"SUM(B2:B10)", 0, 1, "SUM(C2:C10)"},
		{`"A1"&A1&LOG10(A1)`, 1, 1, `"A1"&B2&LOG10(B2)`},
		{"Sheet2!A1+'My Sheet'!B$2", 2, 0, "Sheet2!A3+'My Sheet'!B$2"},
		{"A1", -1, 0, "#REF!"},
	}
	for _, c := range cases {
		if got := ShiftRefs(c.f, c.dr, c.dc); got != c.want {
			t.Errorf("ShiftRefs(%q, %d, %d) = %q, want %q", c.f, c.dr, c.dc, got, c.want)
		}
	}
}

func TestRejectsGarbageAndLimits(t *testing.T) {
	if _, _, err := Decode([]byte("not a zip")); err == nil {
		t.Fatal("garbage accepted")
	}
	big := &Sheet{Name: "x", Cells: map[string]string{}}
	for i := 0; i <= MaxCells; i++ {
		big.Cells[Key(i, 0)] = "1"
	}
	if _, err := Encode(&Workbook{Sheets: []*Sheet{big}}); err == nil {
		t.Fatal("too many cells accepted")
	}
}

func TestWellFormed(t *testing.T) {
	data, err := Encode(&Workbook{Sheets: []*Sheet{{Name: "A&B <x>", Cells: map[string]string{"0:0": `a "q" & <b>`, "0:1": `=IF(A1<>"",1,0)`},
		Styles: map[string]*Style{"0:0": {NumFmt: `#,##0 "€"`, Bold: true}}, Merges: []string{"1:0:1:2"}, FreezeRows: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	z, _ := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	for _, f := range z.File {
		rc, _ := f.Open()
		d := xml.NewDecoder(rc)
		for {
			if _, err := d.Token(); err != nil {
				if err.Error() != "EOF" {
					t.Errorf("%s: %v", f.Name, err)
				}
				break
			}
		}
		rc.Close()
	}
}
