package server

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	zw.Close()
	return buf.Bytes()
}

// testPDF builds a one-page PDF showing text in Helvetica.
func testPDF(text string) []byte {
	stream := fmt.Sprintf("BT /F1 18 Tf 72 720 Td (%s) Tj ET", text)
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

func TestExtractText(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, data, 0o600)
		return p
	}
	cases := []struct {
		name string
		data []byte
		want []string
	}{
		{"a.docx", testZip(t, map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>Quarterly</w:t></w:r><w:r><w:t xml:space="preserve"> report</w:t></w:r></w:p><w:p><w:r><w:t>Second paragraph</w:t></w:r></w:p></w:body></w:document>`,
			"word/footer1.xml": `<w:ftr xmlns:w="w"><w:p><w:r><w:t>Confidential</w:t></w:r></w:p></w:ftr>`}),
			[]string{"Quarterly report\n", "Second paragraph", "Confidential"}},
		{"b.xlsx", testZip(t, map[string]string{"xl/workbook.xml": `<workbook><sheets><sheet name="Budget 2025"/></sheets></workbook>`,
			"xl/sharedStrings.xml":     `<sst><si><t>Rent</t></si><si><t>Travel</t></si></sst>`,
			"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="inlineStr"><is><t>Inline note</t></is></c></row></sheetData></worksheet>`}),
			[]string{"Budget 2025", "Rent", "Travel", "Inline note"}},
		{"c.pptx", testZip(t, map[string]string{"ppt/slides/slide2.xml": `<p:sld xmlns:a="a" xmlns:p="p"><a:p><a:r><a:t>Second slide</a:t></a:r></a:p></p:sld>`,
			"ppt/slides/slide1.xml":           `<p:sld xmlns:a="a" xmlns:p="p"><a:p><a:r><a:t>Welcome</a:t></a:r></a:p></p:sld>`,
			"ppt/notesSlides/notesSlide1.xml": `<p:notes xmlns:a="a" xmlns:p="p"><a:p><a:r><a:t>Speaker notes</a:t></a:r></a:p></p:notes>`}),
			[]string{"Welcome\n", "Second slide", "Speaker notes"}},
		{"d.odt", testZip(t, map[string]string{"content.xml": `<office:document-content xmlns:office="o" xmlns:text="t"><office:body><office:text><text:h>Title</text:h><text:p>Some<text:s/><text:span>styled</text:span> text</text:p></office:text></office:body></office:document-content>`}),
			[]string{"Title\n", "Some styled text"}},
		{"e.md", []byte("# Holiday\n\nPack the sunscreen."), []string{"Pack the sunscreen"}},
		{"f.txt", []byte("Caf\xe9 cr\xe8me"), []string{"Café crème"}},
		{"g.pdf", testPDF("Invoice number 4711"), []string{"Invoice number 4711"}},
	}
	for _, c := range cases {
		got, err := extractText(write(c.name, c.data), c.name)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q does not contain %q", c.name, got, w)
			}
		}
	}
	// Damaged files give no text and no panic.
	for _, name := range []string{"x.docx", "x.pdf", "x.odt"} {
		if got, _ := extractText(write(name, []byte("garbage")), name); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
	if canExtractText("movie.mp4", 10) || !canExtractText("Notes.MD", 10) || canExtractText("big.pdf", 30<<20) {
		t.Error("canExtractText")
	}
}

func TestSnippets(t *testing.T) {
	text := strings.Repeat("filler words here ", 20) + "the Budget for Travel is fixed" + strings.Repeat(" more text", 20)
	got := textSnippet(text, "budget travel", 80)
	if !strings.HasPrefix(got, "…") || !strings.Contains(got, "\x02Budget\x03 for \x02Travel\x03") || !strings.HasSuffix(got, "…") {
		t.Fatalf("snippet: %q", got)
	}
	if h := string(snippetHTML("a <b> \x02c\x03")); h != "a &lt;b&gt; <mark>c</mark>" {
		t.Fatalf("html: %q", h)
	}
	if ftsMatch(`budget "OR" x*`) != `"budget"* "OR"* "x*"*` {
		t.Fatalf("fts: %q", ftsMatch(`budget "OR" x*`))
	}
}

func TestUnifiedSearch(t *testing.T) {
	e := newEnv(t)
	if _, err := e.s.CreateUser("bob", "bobpw", "Bob", ""); err != nil {
		t.Fatal(err)
	}
	dav := "/remote.php/dav/files/alice"
	e.expect("MKCOL", dav+"/Reports", "", nil, 201)
	e.expect("PUT", dav+"/Reports/q3.docx", string(testZip(t, map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>The marmalade budget grew by ten percent.</w:t></w:r></w:p></w:body></w:document>`})), nil, 201)
	e.expect("PUT", dav+"/Reports/scan.pdf", string(testPDF("Marmalade invoice")), nil, 201)
	e.expect("PUT", dav+"/marmalade-recipe.txt", "Oranges and sugar.", nil, 201)
	e.expect("MKCOL", dav+"/Notes", "", nil, 201)
	e.expect("PUT", dav+"/Notes/Shopping.md", "Buy marmalade jars", nil, 201)
	e.as("bob", "bobpw").expect("PUT", "/remote.php/dav/files/bob/secret.txt", "bob's marmalade secret", nil, 201)
	e.expect("PUT", "/remote.php/dav/addressbooks/users/alice/contacts/p.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:p\r\nFN:Paddington Bear\r\nORG:Marmalade Ltd\r\nEMAIL:paddington@example.com\r\nEND:VCARD\r\n", nil, 201)
	start := time.Now().Add(48 * time.Hour).UTC().Format("20060102T150000Z")
	e.expect("PUT", "/remote.php/dav/calendars/alice/personal/m.ics", calendarWith(`
BEGIN:VEVENT
UID:m
DTSTAMP:20240101T000000Z
DTSTART:`+start+`
SUMMARY:Marmalade tasting
LOCATION:Kitchen
END:VEVENT`), nil, 201)
	e.expect("PUT", "/remote.php/dav/calendars/alice/personal/t.ics", calendarWith(`
BEGIN:VTODO
UID:t
DTSTAMP:20240101T000000Z
SUMMARY:Order oranges
DESCRIPTION:for the marmalade
END:VTODO`), nil, 201)
	if n := e.s.indexText(context.Background()); n != 5 {
		t.Fatalf("indexed %d files", n)
	}
	if n := e.s.indexText(context.Background()); n != 0 {
		t.Fatalf("indexed %d files again", n)
	}

	ck, _ := e.webLogin(t, "alice", "secret")
	anon := e.as("", "")
	page := anon.expect("GET", "/index.php/apps/search/?q=marmalade", "", ck, 200)
	mustContain(t, page,
		"marmalade-recipe.txt",                         // name
		"q3.docx", "The <mark>marmalade</mark> budget", // document text
		"scan.pdf",              // PDF text
		"Shopping.md", "Note ·", // note
		"Paddington Bear", "Marmalade Ltd · paddington@example.com", // contact
		"Marmalade tasting", "· Kitchen", // event
		"Order oranges", "for the <mark>marmalade</mark>", // task
		`href="/index.php/apps/files/?dir=%2FReports&amp;open=q3.docx"`, // opens in Files
	)
	mustNotContain(t, page, "secret.txt") // bob's
	page = anon.expect("GET", "/index.php/apps/search/?q=zzzunknown", "", ck, 200)
	mustContain(t, page, "Nothing found")
	// The search field is on the dashboard, so the app bar has no search icon.
	page = anon.expect("GET", "/index.php/apps/files/", "", ck, 200)
	mustNotContain(t, page, `aria-label="Search"`)
	page = anon.expect("GET", "/index.php/apps/dashboard/", "", ck, 200)
	mustContain(t, page, `action="/index.php/apps/search/"`, `id="db-q"`)

	// Mobile apps: providers and their results.
	b := e.expect("GET", "/ocs/v2.php/search/providers?format=json", "", nil, 200)
	mustContain(t, b, `"id":"files"`, `"id":"contacts"`, `"id":"calendar"`, `"id":"tasks"`)
	b = e.expect("GET", "/ocs/v2.php/search/providers/files/search?term=marmalade&format=json", "", nil, 200)
	mustContain(t, b, `"title":"q3.docx"`, `"subline":"The marmalade budget`, `"title":"marmalade-recipe.txt"`)
	b = e.expect("GET", "/ocs/v2.php/search/providers/contacts/search?term=paddington&format=json", "", nil, 200)
	mustContain(t, b, `"title":"Paddington Bear"`)

	// Deleted and changed files leave the index.
	e.expect("DELETE", dav+"/Reports/q3.docx", "", nil, 204)
	e.expect("PUT", dav+"/Reports/scan.pdf", string(testPDF("Something else")), nil, 204)
	e.s.indexText(context.Background())
	var n int
	e.s.db.QueryRow(`SELECT COUNT(*) FROM file_fts WHERE file_fts MATCH 'marmalade'`).Scan(&n)
	if n != 2 { // the note and bob's secret (the recipe matches by name)
		t.Fatalf("index after delete/change: %d matches", n)
	}
	page = anon.expect("GET", "/index.php/apps/search/?q=budget", "", ck, 200)
	mustNotContain(t, page, "q3.docx")
}
