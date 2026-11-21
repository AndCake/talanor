package server

// Text of documents for the full-text search: plain text and code, Office
// (docx, xlsx, pptx), OpenDocument (odt, ods, odp) and PDF. Everything is
// read with limits; damaged files give no text, not an error.

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

const (
	maxIndexedText = 512 << 10 // text kept per file
	maxTextSource  = 25 << 20  // larger files are not read
)

var errNoText = errors.New("no text extractor")

var textExts = map[string]bool{
	".txt": true, ".md": true, ".markdown": true, ".csv": true, ".tsv": true, ".json": true, ".xml": true, ".yaml": true, ".yml": true,
	".toml": true, ".ini": true, ".log": true, ".html": true, ".htm": true, ".css": true, ".js": true, ".mjs": true, ".ts": true,
	".go": true, ".py": true, ".rs": true, ".c": true, ".h": true, ".cpp": true, ".java": true, ".kt": true, ".rb": true, ".php": true,
	".sh": true, ".sql": true, ".tex": true, ".rst": true, ".org": true, ".vcf": true, ".ics": true, ".srt": true,
}

var officeExts = map[string]bool{".docx": true, ".xlsx": true, ".pptx": true, ".odt": true, ".ods": true, ".odp": true, ".pdf": true}

// canExtractText tells whether a file's text can be indexed.
func canExtractText(name string, size int64) bool {
	ext := strings.ToLower(path.Ext(name))
	return size > 0 && size <= maxTextSource && (textExts[ext] || officeExts[ext])
}

// extractText returns the text of the file at p (name gives the type).
func extractText(p, name string) (string, error) {
	ext := strings.ToLower(path.Ext(name))
	switch {
	case textExts[ext]:
		return plainText(p)
	case ext == ".pdf":
		return pdfText(p)
	case officeExts[ext]:
		return zipXMLText(p, ext)
	}
	return "", errNoText
}

func limitText(s string) string {
	if len(s) <= maxIndexedText {
		return s
	}
	s = s[:maxIndexedText]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func plainText(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxIndexedText))
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(b, 0) >= 0 {
		return "", nil // binary
	}
	if !utf8.Valid(b) {
		// Most likely Latin-1 / Windows-1252.
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
		}
		return string(r), nil
	}
	return string(b), nil
}

// zipXMLText reads the text of Office and OpenDocument files.
func zipXMLText(p, ext string) (string, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	var parts []string
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	numbered := func(prefix string) []string {
		var out []string
		for n := range files {
			if strings.HasPrefix(n, prefix) && strings.HasSuffix(n, ".xml") && !strings.Contains(n[len(prefix):], "/") {
				out = append(out, n)
			}
		}
		num := func(s string) int {
			d := strings.TrimSuffix(strings.TrimPrefix(s, prefix), ".xml")
			d = strings.TrimLeft(d, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
			n, _ := strconv.Atoi(d)
			return n
		}
		sort.Slice(out, func(i, j int) bool { return num(out[i]) < num(out[j]) })
		return out
	}
	switch ext {
	case ".docx":
		parts = append(parts, "word/document.xml")
		parts = append(parts, numbered("word/header")...)
		parts = append(parts, numbered("word/footer")...)
		parts = append(parts, "word/footnotes.xml", "word/comments.xml")
	case ".pptx":
		parts = append(parts, numbered("ppt/slides/slide")...)
		parts = append(parts, numbered("ppt/notesSlides/notesSlide")...)
	case ".xlsx":
		parts = append(parts, "xl/workbook.xml", "xl/sharedStrings.xml")
		parts = append(parts, numbered("xl/worksheets/sheet")...)
	default: // OpenDocument
		parts = append(parts, "content.xml")
	}
	var b strings.Builder
	for _, name := range parts {
		f := files[name]
		if f == nil || f.UncompressedSize64 > 64<<20 {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		xmlText(&b, io.LimitReader(rc, 64<<20), ext)
		rc.Close()
		b.WriteString("\n")
		if b.Len() > maxIndexedText {
			break
		}
	}
	return limitText(b.String()), nil
}

// xmlText appends the character data of the text elements of an Office
// XML part, with line breaks after paragraphs.
func xmlText(b *strings.Builder, r io.Reader, ext string) {
	dec := xml.NewDecoder(r)
	dec.Strict = false
	inText := 0
	for b.Len() <= maxIndexedText {
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t": // w:t, a:t, sheet strings
				inText++
			case "sheet": // workbook: sheet names
				for _, a := range t.Attr {
					if a.Name.Local == "name" {
						b.WriteString(a.Value + "\n")
					}
				}
			case "tab":
				b.WriteString("\t")
			case "br", "line-break":
				b.WriteString("\n")
			case "s": // OpenDocument spaces
				if strings.HasPrefix(ext, ".od") {
					b.WriteString(" ")
				}
			}
			if strings.HasPrefix(ext, ".od") && (t.Name.Local == "p" || t.Name.Local == "h" || t.Name.Local == "span") {
				inText++
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText--
				if ext == ".xlsx" {
					b.WriteString(" ")
				}
			case "p", "h":
				if strings.HasPrefix(ext, ".od") {
					inText--
				}
				b.WriteString("\n")
			case "span":
				if strings.HasPrefix(ext, ".od") {
					inText--
				}
			case "si", "row", "tr": // spreadsheet strings and rows
				b.WriteString("\n")
			}
		case xml.CharData:
			if inText > 0 {
				b.Write(t)
			}
		}
	}
}

// pdfText reads the text of a PDF (best effort: scanned pages have none).
func pdfText(p string) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			text, err = "", fmt.Errorf("pdf: %v", r)
		}
	}()
	f, r, err := pdf.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var b strings.Builder
	deadline := time.Now().Add(20 * time.Second)
	for i := 1; i <= r.NumPage() && b.Len() <= maxIndexedText && time.Now().Before(deadline); i++ {
		page := r.Page(i)
		if page.V.IsNull() {
			continue
		}
		fonts := map[string]*pdf.Font{}
		for _, name := range page.Fonts() {
			f := page.Font(name)
			fonts[name] = &f
		}
		t, err := page.GetPlainText(fonts)
		if err != nil {
			continue
		}
		b.WriteString(t)
		b.WriteString("\n")
	}
	s := b.String()
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return limitText(s), nil
}
