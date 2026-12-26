package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/groom"
)

// checkArtifactTarget validates the --to of `oversire project artifacts`: mac, none, or claude:<name>
// with a valid account name. A bare claude is a kind, not a target.
func checkArtifactTarget(to string) error {
	switch to {
	case "mac", "none":
		return nil
	}
	if to == "claude" {
		return errors.New("--to is mac, claude:<name> or none")
	}
	if _, _, err := settings.ParseArtifactTarget(to); err != nil {
		return errors.New("--to is mac, claude:<name> or none")
	}
	return nil
}

// projectArtifacts runs `oversire project artifacts [P] [--to T]`: where the new artifacts of a project go,
// or the change of that target.
func (c *cli) projectArtifacts(ctx context.Context, args []string) error {
	f := c.newAppFlags("project artifacts")
	var to string
	f.fs.StringVar(&to, "to", "", "mac, claude:<name> or none; sets the target")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	if len(pos) > 1 {
		return f.usage(projectUsage, nil)
	}
	if len(pos) == 1 {
		if *f.project != "" && !strings.EqualFold(*f.project, pos[0]) {
			return f.usage(projectUsage, errors.New("the project argument and --project differ"))
		}
		*f.project = pos[0]
	}
	if *f.project == "" {
		return f.usage(projectUsage, errors.New("give the project"))
	}
	project, err := groom.NormalProject(*f.project)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	if to != "" {
		if err := checkArtifactTarget(to); err != nil {
			return f.usage(projectUsage, err)
		}
		return c.runAction(ctx, f, "project.setArtifacts", map[string]any{"project": project, "to": to}, c.printProjectArtifacts)
	}
	return c.runAction(ctx, f, "project.artifacts", map[string]any{"project": project}, c.printProjectArtifacts)
}

// printProjectArtifacts prints where the new artifacts of a project go.
func (c *cli) printProjectArtifacts(data json.RawMessage) error {
	var a struct {
		Project string  `json:"project"`
		Target  *string `json:"target"`
		Label   string  `json:"label"`
	}
	if err := json.Unmarshal(data, &a); err != nil || a.Project == "" {
		return c.printData(data)
	}
	target := "none"
	if a.Target != nil {
		target = *a.Target
	}
	_, _ = fmt.Fprintf(c.out, "Project: %s\n", a.Project)
	_, _ = fmt.Fprintf(c.out, "Artifacts go to: %s (%s)\n", a.Label, target)
	return nil
}
