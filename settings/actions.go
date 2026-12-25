package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/server"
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
	names := Sections()
	if in.Section != "" {
		if !slices.Contains(names, in.Section) {
			return action.Answer{}, action.NotAllowed("Unknown section.")
		}
		names = []Section{in.Section}
	}
	out, err := b.Show(names)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: "The settings of " + b.Machine() + ".", Data: map[string]any{"sections": out}}, nil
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
	if !slices.Contains(Sections(), in.Section) {
		return action.Answer{}, action.NotAllowed("Unknown section.")
	}
	if _, err := DecodeObject(in.Value); err != nil {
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
	if !slices.Contains(Sections(), in.Section) {
		return action.Answer{}, action.NotAllowed("Unknown section.")
	}
	values, err := DecodeObject(in.Values)
	if err != nil || len(values) == 0 {
		return action.Answer{}, action.NotAllowed("Give the new value of the section.")
	}
	keys, err := b.Set(ctx, c.Who, in.Section, values)
	return b.answer(in.Section, keys, err)
}

func (b *Book) answer(s Section, keys []string, err error) (action.Answer, error) {
	_, refused := errors.AsType[*app.Refusal](err)
	switch {
	case errors.Is(err, ErrConflict):
		return action.Answer{Data: map[string]bool{"conflict": true}}, errors.New("Changed on " + b.Machine() + ". Look again.")
	case errors.Is(err, ErrInvalid):
		return action.Answer{}, action.NotAllowed("The value of %s is not valid.", s.Title())
	case refused:
		return action.Answer{}, action.NotAllowed("%s", err)
	case err != nil:
		return action.Answer{}, err
	case len(keys) == 0:
		return action.Answer{Summary: s.Title() + " settings did not change."}, nil
	}
	return action.Answer{Summary: s.Title() + " settings saved on " + b.Machine() + "."}, nil
}

// Routes gives the settings of the file, with their hashes, to a new home.
func (b *Book) Routes() []server.Route {
	return []server.Route{{Pattern: "GET /v1/settings", Access: server.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
		out, err := b.Stored()
		if err != nil {
			server.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		server.WriteJSON(w, http.StatusOK, out)
	}}}
}
