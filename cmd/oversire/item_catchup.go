package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/oversire/cli/internal/tracker/work"
)

const itemCatchUpUsage = `usage:
  oversire item catch-up <KEY> [--recap] [--project P] [--json]
  oversire item confirm <KEY> ID [--project P] [--json]
  oversire item seen <KEY> [--project P] [--json]`

// itemPage runs the commands on where an item stands: catch-up, confirm and seen.
func (c *cli) itemPage(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("item "+sub, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	project := fs.String("project", "", "the project identifier of a bare item number")
	recap := fs.Bool("recap", false, "ask the AI for a recap first")
	words, err := parseMixed(fs, args, itemCatchUpUsage)
	if err != nil {
		return err
	}
	if n := 1 + map[string]int{"confirm": 1}[sub]; len(words) != n {
		return &exitError{2, errors.New(itemCatchUpUsage)}
	}
	key, err := itemKey(words[0], *project)
	if err != nil {
		return &exitError{2, err}
	}
	method, path, body, done := http.MethodGet, "/v1/items/"+url.PathEscape(key), any(nil), ""
	switch {
	case sub == "catch-up" && !*recap:
		path += "/catch-up"
	case sub == "catch-up":
		method, path = http.MethodPost, path+"/catch-up/recap"
	case sub == "confirm":
		method, path = http.MethodPost, path+"/catch-up/confirm"
		body, done = work.CatchConfirm{ID: words[1]}, "Confirmed the choice of "+key+"."
	default:
		method, path, body, done = http.MethodPost, path+"/seen", struct{}{}, "Marked "+key+" as seen."
	}
	var out work.CatchUp
	if err := c.daemonCall(ctx, method, path, body, &out); err != nil {
		return err
	}
	switch {
	case *asJSON:
		return c.printJSON(out)
	case done != "":
		fmt.Fprintln(c.out, done)
	default:
		c.printCatchUp(key, out)
	}
	return nil
}

func (c *cli) printCatchUp(key string, cu work.CatchUp) {
	line := func(format string, a ...any) { fmt.Fprintf(c.out, format+"\n", a...) }
	when := func(t time.Time) string { return t.Local().Format("2 Jan 15:04") }
	if n := cu.Now; n != nil {
		line("%s (%s since %s)", n.Text, n.Mark, when(n.Since))
	} else {
		line("%s: nothing waits and no agent works.", key)
	}
	for _, r := range cu.Board {
		line("  %-8s %s %s: %s", r.Mark, r.Key, r.Title, r.Note)
	}
	if len(cu.Pending) > 0 {
		line("Pending:")
	}
	for _, p := range cu.Pending {
		if p.Kind == work.CatchPendingChoice {
			line("  Agent choice not confirmed [%s]: %s", p.ID, p.Text)
			continue
		}
		line("  %s", p.Text)
	}
	if cu.Since != nil {
		n := cu.Counts
		line("Since you last looked (%s): %d commits, %d CI fails (%d fixed), %d releases, %d merges, %d questions.",
			when(*cu.Since), n.Commits, n.CIFails, n.CIFixed, n.Releases, n.Merges, n.Questions)
		lines := cu.Lines
		if cu.Recap != nil && len(cu.Recap.Lines) > 0 {
			lines = cu.Recap.Lines
		}
		for _, l := range lines {
			line("  %s: %s", l.Mark, l.Text)
		}
	}
	if w := cu.LastWords; w != nil {
		line("Your last words (%s, %s): %s", w.Key, when(w.At), w.Text)
	}
	decided := cu.Decided
	if cu.Recap != nil && len(cu.Recap.Decided) > 0 {
		decided = cu.Recap.Decided
	}
	if len(decided) > 0 {
		line("You decided:")
	}
	for _, d := range decided {
		line("  %s", d.Text)
	}
	if s := cu.Status; s != nil {
		line("Status (%s, %s): %s", s.State, when(s.At), s.Headline)
		for _, step := range s.Steps {
			line("  [ ] %s", step.Text)
		}
	}
}
