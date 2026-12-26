package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// maxMemoryText is MemoryDraft.maxText of the app.
const maxMemoryText = 500

// TrackerSettings is the data of the action project.trackerSettings (project-look.json ProjectTrackerSettings): the
// settings of a project at its tracker, and the fields that the adapter can change.
type TrackerSettings struct {
	provider.ProjectSettings
	Project  string                   `json:"project"`
	Editable []provider.SettingsField `json:"editable"`
}

func (w *ProjectWrites) trackerSettings(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project string }
	s, err := w.open(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	t, err := w.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return action.Answer{}, err
	}
	reader, err := Need[provider.SettingsReader](w.b, t, "project settings")
	if err != nil {
		return action.Answer{}, err
	}
	settings, err := reader.Settings(provider.WithUser(ctx), s.Summary.Ref)
	if err != nil {
		return action.Answer{}, err
	}
	out := TrackerSettings{ProjectSettings: settings, Project: s.Summary.Identifier, Editable: []provider.SettingsField{}}
	if editor, ok := t.(provider.SettingsEditor); ok {
		out.Editable = editor.EditableSettings()
	}
	return action.Answer{Summary: "The settings of " + s.Summary.Identifier + " in " + w.b.o.Vendors.Name(t.ID()) + ".", Data: out}, nil
}

func (w *ProjectWrites) facts() fleet.Collection[map[string]any] {
	return fleet.NewCollection[map[string]any](w.b.o.Store, "memory", w.b.o.Machine)
}

// factsOf gives the facts of a project, the oldest first.
func (w *ProjectWrites) factsOf(ref wire.ProjectRef) ([]wire.MemoryEntry, error) {
	all, err := fleet.NewCollection[wire.MemoryEntry](w.b.o.Store, "memory", w.b.o.Machine).All()
	out := []wire.MemoryEntry{}
	for _, e := range all {
		if e.Scope != "project" || e.Kind != "" && e.Kind != "fact" || e.ScopeRef == nil || e.ScopeRef.Kind != "project" {
			continue
		}
		var of wire.ProjectRef
		if json.Unmarshal(e.ScopeRef.Ref, &of) == nil && of.StoreKey() == ref.StoreKey() {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b wire.MemoryEntry) int {
		if c := a.UpdatedAt.Compare(b.UpdatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, err
}

// fact gives the fact of a project with an id.
func (w *ProjectWrites) fact(s Snap, id string) error {
	all, err := w.factsOf(s.Summary.Ref)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(e wire.MemoryEntry) bool { return e.ID == id }) {
		return action.NotAllowed("%s has no fact %s.", s.Summary.Identifier, id)
	}
	return nil
}

func (w *ProjectWrites) memory(_ context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project string }
	s, err := w.open(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	facts, err := w.factsOf(s.Summary.Ref)
	if err != nil {
		return action.Answer{}, err
	}
	n := fmt.Sprintf("Facts of %s: %d.", s.Summary.Identifier, len(facts))
	return action.Answer{Summary: n, Data: wire.ProjectMemory{Project: s.Summary.Identifier, Facts: facts}}, nil
}

// putFact writes the fields of a fact over its record. It reads the record again when a write of an other machine
// came between.
func (w *ProjectWrites) putFact(id string, fields map[string]any) error {
	entries := w.facts()
	for again := true; ; again = false {
		v, ok, err := entries.Get(id)
		if err != nil {
			return err
		}
		if !ok {
			v = map[string]any{}
		}
		maps.Copy(v, fields)
		delete(v, "suggestion")
		if err = entries.Put(id, v); !again || !errors.Is(err, fleet.ErrStale) {
			return err
		}
	}
}

func (w *ProjectWrites) setMemory(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project, ID, Text string }
	s, err := w.open(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	text := strings.TrimSpace(in.Text)
	switch length := utf8.RuneCountInString(text); {
	case length > maxMemoryText:
		return action.Answer{}, fmt.Errorf("A fact has at most %d characters. This one has %d.", maxMemoryText, length)
	case text == "":
		return action.Answer{}, action.NotAllowed("Give a text.")
	}
	if in.ID == "" {
		in.ID = "fact-" + uuid.NewString()
	} else if err := w.fact(s, in.ID); err != nil {
		return action.Answer{}, err
	}
	ref, _ := json.Marshal(s.Summary.Ref) // strings only
	err = w.putFact(in.ID, map[string]any{"id": in.ID, "scope": "project", "scopeRef": wire.SubjectRef{Kind: "project", Ref: ref},
		"text": text, "kind": "fact", "source": "user", "updatedAt": w.b.o.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return action.Answer{}, err
	}
	w.changed(ctx, c.Who, s, map[string]any{}, []string{"memory"}, wire.VendorRefresh{})
	return action.Answer{Summary: "The fact of " + s.Summary.Identifier + " is saved.", Data: map[string]any{"id": in.ID}}, nil
}

func (w *ProjectWrites) removeMemory(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project, ID string }
	s, err := w.open(c, &in, &in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	if err := w.fact(s, in.ID); err != nil {
		return action.Answer{}, err
	}
	if err := w.facts().Delete(in.ID); err != nil {
		return action.Answer{}, err
	}
	w.changed(ctx, c.Who, s, map[string]any{}, []string{"memory"}, wire.VendorRefresh{})
	return action.Answer{Summary: "The fact of " + s.Summary.Identifier + " is deleted."}, nil
}
