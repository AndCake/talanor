package pptx

import (
	"archive/zip"
	"bytes"
	"fmt"
	"math"
	"strings"
)

type writer struct {
	p      *Presentation
	media  Media
	parts  map[string][]byte
	exts   map[string]bool
	images map[string]string // media id -> part name (ppt/media/imageN.ext)
}

func (w *writer) image(src string) (string, error) {
	id, ok := strings.CutPrefix(src, "media:")
	if !ok || w.media == nil {
		return "", nil
	}
	if part, ok := w.images[id]; ok {
		return part, nil
	}
	mime, data, err := w.media.Get(id)
	if err != nil {
		return "", err
	}
	ext := map[string]string{"image/png": "png", "image/jpeg": "jpeg", "image/gif": "gif"}[mime]
	if ext == "" {
		return "", fmt.Errorf("unsupported picture type %s", mime)
	}
	part := fmt.Sprintf("ppt/media/image%d.%s", len(w.images)+1, ext)
	w.parts[part] = data
	w.exts[ext] = true
	w.images[id] = part
	return part, nil
}

func emu(px float64) int64 { return int64(math.Round(px * emuPx)) }

// Encode writes the presentation as a .pptx file.
func Encode(p *Presentation, media Media) ([]byte, error) {
	if p == nil || len(p.Slides) == 0 {
		if p == nil {
			p = New("")
		} else {
			p.Slides = New("").Slides
		}
	}
	if p.Width == 0 || p.Height == 0 {
		p.Width, p.Height = 1280, 720
	}
	if p.Font == "" {
		p.Font = "Calibri"
	}
	w := &writer{p: p, media: media, parts: map[string][]byte{}, exts: map[string]bool{}, images: map[string]string{}}

	var presRels, sldIDs, ct strings.Builder
	for i, s := range p.Slides {
		x, rels, err := w.slide(s)
		if err != nil {
			return nil, err
		}
		num := itoa(i + 1)
		w.parts["ppt/slides/slide"+num+".xml"] = []byte(x)
		rels += `<Relationship Id="rIdNotes" Type="` + relT + `notesSlide" Target="../notesSlides/notesSlide` + num + `.xml"/>`
		w.parts["ppt/slides/_rels/slide"+num+".xml.rels"] = []byte(relsXML(rels))
		w.parts["ppt/notesSlides/notesSlide"+num+".xml"] = []byte(notesSlideXML(s.Notes))
		w.parts["ppt/notesSlides/_rels/notesSlide"+num+".xml.rels"] = []byte(relsXML(
			`<Relationship Id="rId1" Type="` + relT + `notesMaster" Target="../notesMasters/notesMaster1.xml"/>` +
				`<Relationship Id="rId2" Type="` + relT + `slide" Target="../slides/slide` + num + `.xml"/>`))
		fmt.Fprintf(&presRels, `<Relationship Id="rId%d" Type="%sslide" Target="slides/slide%d.xml"/>`, 100+i, relT, i+1)
		fmt.Fprintf(&sldIDs, `<p:sldId id="%d" r:id="rId%d"/>`, 256+i, 100+i)
		fmt.Fprintf(&ct, `<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, i+1)
		fmt.Fprintf(&ct, `<Override PartName="/ppt/notesSlides/notesSlide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.notesSlide+xml"/>`, i+1)
	}
	w.parts["ppt/presentation.xml"] = []byte(head + `<p:presentation ` + ns3 + ` saveSubsetFonts="1">` +
		`<p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst>` +
		`<p:notesMasterIdLst><p:notesMasterId r:id="rId2"/></p:notesMasterIdLst>` +
		`<p:sldIdLst>` + sldIDs.String() + `</p:sldIdLst>` +
		fmt.Sprintf(`<p:sldSz cx="%d" cy="%d"/><p:notesSz cx="6858000" cy="9144000"/>`, emu(p.Width), emu(p.Height)) +
		`<p:defaultTextStyle>` + levels(1800, "+mn-lt") + `</p:defaultTextStyle></p:presentation>`)
	w.parts["ppt/_rels/presentation.xml.rels"] = []byte(relsXML(
		`<Relationship Id="rId1" Type="` + relT + `slideMaster" Target="slideMasters/slideMaster1.xml"/>` +
			`<Relationship Id="rId2" Type="` + relT + `notesMaster" Target="notesMasters/notesMaster1.xml"/>` +
			`<Relationship Id="rId3" Type="` + relT + `theme" Target="theme/theme1.xml"/>` +
			`<Relationship Id="rId4" Type="` + relT + `presProps" Target="presProps.xml"/>` +
			`<Relationship Id="rId5" Type="` + relT + `viewProps" Target="viewProps.xml"/>` +
			`<Relationship Id="rId6" Type="` + relT + `tableStyles" Target="tableStyles.xml"/>` + presRels.String()))
	w.parts["ppt/slideMasters/slideMaster1.xml"] = []byte(slideMasterXML())
	w.parts["ppt/slideMasters/_rels/slideMaster1.xml.rels"] = []byte(relsXML(
		`<Relationship Id="rId1" Type="` + relT + `slideLayout" Target="../slideLayouts/slideLayout1.xml"/>` +
			`<Relationship Id="rId2" Type="` + relT + `theme" Target="../theme/theme1.xml"/>`))
	w.parts["ppt/slideLayouts/slideLayout1.xml"] = []byte(slideLayoutXML())
	w.parts["ppt/slideLayouts/_rels/slideLayout1.xml.rels"] = []byte(relsXML(`<Relationship Id="rId1" Type="` + relT + `slideMaster" Target="../slideMasters/slideMaster1.xml"/>`))
	w.parts["ppt/notesMasters/notesMaster1.xml"] = []byte(notesMasterXML())
	w.parts["ppt/notesMasters/_rels/notesMaster1.xml.rels"] = []byte(relsXML(`<Relationship Id="rId1" Type="` + relT + `theme" Target="../theme/theme2.xml"/>`))
	w.parts["ppt/theme/theme1.xml"] = []byte(themeXML(p.Font))
	w.parts["ppt/theme/theme2.xml"] = []byte(themeXML(p.Font))
	w.parts["ppt/presProps.xml"] = []byte(presPropsXML())
	w.parts["ppt/viewProps.xml"] = []byte(viewPropsXML())
	w.parts["ppt/tableStyles.xml"] = []byte(tableStylesXML())
	w.parts["_rels/.rels"] = []byte(relsXML(`<Relationship Id="rId1" Type="` + relT + `officeDocument" Target="ppt/presentation.xml"/>`))

	var types strings.Builder
	types.WriteString(head + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>`)
	for _, ext := range []string{"png", "jpeg", "gif"} {
		if w.exts[ext] {
			types.WriteString(`<Default Extension="` + ext + `" ContentType="image/` + ext + `"/>`)
		}
	}
	pp := "application/vnd.openxmlformats-officedocument.presentationml."
	for part, typ := range map[string]string{
		"/ppt/presentation.xml": pp + "presentation.main+xml", "/ppt/slideMasters/slideMaster1.xml": pp + "slideMaster+xml",
		"/ppt/slideLayouts/slideLayout1.xml": pp + "slideLayout+xml", "/ppt/notesMasters/notesMaster1.xml": pp + "notesMaster+xml",
		"/ppt/theme/theme1.xml": "application/vnd.openxmlformats-officedocument.theme+xml", "/ppt/theme/theme2.xml": "application/vnd.openxmlformats-officedocument.theme+xml",
		"/ppt/presProps.xml": pp + "presProps+xml", "/ppt/viewProps.xml": pp + "viewProps+xml", "/ppt/tableStyles.xml": pp + "tableStyles+xml",
	} {
		types.WriteString(`<Override PartName="` + part + `" ContentType="` + typ + `"/>`)
	}
	types.WriteString(ct.String() + `</Types>`)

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
	if err := add("[Content_Types].xml", []byte(types.String())); err != nil {
		return nil, err
	}
	// A stable order keeps files comparable.
	names := make([]string, 0, len(w.parts))
	for k := range w.parts {
		names = append(names, k)
	}
	sortStrings(names)
	for _, name := range names {
		if err := add(name, w.parts[name]); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func relsXML(inner string) string {
	return head + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + inner + `</Relationships>`
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// slide returns the slide XML and its relationships (without the outer element).
func (w *writer) slide(s *Slide) (string, string, error) {
	var b, rels strings.Builder
	rels.WriteString(`<Relationship Id="rId1" Type="` + relT + `slideLayout" Target="../slideLayouts/slideLayout1.xml"/>`)
	relIDs := map[string]string{}
	relFor := func(part string, typ string, target string, external bool) string {
		key := typ + "|" + target
		if id, ok := relIDs[key]; ok {
			return id
		}
		id := fmt.Sprintf("rId%d", len(relIDs)+2)
		relIDs[key] = id
		mode := ""
		if external {
			mode = ` TargetMode="External"`
		}
		rels.WriteString(`<Relationship Id="` + id + `" Type="` + relT + typ + `" Target="` + esc(target) + `"` + mode + `/>`)
		return id
	}
	imageRel := func(src string) (string, error) {
		part, err := w.image(src)
		if err != nil || part == "" {
			return "", err
		}
		return relFor(part, "image", "../"+strings.TrimPrefix(part, "ppt/"), false), nil
	}

	b.WriteString(head + `<p:sld ` + ns3 + `><p:cSld>`)
	if bg := s.Background; bg != nil && (bg.Image != "" || color6(bg.Color) != "") {
		b.WriteString(`<p:bg><p:bgPr>`)
		rid := ""
		if bg.Image != "" {
			var err error
			if rid, err = imageRel(bg.Image); err != nil {
				return "", "", err
			}
		}
		if rid != "" {
			b.WriteString(`<a:blipFill dpi="0" rotWithShape="1"><a:blip r:embed="` + rid + `"/><a:srcRect/><a:stretch><a:fillRect/></a:stretch></a:blipFill>`)
		} else {
			b.WriteString(`<a:solidFill><a:srgbClr val="` + color6(bg.Color) + `"/></a:solidFill>`)
		}
		b.WriteString(`<a:effectLst/></p:bgPr></p:bg>`)
	}
	b.WriteString(`<p:spTree>` + emptyTree)
	id := 2
	for _, e := range s.Elements {
		xfrm := func() string {
			rot := ""
			if e.Rot != 0 {
				r := math.Mod(e.Rot, 360)
				if r < 0 {
					r += 360
				}
				rot = fmt.Sprintf(` rot="%d"`, int64(math.Round(r*60000)))
			}
			return fmt.Sprintf(`<a:xfrm%s><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm>`, rot, emu(e.X), emu(e.Y), emu(math.Max(e.W, 1)), emu(math.Max(e.H, 1)))
		}
		switch e.Type {
		case "image":
			rid, err := imageRel(e.Src)
			if err != nil {
				return "", "", err
			}
			if rid == "" {
				continue
			}
			crop := ""
			if c := e.Crop; c != nil {
				pct := func(f float64) int {
					if f < 0 || f > 0.99 {
						return 0
					}
					return int(math.Round(f * 100000))
				}
				if l, t, r, bb := pct(c.L), pct(c.T), pct(c.R), pct(c.B); l+t+r+bb > 0 {
					crop = fmt.Sprintf(`<a:srcRect l="%d" t="%d" r="%d" b="%d"/>`, l, t, r, bb)
				}
			}
			fmt.Fprintf(&b, `<p:pic><p:nvPicPr><p:cNvPr id="%d" name="Picture %d" descr="%s"/><p:cNvPicPr><a:picLocks noChangeAspect="1"/></p:cNvPicPr><p:nvPr/></p:nvPicPr>`+
				`<p:blipFill><a:blip r:embed="%s"/>%s<a:stretch><a:fillRect/></a:stretch></p:blipFill><p:spPr>%s<a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr></p:pic>`,
				id, id, esc(e.Alt), rid, crop, xfrm())
		default:
			fmt.Fprintf(&b, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="TextBox %d"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr>%s<a:prstGeom prst="rect"><a:avLst/></a:prstGeom>`, id, id, xfrm())
			if c := color6(e.Fill); c != "" {
				b.WriteString(`<a:solidFill><a:srgbClr val="` + c + `"/></a:solidFill>`)
			} else {
				b.WriteString(`<a:noFill/>`)
			}
			if c := color6(e.Line); c != "" {
				lw := e.LineWidth
				if lw <= 0 {
					lw = 1
				}
				fmt.Fprintf(&b, `<a:ln w="%d"><a:solidFill><a:srgbClr val="%s"/></a:solidFill></a:ln>`, emu(lw), c)
			}
			anchor := map[string]string{"middle": "ctr", "bottom": "b"}[e.VAlign]
			if anchor == "" {
				anchor = "t"
			}
			b.WriteString(`</p:spPr><p:txBody><a:bodyPr wrap="square" lIns="91440" tIns="45720" rIns="91440" bIns="45720" rtlCol="0" anchor="` + anchor + `"><a:noAutofit/></a:bodyPr><a:lstStyle/>`)
			w.text(&b, e.Text, func(href string) string { return relFor("", "hyperlink", href, true) })
			b.WriteString(`</p:txBody></p:sp>`)
		}
		id++
	}
	b.WriteString(`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)
	return b.String(), rels.String(), nil
}

func (w *writer) text(b *strings.Builder, doc *Node, linkRel func(string) string) {
	if doc == nil || len(doc.Content) == 0 {
		b.WriteString(`<a:p><a:endParaRPr lang="en-US" dirty="0"/></a:p>`)
		return
	}
	for _, p := range doc.Content {
		if p.Type != "paragraph" {
			continue
		}
		b.WriteString(`<a:p>`)
		lvl := int(p.num("level"))
		if lvl < 0 || lvl > 8 {
			lvl = 0
		}
		var ppr strings.Builder
		switch p.str("align") {
		case "center":
			ppr.WriteString(` algn="ctr"`)
		case "right":
			ppr.WriteString(` algn="r"`)
		case "justify":
			ppr.WriteString(` algn="just"`)
		}
		list := p.str("list")
		if lvl > 0 || list != "" {
			marL := lvl * 457200
			if list != "" {
				marL += 342900
				fmt.Fprintf(&ppr, ` marL="%d" indent="-342900"`, marL)
			} else {
				fmt.Fprintf(&ppr, ` marL="%d" indent="0"`, marL)
			}
			if lvl > 0 {
				fmt.Fprintf(&ppr, ` lvl="%d"`, lvl)
			}
		}
		b.WriteString(`<a:pPr` + ppr.String() + `>`)
		switch list {
		case "bullet":
			b.WriteString(`<a:buFont typeface="Arial" panose="020B0604020202020204"/><a:buChar char="•"/>`)
		case "number":
			b.WriteString(`<a:buFont typeface="+mj-lt"/><a:buAutoNum type="arabicPeriod"/>`)
		default:
			b.WriteString(`<a:buNone/>`)
		}
		b.WriteString(`</a:pPr>`)
		var last []*Mark
		for _, n := range p.Content {
			switch n.Type {
			case "text":
				b.WriteString(`<a:r>` + runProps(n.Marks, linkRel) + `<a:t>` + esc(n.Text) + `</a:t></a:r>`)
				last = n.Marks
			case "hard_break":
				b.WriteString(`<a:br>` + runProps(last, nil) + `</a:br>`)
			}
		}
		// The paragraph mark keeps the size of the last run.
		end := `<a:endParaRPr lang="en-US" dirty="0"/>`
		for _, m := range last {
			if m.Type == "font_size" && m.num("size") > 0 {
				end = fmt.Sprintf(`<a:endParaRPr lang="en-US" sz="%d" dirty="0"/>`, int(math.Round(m.num("size")*100)))
			}
		}
		b.WriteString(end + `</a:p>`)
	}
}

func runProps(marks []*Mark, linkRel func(string) string) string {
	attrs := ` lang="en-US"`
	var inner strings.Builder
	var fill, font, link string
	for _, m := range marks {
		switch m.Type {
		case "strong":
			attrs += ` b="1"`
		case "em":
			attrs += ` i="1"`
		case "underline":
			attrs += ` u="sng"`
		case "strike":
			attrs += ` strike="sngStrike"`
		case "font_size":
			if s := m.num("size"); s > 0 && s < 4000 {
				attrs += fmt.Sprintf(` sz="%d"`, int(math.Round(s*100)))
			}
		case "color":
			fill = color6(m.str("color"))
		case "font":
			font = m.str("family")
		case "link":
			link = m.str("href")
		}
	}
	attrs += ` dirty="0"`
	if fill != "" {
		inner.WriteString(`<a:solidFill><a:srgbClr val="` + fill + `"/></a:solidFill>`)
	}
	if font != "" && len(font) < 64 {
		inner.WriteString(`<a:latin typeface="` + esc(font) + `"/><a:cs typeface="` + esc(font) + `"/>`)
	}
	if link != "" && linkRel != nil {
		inner.WriteString(`<a:hlinkClick r:id="` + linkRel(link) + `"/>`)
	}
	if inner.Len() == 0 {
		return `<a:rPr` + attrs + `/>`
	}
	return `<a:rPr` + attrs + `>` + inner.String() + `</a:rPr>`
}
