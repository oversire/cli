package work

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/wire"
)

const titleLength = 70

// Engine runs an AI task.
type Engine interface {
	Run(ctx context.Context, t wire.AITask) (wire.AIResult, error)
}

// Drafts writes the text of a new item with AI.
type Drafts struct {
	b  *Board
	ai Engine
}

func NewDrafts(b *Board, engine Engine) *Drafts { return &Drafts{b, engine} }

// Actions gives the entry of the table.
func (d *Drafts) Actions() []action.Spec {
	arg := func(name, help string) action.Arg { return action.Arg{Name: name, Type: action.String, Help: help} }
	mode := arg("mode", "draft (title, fields and project) or tidy (the description).")
	mode.Required = true
	return []action.Spec{{ID: "item.draft", Title: "Draft an item with AI", Kind: action.Change, Command: "item draft", Run: d.draft,
		Help: "With AI, draft gives a title, other titles, field options and a project for a note. tidy rewrites the description. " +
			"It writes nothing to the tracker.",
		Args: []action.Arg{mode, arg("title", "The title or the note."), arg("body", "The description, as Markdown."),
			arg("project", "The project identifier. Empty: the AI picks a project."), arg("key", "The key of the item that the text is of.")}}}
}

func (d *Drafts) draft(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Mode, Title, Body, Project, Key string
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	title, body := strings.TrimSpace(in.Title), strings.TrimSpace(in.Body)
	extra := d.b.o.Settings.Now().Engine.ExtraContext
	switch in.Mode {
	case "tidy":
		if body == "" {
			body = title
		}
		if body == "" {
			return action.Answer{}, action.NotAllowed("Give the text to tidy.")
		}
		reply, err := d.run(ctx, "tidy", wire.AIInput{Text: body, Context: map[string]string{"extra": extra}})
		if err != nil {
			return action.Answer{}, err
		}
		out := wire.ItemDraft{Body: strings.TrimSpace(ai.Unfenced(reply))}
		if out.Body == "" {
			return action.Answer{}, action.NotAllowed("The AI reply had no text.")
		}
		return action.Answer{Summary: "The description is tidy.", Data: out}, nil
	case "draft":
		note := strings.TrimSpace(title + "\n\n" + body)
		if note == "" {
			return action.Answer{}, action.NotAllowed("Give a title or a description.")
		}
		project := in.Project
		if project == "" && in.Key != "" {
			it, err := d.b.Item(in.Key)
			if err != nil {
				return action.Answer{}, err
			}
			project = it.Project.Summary.Identifier
		}
		out, err := d.suggest(ctx, project, note, extra)
		if err != nil {
			return action.Answer{}, err
		}
		return action.Answer{Summary: out.Title, Data: out}, nil
	}
	return action.Answer{}, action.NotAllowed("mode must be draft or tidy.")
}

func (d *Drafts) run(ctx context.Context, kind string, in wire.AIInput) (string, error) {
	res, err := d.ai.Run(ctx, wire.AITask{Schema: 1, ID: "item-" + kind, Kind: kind, Input: in})
	if errors.Is(err, ai.ErrNotConfigured) {
		return "", action.NotAllowed("%s", err)
	}
	return res.Text, err
}

// suggest asks for a title, fields and, with no project, a project.
func (d *Drafts) suggest(ctx context.Context, project, note, extra string) (wire.ItemDraft, error) {
	var projects []Snap
	var fields map[string][]string // field name → option names, without the status
	values := map[string]string{"extra": extra}
	if project != "" {
		s, err := d.b.Project(project)
		if err != nil {
			return wire.ItemDraft{}, err
		}
		lines := []string{}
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
	} else {
		var err error
		if projects, err = d.b.Projects(); err != nil {
			return wire.ItemDraft{}, err
		}
		lines := []string{}
		for _, s := range projects {
			lines = append(lines, "- "+s.Summary.Identifier+": "+s.Summary.Title)
		}
		values["projects"] = strings.Join(lines, "\n")
	}
	reply, err := d.run(ctx, "draft", wire.AIInput{Text: note, Context: values})
	if err != nil {
		return wire.ItemDraft{}, err
	}
	var in struct {
		Title        string         `json:"title"`
		Alternatives []any          `json:"alternatives"`
		Fields       map[string]any `json:"fields"`
		Project      string         `json:"project"`
		Reason       string         `json:"reason"`
	}
	raw, ok := ai.Object(reply)
	if !ok || json.Unmarshal(raw, &in) != nil || cleanTitle(in.Title) == "" {
		return wire.ItemDraft{}, action.NotAllowed("The AI reply had no title.")
	}
	out := wire.ItemDraft{Title: cleanTitle(in.Title)}
	for _, a := range in.Alternatives {
		if s, _ := a.(string); cleanTitle(s) != "" && cleanTitle(s) != out.Title {
			out.Alternatives = append(out.Alternatives, cleanTitle(s))
		}
	}
	// Only a given field, option and project stay.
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
	n := slices.IndexFunc(projects, func(s Snap) bool { return strings.EqualFold(s.Summary.Identifier, strings.TrimSpace(in.Project)) })
	if n < 0 {
		return out, nil
	}
	// The project is known now, so ask one more time for its fields.
	picked, err := d.suggest(ctx, projects[n].Summary.Identifier, note, extra)
	if err != nil {
		return wire.ItemDraft{}, err
	}
	picked.Project, picked.Reason = projects[n].Summary.Identifier, strings.TrimSpace(in.Reason)
	return picked, nil
}

// cleanTitle cuts quotes and the last period, and keeps the title short.
func cleanTitle(s string) string {
	s = strings.TrimSuffix(strings.Trim(s, " \t\r\n\"'`"), ".")
	if r := []rune(s); len(r) > titleLength {
		s = string(r[:titleLength])
	}
	return strings.TrimSpace(s)
}
