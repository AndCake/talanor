// Package boards is the Whiteboards module: collaborative drawing boards
// stored as .excalidraw files (the open JSON format of Excalidraw, which
// excalidraw.com and its apps open too). The editor draws the common
// element types; others (frames, embeds, …) are kept as they are and
// shown as placeholders, so nothing in a file is lost.
package boards

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"

	"talanor/internal/collab"
	"talanor/internal/server"
)

// The bundle is built from web/boards with the pure-Go tool in tools/jsbuild.
//go:generate go -C ../../../tools/jsbuild run . build

//go:embed assets
var assets embed.FS

// Empty is a new board.
const Empty = `{
  "type": "excalidraw",
  "version": 2,
  "source": "talanor",
  "elements": [],
  "appState": {"gridSize": null, "viewBackgroundColor": "#ffffff"},
  "files": {}
}
`

const maxBoard = 50 << 20

// New returns the Whiteboards module.
func New() server.Module {
	sub, _ := fs.Sub(assets, "assets")
	return collab.NewEditorModule(collab.EditorConfig{
		ID:          "boards",
		Name:        "Whiteboards",
		Description: "Collaborative whiteboards (.excalidraw files)",
		Noun:        "whiteboard",
		Folder:      "/Documents",
		Exts:        []string{".excalidraw"},
		NewExt:      ".excalidraw",
		NewContent:  func(string) []byte { return []byte(Empty) },
		Decode:      decode,
		Encode:      encode,
		Intro:       "Whiteboards are .excalidraw files: draw, write and stick notes together in real time. Excalidraw (excalidraw.com and its apps) opens them too.",
		Script:      "boards.js",
		Style:       "boards.css",
		Assets:      sub,
		EditorBody:  editorBody,
		CSP: "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
			"connect-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'self'; form-action 'self'",
	})
}

// decode checks that the file is a board and gives it to the editor as is.
func decode(name string, data []byte, _ collab.Media) (string, string, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return Empty, "", nil
	}
	if err := check(data); err != nil {
		return "", "", err
	}
	return string(data), "", nil
}

// encode stores the editor's JSON (indented like Excalidraw does).
func encode(name string, content []byte, _ collab.Media) ([]byte, error) {
	if err := check(content); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, content, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func check(data []byte) error {
	if len(data) > maxBoard {
		return errors.New("the board is too large")
	}
	var doc struct {
		Type     string            `json:"type"`
		Elements []json.RawMessage `json:"elements"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return errors.New("this is not a whiteboard file (invalid JSON)")
	}
	if doc.Type != "" && doc.Type != "excalidraw" {
		return errors.New("this is not an Excalidraw file")
	}
	return nil
}

// editorBody is the board below the common top bar; the script builds the
// tools.
const editorBody = `<div class="bd" id="bd">
<div class="bd-tools" id="bd-tools" role="toolbar" aria-label="Tools"></div>
<div class="bd-stage" id="bd-stage" tabindex="0" aria-label="Whiteboard">
<svg class="bd-svg" id="bd-svg" xmlns="http://www.w3.org/2000/svg"></svg>
<div class="bd-peers" id="bd-peers"></div>
<textarea class="bd-text" id="bd-text" hidden spellcheck="true" aria-label="Text"></textarea>
</div>
<div class="bd-zoom" id="bd-zoom"></div>
</div>`
