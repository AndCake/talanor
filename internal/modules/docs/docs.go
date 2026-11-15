// Package docs is the Documents module: collaborative editing of Word
// documents (.docx, with pictures, tables, lists and formatting) and of
// Markdown files (.md, plain text with simple formatting).
package docs

import (
	"embed"
	"encoding/json"
	"io/fs"
	"strings"

	"gonext/internal/collab"
	"gonext/internal/modules/docs/docx"
	"gonext/internal/server"
)

// The bundle is built from web/docs with the pure-Go tool in tools/jsbuild.
//go:generate go -C ../../../tools/jsbuild run . build

//go:embed assets
var assets embed.FS

// New returns the Documents module.
func New() server.Module {
	sub, _ := fs.Sub(assets, "assets")
	return collab.NewEditorModule(collab.EditorConfig{
		ID:          "docs",
		Name:        "Documents",
		Description: "Collaborative editing of Word (.docx) and Markdown documents",
		Noun:        "document",
		Folder:      "/Documents",
		Exts:        []string{".docx", ".md", ".markdown"},
		Exclude:     []string{".slides.md"},
		NewExt:      ".docx",
		NewContent:  newDocument,
		Decode:      decode,
		Encode:      encode,
		Images:      true,
		Intro:       "Documents are Word files (.docx), which Word, LibreOffice and Pages open too. Markdown files open here as well.",
		Script:      "docs.js",
		Style:       "docs.css",
		Assets:      sub,
		EditorBody: `{{if .CanWrite}}<div id="dc-toolbar" class="dc-toolbar" role="toolbar" aria-label="Formatting"></div>{{end}}
<div id="dc-notice" class="dc-notice" hidden></div>
<div class="dc-page"><div id="dc-editor"></div></div>`,
	})
}

func isDOCX(name string) bool { return strings.HasSuffix(strings.ToLower(name), ".docx") }

func newDocument(title string) []byte {
	d := docx.Empty()
	d.Doc.Content = []*docx.Node{
		{Type: "heading", Attrs: map[string]any{"level": 1.0}, Content: []*docx.Node{{Type: "text", Text: title}}},
		{Type: "paragraph"},
	}
	b, _ := docx.Encode(d, nil)
	return b
}

// decode gives the editor the document as JSON (.docx) or the text (.md).
func decode(name string, data []byte, media collab.Media) (string, string, error) {
	if !isDOCX(name) {
		return string(data), "", nil
	}
	if len(data) == 0 {
		data = newDocument("")
	}
	d, unsupported, err := docx.Decode(data, media)
	if err != nil {
		return "", "", err
	}
	b, err := json.Marshal(d)
	if err != nil {
		return "", "", err
	}
	notice := ""
	if len(unsupported) > 0 {
		notice = "This document contains " + strings.Join(unsupported, ", ") +
			", which this editor cannot keep. It is open read only; make an editable copy to work on it without them."
	}
	return string(b), notice, nil
}

// encode turns the editor's JSON into a .docx file (Markdown is saved as sent).
func encode(name string, content []byte, media collab.Media) ([]byte, error) {
	if !isDOCX(name) {
		return content, nil
	}
	d, err := docx.ParseJSON(content)
	if err != nil {
		return nil, err
	}
	return docx.Encode(d, media)
}
