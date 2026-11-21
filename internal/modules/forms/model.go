package forms

import (
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Def is a form: sections shown one after the other. After a section the
// form continues with the next one, unless the section says otherwise
// (Next) or a chosen option of a single choice question jumps (Goto; the
// last such answer in the section wins). Jumps only go forward, so every
// path ends.
type Def struct {
	Sections []Section `json:"sections"`
}

type Section struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Questions   []Question `json:"questions"`
	Next        string     `json:"next,omitempty"` // "" = next section, "submit", or a section id
}

type Question struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Label    string   `json:"label"`
	Help     string   `json:"help,omitempty"`
	Required bool     `json:"required,omitempty"`
	Options  []Option `json:"options,omitempty"`
	Min      int      `json:"min,omitempty"` // scale
	Max      int      `json:"max,omitempty"`
	// Show, when set, shows the question only when earlier answers match.
	// Hidden questions are not required and their answers are dropped.
	Show *Cond `json:"show,omitempty"`
}

// Cond is a condition on earlier answers.
type Cond struct {
	Any   bool   `json:"any,omitempty"` // one rule is enough (default: all rules)
	Rules []Rule `json:"rules"`
}

// Rule compares the answer to an earlier question.
type Rule struct {
	Q     string `json:"q"`
	Op    string `json:"op"` // is, isnot, contains, answered, empty, gt, lt
	Value string `json:"value,omitempty"`
}

var ops = map[string]bool{"is": true, "isnot": true, "contains": true, "answered": true, "empty": true, "gt": true, "lt": true}

func (r Rule) match(a Answers) bool {
	vals := a[r.Q]
	switch r.Op {
	case "answered":
		return len(vals) > 0
	case "empty":
		return len(vals) == 0
	case "is", "isnot":
		is := slices.ContainsFunc(vals, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(r.Value)) })
		return is == (r.Op == "is")
	case "contains":
		return slices.ContainsFunc(vals, func(v string) bool {
			return strings.Contains(strings.ToLower(v), strings.ToLower(strings.TrimSpace(r.Value)))
		})
	case "gt", "lt":
		if len(vals) == 0 {
			return false
		}
		x, err1 := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(vals[0]), ",", "."), 64)
		y, err2 := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(r.Value), ",", "."), 64)
		if err1 != nil || err2 != nil {
			return false
		}
		if r.Op == "gt" {
			return x > y
		}
		return x < y
	}
	return false
}

// visible tells whether q is shown with these answers.
func (q *Question) visible(a Answers) bool {
	if q.Show == nil || len(q.Show.Rules) == 0 {
		return true
	}
	for _, r := range q.Show.Rules {
		if m := r.match(a); m == q.Show.Any {
			return m
		}
	}
	return !q.Show.Any
}

type Option struct {
	Label string `json:"label"`
	Goto  string `json:"goto,omitempty"` // choice and dropdown: "" = as the section says, "submit", or a section id
}

const (
	submit       = "submit"
	maxSections  = 50
	maxQuestions = 200
	maxOptions   = 100
	maxAnswer    = 5000
)

// Question types.
var types = map[string]string{
	"text": "Short answer", "paragraph": "Paragraph", "email": "Email", "number": "Number", "date": "Date", "time": "Time",
	"choice": "Choices (one answer)", "dropdown": "Dropdown", "checkboxes": "Choices (several answers)", "scale": "Linear scale",
}

func (q *Question) hasOptions() bool {
	return q.Type == "choice" || q.Type == "dropdown" || q.Type == "checkboxes"
}

func (q *Question) branches() bool { return q.Type == "choice" || q.Type == "dropdown" }

var idRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,24}$`)

// Validate checks a definition from the editor and normalizes it.
func (d *Def) Validate() error {
	if len(d.Sections) == 0 {
		return errors.New("the form needs at least one section")
	}
	if len(d.Sections) > maxSections {
		return fmt.Errorf("at most %d sections", maxSections)
	}
	pos := map[string]int{}
	qids := map[string]bool{}
	n := 0
	for i := range d.Sections {
		sec := &d.Sections[i]
		if !idRe.MatchString(sec.ID) || pos[sec.ID] != 0 {
			return fmt.Errorf("section %d: invalid or duplicate id", i+1)
		}
		pos[sec.ID] = i + 1
		sec.Title = strings.TrimSpace(sec.Title)
		for j := range sec.Questions {
			q := &sec.Questions[j]
			n++
			if !idRe.MatchString(q.ID) || qids[q.ID] {
				return fmt.Errorf("section %d, question %d: invalid or duplicate id", i+1, j+1)
			}
			qids[q.ID] = true
			if types[q.Type] == "" {
				return fmt.Errorf("question %q: unknown type %q", q.Label, q.Type)
			}
			q.Label = strings.TrimSpace(q.Label)
			if q.Label == "" {
				return fmt.Errorf("section %d, question %d: please enter the question", i+1, j+1)
			}
			if len(q.Label) > 500 || len(q.Help) > 2000 {
				return fmt.Errorf("question %q is too long", q.Label)
			}
			if q.hasOptions() {
				var opts []Option
				seen := map[string]bool{}
				for _, o := range q.Options {
					o.Label = strings.TrimSpace(o.Label)
					if o.Label == "" || seen[o.Label] {
						continue
					}
					seen[o.Label] = true
					if !q.branches() {
						o.Goto = ""
					}
					opts = append(opts, o)
				}
				if len(opts) == 0 {
					return fmt.Errorf("question %q needs options", q.Label)
				}
				if len(opts) > maxOptions {
					return fmt.Errorf("question %q: at most %d options", q.Label, maxOptions)
				}
				q.Options = opts
			} else {
				q.Options = nil
			}
			if q.Type == "scale" {
				if q.Min != 0 && q.Min != 1 {
					q.Min = 1
				}
				if q.Max < 2 || q.Max > 10 {
					q.Max = 5
				}
			} else {
				q.Min, q.Max = 0, 0
			}
			// Conditions refer to questions before this one.
			if q.Show != nil {
				var rules []Rule
				for _, r := range q.Show.Rules {
					if r.Q == "" {
						continue
					}
					if !qids[r.Q] || r.Q == q.ID {
						return fmt.Errorf("question %q: “Show only if” must refer to a question before it", q.Label)
					}
					if !ops[r.Op] {
						return fmt.Errorf("question %q: unknown condition %q", q.Label, r.Op)
					}
					if r.Op == "answered" || r.Op == "empty" {
						r.Value = ""
					}
					if len(r.Value) > 500 {
						return fmt.Errorf("question %q: the condition value is too long", q.Label)
					}
					rules = append(rules, r)
				}
				if len(rules) > 20 {
					return fmt.Errorf("question %q: at most 20 conditions", q.Label)
				}
				q.Show.Rules = rules
				if len(rules) == 0 {
					q.Show = nil
				}
			}
		}
	}
	if n > maxQuestions {
		return fmt.Errorf("at most %d questions", maxQuestions)
	}
	// Jumps go to later sections (or submit).
	jump := func(from int, to, what string) error {
		if to == "" || to == submit {
			return nil
		}
		if p := pos[to]; p == 0 || p-1 <= from {
			return fmt.Errorf("%s in section %d jumps to a section that is not after it", what, from+1)
		}
		return nil
	}
	for i, sec := range d.Sections {
		if err := jump(i, sec.Next, "“After this section”"); err != nil {
			return err
		}
		for _, q := range sec.Questions {
			for _, o := range q.Options {
				if err := jump(i, o.Goto, fmt.Sprintf("option %q", o.Label)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Questions lists all questions in order.
func (d *Def) Questions() []Question {
	var out []Question
	for _, s := range d.Sections {
		out = append(out, s.Questions...)
	}
	return out
}

func (d *Def) index(id string) int {
	return slices.IndexFunc(d.Sections, func(s Section) bool { return s.ID == id })
}

// Answers maps question ids to the answers (several for checkboxes).
type Answers map[string][]string

func (a Answers) get(id string) string {
	if v := a[id]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// next returns the section after section i given the answers, or -1 to
// submit.
func (d *Def) next(i int, a Answers) int {
	target := d.Sections[i].Next
	for _, q := range d.Sections[i].Questions {
		if !q.branches() || !q.visible(a) {
			continue
		}
		v := a.get(q.ID)
		for _, o := range q.Options {
			if o.Label == v && o.Goto != "" {
				target = o.Goto
			}
		}
	}
	switch target {
	case "":
		if i+1 < len(d.Sections) {
			return i + 1
		}
		return -1
	case submit:
		return -1
	}
	if j := d.index(target); j > i {
		return j
	}
	return -1
}

// Path is the sections a person goes through with these answers, up to and
// including section stop (or to the end with stop = -1).
func (d *Def) Path(a Answers, stop int) []int {
	var out []int
	for i := 0; i >= 0 && i < len(d.Sections); i = d.next(i, a) {
		out = append(out, i)
		if i == stop {
			break
		}
	}
	return out
}

// checkSection validates the answers of one section, normalizing them in a.
// It returns errors per question id.
func (d *Def) checkSection(i int, a Answers) map[string]string {
	errs := map[string]string{}
	for _, q := range d.Sections[i].Questions {
		// Hidden questions (by earlier answers, in order) don't count.
		if !q.visible(a) {
			delete(a, q.ID)
			continue
		}
		var vals []string
		for _, v := range a[q.ID] {
			if v = strings.TrimSpace(v); v != "" {
				vals = append(vals, v)
			}
		}
		if q.Type != "paragraph" && len(vals) > 1 && q.Type != "checkboxes" {
			vals = vals[:1]
		}
		bad := ""
		for _, v := range vals {
			if len(v) > maxAnswer {
				bad = "This answer is too long."
			}
			switch q.Type {
			case "email":
				if ad, err := mail.ParseAddress(v); err != nil || ad.Address != v {
					bad = "Please enter an email address."
				}
			case "number":
				if _, err := strconv.ParseFloat(strings.ReplaceAll(v, ",", "."), 64); err != nil {
					bad = "Please enter a number."
				}
			case "date":
				if _, err := time.Parse("2006-01-02", v); err != nil {
					bad = "Please enter a date."
				}
			case "time":
				if _, err := time.Parse("15:04", v); err != nil {
					bad = "Please enter a time."
				}
			case "scale":
				if n, err := strconv.Atoi(v); err != nil || n < q.Min || n > q.Max {
					bad = "Please choose a value."
				}
			case "choice", "dropdown", "checkboxes":
				if !slices.ContainsFunc(q.Options, func(o Option) bool { return o.Label == v }) {
					bad = "Please choose one of the options."
				}
			}
		}
		if bad == "" && q.Required && len(vals) == 0 {
			bad = "This question is required."
		}
		if bad != "" {
			errs[q.ID] = bad
		}
		if len(vals) > 0 {
			a[q.ID] = vals
		} else {
			delete(a, q.ID)
		}
	}
	return errs
}

// Final checks all sections on the path and drops answers to questions
// that are not on it.
func (d *Def) Final(a Answers) (Answers, int, map[string]string) {
	out := Answers{}
	path := d.Path(a, -1)
	for _, i := range path {
		for _, q := range d.Sections[i].Questions {
			if v, ok := a[q.ID]; ok {
				out[q.ID] = v
			}
		}
		if errs := d.checkSection(i, out); len(errs) > 0 {
			return nil, i, errs
		}
	}
	// A changed answer on the way may have changed the path; check again.
	if !slices.Equal(d.Path(out, -1), path) {
		return d.Final(out)
	}
	return out, -1, nil
}

// cell is the text written to the spreadsheet for an answer.
func (q *Question) cell(vals []string) string {
	return strings.Join(vals, ", ")
}

func newDef() Def {
	return Def{Sections: []Section{{ID: "s1", Questions: []Question{
		{ID: "q1", Type: "text", Label: "Name", Required: true},
	}}}}
}
