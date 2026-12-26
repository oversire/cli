package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/flow/cleanup"
	"github.com/oversire/cli/internal/session"
)

const worktreeUsage = `usage:
  oversire worktree ls [--json]
  oversire worktree ls --all [--json]
  oversire worktree bindings [--key KEY | --dir DIR] [--json]
  oversire worktree rm KEY [--force] [--line ID]... [--harness H] [--session ID] [--json]
  oversire worktree rm KEY --dry-run [--json]
ls shows the git worktrees on this machine. ls --all shows those of each machine of the group. bindings shows the worktree group of each item, or of one KEY or one DIR.
rm removes the finished worktrees of the item (and the merged branches). The daemon on home runs it.
--dry-run shows each cleanup line with its id, if it is safe, and why. It removes nothing.
With no --force, rm removes only the lines that are safe. --force also removes a worktree with changes that are not in the base branch.
--line ID limits the cleanup to that line of the cleanup list of the item. Repeat it for more lines.
An agent cannot run rm. Ask the user to run it. An agent can run rm --dry-run.
Exit codes: 0 ok, 1 refused or failed, 2 usage, 3 no daemon or the daemon is not ready.`

// worktree runs `oversire worktree <ls|bindings|rm>`.
func (c *cli) worktree(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(worktreeUsage)}
	}
	if args[0] == "rm" {
		return c.worktreeRemove(ctx, args[1:])
	}
	var key, dir string
	var all bool
	pos, asJSON, err := c.runtimeFlags("worktree "+args[0], worktreeUsage, args[1:], func(fs *flag.FlagSet) {
		if args[0] == "ls" {
			fs.BoolVar(&all, "all", false, "the worktrees of each machine of the group")
		}
		if args[0] == "bindings" {
			fs.StringVar(&key, "key", "", "the item key")
			fs.StringVar(&dir, "dir", "", "a folder inside a worktree group")
		}
	})
	if err != nil {
		return err
	}
	if len(pos) > 0 || key != "" && dir != "" {
		return &exitError{2, errors.New(worktreeUsage)}
	}
	switch args[0] {
	case "ls":
		if all {
			return c.worktreeListAll(ctx, asJSON)
		}
		return c.worktreeList(ctx, asJSON)
	case "bindings":
		return c.worktreeBindings(ctx, key, dir, asJSON)
	}
	return &exitError{2, errors.New(worktreeUsage)}
}

func (c *cli) worktreeList(ctx context.Context, asJSON bool) error {
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page binding.WorktreesPage
	if err := d.call(ctx, "GET", "/v1/worktrees", nil, &page); err != nil {
		return err
	}
	if asJSON {
		return encodeIndent(c.out, page)
	}
	if len(page.Worktrees) == 0 {
		fmt.Fprintln(c.out, "No worktrees.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, worktreeHead)
	for _, w := range page.Worktrees {
		fmt.Fprintln(tw, worktreeRow(w))
	}
	return tw.Flush()
}

const worktreeHead = "REPO\tBRANCH\tBASE\tCHANGES\tAHEAD\tSESSION\tITEM\tPATH"

func worktreeRow(w binding.WorktreeInfo) string {
	item := "-"
	if w.Guess != nil {
		item = w.Guess.Key + " (" + w.Guess.From + ")"
	}
	return fmt.Sprintf("%s\t%s\t%s\t%d\t%d\t%s\t%s\t%s", w.Repo, w.Branch, dash(w.Base), w.Uncommitted, w.Ahead, dash(w.Session), item, w.Path)
}

// worktreeListAll runs the action worktree.list, which reads the group.
func (c *cli) worktreeListAll(ctx context.Context, asJSON bool) error {
	f := c.newAppFlags("worktree ls")
	*f.json = asJSON
	return c.runAction(ctx, f, "worktree.list", map[string]any{}, func(data json.RawMessage) error {
		var g binding.GroupWorktrees
		if err := json.Unmarshal(data, &g); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "MACHINE\t"+worktreeHead)
		for _, m := range g.Machines {
			for _, w := range m.Worktrees {
				fmt.Fprintln(tw, m.Machine+"\t"+worktreeRow(w))
			}
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		for _, m := range g.Machines {
			switch {
			case m.Offline:
				fmt.Fprintf(c.out, "%s is offline.\n", m.Machine)
			case m.TooOld:
				fmt.Fprintf(c.out, "The daemon on %s is too old. Run oversire update there.\n", m.Machine)
			}
		}
		return nil
	})
}

func (c *cli) worktreeBindings(ctx context.Context, key, dir string, asJSON bool) error {
	q := url.Values{}
	if key != "" {
		k, err := session.NormalKey(key)
		if err != nil {
			return &exitError{2, err}
		}
		q.Set("key", k)
	}
	if dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return &exitError{2, err}
		}
		q.Set("dir", abs)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	path := "/v1/worktree-bindings"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var page binding.WorktreeBindingsPage
	if err := d.call(ctx, "GET", path, nil, &page); err != nil {
		return err
	}
	if asJSON {
		return encodeIndent(c.out, page)
	}
	if len(page.Bindings) == 0 {
		fmt.Fprintln(c.out, "No bindings.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "KEY\tMODE\tMACHINE\tBRANCH\tPARENT\tSOURCE\tDIR")
	for _, b := range page.Bindings {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", b.Key, b.Mode, b.Machine, b.Branch, dash(b.Parent), b.Source, b.Dir())
	}
	return tw.Flush()
}

// worktreeRemove runs the action worktree.remove, which an agent gets a refusal for. --dry-run runs worktree.lines.
func (c *cli) worktreeRemove(ctx context.Context, args []string) error {
	f := c.newAppFlags("worktree rm")
	force := f.fs.Bool("force", false, "remove also the lines that are not safe")
	dry := f.fs.Bool("dry-run", false, "show the cleanup lines and remove nothing")
	var lines []string
	f.fs.Func("line", "a cleanup line id; repeat for more", func(s string) error {
		if strings.TrimSpace(s) == "" {
			return errors.New("the line id is empty")
		}
		lines = append(lines, s)
		return nil
	})
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(worktreeUsage, err)
	}
	if len(pos) != 1 {
		return f.usage(worktreeUsage, nil)
	}
	key, err := session.NormalKey(pos[0])
	if err != nil {
		return f.usage(worktreeUsage, err)
	}
	a := map[string]any{"key": key}
	if *dry {
		if *force || len(lines) > 0 {
			return f.usage(worktreeUsage, errors.New("--dry-run takes no --force and no --line"))
		}
		return c.runAction(ctx, f, "worktree.lines", a, c.printCleanupLines)
	}
	if *force {
		a["force"] = true
	}
	if len(lines) > 0 {
		a["lines"] = lines
	}
	return c.runAction(ctx, f, "worktree.remove", a, nil)
}

func (c *cli) printCleanupLines(data json.RawMessage) error {
	var page struct {
		Items map[string][]cleanup.CleanupLine
	}
	if err := json.Unmarshal(data, &page); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	for _, key := range slices.Sorted(maps.Keys(page.Items)) {
		fmt.Fprintln(tw, "ID\tSAFE\tLINE\tWHY")
		for _, l := range page.Items[key] {
			safe := "no"
			switch {
			case l.Safe:
				safe = "yes"
			case !l.Removable:
				safe = "stays"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", l.ID, safe, l.Title, l.Detail)
		}
	}
	return tw.Flush()
}

// worktreeHelp is the part of the main usage text for worktree.
const worktreeHelp = `  oversire worktree ls [--json]                        list the git worktrees on this machine
  oversire worktree ls --all [--json]                  list the git worktrees of each machine of the group
  oversire worktree bindings [--key K | --dir D] [--json]
                                                       show the worktree group of each item
  oversire worktree rm KEY [--force] [--line ID]...    remove the finished worktrees of an item (a human runs it)
  oversire worktree rm KEY --dry-run                   show what the removal takes and why; removes nothing
`
