package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// projectSettingsFlags are the change flags of `oversire project settings`.
type projectSettingsFlags struct{ name, descFile, lead, assignee, patchFile string }

// projectSettings runs `oversire project settings`. With no change flag it reads. The patch is a ProjectSettingsPatch: a missing key keeps the value, a null clears it.
func (c *cli) projectSettings(ctx context.Context, args []string) error {
	f := c.newAppFlags("project settings")
	var v projectSettingsFlags
	f.fs.StringVar(&v.name, "name", "", "the new project name")
	f.fs.StringVar(&v.descFile, "description-file", "", "the new Markdown description: a file, or - for stdin")
	f.fs.StringVar(&v.lead, "lead", "", "the person id of the lead, or none")
	f.fs.StringVar(&v.assignee, "default-assignee", "", "the person id of the default assignee, or none")
	f.fs.StringVar(&v.patchFile, "patch-file", "", "a JSON patch: a file, or - for stdin")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	if err := f.takeProject(pos); err != nil {
		return f.usage(projectUsage, err)
	}
	p, err := f.projectArg()
	if err != nil {
		return f.usage(projectUsage, err)
	}
	given := f.projectGiven()
	if v.descFile == "-" && v.patchFile == "-" {
		return f.usage(projectUsage, errors.New("only one of --description-file and --patch-file can read stdin"))
	}
	patch, err := c.projectPatch(f, v, given)
	if err != nil {
		return err
	}
	if len(patch) == 0 && !given["patch-file"] {
		return c.runAction(ctx, f, "project.trackerSettings", map[string]any{"project": p}, c.printData)
	}
	if len(patch) == 0 {
		return f.usage(projectUsage, errors.New("give a flag that changes a setting"))
	}
	return c.runAction(ctx, f, "project.updateSettings", map[string]any{"project": p, "patch": patch}, nil)
}

// projectPatch makes the patch from the patch file and the flags. A flag wins over the file.
func (c *cli) projectPatch(f *appFlags, v projectSettingsFlags, given map[string]bool) (map[string]any, error) {
	patch := map[string]any{}
	if given["patch-file"] {
		raw, err := c.readBody(v.patchFile)
		if err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(raw), &patch) != nil || patch == nil {
			return nil, f.usage(projectUsage, errors.New("the patch file must hold a JSON object"))
		}
	}
	if given["name"] {
		if strings.TrimSpace(v.name) == "" {
			return nil, f.usage(projectUsage, errors.New("give a project name"))
		}
		patch["name"] = v.name
	}
	if given["description-file"] {
		var err error
		if patch["description"], err = c.readBody(v.descFile); err != nil {
			return nil, err
		}
	}
	if err := v.people(patch, given); err != nil {
		return nil, f.usage(projectUsage, err)
	}
	return patch, nil
}

// people puts --lead and --default-assignee in patch.
func (v projectSettingsFlags) people(patch map[string]any, given map[string]bool) error {
	for flagName, p := range map[string]struct {
		key, val string
	}{"lead": {"lead", v.lead}, "default-assignee": {"defaultAssignee", v.assignee}} {
		if !given[flagName] {
			continue
		}
		switch {
		case strings.TrimSpace(p.val) == "":
			return errors.New("give a person id or none to --" + flagName)
		case strings.EqualFold(p.val, "none"):
			patch[p.key] = nil
		default:
			patch[p.key] = p.val
		}
	}
	return nil
}
