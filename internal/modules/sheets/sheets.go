// Package sheets is the Sheets module: collaborative spreadsheets stored as
// CSV files. Formulas are kept in the CSV as "=SUM(A1:A3)" text, which
// other spreadsheet programs evaluate when they open the file.
package sheets

import (
	"embed"
	"io/fs"

	"gonext/internal/collab"
	"gonext/internal/server"
)

// The bundle is built from web/sheets with the pure-Go tool in tools/jsbuild.
//go:generate go -C ../../../tools/jsbuild run . build

//go:embed assets
var assets embed.FS

// New returns the Sheets module.
func New() server.Module {
	sub, _ := fs.Sub(assets, "assets")
	return collab.NewEditorModule(collab.EditorConfig{
		ID:          "sheets",
		Name:        "Sheets",
		Description: "Collaborative spreadsheets (CSV files with formulas)",
		Noun:        "spreadsheet",
		Folder:      "/Documents",
		Exts:        []string{".csv"},
		NewExt:      ".csv",
		NewContent:  func(string) []byte { return nil },
		NavOrder:    55,
		Intro:       "Spreadsheets are CSV files in your files; formulas are kept as =… text, which other spreadsheet programs understand.",
		Script:      "sheets.js",
		Style:       "sheets.css",
		Assets:      sub,
		EditorBody: `<div class="sh-bar">
<input id="sh-addr" class="sh-addr" aria-label="Cell" spellcheck="false" autocomplete="off">
<span class="sh-fx" aria-hidden="true">fx</span>
<input id="sh-formula" class="sh-formula" aria-label="Cell content" spellcheck="false" autocomplete="off" list="sh-functions"{{if not .CanWrite}} readonly{{end}}>
<datalist id="sh-functions"></datalist>
{{if .CanWrite}}<button type="button" id="sh-undo" class="sh-btn" title="Undo (Ctrl+Z)" aria-label="Undo"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M9 14L4 9l5-5"/><path d="M4 9h10a6 6 0 0 1 0 12h-3"/></svg></button>
<button type="button" id="sh-redo" class="sh-btn" title="Redo (Ctrl+Y)" aria-label="Redo"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 14l5-5-5-5"/><path d="M20 9H10a6 6 0 0 0 0 12h3"/></svg></button>{{end}}
</div>
<div class="sh-scroll" tabindex="0" aria-label="Spreadsheet">
<div class="sh-wrap">
<table class="sh-grid"><colgroup></colgroup><thead><tr></tr></thead><tbody></tbody></table>
<div class="sh-sel" hidden></div><div class="sh-active"></div><div class="sh-peers"></div>
<textarea class="sh-input" hidden spellcheck="false" aria-label="Edit cell"></textarea>
</div>
</div>
<div class="sh-menu" role="menu" hidden></div>
<p class="sh-help muted">Type to fill a cell, Enter to edit, = to start a formula. Right-click a row or column header to insert or delete. Copy and paste work with other spreadsheets.</p>`,
	})
}
