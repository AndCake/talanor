// Package pptx converts between PowerPoint presentations (.pptx) and the
// presentation model edited in the browser: slides with a background,
// speaker notes and freely positioned text boxes and pictures.
//
// Lengths in the model are CSS pixels at 96 dpi (a 16:9 slide is
// 1280 × 720). Text is ProseMirror JSON in the slide text schema of
// web/slides/schema.js. Reading reports what the editor cannot keep
// (animations, charts, tables, master design elements, …) so such files
// can be opened read only.
package pptx

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Presentation is what the editor exchanges with the server.
type Presentation struct {
	Width  float64  `json:"width"`
	Height float64  `json:"height"`
	Font   string   `json:"font,omitempty"` // default font of the text
	Slides []*Slide `json:"slides"`
}

// Slide is one slide.
type Slide struct {
	ID         string      `json:"id"`
	Background *Background `json:"background,omitempty"`
	Notes      string      `json:"notes,omitempty"`
	Elements   []*Element  `json:"elements"`
}

// Background is a colour and/or a picture stretched over the slide.
type Background struct {
	Color string `json:"color,omitempty"`
	Image string `json:"image,omitempty"` // "media:<id>"
}

// Element is a text box or a picture.
type Element struct {
	ID   string  `json:"id"`
	Type string  `json:"type"` // "text" | "image"
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	W    float64 `json:"w"`
	H    float64 `json:"h"`
	Rot  float64 `json:"rot,omitempty"` // degrees, clockwise
	// text boxes
	Text      *Node   `json:"text,omitempty"`
	Fill      string  `json:"fill,omitempty"`
	Line      string  `json:"line,omitempty"`
	LineWidth float64 `json:"lineWidth,omitempty"` // px
	VAlign    string  `json:"valign,omitempty"`    // top | middle | bottom
	// pictures
	Src  string `json:"src,omitempty"`
	Crop *Crop  `json:"crop,omitempty"`
	Alt  string `json:"alt,omitempty"`
}

// Crop is the share cut off each side (0..1).
type Crop struct {
	L float64 `json:"l"`
	T float64 `json:"t"`
	R float64 `json:"r"`
	B float64 `json:"b"`
}

// Node is a ProseMirror node of the slide text schema.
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

// Media is where pictures are kept (collab.Media satisfies it).
type Media interface {
	Put(mime string, data []byte) (string, error)
	Get(id string) (string, []byte, error)
}

const (
	emuPx     = 9525 // EMU per CSS pixel
	maxSlides = 2000
	maxElems  = 20000
)

// New returns a presentation with a title slide.
func New(title string) *Presentation {
	para := func(text string, size float64, align string) *Node {
		p := &Node{Type: "paragraph", Attrs: map[string]any{"align": align}}
		if text != "" {
			p.Content = []*Node{{Type: "text", Text: text, Marks: []*Mark{{Type: "font_size", Attrs: map[string]any{"size": size}}}}}
		}
		return p
	}
	doc := func(ps ...*Node) *Node { return &Node{Type: "doc", Content: ps} }
	return &Presentation{Width: 1280, Height: 720, Font: "Calibri", Slides: []*Slide{{
		ID: "s1",
		Elements: []*Element{
			{ID: "e1", Type: "text", X: 160, Y: 220, W: 960, H: 150, VAlign: "bottom", Text: doc(para(title, 54, "center"))},
			{ID: "e2", Type: "text", X: 160, Y: 390, W: 960, H: 90, Text: doc(para("", 24, "center"))},
		},
	}}}
}

// ParseJSON reads the editor's model.
func ParseJSON(data []byte) (*Presentation, error) {
	var p Presentation
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("invalid presentation data: %w", err)
	}
	if p.Width < 100 || p.Height < 100 || p.Width > 20000 || p.Height > 20000 {
		p.Width, p.Height = 1280, 720
	}
	if len(p.Slides) > maxSlides {
		return nil, errors.New("too many slides")
	}
	n := 0
	for _, s := range p.Slides {
		if s == nil {
			return nil, errors.New("invalid slide")
		}
		n += len(s.Elements)
		for _, e := range s.Elements {
			if e == nil {
				return nil, errors.New("invalid element")
			}
		}
	}
	if n > maxElems {
		return nil, errors.New("too many elements")
	}
	if p.Font == "" {
		p.Font = "Calibri"
	}
	return &p, nil
}

var hexColor = regexp.MustCompile(`^#?([0-9a-fA-F]{6})$`)

func color6(s string) string {
	if m := hexColor.FindStringSubmatch(s); m != nil {
		return strings.ToUpper(m[1])
	}
	return ""
}

func (n *Node) str(k string) string {
	if n.Attrs == nil {
		return ""
	}
	s, _ := n.Attrs[k].(string)
	return s
}

func (n *Node) num(k string) float64 {
	if n.Attrs == nil {
		return 0
	}
	f, _ := n.Attrs[k].(float64)
	return f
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
