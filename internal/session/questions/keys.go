package questions

import (
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/session"
)

// Keys of the terminal.
const (
	KeyEnter = "\r"
	KeyDown  = "\x1b[B"
	KeyTab   = "\t"
	KeyEsc   = "\x1b"
)

// Step is one key of a form answer, and the screen that the key needs.
type Step struct {
	Question *string      // the question of the tab; nil: the review page
	Cursor   string       // the start of the cursor row, for example "4." or "Next|Submit"; "" for any
	Boxes    map[int]bool // the boxes of a multi question before the key
	Keys     string
}

// Holds tells whether the form on the screen is at this step.
func (s Step) Holds(f Form) bool {
	if s.Question != nil {
		if f.Review || len(f.Items) != 1 || flat(f.Items[0].Text) != flat(*s.Question) {
			return false
		}
	} else if !f.Review {
		return false
	}
	if s.Cursor != "" {
		ok := false
		for _, c := range strings.Split(s.Cursor, "|") {
			ok = ok || strings.HasPrefix(f.Cursor, c)
		}
		if !ok {
			return false
		}
	}
	for n, on := range s.Boxes {
		if got, ok := f.Boxes[n]; !ok || got != on {
			return false
		}
	}
	return true
}

// FormKeys gives the keys that answer an AskUserQuestion form, one step for each key.
// Recorded on Claude Code 2.1.308: a number picks a single option, or toggles a multi option and leaves the cursor.
// The number of "Type something" moves the cursor there in a single question. Then the text goes into that row.
// A form with a tab bar ends on a review page. page: q is one page of a form from the screen; its review page is another question.
func FormKeys(q session.DaemonQuestion, a session.QuestionAnswer, page bool) []Step {
	if len(q.Items) > 0 && q.Items[0].ID == ReviewID {
		return reviewKeys(q.Items[0], a)
	}
	var steps []Step
	multi := false
	for i, item := range q.Items {
		answer := newItemAnswer(item, a)
		switch item.Kind {
		case session.QuestionFree:
			steps = append(steps, answer.free()...)
		case session.QuestionMulti:
			multi = true
			last := "Next"
			if page {
				last = "Next|Submit"
			} else if i == len(q.Items)-1 {
				last = "Submit"
			}
			steps = append(steps, answer.multi(last)...)
		default: // single and approve
			steps = append(steps, answer.single()...)
		}
	}
	if !page && (len(q.Items) > 1 || multi) {
		steps = append(steps, Step{Cursor: "1. Submit answers", Keys: "1"})
	}
	return steps
}

// reviewKeys picks the choice of the review page of a form.
func reviewKeys(item session.DaemonQuestionItem, a session.QuestionAnswer) []Step {
	for _, g := range a.Items {
		if g.ID != item.ID || len(g.Choices) == 0 {
			continue
		}
		if n := labelIndex(item, g.Choices[0]); n > 0 {
			return []Step{{Keys: strconv.Itoa(n)}}
		}
	}
	return nil
}

// itemAnswer is the answer of one item of a form.
type itemAnswer struct {
	item   session.DaemonQuestionItem
	other  string // the text on one line
	picked []int  // the numbers of the chosen options
}

func newItemAnswer(item session.DaemonQuestionItem, a session.QuestionAnswer) itemAnswer {
	given := session.QuestionAnswerItem{ID: item.ID}
	for _, g := range a.Items {
		if g.ID == item.ID {
			given = g
			break
		}
	}
	out := itemAnswer{item: item, other: oneLine(given.Other)}
	for _, c := range given.Choices {
		if k := labelIndex(item, c); k > 0 {
			out.picked = append(out.picked, k)
		}
	}
	return out
}

// typed is the number of the "Type something" row.
func (a itemAnswer) typed() int { return len(a.item.Options) + 1 }

// at is a key on the page of the item.
func (a itemAnswer) at(cursor string, boxes map[int]bool, keys string) Step {
	return Step{Question: &a.item.Text, Cursor: cursor, Boxes: boxes, Keys: keys}
}

func (a itemAnswer) free() []Step {
	return []Step{a.at("", nil, a.other), a.at("", nil, KeyEnter)}
}

func (a itemAnswer) single() []Step {
	if len(a.picked) > 0 {
		return []Step{a.at("", nil, strconv.Itoa(a.picked[0]))}
	}
	c := strconv.Itoa(a.typed()) + "."
	return []Step{a.at("", nil, strconv.Itoa(a.typed())), a.at(c, nil, a.other), a.at(c, nil, KeyEnter)}
}

// multi toggles the boxes, moves to the cursor row last and presses Enter.
func (a itemAnswer) multi(last string) []Step {
	typed := a.typed()
	on := a.picked
	if a.other != "" {
		on = append(append([]int{}, a.picked...), typed)
	}
	var steps []Step
	for _, k := range on {
		steps = append(steps, a.at("", map[int]bool{k: false}, strconv.Itoa(k)))
	}
	rows := len(a.item.Options)
	if a.item.AllowsOther {
		rows++
	}
	if a.other == "" {
		for k := 1; k <= rows; k++ {
			steps = append(steps, a.at(strconv.Itoa(k)+".", nil, KeyDown))
		}
	} else {
		for k := 1; k < typed; k++ {
			steps = append(steps, a.at(strconv.Itoa(k)+".", nil, KeyDown))
		}
		steps = append(steps, a.at(strconv.Itoa(typed)+".", nil, a.other), a.at(strconv.Itoa(typed)+".", nil, KeyDown))
	}
	boxes := map[int]bool{}
	for k := 1; k <= rows; k++ {
		boxes[k] = slices.Contains(on, k)
	}
	return append(steps, a.at(last, boxes, KeyEnter))
}

// PromptStep is one key of a prompt answer.
type PromptStep struct {
	Cursor   string // the start of the cursor row, for example "4."; "" for any
	Amending *bool  // the state of the "No" text of a permission; nil for either
	Keys     string
}

func (s PromptStep) Holds(p Prompt) bool {
	if s.Cursor != "" && !strings.HasPrefix(p.Cursor, s.Cursor) {
		return false
	}
	return s.Amending == nil || *s.Amending == p.Amending
}

// PromptKeys gives the keys that answer a prompt, one step for each key.
// A text for a permission: Down to "No", Tab, the text, Enter. A text for a plan: the number moves the cursor, the text, Enter.
func PromptKeys(p Prompt, a session.QuestionAnswerItem) []PromptStep {
	no, yes := false, true
	other := oneLine(a.Other)
	if len(a.Choices) > 0 {
		for _, o := range p.Options {
			if o.Label == a.Choices[0] {
				return []PromptStep{{Amending: &no, Keys: strconv.Itoa(o.N)}}
			}
		}
	}
	if p.Typed == 0 {
		return nil
	}
	t := strconv.Itoa(p.Typed)
	if p.Kind == PromptPlan {
		return []PromptStep{{Keys: t}, {Cursor: t + ".", Keys: other}, {Cursor: t + ".", Keys: KeyEnter}}
	}
	var steps []PromptStep
	for k := 1; k < p.Typed; k++ {
		steps = append(steps, PromptStep{Cursor: strconv.Itoa(k) + ".", Amending: &no, Keys: KeyDown})
	}
	return append(steps, PromptStep{Cursor: t + ".", Amending: &no, Keys: KeyTab}, PromptStep{Cursor: t + ".", Amending: &yes, Keys: other},
		PromptStep{Cursor: t + ".", Amending: &yes, Keys: KeyEnter})
}

// oneLine joins the lines of a text with one space. A new line in the text would submit early.
func oneLine(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' || r == '\v' || r == '\f' || r == '\u0085'
	})
	return trim(strings.Join(parts, " "))
}

// labelIndex gives the 1-based number of the option with label, or 0.
func labelIndex(item session.DaemonQuestionItem, label string) int {
	for i, o := range item.Options {
		if o.Label == label {
			return i + 1
		}
	}
	return 0
}
