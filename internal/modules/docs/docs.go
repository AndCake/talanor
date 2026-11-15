// Package docs is the Documents module: collaborative editing of Markdown
// files in the browser. Documents are ordinary .md files in the user's
// files, so they sync to the desktop and phone and work with any editor.
package docs

import (
	"embed"
	"io/fs"

	"gonext/internal/collab"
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
		Description: "Collaborative editing of Markdown documents",
		Noun:        "document",
		Folder:      "/Documents",
		Exts:        []string{".md", ".markdown"},
		Exclude:     []string{".slides.md"},
		NewExt:      ".md",
		NewContent:  func(title string) []byte { return []byte("# " + title + "\n\n") },
		NavOrder:    50,
		Intro:       "Documents are Markdown files in your files, so they also open in any other editor.",
		Script:      "docs.js",
		Style:       "docs.css",
		Assets:      sub,
		EditorBody: `{{if .CanWrite}}<div id="dc-toolbar" class="dc-toolbar" role="toolbar" aria-label="Formatting"></div>{{end}}
<div class="dc-page"><div id="dc-editor"></div></div>`,
	})
}
