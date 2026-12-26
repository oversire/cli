package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversire/cli/internal/settings"
)

// projectLinks runs `oversire project links`: it shows or sets the Links card of a project.
func (c *cli) projectLinks(ctx context.Context, args []string) error {
	f := c.newAppFlags("project links")
	var v projectLinkFlags
	f.fs.Var(&v.add, "add", "an org or owner/repo to link; repeat for more")
	f.fs.Var(&v.remove, "remove", "a link to remove; repeat for more")
	f.fs.StringVar(&v.set, "set", "", "replace all links; a comma list")
	f.fs.BoolVar(&v.none, "none", false, "remove all links")
	f.fs.StringVar(&v.root, "root", "", "the workspace folder, or none")
	f.fs.StringVar(&v.branch, "branch", "", "the branch name template, or none")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	given := f.projectGiven()
	if err := f.projectWord(projectUsage, pos); err != nil {
		return err
	}
	change, err := v.links(given["set"])
	if err != nil {
		return f.usage(projectUsage, err)
	}
	if given["root"] {
		if err := c.projectRoot(f, v.root, change); err != nil {
			return err
		}
	}
	if given["branch"] {
		switch strings.TrimSpace(v.branch) {
		case "":
			return f.usage(projectUsage, errors.New("--branch takes a template, or none"))
		case "none":
			change["branchTemplate"] = ""
		default:
			change["branchTemplate"] = strings.TrimSpace(v.branch)
		}
	}
	var cur settings.ProjectLinks
	return c.runProjectCard(ctx, f, projectCard{"project.links", "project.setLinks", c.printProjectLinks, &cur, &cur.Project}, change)
}

// projectLinkFlags are the change flags of `oversire project links`.
type projectLinkFlags struct {
	add, remove       stringList
	set, root, branch string
	none              bool
}

// links gives the change of the GitHub links. hasSet tells that the call has --set.
func (v *projectLinkFlags) links(hasSet bool) (map[string]any, error) {
	if hasSet && v.none {
		return nil, errors.New("--set and --none do not go together")
	}
	if (hasSet || v.none) && (len(v.add) > 0 || len(v.remove) > 0) {
		return nil, errors.New("--set and --none do not go with --add or --remove")
	}
	change := map[string]any{}
	for _, l := range []struct {
		name string
		list []string
	}{{"add", v.add}, {"remove", v.remove}} {
		if len(l.list) == 0 {
			continue
		}
		out, err := projectLinkNames(l.list)
		if err != nil {
			return nil, err
		}
		change[l.name] = out
	}
	if hasSet {
		out, err := projectLinkNames(strings.Split(v.set, ","))
		if err != nil {
			return nil, err
		}
		change["set"] = out
	}
	if v.none {
		change["set"] = []string{}
	}
	return change, nil
}

func projectLinkNames(list []string) ([]string, error) {
	out := make([]string, 0, len(list))
	for _, l := range list {
		n, ok := settings.NormalLink(l)
		if !ok {
			return nil, fmt.Errorf("%q is not an org or owner/repo", l)
		}
		out = append(out, n)
	}
	return out, nil
}

// projectRoot puts the folder of --root in change.
func (c *cli) projectRoot(f *appFlags, root string, change map[string]any) error {
	switch strings.TrimSpace(root) {
	case "":
		return f.usage(projectUsage, errors.New("--root takes a folder, or none"))
	case "none":
		change["root"] = ""
	default:
		if err := c.refuseFolder(); err != nil {
			return err
		}
		abs, err := filepath.Abs(expandHome(strings.TrimSpace(root)))
		if err != nil {
			return f.usage(projectUsage, err)
		}
		change["root"] = abs
	}
	return nil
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
	var l settings.ProjectLinks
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
