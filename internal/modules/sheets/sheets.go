// Package sheets is the Sheets module: collaborative spreadsheets stored as
// .xlsx files (with formatting, several sheets, merged cells, …), and plain
// .csv files (values and formulas only, kept as "=SUM(A1:A3)" text).
package sheets

import (
	"embed"
	"encoding/json"
	"io/fs"
	"strings"

	"talanor/internal/collab"
	"talanor/internal/modules/sheets/xlsx"
	"talanor/internal/server"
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
		Description: "Collaborative spreadsheets (.xlsx and .csv files)",
		Noun:        "spreadsheet",
		Folder:      "/Documents",
		Exts:        []string{".xlsx", ".csv"},
		NewExt:      ".xlsx",
		NewContent:  func(string) []byte { b, _ := xlsx.Encode(xlsx.Empty()); return b },
		Decode:      decode,
		Encode:      encode,
		Intro:       "Spreadsheets are .xlsx files, which Excel, LibreOffice and other spreadsheet programs open too. CSV files open here as well (values and formulas only).",
		Script:      "sheets.js",
		Style:       "sheets.css",
		Assets:      sub,
		EditorBody:  editorBody,
	})
}

func isXLSX(name string) bool { return strings.HasSuffix(strings.ToLower(name), ".xlsx") }

// decode gives the editor the workbook as JSON (.xlsx) or the text (.csv).
func decode(name string, data []byte, _ collab.Media) (string, string, error) {
	if !isXLSX(name) {
		return string(data), "", nil
	}
	if len(data) == 0 {
		data, _ = xlsx.Encode(xlsx.Empty())
	}
	wb, unsupported, err := xlsx.Decode(data)
	if err != nil {
		return "", "", err
	}
	b, err := json.Marshal(wb)
	if err != nil {
		return "", "", err
	}
	notice := ""
	if len(unsupported) > 0 {
		notice = "This file contains " + strings.Join(unsupported, ", ") +
			", which this editor cannot keep. It is open read only; make an editable copy to work on it without them."
	}
	return string(b), notice, nil
}

// encode turns the editor's JSON workbook into an .xlsx file (CSV is saved as sent).
func encode(name string, content []byte, _ collab.Media) ([]byte, error) {
	if !isXLSX(name) {
		return content, nil
	}
	wb, err := xlsx.DecodeJSON(content)
	if err != nil {
		return nil, err
	}
	return xlsx.Encode(wb)
}

// editorBody is the spreadsheet below the common top bar; the toolbar and
// sheet tabs are built by the script.
const editorBody = `<div id="sh-notice" class="sh-notice" hidden></div>
<div id="sh-tools" class="sh-tools" role="toolbar" aria-label="Formatting"></div>
<div class="sh-bar">
<input id="sh-addr" class="sh-addr" aria-label="Cell" spellcheck="false" autocomplete="off">
<span class="sh-fx" aria-hidden="true">fx</span>
<input id="sh-formula" class="sh-formula" aria-label="Cell content" spellcheck="false" autocomplete="off" list="sh-functions"{{if not .CanWrite}} readonly{{end}}>
<datalist id="sh-functions"></datalist>
</div>
<div class="sh-scroll" tabindex="0" aria-label="Spreadsheet">
<div class="sh-wrap">
<table class="sh-grid"></table>
<div class="sh-sel" hidden></div><div class="sh-active"></div><div class="sh-peers"></div>
<textarea class="sh-input" hidden spellcheck="false" aria-label="Edit cell"></textarea>
</div>
</div>
<div id="sh-tabs" class="sh-tabs" aria-label="Sheets"></div>
<div class="sh-menu" role="menu" hidden></div>`
