package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/oversire/cli/internal/core/app"
)

const settingsUsage = `  oversire settings show [SECTION] [--json]
  oversire settings set SECTION KEY=VALUE... [--json]    change keys of one section of the shared settings
  oversire settings patch SECTION --file F|- [--json]    replace one section
`

const settingsHelp = `The sections: repos, ci, projects, linking, agents, aiJobs, sessions, engine, snap, notices, backup.
A KEY is a path in the section, for example ci.approve. A VALUE is JSON when it parses as JSON, else text. null removes the key.
patch reads the section first, then replaces it. It refuses when the section changed in between.`

type shownSections struct {
	Sections map[string]struct {
		Value json.RawMessage `json:"value"`
		Hash  string          `json:"hash"`
	} `json:"sections"`
}

func (c *cli) settingsCommand(ctx context.Context, args []string) error {
	usage := settingsUsage + "\n" + settingsHelp
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	f := c.newAppFlags("settings " + sub)
	file := f.fs.String("file", "", "the JSON value of the section: a file, or - for stdin")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(usage, err)
	}
	section := ""
	if len(pos) > 0 {
		section = pos[0]
	}
	switch {
	case sub == "show" && len(pos) <= 1 && *file == "":
		return c.runAction(ctx, f, "settings.show", map[string]any{"section": section}, c.printSections)
	case sub == "set" && len(pos) > 1 && *file == "":
		return c.settingsSet(ctx, f, section, pos[1:])
	case sub == "patch" && len(pos) == 1 && *file != "":
		value, err := c.readBody(*file)
		if err != nil {
			return err
		}
		if !json.Valid([]byte(value)) {
			return f.usage(usage, errors.New("the file must hold a JSON object"))
		}
		return c.settingsPatch(ctx, f, section, json.RawMessage(value))
	}
	return f.usage(usage, nil)
}

func (c *cli) settingsSet(ctx context.Context, f *appFlags, section string, pairs []string) error {
	values := map[string]any{}
	for _, kv := range pairs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return f.usage(settingsUsage+"\n"+settingsHelp, errors.New("give each change as KEY=VALUE"))
		}
		if values[k] = any(v); json.Valid([]byte(v)) {
			values[k] = json.RawMessage(v)
		}
	}
	return c.runAction(ctx, f, "settings.set", map[string]any{"section": section, "values": values}, nil)
}

// settingsPatch replaces a section with value. It gives the hash that it reads, so the daemon refuses a change in between.
func (c *cli) settingsPatch(ctx context.Context, f *appFlags, section string, value json.RawMessage) error {
	res, err := c.callAction(ctx, f, "settings.show", map[string]any{"section": section})
	if err != nil {
		return err
	}
	var now shownSections
	if res.Status != app.AppCallOK || json.Unmarshal(res.Data, &now) != nil {
		return c.showAction(f, res, nil)
	}
	return c.runAction(ctx, f, "settings.patch",
		map[string]any{"section": section, "value": value, "baseHash": now.Sections[section].Hash}, nil)
}

func (c *cli) printSections(data json.RawMessage) error {
	var in shownSections
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	out := map[string]json.RawMessage{}
	for name, s := range in.Sections {
		out[name] = s.Value
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, string(b))
	return nil
}
