package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/tracker/groom"
)

// projectSessions runs `oversire project sessions`: it shows or sets where the sessions of a project open, and with
// which agent and model. With no change flag it reads the setting. `--open-in tab|workspace` sets the place.
// `--agent A` and `--model M` set the agent and its model; `default` sends an empty value.
func (c *cli) projectSessions(ctx context.Context, args []string) error {
	f := c.newAppFlags("project sessions")
	var openIn, agent, model string
	f.fs.StringVar(&openIn, "open-in", "", "where the sessions open: tab or workspace")
	f.fs.StringVar(&agent, "agent", "", "the agent of the sessions: an agent name, orca:<id> for an agent kind of Orca, or default")
	f.fs.StringVar(&model, "model", "", "the model of that agent, or default")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	if len(pos) > 1 {
		return f.usage(projectUsage, nil)
	}
	if len(pos) == 1 {
		if *f.project != "" && !strings.EqualFold(*f.project, pos[0]) {
			return f.usage(projectUsage, errors.New("the project argument and --project differ"))
		}
		*f.project = pos[0]
	}
	change := map[string]any{}
	if given["open-in"] {
		if openIn = strings.ToLower(strings.TrimSpace(openIn)); openIn != "tab" && openIn != "workspace" {
			return f.usage(projectUsage, errors.New("--open-in takes tab or workspace"))
		}
		change["openIn"] = openIn
	}
	for _, r := range []struct{ flag, arg, what string }{{"agent", agent, "an agent name"}, {"model", model, "a model id"}} {
		if !given[r.flag] {
			continue
		}
		v := strings.TrimSpace(r.arg)
		switch {
		case v == "":
			return f.usage(projectUsage, fmt.Errorf("--%s takes %s, or default", r.flag, r.what))
		case v == "default":
			change[r.flag] = ""
		default:
			change[r.flag] = v
		}
	}
	project := ""
	if *f.project != "" {
		if project, err = groom.NormalProject(*f.project); err != nil {
			return f.usage(projectUsage, err)
		}
	}
	wd, _ := c.workdir()
	dirs := []string{wd}
	if main, ok := review.MainCheckout(wd); ok {
		dirs = append(dirs, main)
	}
	read := map[string]any{"dirs": dirs}
	if project != "" {
		read["project"] = project
	}
	if len(change) == 0 {
		return c.runAction(ctx, f, "project.sessions", read, c.printProjectSessions)
	}
	if project == "" {
		res, err := c.callAction(ctx, f, "project.sessions", read)
		if err != nil {
			return err
		}
		var cur projectSessionsData
		if res.Status != app.AppCallOK || json.Unmarshal(res.Data, &cur) != nil || cur.Project == "" {
			return &exitError{1, errors.New(res.Summary)}
		}
		project = cur.Project
	}
	change["project"] = project
	return c.runAction(ctx, f, "project.setSessions", change, c.printProjectSessions)
}

// projectSessionsData is the answer of project.sessions and project.setSessions: {project, openIn, root, group, agent, model}.
type projectSessionsData struct {
	Project string  `json:"project"`
	OpenIn  string  `json:"openIn"`
	Root    *string `json:"root"`
	Group   string  `json:"group"`
	Agent   *string `json:"agent"`
	Model   *string `json:"model"`
}

// printProjectSessions prints where the sessions of the project open, the workspace, the folder of the code, and the agent and its model.
func (c *cli) printProjectSessions(data json.RawMessage) error {
	var s projectSessionsData
	if err := json.Unmarshal(data, &s); err != nil || s.Project == "" {
		return c.printData(data)
	}
	if s.OpenIn == "workspace" {
		fmt.Fprintln(c.out, "Sessions open in: own Orca workspace")
		fmt.Fprintln(c.out, "Each session gets its own Orca card. The code goes to "+s.Group+".")
	} else {
		fmt.Fprintln(c.out, "Sessions open in: tab")
		fmt.Fprintln(c.out, "One tab for each epic in the main workspace, one pane for each session. The code goes to "+s.Group+".")
	}
	if s.Root == nil || *s.Root == "" {
		fmt.Fprintln(c.out, "Workspace: none. Set it with: oversire project links --root DIR")
	} else {
		fmt.Fprintln(c.out, "Workspace: "+*s.Root)
	}
	if s.Agent != nil && *s.Agent != "" {
		fmt.Fprintln(c.out, "Agent: "+*s.Agent)
	}
	if s.Model != nil && *s.Model != "" {
		fmt.Fprintln(c.out, "Model: "+*s.Model)
	}
	return nil
}
