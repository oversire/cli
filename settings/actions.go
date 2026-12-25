package settings

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const sectionHelp = "repos, ci, projects, linking, agents, aiJobs, sessions, engine, snap, notices or backup."

// Actions gives the entries of the table that read and change the settings.
func (b *Book) Actions() []action.Spec {
	section := action.Arg{Name: "section", Type: action.String, Help: sectionHelp, Required: true}
	optional := section
	optional.Required = false
	return []action.Spec{
		{ID: "settings.show", Title: "Show the settings", Kind: action.Read, Command: "settings show", Args: []action.Arg{optional},
			Help: "Gives the value and the hash of each section of the shared settings, or of one section.", Run: b.show},
		{ID: "settings.patch", Title: "Change a shared setting", Kind: action.Settings, Command: "settings patch",
			Help: "Replaces one section of the shared settings. It refuses the change when the section changed since baseHash. " +
				"The accounts and the secrets are not settings.",
			Args: []action.Arg{section,
				{Name: "value", Type: action.Object, Help: "The new body of the section.", Required: true},
				{Name: "baseHash", Type: action.String, Help: "The hash of the section that the caller saw.", Required: true}},
			Run: b.patch},
		{ID: "settings.set", Title: "Set shared settings", Kind: action.Settings, Command: "settings set",
			Help: "Sets keys of one section of the shared settings.",
			Args: []action.Arg{section,
				{Name: "values", Type: action.Object, Help: "The values by the path of the key in the section, for example ci.approve.", Required: true}},
			Run: b.set},
	}
}

func (b *Book) show(_ context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Section Section `json:"section"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	names := sections
	if in.Section != "" {
		if !slices.Contains(sections, in.Section) {
			return action.Answer{}, action.NotAllowed("Unknown section.")
		}
		names = []Section{in.Section}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bad != nil {
		return action.Answer{}, b.bad
	}
	type shown struct {
		Value map[string]any `json:"value"`
		Hash  string         `json:"hash"`
	}
	out := map[Section]shown{}
	for _, s := range names {
		v := b.value(s)
		out[s] = shown{v, hash(v)}
	}
	return action.Answer{Summary: "The settings of " + b.o.Machine + ".", Data: map[string]any{"sections": out}}, nil
}

func (b *Book) patch(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Section  Section         `json:"section"`
		Value    json.RawMessage `json:"value"`
		BaseHash string          `json:"baseHash"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if !slices.Contains(sections, in.Section) {
		return action.Answer{}, action.NotAllowed("Unknown section.")
	}
	if _, err := decodeObject(in.Value); err != nil {
		return action.Answer{}, action.NotAllowed("Give the new value of the section.")
	}
	keys, err := b.Patch(ctx, c.Who, in.Section, in.Value, in.BaseHash)
	return b.answer(in.Section, keys, err)
}

func (b *Book) set(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Section Section         `json:"section"`
		Values  json.RawMessage `json:"values"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if !slices.Contains(sections, in.Section) {
		return action.Answer{}, action.NotAllowed("Unknown section.")
	}
	values, err := decodeObject(in.Values)
	if err != nil || len(values) == 0 {
		return action.Answer{}, action.NotAllowed("Give the new value of the section.")
	}
	keys, err := b.Edit(ctx, c.Who, in.Section, func(v map[string]any) error {
		old, _ := decodeObject(canon(v))
		// A parent comes before its keys.
		for _, path := range slices.Sorted(maps.Keys(values)) {
			if !setPath(in.Section, v, path, values[path]) {
				return action.NotAllowed("%s has no setting %s.", in.Section.Title(), path)
			}
		}
		return keepRunbooks(c.Who, in.Section, old, v)
	})
	return b.answer(in.Section, keys, err)
}

func (b *Book) answer(s Section, keys []string, err error) (action.Answer, error) {
	switch {
	case errors.Is(err, ErrConflict):
		return action.Answer{Data: map[string]bool{"conflict": true}}, errors.New("Changed on " + b.o.Machine + ". Look again.")
	case errors.Is(err, errInvalid):
		return action.Answer{}, action.NotAllowed("The value of %s is not valid.", s.Title())
	case errors.Is(err, errRunbook), errors.Is(err, errBackup):
		return action.Answer{}, action.NotAllowed("%s", err)
	case err != nil:
		return action.Answer{}, err
	case len(keys) == 0:
		return action.Answer{Summary: s.Title() + " settings did not change."}, nil
	}
	return action.Answer{Summary: s.Title() + " settings saved on " + b.o.Machine + "."}, nil
}

// keepRunbooks refuses a settings command of an agent that removes a runbook. An agent adds and changes runbooks.
// Only a person removes one: an open run or the queue can use it (OVERSIRE-1277).
func keepRunbooks(who server.Who, s Section, old, next map[string]any) error {
	if s != Projects || who.Type != wire.ActorAgent {
		return nil
	}
	ids := func(projects map[string]any) []any {
		runtime, _ := projects["runtime"].(map[string]any)
		list, _ := runtime["runbooks"].([]any)
		var out []any
		for _, r := range list {
			m, _ := r.(map[string]any)
			out = append(out, m["id"])
		}
		return out
	}
	have := ids(next)
	if slices.ContainsFunc(ids(old), func(id any) bool { return !slices.Contains(have, id) }) {
		return errRunbook
	}
	return nil
}

// setPath sets one key of a section by its dot path. A null removes the key. It gives false for a path that the
// section and its typed view do not have. A map with free keys takes a new last word.
func setPath(s Section, v map[string]any, path string, value any) bool {
	var t Settings
	typ := reflect.TypeOf(t.field(s)).Elem()
	var def any = defaultOf(s)
	words := strings.Split(path, ".")
	for i, word := range words {
		defs, _ := def.(map[string]any)
		next, known := fieldType(typ, word)
		_, present := v[word]
		if i == len(words)-1 {
			if value == nil {
				delete(v, word)
			} else {
				v[word] = value
			}
			return present || known || defs != nil && len(defs) == 0 // an empty default map has free keys
		}
		child, ok := v[word].(map[string]any)
		if !ok {
			// A struct key with no value yet. A missing key of a free map is unknown.
			if present || !known || typ.Kind() == reflect.Map {
				return false
			}
			child = map[string]any{}
			v[word] = child
		}
		v, typ, def = child, next, defs[word]
	}
	return false
}

// fieldType gives the type below one key of a typed view. known is false when the type does not name the key.
func fieldType(t reflect.Type, key string) (next reflect.Type, known bool) {
	switch {
	case t == nil:
	case t.Kind() == reflect.Map:
		return t.Elem(), true
	case t.Kind() == reflect.Struct:
		for f := range t.Fields() {
			if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == key {
				return f.Type, true
			}
		}
	}
	return nil, false
}
