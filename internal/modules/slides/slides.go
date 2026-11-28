// Package slides is the Slides module: collaborative presentations stored
// as PowerPoint files (.pptx), with freely positioned text boxes and
// pictures, backgrounds and speaker notes.
package slides

import (
	"embed"
	"encoding/json"
	"io/fs"
	"strings"

	"talanor/internal/collab"
	"talanor/internal/modules/slides/pptx"
	"talanor/internal/server"
)

// The bundle is built from web/slides with the pure-Go tool in tools/jsbuild.
//go:generate go -C ../../../tools/jsbuild run . build

//go:embed assets
var assets embed.FS

// New returns the Slides module.
func New() server.Module {
	sub, _ := fs.Sub(assets, "assets")
	return collab.NewEditorModule(collab.EditorConfig{
		ID:          "slides",
		Name:        "Slides",
		Description: "Collaborative presentations (.pptx)",
		Noun:        "presentation",
		Folder:      "/Documents",
		Exts:        []string{".pptx"},
		NewExt:      ".pptx",
		NewContent: func(title string) []byte {
			b, _ := pptx.Encode(pptx.New(title), nil)
			return b
		},
		Decode: decode,
		Encode: encode,
		Images: true,
		Intro:  "Presentations are PowerPoint files (.pptx), which PowerPoint, LibreOffice Impress, Keynote and Google Slides open too.",
		Script: "slides.js",
		Style:  "slides.css",
		Assets: sub,
		EditorBody: `<div id="sl-notice" class="sl-notice" hidden></div>
<div id="sl-toolbar" class="sl-toolbar" role="toolbar" aria-label="Slide tools"></div>
<div class="sl-main">
<nav id="sl-sorter" class="sl-sorter" aria-label="Slides"></nav>
<div class="sl-center">
<div id="sl-stage" class="sl-stage"><div id="sl-canvas" class="sl-canvas"></div></div>
<label class="sl-notes-label" for="sl-notes">Speaker notes</label>
<textarea id="sl-notes" class="sl-notes" placeholder="Notes for the presenter"{{if not .CanWrite}} readonly{{end}}></textarea>
</div>
</div>`,
	})
}

func decode(name string, data []byte, media collab.Media) (string, string, error) {
	if len(data) == 0 {
		data, _ = pptx.Encode(pptx.New(""), nil)
	}
	p, unsupported, err := pptx.Decode(data, media)
	if err != nil {
		return "", "", err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", "", err
	}
	notice := ""
	if len(unsupported) > 0 {
		notice = "This presentation contains " + strings.Join(unsupported, ", ") +
			", which this editor cannot keep. It is open read only; make an editable copy to work on it without them."
	}
	return string(b), notice, nil
}

func encode(name string, content []byte, media collab.Media) ([]byte, error) {
	p, err := pptx.ParseJSON(content)
	if err != nil {
		return nil, err
	}
	return pptx.Encode(p, media)
}
