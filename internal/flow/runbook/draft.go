package runbook

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/settings"
)

// draft reads a runbook of a caller: an object, or its JSON text. A missing id comes from the name.
func draft(raw json.RawMessage) (settings.Runbook, error) {
	var in struct {
		ID    *string           `json:"id"`
		Name  *string           `json:"name"`
		Steps []json.RawMessage `json:"steps"`
	}
	var b settings.Runbook
	raw = unquote(raw)
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return b, app.NotAllowed("The runbook must be a JSON object.")
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return b, decodeError(err, "")
	}
	if in.Name == nil {
		return b, app.NotAllowed("The runbook has no name.")
	}
	b.Name, b.Steps = *in.Name, []settings.RunbookStep{}
	if in.ID != nil {
		b.ID = *in.ID
	}
	if b.ID == "" {
		b.ID = slug(b.Name)
	}
	for i, raw := range in.Steps {
		s, err := draftStep(raw, "steps."+strconv.Itoa(i)+".")
		if err != nil {
			return b, err
		}
		b.Steps = append(b.Steps, s)
	}
	return b, nil
}

// draftStep reads one step. A missing id comes from the name. path is the place of the step for an error.
func draftStep(raw json.RawMessage, path string) (settings.RunbookStep, error) {
	var in struct {
		ID          string          `json:"id"`
		Name        *string         `json:"name"`
		Agent       *string         `json:"agent"`
		Prompt      *string         `json:"prompt"`
		PauseBefore bool            `json:"pauseBefore"`
		Review      json.RawMessage `json:"review"`
	}
	var s settings.RunbookStep
	if err := json.Unmarshal(raw, &in); err != nil {
		return s, decodeError(err, path)
	}
	for _, f := range []struct {
		key string
		v   *string
		to  *string
	}{{"name", in.Name, &s.Name}, {"agent", in.Agent, &s.Agent}, {"prompt", in.Prompt, &s.Prompt}} {
		if f.v == nil {
			return s, app.NotAllowed("The runbook has no %s.", path+f.key)
		}
		*f.to = *f.v
	}
	s.ID, s.PauseBefore = in.ID, in.PauseBefore
	if s.ID == "" {
		s.ID = slug(s.Name)
	}
	var err error
	s.Review, err = draftReview(in.Review, path+"review.")
	return s, err
}

// draftReview reads a review. No value and null give no review.
func draftReview(raw json.RawMessage, path string) (*settings.Review, error) {
	var in *struct {
		Fix    *string `json:"fix"`
		Rounds *int    `json:"rounds"`
	}
	if raw == nil {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, decodeError(err, path)
	}
	switch {
	case in == nil:
		return nil, nil
	case in.Fix == nil:
		return nil, app.NotAllowed("The runbook has no %sfix.", path)
	case in.Rounds == nil:
		return nil, app.NotAllowed("The runbook has no %srounds.", path)
	}
	return &settings.Review{Fix: *in.Fix, Rounds: *in.Rounds}, nil
}

func decodeError(err error, path string) error {
	var t *json.UnmarshalTypeError
	if errors.As(err, &t) {
		return app.NotAllowed("The runbook JSON is not valid at %s.", strings.TrimSuffix(path+t.Field, "."))
	}
	return app.NotAllowed("The runbook JSON is not valid.")
}

// unquote gives the JSON inside a JSON string, else raw.
func unquote(raw json.RawMessage) json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return json.RawMessage(text)
	}
	return raw
}

// slug makes an id from a name: "Plan & Refine" gives "plan-refine".
func slug(name string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}), "-")
}

// patchOp is one op of runbook.update: an object, or its JSON text.
type patchOp map[string]json.RawMessage

func (o *patchOp) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(unquote(raw), (*map[string]json.RawMessage)(o))
}

// text gives the string at key.
func (o patchOp) text(key string) (string, bool) {
	var s *string
	if json.Unmarshal(o[key], &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}

// apply changes b by the op. b owns its steps.
func (o patchOp) apply(b *settings.Runbook) error {
	op, _ := o.text("op")
	step, _ := o.text("step")
	switch op {
	case "add":
		return o.add(b)
	case "remove":
		i, err := stepAt(b, step)
		if err != nil {
			return err
		}
		b.Steps = slices.Delete(b.Steps, i, i+1)
	case "move":
		return o.move(b, step)
	case "set":
		return o.set(b, step)
	case "rename":
		name, ok := o.text("name")
		if !ok {
			return app.NotAllowed("A rename needs `name`.")
		}
		b.Name = name
	default:
		return app.NotAllowed("The op must be add, remove, move, set or rename.")
	}
	return nil
}

func stepAt(b *settings.Runbook, id string) (int, error) {
	if i := b.Index(id); i >= 0 {
		return i, nil
	}
	return 0, app.NotAllowed("%s has no step %s.", b.Name, id)
}

// after gives the place that the key `after` names: the end with no key, the start for "".
func (o patchOp) after(b *settings.Runbook) (int, error) {
	id, ok := o.text("after")
	switch {
	case !ok:
		return len(b.Steps), nil
	case id == "":
		return 0, nil
	}
	i, err := stepAt(b, id)
	return i + 1, err
}

func (o patchOp) add(b *settings.Runbook) error {
	if o["step"] == nil {
		return app.NotAllowed("An add needs `step`.")
	}
	s, err := draftStep(o["step"], "")
	if err != nil {
		return err
	}
	i, err := o.after(b)
	if err != nil {
		return err
	}
	b.Steps = slices.Insert(b.Steps, i, s)
	return nil
}

func (o patchOp) move(b *settings.Runbook, step string) error {
	i, err := stepAt(b, step)
	if err != nil {
		return err
	}
	s := b.Steps[i]
	b.Steps = slices.Delete(b.Steps, i, i+1)
	j, err := o.after(b)
	if err != nil {
		return err
	}
	b.Steps = slices.Insert(b.Steps, min(j, len(b.Steps)), s)
	return nil
}

func (o patchOp) set(b *settings.Runbook, step string) error {
	i, err := stepAt(b, step)
	if err != nil {
		return err
	}
	s := &b.Steps[i]
	for key, to := range map[string]*string{"name": &s.Name, "agent": &s.Agent, "prompt": &s.Prompt} {
		if v, ok := o.text(key); ok {
			*to = v
		}
	}
	var pause *bool
	if json.Unmarshal(o["pauseBefore"], &pause) == nil && pause != nil {
		s.PauseBefore = *pause
	}
	if o["review"] != nil {
		if s.Review, err = draftReview(o["review"], "review."); err != nil {
			return err
		}
	}
	return nil
}
