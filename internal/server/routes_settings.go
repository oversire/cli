package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/settings"
)

const sectionHelp = "repos, ci, projects, linking, agents, aiJobs, sessions, engine, snap, notices or backup."

type settingsActions struct{ book *settings.Book }

// SettingsActions gives the entries of the table that read and change the settings.
func SettingsActions(b *settings.Book) []Action {
	a := settingsActions{b}
	section := ActionArg{Name: "section", Type: ArgString, Help: sectionHelp, Required: true}
	optional := section
	optional.Required = false
	return []Action{
		{ID: "settings.show", Title: "Show the settings", Kind: ActionRead, Command: "settings show", Args: []ActionArg{optional},
			Help: "Gives the value and the hash of each section of the shared settings, or of one section.", Run: a.show},
		{ID: "settings.patch", Title: "Change a shared setting", Kind: ActionSettings, Command: "settings patch",
			Help: "Replaces one section of the shared settings. It refuses the change when the section changed since baseHash. " +
				"The accounts and the secrets are not settings.",
			Args: []ActionArg{section,
				{Name: "value", Type: ArgObject, Help: "The new body of the section.", Required: true},
				{Name: "baseHash", Type: ArgString, Help: "The hash of the section that the caller saw.", Required: true}},
			Run: a.patch},
		{ID: "settings.set", Title: "Set shared settings", Kind: ActionSettings, Command: "settings set",
			Help: "Sets keys of one section of the shared settings.",
			Args: []ActionArg{section,
				{Name: "values", Type: ArgObject, Help: "The values by the path of the key in the section, for example ci.approve.", Required: true}},
			Run: a.set},
	}
}

func (a settingsActions) show(_ context.Context, c Call) (Answer, error) {
	var in struct {
		Section settings.Section `json:"section"`
	}
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	names := settings.Sections()
	if in.Section != "" {
		if !slices.Contains(names, in.Section) {
			return Answer{}, NotAllowed("Unknown section.")
		}
		names = []settings.Section{in.Section}
	}
	out, err := a.book.Show(names)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: "The settings of " + a.book.Machine() + ".", Data: map[string]any{"sections": out}}, nil
}

func (a settingsActions) patch(ctx context.Context, c Call) (Answer, error) {
	var in struct {
		Section  settings.Section `json:"section"`
		Value    json.RawMessage  `json:"value"`
		BaseHash string           `json:"baseHash"`
	}
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	if !slices.Contains(settings.Sections(), in.Section) {
		return Answer{}, NotAllowed("Unknown section.")
	}
	if _, err := settings.DecodeObject(in.Value); err != nil {
		return Answer{}, NotAllowed("Give the new value of the section.")
	}
	keys, err := a.book.Patch(ctx, c.Who, in.Section, in.Value, in.BaseHash)
	return a.answer(in.Section, keys, err)
}

func (a settingsActions) set(ctx context.Context, c Call) (Answer, error) {
	var in struct {
		Section settings.Section `json:"section"`
		Values  json.RawMessage  `json:"values"`
	}
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	if !slices.Contains(settings.Sections(), in.Section) {
		return Answer{}, NotAllowed("Unknown section.")
	}
	values, err := settings.DecodeObject(in.Values)
	if err != nil || len(values) == 0 {
		return Answer{}, NotAllowed("Give the new value of the section.")
	}
	keys, err := a.book.Set(ctx, c.Who, in.Section, values)
	return a.answer(in.Section, keys, err)
}

func (a settingsActions) answer(s settings.Section, keys []string, err error) (Answer, error) {
	_, refused := errors.AsType[*app.Refusal](err)
	switch {
	case errors.Is(err, settings.ErrConflict):
		return Answer{Data: map[string]bool{"conflict": true}}, errors.New("Changed on " + a.book.Machine() + ". Look again.")
	case errors.Is(err, settings.ErrInvalid):
		return Answer{}, NotAllowed("The value of %s is not valid.", s.Title())
	case refused:
		return Answer{}, NotAllowed("%s", err)
	case err != nil:
		return Answer{}, err
	case len(keys) == 0:
		return Answer{Summary: s.Title() + " settings did not change."}, nil
	}
	return Answer{Summary: s.Title() + " settings saved on " + a.book.Machine() + "."}, nil
}

// SettingsRoutes gives the settings of the file, with their hashes, to a new home.
func SettingsRoutes(b *settings.Book) []Route {
	return []Route{{Pattern: "GET /v1/settings", Access: Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
		out, err := b.Stored()
		if err != nil {
			WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		WriteJSON(w, http.StatusOK, out)
	}}}
}
