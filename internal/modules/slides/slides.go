// Package slides is the Slides module: presentations written together as
// Markdown (".slides.md" files). Slides are separated by a horizontal
// line ("---"), and a paragraph starting with "Note:" begins a slide's
// speaker notes. The files also work with Markdown slide tools like Marp
// or reveal.js.
package slides

import (
	"embed"
	"io/fs"
	"strings"

	"gonext/internal/collab"
	"gonext/internal/server"
)

// The bundle is built from web/slides with the pure-Go tool in tools/jsbuild.
//go:generate go -C ../../../tools/jsbuild run . build

//go:embed assets
var assets embed.FS

func newDeck(title string) []byte {
	title = strings.TrimSpace(title)
	return []byte("# " + title + "\n\nSubtitle or your name\n\n---\n\n## First point\n\n* Something worth saying\n* Something else\n\nNote: Speaker notes go below a line starting with \"Note:\". Only you see them in the presenter view.\n")
}

// New returns the Slides module.
func New() server.Module {
	sub, _ := fs.Sub(assets, "assets")
	return collab.NewEditorModule(collab.EditorConfig{
		ID:          "slides",
		Name:        "Slides",
		Description: "Collaborative presentations written in Markdown",
		Noun:        "presentation",
		Folder:      "/Documents",
		Exts:        []string{".slides.md"},
		NewExt:      ".slides.md",
		NewContent:  newDeck,
		NavOrder:    57,
		Intro:       "Presentations are Markdown files (name.slides.md): a horizontal line starts a new slide, and a paragraph beginning with \"Note:\" holds the speaker notes.",
		Script:      "slides.js",
		Style:       "slides.css",
		Assets:      sub,
		EditorBody: `{{if .CanWrite}}<div id="dc-toolbar" class="dc-toolbar" role="toolbar" aria-label="Formatting"></div>{{end}}
<div class="sl-layout">
<div class="dc-page"><div id="dc-editor"></div></div>
<aside class="sl-side" aria-label="Slides">
<div class="sl-tools">
<button class="btn" type="button" id="sl-present" title="Present (Esc ends, S opens the presenter view)">Present</button>
<button class="btn light" type="button" id="sl-presenter" title="Present with notes, next slide and timer in a second window">Presenter view</button>
{{if .CanWrite}}<button class="btn light" type="button" id="sl-add">Add slide</button>{{end}}
<span class="sp"></span><span id="sl-counter"></span>
</div>
<div id="sl-stage"></div>
<div id="sl-strip"></div>
</aside>
</div>`,
	})
}
