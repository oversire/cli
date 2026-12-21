package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"strings"
)

// projectSettings runs `oversire project settings`. The patch is a ProjectSettingsPatch: a missing key keeps the value, a null clears it.
func (c *cli) projectSettings(ctx context.Context, args []string) error {
	f := c.newAppFlags("project settings")
	name := f.fs.String("name", "", "the new project name")
	descFile := f.fs.String("description-file", "", "the new Markdown description: a file, or - for stdin")
	lead := f.fs.String("lead", "", "the person id of the lead, or none")
	assignee := f.fs.String("default-assignee", "", "the person id of the default assignee, or none")
	patchFile := f.fs.String("patch-file", "", "a JSON patch: a file, or - for stdin")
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
	p, err := f.projectArg()
	if err != nil {
		return f.usage(projectUsage, err)
	}
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	if *descFile == "-" && *patchFile == "-" {
		return f.usage(projectUsage, errors.New("only one of --description-file and --patch-file can read stdin"))
	}
	patch := map[string]any{}
	if given["patch-file"] {
		raw, err := c.readBody(*patchFile)
		if err != nil {
			return err
		}
		if json.Unmarshal([]byte(raw), &patch) != nil || patch == nil {
			return f.usage(projectUsage, errors.New("the patch file must hold a JSON object"))
		}
	}
	if given["name"] {
		if strings.TrimSpace(*name) == "" {
			return f.usage(projectUsage, errors.New("give a project name"))
		}
		patch["name"] = *name
	}
	if given["description-file"] {
		if patch["description"], err = c.readBody(*descFile); err != nil {
			return err
		}
	}
	for flagName, v := range map[string]struct {
		key, val string
	}{"lead": {"lead", *lead}, "default-assignee": {"defaultAssignee", *assignee}} {
		if !given[flagName] {
			continue
		}
		switch {
		case strings.TrimSpace(v.val) == "":
			return f.usage(projectUsage, errors.New("give a person id or none to --"+flagName))
		case strings.EqualFold(v.val, "none"):
			patch[v.key] = nil
		default:
			patch[v.key] = v.val
		}
	}
	if len(patch) == 0 {
		return f.usage(projectUsage, errors.New("give a flag that changes a setting"))
	}
	return c.runApp(ctx, f, "project.updateSettings", map[string]any{"project": p, "patch": patch}, nil)
}
