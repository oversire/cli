package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/wire"
)

// takeProject takes the project from the one positional argument.
func (f *appFlags) takeProject(pos []string) error {
	switch {
	case len(pos) == 0:
		return nil
	case len(pos) > 1:
		return errors.New("give one project")
	case *f.project != "" && !strings.EqualFold(*f.project, pos[0]):
		return errors.New("the project argument and --project differ")
	}
	*f.project = pos[0]
	return nil
}

// projectLook runs `oversire project look`.
func (c *cli) projectLook(ctx context.Context, args []string) error {
	f := c.newAppFlags("project look")
	f.fs.String("icon", "", "auto, upload, tracker, letter, repo:owner/name or org:name")
	f.fs.String("color", "", "the color of the letter, #RRGGBB or none")
	f.fs.String("hidden", "", "on or off")
	f.fs.String("muted", "", "on or off")
	pos, err := f.parse(args)
	if err == nil {
		err = f.takeProject(pos)
	}
	if err != nil {
		return f.usage(projectUsage, err)
	}
	p, err := f.optionalProject()
	if err != nil {
		return f.usage(projectUsage, err)
	}
	change := map[string]any{}
	f.fs.Visit(func(fl *flag.Flag) {
		switch v := fl.Value.String(); fl.Name {
		case "icon", "color":
			change[fl.Name] = v
		case "hidden", "muted":
			if v != "on" && v != "off" {
				err = fmt.Errorf("--%s is on or off", fl.Name)
			}
			change[fl.Name] = v == "on"
		}
	})
	if err != nil {
		return f.usage(projectUsage, err)
	}
	if len(change) > 0 {
		if p == "" {
			return f.usage(projectUsage, errors.New("give --project"))
		}
		change["project"] = p
		return c.runApp(ctx, f, "project.setLook", change, nil)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var looks map[string]wire.ProjectLook
	if err := d.call(ctx, http.MethodGet, "/v1/project-looks", nil, &looks); err != nil {
		return err
	}
	if p != "" {
		l, ok := looks[p]
		if !ok {
			return &exitError{1, fmt.Errorf("OverSire has no loaded project %s.", p)}
		}
		looks = map[string]wire.ProjectLook{p: l}
	}
	if *f.json {
		return c.ciJSON(looks)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "PROJECT\tMARK\tCOLOR\tHIDDEN\tMUTED")
	for _, key := range slices.Sorted(maps.Keys(looks)) {
		l := looks[key]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", key, strings.TrimSpace(l.Mark+" "+l.Emoji), dash(l.Color), onOff(l.Hidden), onOff(l.Muted))
	}
	return tw.Flush()
}

// projectIcon runs `oversire project icon P --out FILE | --set FILE | --clear`.
func (c *cli) projectIcon(ctx context.Context, args []string) error {
	f := c.newAppFlags("project icon")
	out := f.fs.String("out", "", "write the image to this file")
	set := f.fs.String("set", "", "upload this PNG or JPEG file")
	remove := f.fs.Bool("clear", false, "remove the uploaded image")
	pos, err := f.parse(args)
	if err == nil {
		err = f.takeProject(pos)
	}
	if err != nil {
		return f.usage(projectUsage, err)
	}
	p, err := f.projectArg()
	if err != nil {
		return f.usage(projectUsage, err)
	}
	given := 0
	for _, g := range []bool{*out != "", *set != "", *remove} {
		if g {
			given++
		}
	}
	if given != 1 {
		return f.usage(projectUsage, errors.New("give one of --out, --set and --clear"))
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	path := "/v1/projects/" + url.PathEscape(p) + "/icon"
	switch {
	case *remove:
		if err := d.call(ctx, http.MethodDelete, path, nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s has no uploaded image.\n", p)
		return nil
	case *set != "":
		raw, err := c.readBody(*set)
		if err != nil {
			return err
		}
		if d.contentType = http.DetectContentType([]byte(raw)); d.contentType != "image/png" && d.contentType != "image/jpeg" {
			return f.usage(projectUsage, errors.New("give a PNG or a JPEG file"))
		}
		resp, err := d.do(ctx, http.MethodPut, path, []byte(raw))
		if err != nil {
			return d.noAnswer()
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			return d.statusError(resp, data)
		}
		fmt.Fprintf(c.out, "%s uses the uploaded image when its icon is auto or upload.\n", p)
		return nil
	}
	resp, err := d.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return d.noAnswer()
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return d.statusError(resp, data)
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		return err
	}
	fmt.Fprintln(c.out, *out)
	return nil
}

// projectMemory runs `oversire project memory P`.
func (c *cli) projectMemory(ctx context.Context, args []string) error {
	f := c.newAppFlags("project memory")
	add := f.fs.String("add", "", "a new fact")
	edit := f.fs.String("edit", "", "the id of the fact to change; the new text is the last argument")
	remove := f.fs.String("rm", "", "the id of the fact to remove")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	var text string
	if given["edit"] && len(pos) > 0 {
		text, pos = pos[len(pos)-1], pos[:len(pos)-1]
	}
	if err := f.takeProject(pos); err != nil {
		return f.usage(projectUsage, err)
	}
	p, err := f.projectArg()
	if err != nil {
		return f.usage(projectUsage, err)
	}
	call := map[string]any{"project": p}
	switch {
	case given["add"] && !given["edit"] && !given["rm"]:
		call["text"] = *add
		return c.runApp(ctx, f, "project.setMemory", call, c.printID)
	case given["edit"] && !given["add"] && !given["rm"]:
		call["id"], call["text"] = *edit, text
		return c.runApp(ctx, f, "project.setMemory", call, nil)
	case given["rm"] && !given["add"] && !given["edit"]:
		call["id"] = *remove
		return c.runApp(ctx, f, "project.removeMemory", call, nil)
	case given["add"] || given["edit"] || given["rm"]:
		return f.usage(projectUsage, errors.New("give one of --add, --edit and --rm"))
	}
	return c.runApp(ctx, f, "project.memory", call, func(data json.RawMessage) error {
		var m wire.ProjectMemory
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("The answer is not valid: %w", err)
		}
		for _, fact := range m.Facts {
			fmt.Fprintf(c.out, "%s  %s\n", fact.ID, fact.Text)
		}
		return nil
	})
}
