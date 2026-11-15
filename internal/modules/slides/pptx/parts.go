package pptx

import "strings"

// Fixed parts of a written presentation: one slide master with a blank
// layout, a theme, a notes master and the small property parts PowerPoint
// expects.

const (
	nsA  = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"`
	nsR  = `xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	nsP  = `xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`
	head = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
	ns3  = nsA + ` ` + nsR + ` ` + nsP
	relT = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"

	emptyTree = `<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr>` +
		`<p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>`
	clrMap = `<p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>`
)

func defRPr(size int, font string) string {
	return `<a:defRPr sz="` + itoa(size) + `"><a:solidFill><a:schemeClr val="tx1"/></a:solidFill><a:latin typeface="` + font + `"/><a:ea typeface="` + font + `"/><a:cs typeface="` + font + `"/></a:defRPr>`
}

func levels(size int, font string) string {
	var b strings.Builder
	for l := 1; l <= 9; l++ {
		b.WriteString(`<a:lvl` + itoa(l) + `pPr marL="` + itoa((l-1)*457200) + `" algn="l" defTabSz="914400" rtl="0" eaLnBrk="1" latinLnBrk="0" hangingPunct="1">` + defRPr(size, font) + `</a:lvl` + itoa(l) + `pPr>`)
	}
	return b.String()
}

func slideMasterXML() string {
	return head + `<p:sldMaster ` + ns3 + `><p:cSld><p:bg><p:bgRef idx="1001"><a:schemeClr val="bg1"/></p:bgRef></p:bg><p:spTree>` + emptyTree + `</p:spTree></p:cSld>` +
		clrMap + `<p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst>` +
		`<p:txStyles><p:titleStyle>` + levels(4400, "+mj-lt") + `</p:titleStyle><p:bodyStyle>` + levels(2800, "+mn-lt") + `</p:bodyStyle><p:otherStyle>` + levels(1800, "+mn-lt") + `</p:otherStyle></p:txStyles></p:sldMaster>`
}

func slideLayoutXML() string {
	return head + `<p:sldLayout ` + ns3 + ` type="blank" preserve="1"><p:cSld name="Blank"><p:spTree>` + emptyTree + `</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`
}

func notesMasterXML() string {
	return head + `<p:notesMaster ` + ns3 + `><p:cSld><p:bg><p:bgRef idx="1001"><a:schemeClr val="bg1"/></p:bgRef></p:bg><p:spTree>` + emptyTree + `</p:spTree></p:cSld>` + clrMap +
		`<p:notesStyle>` + levels(1200, "+mn-lt") + `</p:notesStyle></p:notesMaster>`
}

func notesSlideXML(notes string) string {
	var b strings.Builder
	b.WriteString(head + `<p:notes ` + ns3 + `><p:cSld><p:spTree>` + emptyTree +
		`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Notes Placeholder 1"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph type="body" idx="1"/></p:nvPr></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:lstStyle/>`)
	for _, line := range strings.Split(notes, "\n") {
		b.WriteString(`<a:p>`)
		if line != "" {
			b.WriteString(`<a:r><a:rPr lang="en-US" dirty="0"/><a:t>` + esc(line) + `</a:t></a:r>`)
		}
		b.WriteString(`</a:p>`)
	}
	b.WriteString(`</p:txBody></p:sp></p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:notes>`)
	return b.String()
}

func themeXML(font string) string {
	f := esc(font)
	style := func(inner string) string { return inner + inner + inner }
	return head + `<a:theme ` + nsA + ` name="Office Theme"><a:themeElements><a:clrScheme name="Office">` +
		`<a:dk1><a:sysClr val="windowText" lastClr="000000"/></a:dk1><a:lt1><a:sysClr val="window" lastClr="FFFFFF"/></a:lt1>` +
		`<a:dk2><a:srgbClr val="44546A"/></a:dk2><a:lt2><a:srgbClr val="E7E6E6"/></a:lt2>` +
		`<a:accent1><a:srgbClr val="4472C4"/></a:accent1><a:accent2><a:srgbClr val="ED7D31"/></a:accent2><a:accent3><a:srgbClr val="A5A5A5"/></a:accent3>` +
		`<a:accent4><a:srgbClr val="FFC000"/></a:accent4><a:accent5><a:srgbClr val="5B9BD5"/></a:accent5><a:accent6><a:srgbClr val="70AD47"/></a:accent6>` +
		`<a:hlink><a:srgbClr val="0563C1"/></a:hlink><a:folHlink><a:srgbClr val="954F72"/></a:folHlink></a:clrScheme>` +
		`<a:fontScheme name="Office"><a:majorFont><a:latin typeface="` + f + `"/><a:ea typeface=""/><a:cs typeface=""/></a:majorFont>` +
		`<a:minorFont><a:latin typeface="` + f + `"/><a:ea typeface=""/><a:cs typeface=""/></a:minorFont></a:fontScheme>` +
		`<a:fmtScheme name="Office"><a:fillStyleLst>` + style(`<a:solidFill><a:schemeClr val="phClr"/></a:solidFill>`) + `</a:fillStyleLst>` +
		`<a:lnStyleLst>` + style(`<a:ln w="12700" cap="flat" cmpd="sng" algn="ctr"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:prstDash val="solid"/><a:miter lim="800000"/></a:ln>`) + `</a:lnStyleLst>` +
		`<a:effectStyleLst>` + style(`<a:effectStyle><a:effectLst/></a:effectStyle>`) + `</a:effectStyleLst>` +
		`<a:bgFillStyleLst>` + style(`<a:solidFill><a:schemeClr val="phClr"/></a:solidFill>`) + `</a:bgFillStyleLst></a:fmtScheme>` +
		`</a:themeElements><a:objectDefaults/><a:extraClrSchemeLst/></a:theme>`
}

func presPropsXML() string { return head + `<p:presentationPr ` + ns3 + `/>` }

func viewPropsXML() string {
	return head + `<p:viewPr ` + ns3 + `><p:normalViewPr><p:restoredLeft sz="15620"/><p:restoredTop sz="94660"/></p:normalViewPr><p:gridSpacing cx="76200" cy="76200"/></p:viewPr>`
}

func tableStylesXML() string {
	return head + `<a:tblStyleLst ` + nsA + ` def="{5C22544A-7EE6-4342-B048-85BDC9FD1C3A}"/>`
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

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var d []byte
	for n > 0 {
		d = append([]byte{byte('0' + n%10)}, d...)
		n /= 10
	}
	if neg {
		d = append([]byte{'-'}, d...)
	}
	return string(d)
}
