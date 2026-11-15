// Package docx converts between Word documents (.docx) and the document
// model edited in the browser: ProseMirror JSON in the schema of
// web/docs/schema.js, plus page settings. Pictures are kept in a media
// store while editing and embedded into the file when writing.
//
// Reading reports features the editor cannot keep (tracked changes,
// comments, headers, text boxes, …) so the caller can open such files
// read only instead of silently dropping them.
package docx

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Node is a ProseMirror node.
type Node struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Content []*Node        `json:"content,omitempty"`
	Text    string         `json:"text,omitempty"`
	Marks   []*Mark        `json:"marks,omitempty"`
}

// Mark is a ProseMirror mark.
type Mark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// Page holds the page setup and default font (lengths in twips, 1/1440 inch).
type Page struct {
	Width    int     `json:"width"`
	Height   int     `json:"height"`
	Margins  [4]int  `json:"margins"` // top, right, bottom, left
	Font     string  `json:"font,omitempty"`
	FontSize float64 `json:"fontSize,omitempty"` // points
}

// Document is what the editor exchanges with the server.
type Document struct {
	Doc  *Node `json:"doc"`
	Page Page  `json:"page"`
}

// A4 with 2.5 cm margins, Calibri 11 pt.
func DefaultPage() Page {
	return Page{Width: 11906, Height: 16838, Margins: [4]int{1418, 1418, 1134, 1418}, Font: "Calibri", FontSize: 11}
}

// Empty returns a document with one empty paragraph.
func Empty() *Document {
	return &Document{Doc: &Node{Type: "doc", Content: []*Node{{Type: "paragraph"}}}, Page: DefaultPage()}
}

// TextWidthPx is the width between the margins in CSS pixels.
func (p Page) TextWidthPx() int {
	w := (p.Width - p.Margins[1] - p.Margins[3]) / 15
	if w < 100 {
		w = 600
	}
	return w
}

// ParseJSON reads the editor's model.
func ParseJSON(data []byte) (*Document, error) {
	var d Document
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("invalid document data: %w", err)
	}
	if d.Doc == nil || d.Doc.Type != "doc" {
		return nil, errors.New("invalid document data")
	}
	if d.Page.Width < 2000 || d.Page.Height < 2000 || d.Page.Width > 50000 || d.Page.Height > 50000 {
		d.Page = DefaultPage()
	}
	if d.Page.Font == "" {
		d.Page.Font = "Calibri"
	}
	if d.Page.FontSize <= 0 || d.Page.FontSize > 72 {
		d.Page.FontSize = 11
	}
	return &d, nil
}

func (n *Node) attr(k string) any {
	if n.Attrs == nil {
		return nil
	}
	return n.Attrs[k]
}

func (n *Node) str(k string) string {
	s, _ := n.attr(k).(string)
	return s
}

func (n *Node) num(k string) float64 {
	switch v := n.attr(k).(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return 0
}

func (m *Mark) str(k string) string {
	if m.Attrs == nil {
		return ""
	}
	s, _ := m.Attrs[k].(string)
	return s
}

func (m *Mark) num(k string) float64 {
	if m.Attrs == nil {
		return 0
	}
	f, _ := m.Attrs[k].(float64)
	return f
}

// Media is where pictures are kept (collab.Media satisfies it).
type Media interface {
	Put(mime string, data []byte) (string, error)
	Get(id string) (string, []byte, error)
}

// maxNodes bounds the work for hostile input.
const maxNodes = 2_000_000
