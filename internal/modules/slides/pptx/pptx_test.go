package pptx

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

type memMedia map[string][]byte

func (m memMedia) Put(mime string, data []byte) (string, error) {
	for k, v := range m {
		if bytes.Equal(v, data) {
			return k, nil
		}
	}
	id := strings.Repeat("0", 31) + string(rune('a'+len(m)))
	m[id] = data
	return id, nil
}

func (m memMedia) Get(id string) (string, []byte, error) {
	if d, ok := m[id]; ok {
		return "image/png", d, nil
	}
	return "", nil, errors.New("missing")
}

func pngBytes(w, h int, c color.Color) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, c)
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func sortMarks(n *Node) {
	if n == nil {
		return
	}
	sort.Slice(n.Marks, func(i, j int) bool { return n.Marks[i].Type < n.Marks[j].Type })
	for _, c := range n.Content {
		sortMarks(c)
	}
}

func normalize(p *Presentation) string {
	for _, s := range p.Slides {
		for _, e := range s.Elements {
			sortMarks(e.Text)
		}
	}
	return toJSON(p)
}

const model = `{"width":1280,"height":720,"font":"Arial","slides":[
{"id":"s1","background":{"color":"#102030"},"notes":"Say hello\nthen smile","elements":[
 {"id":"e1","type":"text","x":100,"y":80,"w":1080,"h":120,"rot":0,"valign":"middle","fill":"#ffeecc","line":"#336699","lineWidth":2,
  "text":{"type":"doc","content":[{"type":"paragraph","attrs":{"align":"center","level":0,"list":null},"content":[
   {"type":"text","text":"Big ","marks":[{"type":"strong"},{"type":"font_size","attrs":{"size":44}},{"type":"color","attrs":{"color":"#c00000"}}]},
   {"type":"text","text":"title","marks":[{"type":"em"},{"type":"underline"},{"type":"font_size","attrs":{"size":44}},{"type":"font","attrs":{"family":"Georgia"}}]}]}]}},
 {"id":"e2","type":"text","x":100,"y":240,"w":600,"h":300,"rot":5,
  "text":{"type":"doc","content":[
   {"type":"paragraph","attrs":{"align":null,"level":0,"list":"bullet"},"content":[{"type":"text","text":"One","marks":[{"type":"font_size","attrs":{"size":24}}]}]},
   {"type":"paragraph","attrs":{"align":null,"level":1,"list":"number"},"content":[{"type":"text","text":"Two","marks":[{"type":"font_size","attrs":{"size":20}},{"type":"link","attrs":{"href":"https://example.com/?a=1&b=2"}}]},{"type":"hard_break"},{"type":"text","text":"line","marks":[{"type":"font_size","attrs":{"size":20}},{"type":"strike"}]}]},
   {"type":"paragraph","attrs":{"align":"right","level":0,"list":null}}]}},
 {"id":"e3","type":"image","x":760,"y":240,"w":400,"h":300,"rot":350,"src":"media:IMG","alt":"A picture","crop":{"l":0.1,"t":0,"r":0.2,"b":0.05}}]},
{"id":"s2","background":{"image":"media:IMG"},"elements":[]}]}`

func TestRoundTrip(t *testing.T) {
	media := memMedia{}
	id, _ := media.Put("image/png", pngBytes(40, 30, color.RGBA{255, 0, 0, 255}))
	p, err := ParseJSON([]byte(strings.ReplaceAll(model, "IMG", id)))
	if err != nil {
		t.Fatal(err)
	}
	data, err := Encode(p, media)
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
	var newID string
	for k := range media2 {
		newID = k
	}
	want, _ := ParseJSON([]byte(strings.ReplaceAll(model, "IMG", newID)))
	// Element ids are assigned on reading.
	for si, s := range got.Slides {
		s.ID = want.Slides[si].ID
		for ei, e := range s.Elements {
			e.ID = want.Slides[si].Elements[ei].ID
		}
	}
	if a, b := normalize(want), normalize(got); a != b {
		t.Errorf("round trip changed the presentation:\nwant %s\n got %s", a, b)
	}
	// Stable when written again.
	data2, _ := Encode(got, media2)
	again, _, _ := Decode(data2, memMedia{})
	for si, s := range again.Slides {
		s.ID = got.Slides[si].ID
		for ei, e := range s.Elements {
			e.ID = got.Slides[si].Elements[ei].ID
		}
	}
	if normalize(again) != normalize(got) {
		t.Errorf("second round trip differs")
	}
}

func TestWellFormed(t *testing.T) {
	media := memMedia{}
	id, _ := media.Put("image/png", pngBytes(4, 4, color.Black))
	p, _ := ParseJSON([]byte(strings.ReplaceAll(model, "IMG", id)))
	data, err := Encode(p, media)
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
	for _, part := range []string{"[Content_Types].xml", "ppt/presentation.xml", "ppt/slides/slide1.xml", "ppt/slides/slide2.xml",
		"ppt/slideMasters/slideMaster1.xml", "ppt/slideLayouts/slideLayout1.xml", "ppt/theme/theme1.xml", "ppt/notesSlides/notesSlide1.xml", "ppt/media/image1.png"} {
		if !seen[part] {
			t.Errorf("missing %s", part)
		}
	}
	if New("x") == nil {
		t.Fatal("no new presentation")
	}
	if _, err := Encode(New("Hello"), nil); err != nil {
		t.Fatal(err)
	}
}

func zipOf(parts map[string]string) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, content := range parts {
		w, _ := z.Create(name)
		w.Write([]byte(content))
	}
	z.Close()
	return buf.Bytes()
}

const NS = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`

func rels(items ...string) string {
	return `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + strings.Join(items, "") + `</Relationships>`
}

func rl(id, typ, target string) string {
	return `<Relationship Id="` + id + `" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/` + typ + `" Target="` + target + `"/>`
}

const group = `<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>`

// A deck the way PowerPoint writes it: placeholders take their position
// and text styles from the layout and the master, colours from the theme.
func powerpointLike(slideTree string, extra map[string]string) map[string]string {
	parts := map[string]string{
		"_rels/.rels": rels(rl("rId1", "officeDocument", "ppt/presentation.xml")),
		"ppt/presentation.xml": `<p:presentation ` + NS + `><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst><p:sldIdLst><p:sldId id="256" r:id="rId2"/></p:sldIdLst><p:sldSz cx="9144000" cy="6858000"/>` +
			`<p:defaultTextStyle><a:lvl1pPr><a:defRPr sz="1800"/></a:lvl1pPr></p:defaultTextStyle></p:presentation>`,
		"ppt/_rels/presentation.xml.rels": rels(rl("rId1", "slideMaster", "slideMasters/slideMaster1.xml"), rl("rId2", "slide", "slides/slide1.xml"), rl("rId3", "theme", "theme/theme1.xml")),
		"ppt/theme/theme1.xml": `<a:theme ` + NS + `><a:themeElements><a:clrScheme name="x"><a:dk1><a:srgbClr val="1F1F1F"/></a:dk1><a:lt1><a:srgbClr val="FFFFFF"/></a:lt1><a:dk2><a:srgbClr val="0E2841"/></a:dk2><a:lt2><a:srgbClr val="E8E8E8"/></a:lt2><a:accent1><a:srgbClr val="156082"/></a:accent1></a:clrScheme>` +
			`<a:fontScheme name="x"><a:majorFont><a:latin typeface="Aptos Display"/></a:majorFont><a:minorFont><a:latin typeface="Aptos"/></a:minorFont></a:fontScheme></a:themeElements></a:theme>`,
		"ppt/slideMasters/slideMaster1.xml": `<p:sldMaster ` + NS + `><p:cSld><p:bg><p:bgRef idx="1001"><a:schemeClr val="bg1"/></p:bgRef></p:bg><p:spTree>` + group +
			`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title"/><p:cNvSpPr/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="274638"/><a:ext cx="8229600" cy="1143000"/></a:xfrm></p:spPr><p:txBody><a:bodyPr anchor="ctr"/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
			`<p:sp><p:nvSpPr><p:cNvPr id="3" name="Body"/><p:cNvSpPr/><p:nvPr><p:ph type="body" idx="1"/></p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="1600200"/><a:ext cx="8229600" cy="4525963"/></a:xfrm></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
			`</p:spTree></p:cSld><p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1"/>` +
			`<p:txStyles><p:titleStyle><a:lvl1pPr algn="ctr"><a:defRPr sz="4400"><a:solidFill><a:schemeClr val="tx2"/></a:solidFill><a:latin typeface="+mj-lt"/></a:defRPr></a:lvl1pPr></p:titleStyle>` +
			`<p:bodyStyle><a:lvl1pPr><a:buChar char="•"/><a:defRPr sz="3200"><a:solidFill><a:schemeClr val="tx1"/></a:solidFill></a:defRPr></a:lvl1pPr><a:lvl2pPr><a:buChar char="–"/><a:defRPr sz="2800"/></a:lvl2pPr></p:bodyStyle><p:otherStyle/></p:txStyles></p:sldMaster>`,
		"ppt/slideMasters/_rels/slideMaster1.xml.rels": rels(rl("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"), rl("rId2", "theme", "../theme/theme1.xml")),
		"ppt/slideLayouts/slideLayout1.xml": `<p:sldLayout ` + NS + `><p:cSld><p:spTree>` + group +
			`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title"/><p:cNvSpPr/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
			`<p:sp><p:nvSpPr><p:cNvPr id="3" name="Content"/><p:cNvSpPr/><p:nvPr><p:ph idx="1"/></p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="1828800"/><a:ext cx="4114800" cy="3657600"/></a:xfrm></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
			`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`,
		"ppt/slideLayouts/_rels/slideLayout1.xml.rels": rels(rl("rId1", "slideMaster", "../slideMasters/slideMaster1.xml")),
		"ppt/slides/slide1.xml":                        `<p:sld ` + NS + `><p:cSld><p:spTree>` + group + slideTree + `</p:spTree></p:cSld></p:sld>`,
		"ppt/slides/_rels/slide1.xml.rels":             rels(rl("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"), rl("rId2", "notesSlide", "../notesSlides/notesSlide1.xml")),
		"ppt/notesSlides/notesSlide1.xml":              `<p:notes ` + NS + `><p:cSld><p:spTree>` + group + `<p:sp><p:nvSpPr><p:cNvPr id="2" name="N"/><p:cNvSpPr/><p:nvPr><p:ph type="body" idx="1"/></p:nvPr></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:p><a:r><a:t>Remember</a:t></a:r></a:p><a:p><a:r><a:t>this</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:notes>`,
	}
	for k, v := range extra {
		parts[k] = v
	}
	return parts
}

func TestDecodePowerPointFile(t *testing.T) {
	tree := `<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title 1"/><p:cNvSpPr/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="de-DE"/><a:t>Quarterly</a:t></a:r></a:p></p:txBody></p:sp>` +
		`<p:sp><p:nvSpPr><p:cNvPr id="3" name="Content 2"/><p:cNvSpPr/><p:nvPr><p:ph idx="1"/></p:nvPr></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr><a:normAutofit fontScale="50000"/></a:bodyPr><a:lstStyle/>` +
		`<a:p><a:r><a:rPr lang="de-DE"/><a:t>Point</a:t></a:r></a:p><a:p><a:pPr lvl="1"/><a:r><a:rPr lang="de-DE"><a:solidFill><a:schemeClr val="accent1"><a:lumMod val="75000"/></a:schemeClr></a:solidFill></a:rPr><a:t>Sub</a:t></a:r></a:p></p:txBody></p:sp>` +
		`<p:grpSp><p:nvGrpSpPr><p:cNvPr id="4" name="G"/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="952500" y="952500"/><a:ext cx="1905000" cy="952500"/><a:chOff x="0" y="0"/><a:chExt cx="952500" cy="952500"/></a:xfrm></p:grpSpPr>` +
		`<p:sp><p:nvSpPr><p:cNvPr id="5" name="Box"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="952500" cy="476250"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:noFill/></p:spPr><p:txBody><a:bodyPr/><a:p><a:r><a:t>grouped</a:t></a:r></a:p></p:txBody></p:sp></p:grpSp>`
	p, unsupported, err := Decode(zipOf(powerpointLike(tree, nil)), memMedia{})
	if err != nil {
		t.Fatal(err)
	}
	if len(unsupported) > 0 {
		t.Fatalf("unsupported: %v", unsupported)
	}
	if p.Width != 960 || p.Height != 720 || p.Font != "Aptos" {
		t.Errorf("size/font: %v %v %q", p.Width, p.Height, p.Font)
	}
	s := p.Slides[0]
	if s.Notes != "Remember\nthis" || s.Background == nil || s.Background.Color != "#ffffff" {
		t.Errorf("notes/background: %q %+v", s.Notes, s.Background)
	}
	if len(s.Elements) != 3 {
		t.Fatalf("elements: %s", toJSON(s.Elements))
	}
	title, body, box := s.Elements[0], s.Elements[1], s.Elements[2]
	// Title: position from the master (the layout has none), style from titleStyle.
	if title.X != 48 || title.Y != 28.83 || title.W != 864 || title.VAlign != "middle" {
		t.Errorf("title box: %+v", title)
	}
	tj := toJSON(title.Text)
	for _, want := range []string{`"align":"center"`, `"color":"#0e2841"`, `"size":44`, `"family":"Aptos Display"`, `"list":null`} {
		if !strings.Contains(tj, want) {
			t.Errorf("title text lacks %s: %s", want, tj)
		}
	}
	// Body: position from the layout, bullets from the master, autofit scale applied.
	if body.X != 48 || body.Y != 192 || body.W != 432 {
		t.Errorf("body box: %+v", body)
	}
	bj := toJSON(body.Text)
	for _, want := range []string{`"list":"bullet"`, `"size":16`, `"size":14`, `"level":1`, `"color":"#104862"`} {
		if !strings.Contains(bj, want) {
			t.Errorf("body text lacks %s: %s", want, bj)
		}
	}
	// Grouped text box: scaled by the group (2× wide), moved by its offset.
	if box.X != 100 || box.Y != 100 || box.W != 200 || box.H != 50 {
		t.Errorf("grouped box: %+v", box)
	}
}

func TestUnsupported(t *testing.T) {
	tree := `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="9" name="T"/><p:cNvGraphicFramePr/><p:nvPr/></p:nvGraphicFramePr><p:xfrm/><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl/></a:graphicData></a:graphic></p:graphicFrame>` +
		`<p:cxnSp/><p:sp><p:nvSpPr><p:cNvPr id="7" name="Star"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr><p:spPr><a:prstGeom prst="star5"/></p:spPr></p:sp>`
	parts := powerpointLike(tree, nil)
	parts["ppt/slides/slide1.xml"] = strings.Replace(parts["ppt/slides/slide1.xml"], `</p:cSld>`, `</p:cSld><p:transition/><p:timing><p:tnLst><p:par><p:cTn><p:childTnLst><p:set/></p:childTnLst></p:cTn></p:par></p:tnLst></p:timing>`, 1)
	parts["ppt/slideMasters/slideMaster1.xml"] = strings.Replace(parts["ppt/slideMasters/slideMaster1.xml"], `</p:spTree>`, `<p:pic><p:nvPicPr><p:cNvPr id="9" name="Logo"/><p:cNvPicPr/><p:nvPr/></p:nvPicPr><p:blipFill/><p:spPr/></p:pic></p:spTree>`, 1)
	_, unsupported, err := Decode(zipOf(parts), memMedia{})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(unsupported, ", ")
	for _, f := range []string{"animations", "design elements", "lines and arrows", "shapes other than rectangles", "slide transitions", "tables"} {
		if !strings.Contains(got, f) {
			t.Errorf("missing %q in %q", f, got)
		}
	}
}

func TestRejects(t *testing.T) {
	if _, _, err := Decode([]byte("x"), memMedia{}); err == nil {
		t.Fatal("garbage accepted")
	}
	if _, err := ParseJSON([]byte(`{"slides":[null]}`)); err == nil {
		t.Fatal("null slide accepted")
	}
}
