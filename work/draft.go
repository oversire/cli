package work

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	twork "github.com/oversire/cli/internal/tracker/work"
)

const titleLength = 70

// Engine runs an AI task.
type Engine interface {
	Run(ctx context.Context, t ai.AITask) (ai.AIResult, error)
}

// Drafts writes the text of a new item with AI.
type Drafts struct {
	b  *Board
	ai Engine
}

func NewDrafts(b *Board, engine Engine) *Drafts { return &Drafts{b, engine} }

// Actions gives the entry of the table.
func (d *Drafts) Actions() []app.Action {
	arg := func(name, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: app.ArgString, Help: help}
	}
	mode := arg("mode", "draft (title, fields and project) or tidy (the description).")
	mode.Required = true
	return []app.Action{{ID: "item.draft", Title: "Draft an item with AI", Kind: app.ActionChange, Command: "item draft", Run: d.draft,
		Help: "With AI, draft gives a title, other titles, field options and a project for a note. tidy rewrites the description. " +
			"It writes nothing to the tracker.",
		Args: []app.ActionArg{mode, arg("title", "The title or the note."), arg("body", "The description, as Markdown."),
			arg("project", "The project identifier. Empty: the AI picks a project."), arg("key", "The key of the item that the text is of.")}}}
}

func (d *Drafts) draft(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Mode, Title, Body, Project, Key string
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	title, body := strings.TrimSpace(in.Title), strings.TrimSpace(in.Body)
	extra := d.b.o.Settings.Now().Engine.ExtraContext
	switch in.Mode {
	case "tidy":
		if body == "" {
			body = title
		}
		if body == "" {
			return app.Answer{}, app.NotAllowed("Give the text to tidy.")
		}
		reply, err := d.run(ctx, "tidy", ai.AIInput{Text: body, Context: map[string]string{"extra": extra}})
		if err != nil {
			return app.Answer{}, err
		}
		out := twork.ItemDraft{Body: strings.TrimSpace(ai.Unfenced(reply))}
		if out.Body == "" {
			return app.Answer{}, app.NotAllowed("The AI reply had no text.")
		}
		return app.Answer{Summary: "The description is tidy.", Data: out}, nil
	case "draft":
		note := strings.TrimSpace(title + "\n\n" + body)
		if note == "" {
			return app.Answer{}, app.NotAllowed("Give a title or a description.")
		}
		project := in.Project
		if project == "" && in.Key != "" {
			it, err := d.b.Item(in.Key)
			if err != nil {
				return app.Answer{}, err
			}
			project = it.Project.Summary.Identifier
		}
		out, err := d.suggest(ctx, project, note, extra)
		if err != nil {
			return app.Answer{}, err
		}
		return app.Answer{Summary: out.Title, Data: out}, nil
	}
	return app.Answer{}, app.NotAllowed("mode must be draft or tidy.")
}

func (d *Drafts) run(ctx context.Context, kind string, in ai.AIInput) (string, error) {
	res, err := d.ai.Run(ctx, ai.AITask{Schema: 1, ID: "item-" + kind, Kind: kind, Input: in})
	if errors.Is(err, ai.ErrNotConfigured) {
		return "", app.NotAllowed("%s", err)
	}
	return res.Text, err
}

// suggest asks for a title, fields and, with no project, a project.
func (d *Drafts) suggest(ctx context.Context, project, note, extra string) (twork.ItemDraft, error) {
	values := map[string]string{"extra": extra}
	projects, fields, err := d.choices(project, values)
	if err != nil {
		return twork.ItemDraft{}, err
	}
	reply, err := d.run(ctx, "draft", ai.AIInput{Text: note, Context: values})
	if err != nil {
		return twork.ItemDraft{}, err
	}
	in, err := readSuggestion(reply)
	if err != nil {
		return twork.ItemDraft{}, err
	}
	n := slices.IndexFunc(projects, func(s Snap) bool { return strings.EqualFold(s.Summary.Identifier, strings.TrimSpace(in.Project)) })
	if n < 0 {
		return in.draft(fields), nil
	}
	// The project is known now, so ask one more time for its fields.
	picked, err := d.suggest(ctx, projects[n].Summary.Identifier, note, extra)
	if err != nil {
		return twork.ItemDraft{}, err
	}
	picked.Project, picked.Reason = projects[n].Summary.Identifier, strings.TrimSpace(in.Reason)
	return picked, nil
}

// choices puts into values what the AI picks from: the fields of the project, else, with no project, the projects.
// fields are the option names by field name, without the status.
func (d *Drafts) choices(project string, values map[string]string) (projects []Snap, fields map[string][]string, err error) {
	lines := []string{}
	if project != "" {
		s, err := d.b.Project(project)
		if err != nil {
			return nil, nil, err
		}
		fields = map[string][]string{}
		for _, f := range s.Fields {
			if f.Name == "Status" || len(f.Options) == 0 {
				continue
			}
			for _, o := range f.Options {
				fields[f.Name] = append(fields[f.Name], o.Name)
			}
			lines = append(lines, "- "+f.Name+": "+strings.Join(fields[f.Name], ", "))
		}
		values["fields"] = strings.Join(lines, "\n")
		return nil, fields, nil
	}
	if projects, err = d.b.Projects(); err != nil {
		return nil, nil, err
	}
	for _, s := range projects {
		lines = append(lines, "- "+s.Summary.Identifier+": "+s.Summary.Title)
	}
	values["projects"] = strings.Join(lines, "\n")
	return projects, nil, nil
}

// suggestion is the reply of the AI to a draft task.
type suggestion struct {
	Title        string         `json:"title"`
	Alternatives []any          `json:"alternatives"`
	Fields       map[string]any `json:"fields"`
	Project      string         `json:"project"`
	Reason       string         `json:"reason"`
}

func readSuggestion(reply string) (suggestion, error) {
	var in suggestion
	raw, ok := ai.Object(reply)
	if !ok || json.Unmarshal(raw, &in) != nil || cleanTitle(in.Title) == "" {
		return in, app.NotAllowed("The AI reply had no title.")
	}
	return in, nil
}

// draft gives the titles of the reply and its fields. Only a given field and option stay.
func (in suggestion) draft(fields map[string][]string) twork.ItemDraft {
	out := twork.ItemDraft{Title: cleanTitle(in.Title)}
	for _, a := range in.Alternatives {
		if s, _ := a.(string); cleanTitle(s) != "" && cleanTitle(s) != out.Title {
			out.Alternatives = append(out.Alternatives, cleanTitle(s))
		}
	}
	for name, value := range in.Fields {
		for field, options := range fields {
			v, _ := value.(string)
			if n := slices.IndexFunc(options, func(o string) bool { return strings.EqualFold(o, v) }); n >= 0 && strings.EqualFold(field, name) {
				if out.Fields == nil {
					out.Fields = map[string]string{}
				}
				out.Fields[field] = options[n]
			}
		}
	}
	return out
}

// cleanTitle cuts quotes and the last period, and keeps the title short.
func cleanTitle(s string) string {
	s = strings.TrimSuffix(strings.Trim(s, " \t\r\n\"'`"), ".")
	if r := []rune(s); len(r) > titleLength {
		s = string(r[:titleLength])
	}
	return strings.TrimSpace(s)
}
