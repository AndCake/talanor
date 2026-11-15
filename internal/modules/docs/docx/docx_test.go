package docx

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"sort"
	"strings"
	"testing"
)

type memMedia map[string]struct {
	mime string
	data []byte
}

func (m memMedia) Put(mime string, data []byte) (string, error) {
	id := strings.Repeat("0", 31) + string(rune('a'+len(m)))
	for k, v := range m {
		if bytes.Equal(v.data, data) {
			return k, nil
		}
	}
	m[id] = struct {
		mime string
		data []byte
	}{mime, data}
	return id, nil
}

func (m memMedia) Get(id string) (string, []byte, error) {
	v, ok := m[id]
	if !ok {
		return "", nil, errors.New("missing")
	}
	return v.mime, v.data, nil
}

func pngBytes(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		img.Set(x, 0, color.RGBA{255, 0, 0, 255})
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func mustJSON(t *testing.T, s string) *Document {
	t.Helper()
	d, err := ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// sortMarks puts marks in a fixed order (the editor's schema orders them anyway).
func sortMarks(n *Node) {
	if n == nil {
		return
	}
	sort.Slice(n.Marks, func(i, j int) bool { return n.Marks[i].Type < n.Marks[j].Type })
	for _, c := range n.Content {
		sortMarks(c)
	}
}

func toJSON(n any) string {
	if d, ok := n.(*Node); ok {
		sortMarks(d)
	}
	b, _ := json.Marshal(n)
	return string(b)
}

const richDoc = `{"page":{"width":12240,"height":15840,"margins":[1440,1440,1440,1440],"font":"Arial","fontSize":12},"doc":{"type":"doc","content":[
{"type":"heading","attrs":{"level":1,"align":"center"},"content":[{"type":"text","text":"Report"}]},
{"type":"paragraph","content":[
  {"type":"text","text":"Bold","marks":[{"type":"strong"}]},{"type":"text","text":" & "},
  {"type":"text","text":"red italic","marks":[{"type":"em"},{"type":"color","attrs":{"color":"#c00000"}}]},
  {"type":"text","text":" link","marks":[{"type":"link","attrs":{"href":"https://example.com/?a=1&b=2","title":null}}]},
  {"type":"hard_break"},{"type":"text","text":"under\tstrike","marks":[{"type":"underline"},{"type":"strike"}]},
  {"type":"text","text":"big","marks":[{"type":"font_size","attrs":{"size":18}},{"type":"highlight","attrs":{"color":"#ffff00"}},{"type":"font","attrs":{"family":"Georgia"}}]},
  {"type":"text","text":"x2","marks":[{"type":"sup"}]},{"type":"text","text":"code","marks":[{"type":"code"}]}]},
{"type":"paragraph","attrs":{"align":"justify"},"content":[{"type":"text","text":"Justified"}]},
{"type":"bullet_list","content":[
  {"type":"list_item","content":[{"type":"paragraph","content":[{"type":"text","text":"one"}]},
    {"type":"ordered_list","attrs":{"order":3},"content":[{"type":"list_item","content":[{"type":"paragraph","content":[{"type":"text","text":"three"}]}]},{"type":"list_item","content":[{"type":"paragraph","content":[{"type":"text","text":"four"}]}]}]}]},
  {"type":"list_item","content":[{"type":"paragraph","content":[{"type":"text","text":"two"}]}]}]},
{"type":"blockquote","content":[{"type":"paragraph","content":[{"type":"text","text":"Quoted"}]},{"type":"paragraph","content":[{"type":"text","text":"twice"}]}]},
{"type":"code_block","content":[{"type":"text","text":"line 1\n  line 2"}]},
{"type":"horizontal_rule"},
{"type":"page_break"},
{"type":"table","content":[
  {"type":"table_row","content":[{"type":"table_header","attrs":{"colspan":2,"rowspan":1,"colwidth":[100,200],"background":"#ddeeff"},"content":[{"type":"paragraph","content":[{"type":"text","text":"Head"}]}]}]},
  {"type":"table_row","content":[{"type":"table_cell","attrs":{"colspan":1,"rowspan":2,"colwidth":[100],"background":null},"content":[{"type":"paragraph","content":[{"type":"text","text":"tall"}]}]},{"type":"table_cell","attrs":{"colspan":1,"rowspan":1,"colwidth":[200],"background":null},"content":[{"type":"paragraph","content":[{"type":"text","text":"b"}]}]}]},
  {"type":"table_row","content":[{"type":"table_cell","attrs":{"colspan":1,"rowspan":1,"colwidth":[200],"background":null},"content":[{"type":"paragraph","content":[{"type":"text","text":"c"}]}]}]}]},
{"type":"paragraph","content":[{"type":"text","text":"Picture: "},{"type":"image","attrs":{"src":"media:IMG","alt":"A red line","title":null,"width":240,"height":120,"crop":{"l":0.1,"t":0,"r":0.2,"b":0.05}}}]}
]}}`

func TestRoundTrip(t *testing.T) {
	media := memMedia{}
	id, _ := media.Put("image/png", pngBytes(400, 200))
	d := mustJSON(t, strings.ReplaceAll(richDoc, "IMG", id))
	data, err := Encode(d, media)
	if err != nil {
		t.Fatal(err)
	}
	media2 := memMedia{}
	got, unsupported, err := Decode(data, media2)
	if err != nil {
		t.Fatal(err)
	}
	if len(unsupported) > 0 {
		t.Fatalf("unsupported: %v", unsupported)
	}
	if got.Page.Width != 12240 || got.Page.Margins != [4]int{1440, 1440, 1440, 1440} || got.Page.Font != "Arial" || got.Page.FontSize != 12 {
		t.Errorf("page: %+v", got.Page)
	}
	// The picture came back into the media store with the same bytes.
	if len(media2) != 1 {
		t.Fatalf("media: %d", len(media2))
	}
	var newID string
	for k := range media2 {
		newID = k
	}
	want := mustJSON(t, strings.ReplaceAll(richDoc, "IMG", newID))
	a, b := toJSON(want.Doc), toJSON(got.Doc)
	if a != b {
		t.Errorf("document changed in the round trip:\nwant %s\n got %s", a, b)
	}
	// Writing again gives the same document (stable).
	data2, err := Encode(got, media2)
	if err != nil {
		t.Fatal(err)
	}
	again, _, _ := Decode(data2, memMedia{})
	if toJSON(again.Doc) != b {
		t.Errorf("second round trip differs:\n%s\n%s", b, toJSON(again.Doc))
	}
}

func TestEmpty(t *testing.T) {
	data, err := Encode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d, u, err := Decode(data, memMedia{})
	if err != nil || len(u) > 0 || len(d.Doc.Content) != 1 || d.Doc.Content[0].Type != "paragraph" {
		t.Fatalf("%v %v %s", err, u, toJSON(d))
	}
}

func zipOf(t *testing.T, parts map[string]string) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, content := range parts {
		w, _ := z.Create(name)
		w.Write([]byte(content))
	}
	z.Close()
	return buf.Bytes()
}

const W = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`

// A document the way Word writes it: style ids that differ from names,
// a list defined in a paragraph style, character styles, theme fonts.
func wordLike(body string, extra map[string]string) map[string]string {
	parts := map[string]string{
		"_rels/.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`,
		"word/_rels/document.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/numbering" Target="numbering.xml"/>
<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="theme/theme1.xml"/>
<Relationship Id="rId4" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/header" Target="header1.xml"/>
<Relationship Id="rId5" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="https://example.org" TargetMode="External"/></Relationships>`,
		"word/theme/theme1.xml": `<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><a:themeElements><a:fontScheme name="x"><a:majorFont><a:latin typeface="Calibri Light"/></a:majorFont><a:minorFont><a:latin typeface="Aptos"/></a:minorFont></a:fontScheme></a:themeElements></a:theme>`,
		"word/styles.xml": `<w:styles ` + W + `><w:docDefaults><w:rPrDefault><w:rPr><w:rFonts w:asciiTheme="minorHAnsi"/><w:sz w:val="22"/></w:rPr></w:rPrDefault></w:docDefaults>
<w:style w:type="paragraph" w:default="1" w:styleId="Standard"><w:name w:val="Normal"/></w:style>
<w:style w:type="paragraph" w:styleId="berschrift1"><w:name w:val="heading 1"/><w:basedOn w:val="Standard"/><w:pPr><w:outlineLvl w:val="0"/></w:pPr></w:style>
<w:style w:type="paragraph" w:styleId="Aufzhlungszeichen"><w:name w:val="List Bullet"/><w:basedOn w:val="Standard"/><w:pPr><w:numPr><w:numId w:val="7"/></w:numPr></w:pPr></w:style>
<w:style w:type="paragraph" w:styleId="Zitat"><w:name w:val="Quote"/><w:basedOn w:val="Standard"/></w:style>
<w:style w:type="character" w:styleId="Fett"><w:name w:val="Strong"/><w:rPr><w:b/></w:rPr></w:style></w:styles>`,
		"word/numbering.xml": `<w:numbering ` + W + `><w:abstractNum w:abstractNumId="3"><w:lvl w:ilvl="0"><w:numFmt w:val="bullet"/></w:lvl></w:abstractNum>
<w:abstractNum w:abstractNumId="4"><w:lvl w:ilvl="0"><w:start w:val="1"/><w:numFmt w:val="decimal"/></w:lvl></w:abstractNum>
<w:num w:numId="7"><w:abstractNumId w:val="3"/></w:num><w:num w:numId="8"><w:abstractNumId w:val="4"/></w:num></w:numbering>`,
		"word/header1.xml":  `<w:hdr ` + W + `><w:p/></w:hdr>`,
		"word/document.xml": `<w:document ` + W + `><w:body>` + body + `<w:sectPr><w:headerReference w:type="default" r:id="rId4"/><w:pgSz w:w="11906" w:h="16838"/><w:pgMar w:top="1417" w:right="1417" w:bottom="1134" w:left="1417"/></w:sectPr></w:body></w:document>`,
	}
	for k, v := range extra {
		parts[k] = v
	}
	return parts
}

func TestDecodeWordFile(t *testing.T) {
	body := `<w:p><w:pPr><w:pStyle w:val="berschrift1"/></w:pPr><w:r><w:t>Titel</w:t></w:r></w:p>
<w:p><w:r><w:rPr><w:rStyle w:val="Fett"/></w:rPr><w:t xml:space="preserve">Strong </w:t></w:r><w:hyperlink r:id="rId5"><w:r><w:rPr><w:color w:val="0563C1"/><w:u w:val="single"/></w:rPr><w:t>link</w:t></w:r></w:hyperlink><w:bookmarkStart w:id="0" w:name="x"/><w:proofErr w:type="spellStart"/><w:r><w:rPr><w:rFonts w:ascii="Aptos"/><w:highlight w:val="yellow"/></w:rPr><w:t>!</w:t></w:r></w:p>
<w:p><w:pPr><w:pStyle w:val="Aufzhlungszeichen"/></w:pPr><w:r><w:t>a</w:t></w:r></w:p>
<w:p><w:pPr><w:pStyle w:val="Aufzhlungszeichen"/></w:pPr><w:r><w:t>b</w:t></w:r></w:p>
<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="8"/></w:numPr></w:pPr><w:r><w:t>first</w:t></w:r></w:p>
<w:p><w:r><w:t>interrupted</w:t></w:r></w:p>
<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="8"/></w:numPr></w:pPr><w:r><w:t>second</w:t></w:r></w:p>
<w:p><w:pPr><w:pStyle w:val="Zitat"/></w:pPr><w:r><w:t>Said</w:t></w:r></w:p>
<w:p><w:r><w:t>Before</w:t></w:r><w:r><w:br w:type="page"/></w:r><w:r><w:t>After</w:t></w:r></w:p>`
	d, unsupported, err := Decode(zipOf(t, wordLike(body, nil)), memMedia{})
	if err != nil {
		t.Fatal(err)
	}
	if len(unsupported) > 0 {
		t.Fatalf("unsupported: %v (an empty header is fine)", unsupported)
	}
	if d.Page.Font != "Aptos" || d.Page.FontSize != 11 || d.Page.Margins[0] != 1417 {
		t.Errorf("page: %+v", d.Page)
	}
	got := toJSON(d.Doc)
	for _, want := range []string{
		`{"type":"heading","attrs":{"level":1},"content":[{"type":"text","text":"Titel"}]}`,
		`{"type":"text","text":"Strong ","marks":[{"type":"strong"}]}`,
		`{"type":"text","text":"link","marks":[{"type":"link","attrs":{"href":"https://example.org","title":null}}]}`,
		`{"type":"text","text":"!","marks":[{"type":"highlight","attrs":{"color":"#ffff00"}}]}`,
		`{"type":"bullet_list","content":[{"type":"list_item","content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]}]},{"type":"list_item","content":[{"type":"paragraph","content":[{"type":"text","text":"b"}]}]}]}`,
		`{"type":"ordered_list","attrs":{"order":2},"content":[{"type":"list_item","content":[{"type":"paragraph","content":[{"type":"text","text":"second"}]}]}]}`,
		`{"type":"blockquote","content":[{"type":"paragraph","content":[{"type":"text","text":"Said"}]}]}`,
		`{"type":"paragraph","content":[{"type":"text","text":"Before"}]},{"type":"page_break"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s\nin %s", want, got)
		}
	}
}

func TestUnsupported(t *testing.T) {
	body := `<w:p><w:ins w:id="1" w:author="x"><w:r><w:t>new</w:t></w:r></w:ins><w:r><w:footnoteReference w:id="2"/></w:r><w:commentRangeStart w:id="0"/>
<w:r><w:fldChar w:fldCharType="begin"/></w:r><w:r><w:instrText>PAGE</w:instrText></w:r><w:r><w:fldChar w:fldCharType="separate"/></w:r><w:r><w:t>3</w:t></w:r><w:r><w:fldChar w:fldCharType="end"/></w:r></w:p>`
	parts := wordLike(body, map[string]string{"word/header1.xml": `<w:hdr ` + W + `><w:p><w:r><w:t>Company</w:t></w:r></w:p></w:hdr>`})
	d, unsupported, err := Decode(zipOf(t, parts), memMedia{})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(unsupported, ", ")
	for _, f := range []string{"comments", "fields", "footnotes", "headers and footers", "tracked changes"} {
		if !strings.Contains(got, f) {
			t.Errorf("missing %q in %q", f, got)
		}
	}
	// Text inside the field result and inserted text is still shown.
	if s := toJSON(d.Doc); !strings.Contains(s, `"new3"`) || strings.Contains(s, "PAGE") {
		t.Errorf("text: %s", s)
	}
}

func TestRejectsGarbage(t *testing.T) {
	if _, _, err := Decode([]byte("nope"), memMedia{}); err == nil {
		t.Fatal("accepted garbage")
	}
	if _, err := ParseJSON([]byte(`{"doc":{"type":"paragraph"}}`)); err == nil {
		t.Fatal("accepted a non-doc root")
	}
}

// Every part of a written file is well-formed XML with the parts Word needs.
func TestWellFormed(t *testing.T) {
	media := memMedia{}
	id, _ := media.Put("image/png", pngBytes(10, 10))
	data, err := Encode(mustJSON(t, strings.ReplaceAll(richDoc, "IMG", id)), media)
	if err != nil {
		t.Fatal(err)
	}
	z, _ := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	seen := map[string]bool{}
	for _, f := range z.File {
		seen[f.Name] = true
		if !strings.HasSuffix(f.Name, ".xml") && !strings.HasSuffix(f.Name, ".rels") {
			continue
		}
		rc, _ := f.Open()
		d := xml.NewDecoder(rc)
		for {
			if _, err := d.Token(); err != nil {
				if err != io.EOF {
					t.Errorf("%s: %v", f.Name, err)
				}
				break
			}
		}
		rc.Close()
	}
	for _, p := range []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml", "word/_rels/document.xml.rels", "word/styles.xml", "word/numbering.xml", "word/media/image1.png"} {
		if !seen[p] {
			t.Errorf("missing part %s", p)
		}
	}
}
