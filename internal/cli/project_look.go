package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/tracker/icon"
	"github.com/oversire/cli/internal/tracker/work"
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
func (c *CLI) projectLook(ctx context.Context, args []string) error {
	f := c.newAppFlags("project look")
	f.fs.String("icon", "", "auto, upload, tracker, letter, repo:owner/name or org:name")
	f.fs.String("color", "", "the color of the letter, #RRGGBB or none")
	f.fs.String("hidden", "", "on or off")
	f.fs.String("muted", "", "on or off")
	f.fs.String("favorite", "", "on or off")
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
		case "hidden", "muted", "favorite":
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
		return c.runAction(ctx, f, "project.setLook", change, nil)
	}
	return c.showProjectLooks(ctx, f, p)
}

// showProjectLooks prints the mark of project p, or of each loaded project when p is empty.
func (c *CLI) showProjectLooks(ctx context.Context, f *appFlags, p string) error {
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var looks map[string]icon.ProjectLook
	if err := d.call(ctx, http.MethodGet, "/v1/project-looks", nil, &looks); err != nil {
		return err
	}
	if p != "" {
		l, ok := looks[p]
		if !ok {
			return &ExitError{1, fmt.Errorf("OverSire has no loaded project %s.", p)}
		}
		looks = map[string]icon.ProjectLook{p: l}
	}
	if *f.json {
		return c.ciJSON(looks)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "PROJECT\tMARK\tCOLOR\tHIDDEN\tMUTED\tFAVORITE")
	for _, key := range slices.Sorted(maps.Keys(looks)) {
		l := looks[key]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", key, strings.TrimSpace(l.Mark+" "+l.Emoji), dash(l.Color),
			onOff(l.Hidden), onOff(l.Muted), onOff(l.Favorite))
	}
	return tw.Flush()
}

// projectIcon runs `oversire project icon P --out FILE | --set FILE | --clear`.
func (c *CLI) projectIcon(ctx context.Context, args []string) error {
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
		if err := c.uploadProjectIcon(ctx, f, d, path, *set); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s uses the uploaded image when its icon is auto or upload.\n", p)
		return nil
	}
	data, err := d.raw(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		return err
	}
	fmt.Fprintln(c.out, *out)
	return nil
}

// uploadProjectIcon sends the image of file to the icon path of a project.
func (c *CLI) uploadProjectIcon(ctx context.Context, f *appFlags, d DaemonClient, path, file string) error {
	raw, err := c.readBody(file)
	if err != nil {
		return err
	}
	typ := http.DetectContentType([]byte(raw))
	if typ != "image/png" && typ != "image/jpeg" {
		return f.usage(projectUsage, errors.New("give a PNG or a JPEG file"))
	}
	_, err = d.raw(ctx, http.MethodPut, path, typ, []byte(raw))
	return err
}

// projectFact are the change flags of `oversire project memory`. text is the new text of --edit.
type projectFact struct{ add, edit, remove, text string }

// projectMemory runs `oversire project memory P`.
func (c *CLI) projectMemory(ctx context.Context, args []string) error {
	f := c.newAppFlags("project memory")
	var v projectFact
	f.fs.StringVar(&v.add, "add", "", "a new fact")
	f.fs.StringVar(&v.edit, "edit", "", "the id of the fact to change; the new text is the last argument")
	f.fs.StringVar(&v.remove, "rm", "", "the id of the fact to remove")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	given := f.projectGiven()
	if given["edit"] && len(pos) > 0 {
		v.text, pos = pos[len(pos)-1], pos[:len(pos)-1]
	}
	if err := f.takeProject(pos); err != nil {
		return f.usage(projectUsage, err)
	}
	p, err := f.projectArg()
	if err != nil {
		return f.usage(projectUsage, err)
	}
	return c.projectFacts(ctx, f, map[string]any{"project": p}, given, v)
}

// projectFacts changes one fact of the project in call, or lists the facts.
func (c *CLI) projectFacts(ctx context.Context, f *appFlags, call map[string]any, given map[string]bool, v projectFact) error {
	switch {
	case given["add"] && !given["edit"] && !given["rm"]:
		call["text"] = v.add
		return c.runAction(ctx, f, "project.setMemory", call, c.printID)
	case given["edit"] && !given["add"] && !given["rm"]:
		call["id"], call["text"] = v.edit, v.text
		return c.runAction(ctx, f, "project.setMemory", call, nil)
	case given["rm"] && !given["add"] && !given["edit"]:
		call["id"] = v.remove
		return c.runAction(ctx, f, "project.removeMemory", call, nil)
	case given["add"] || given["edit"] || given["rm"]:
		return f.usage(projectUsage, errors.New("give one of --add, --edit and --rm"))
	}
	return c.runAction(ctx, f, "project.memory", call, c.printProjectMemory)
}

func (c *CLI) printProjectMemory(data json.RawMessage) error {
	var m work.ProjectMemory
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	for _, fact := range m.Facts {
		fmt.Fprintf(c.out, "%s  %s\n", fact.ID, fact.Text)
	}
	return nil
}
