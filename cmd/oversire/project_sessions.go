package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/oversire/cli/review"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

// projectSessions runs `oversire project sessions`: it shows or sets where the sessions of a project open.
// With no --open-in it reads the setting. `--open-in tab|workspace` sets it.
func (c *cli) projectSessions(ctx context.Context, args []string) error {
	f := newAppFlags("project sessions")
	var openIn string
	f.fs.StringVar(&openIn, "open-in", "", "where the sessions open: tab or workspace")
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
	if given["open-in"] {
		if openIn = strings.ToLower(strings.TrimSpace(openIn)); openIn != "tab" && openIn != "workspace" {
			return f.usage(projectUsage, errors.New("--open-in takes tab or workspace"))
		}
	}
	project := ""
	if *f.project != "" {
		if project, err = ticket.NormalProject(*f.project); err != nil {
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
	if !given["open-in"] {
		return c.runApp(ctx, f, "project.sessions", read, c.printProjectSessions)
	}
	if project == "" {
		res, err := c.callApp(ctx, f, "project.sessions", read)
		if err != nil {
			return err
		}
		var cur projectSessionsData
		if res.Status != wire.AppCallOK || json.Unmarshal(res.Data, &cur) != nil || cur.Project == "" {
			return &exitError{1, errors.New(res.Summary)}
		}
		project = cur.Project
	}
	return c.runApp(ctx, f, "project.setSessions", map[string]any{"project": project, "openIn": openIn}, c.printProjectSessions)
}

// projectSessionsData is the answer of project.sessions and project.setSessions: {project, openIn, root, group}.
type projectSessionsData struct {
	Project string  `json:"project"`
	OpenIn  string  `json:"openIn"`
	Root    *string `json:"root"`
	Group   string  `json:"group"`
}

// printProjectSessions prints where the sessions of the project open, and the workspace and the folder of the code.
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
	return nil
}
