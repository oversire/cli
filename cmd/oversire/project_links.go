package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/oversire/cli/review"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

var linkPart = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// projectLink cleans an org or an owner/repo link. It is the Go copy of ProjectLinks.normalize in the app.
func projectLink(s string) (string, error) {
	g := strings.Trim(strings.TrimSpace(s), "/")
	parts := strings.Split(g, "/")
	if len(parts) > 2 {
		return "", fmt.Errorf("%q is not an org or owner/repo", s)
	}
	for _, p := range parts {
		if !linkPart.MatchString(p) {
			return "", fmt.Errorf("%q is not an org or owner/repo", s)
		}
	}
	return g, nil
}

// projectLinks runs `oversire project links`: it shows or sets the Links card of a project.
func (c *cli) projectLinks(ctx context.Context, args []string) error {
	f := c.newAppFlags("project links")
	var add, remove stringList
	var set, root, branch string
	var none bool
	f.fs.Var(&add, "add", "an org or owner/repo to link; repeat for more")
	f.fs.Var(&remove, "remove", "a link to remove; repeat for more")
	f.fs.StringVar(&set, "set", "", "replace all links; a comma list")
	f.fs.BoolVar(&none, "none", false, "remove all links")
	f.fs.StringVar(&root, "root", "", "the workspace folder, or none")
	f.fs.StringVar(&branch, "branch", "", "the branch name template, or none")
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
	if given["set"] && none {
		return f.usage(projectUsage, errors.New("--set and --none do not go together"))
	}
	if (given["set"] || none) && (len(add) > 0 || len(remove) > 0) {
		return f.usage(projectUsage, errors.New("--set and --none do not go with --add or --remove"))
	}
	set1 := map[string]any{}
	clean := func(list []string) ([]string, error) {
		out := make([]string, 0, len(list))
		for _, l := range list {
			n, err := projectLink(l)
			if err != nil {
				return nil, err
			}
			out = append(out, n)
		}
		return out, nil
	}
	for _, l := range []struct {
		name string
		list []string
	}{{"add", add}, {"remove", remove}} {
		if len(l.list) == 0 {
			continue
		}
		out, err := clean(l.list)
		if err != nil {
			return f.usage(projectUsage, err)
		}
		set1[l.name] = out
	}
	if given["set"] {
		out, err := clean(strings.Split(set, ","))
		if err != nil {
			return f.usage(projectUsage, err)
		}
		set1["set"] = out
	}
	if none {
		set1["set"] = []string{}
	}
	if given["root"] {
		switch strings.TrimSpace(root) {
		case "":
			return f.usage(projectUsage, errors.New("--root takes a folder, or none"))
		case "none":
			set1["root"] = ""
		default:
			if err := c.refuseFolder(); err != nil {
				return err
			}
			abs, err := filepath.Abs(expandHome(strings.TrimSpace(root)))
			if err != nil {
				return f.usage(projectUsage, err)
			}
			set1["root"] = abs
		}
	}
	if given["branch"] {
		switch strings.TrimSpace(branch) {
		case "":
			return f.usage(projectUsage, errors.New("--branch takes a template, or none"))
		case "none":
			set1["branchTemplate"] = ""
		default:
			set1["branchTemplate"] = strings.TrimSpace(branch)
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
	if len(set1) == 0 {
		return c.runApp(ctx, f, "project.links", read, c.printProjectLinks)
	}
	if project == "" {
		res, err := c.callApp(ctx, f, "project.links", read)
		if err != nil {
			return err
		}
		var cur wire.ProjectLinks
		if res.Status != wire.AppCallOK || json.Unmarshal(res.Data, &cur) != nil || cur.Project == "" {
			return &exitError{1, errors.New(res.Summary)}
		}
		project = cur.Project
	}
	set1["project"] = project
	return c.runApp(ctx, f, "project.setLinks", set1, c.printProjectLinks)
}

// expandHome turns a leading ~/ into the home folder.
func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// printProjectLinks prints the Links card of a project.
func (c *cli) printProjectLinks(data json.RawMessage) error {
	var l wire.ProjectLinks
	if err := json.Unmarshal(data, &l); err != nil {
		return c.printData(data)
	}
	orNone := func(s string) string {
		if s == "" {
			return "none"
		}
		return s
	}
	fmt.Fprintf(c.out, "Project: %s\n", l.Project)
	fmt.Fprintf(c.out, "GitHub: %s\n", orNone(strings.Join(l.Github, ", ")))
	fmt.Fprintf(c.out, "Workspace folder: %s\n", orNone(l.Root))
	branch := l.BranchTemplate
	if branch == "" {
		branch = "default"
	}
	fmt.Fprintf(c.out, "Branch name: %s\n", branch)
	if len(l.Missing) > 0 {
		fmt.Fprintf(c.out, "Not linked: %s\n", strings.Join(l.Missing, ", "))
	}
	return nil
}
