package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/wire"
)

const (
	noticeUsage = `usage:
  oversire notice ls [--json]
  oversire notice press ID BUTTON [--text T]
  oversire notice test
ls gives the open notices of the home daemon, the newest first, with their buttons. press runs one button, as a
click on the notice does. Only a person runs it. --text gives the text of a button that takes one, for example
Reply. test shows a test notice on the screen that gets the notices.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon.`
	lightUsage = `usage: oversire light [--json]
Gives the light of the menu bar: the state of the runs, and what waits. The home daemon makes it.`
	popoverUsage = `usage: oversire popover [--tab now|runs|work|limits] [--json]
Gives the rows of the menu bar popover, with the id of each row and of its buttons. ` + "`oversire notice press ROW BUTTON`" + `
presses the button of a row.`
	openInUsage = `usage: oversire open-in finder|terminal (KEY | --session ID | --artifact ID | --logs) [--file F]
Shows a folder of this machine in the file manager or in a terminal: the worktree of an item, the folder of a
session, the draft of an artifact or the log folder. --file is a path in that folder.`
)

func init() {
	addFamily(family{name: "notice", order: 116, run: (*cli).notice, usage: `  oversire notice ls [--json]
  oversire notice press ID BUTTON [--text T]
  oversire notice test                                 the open notices, press a button, and a test notice
`})
	addFamily(family{name: "light", order: 117, run: (*cli).light, usage: `  oversire light [--json]                              the light of the menu bar
`})
	addFamily(family{name: "popover", order: 118, run: (*cli).popover, usage: `  oversire popover [--tab now|runs|work|limits] [--json]
                                                       the rows of the menu bar popover
`})
	addFamily(family{name: "open-in", order: 181, run: (*cli).openIn, usage: `  oversire open-in finder|terminal (KEY|--session ID|--artifact ID|--logs) [--file F]
                                                       show a folder of this machine
`})
}

func (c *cli) notice(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("notice", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	text := fs.String("text", "", "the text of a button that takes one")
	words, err := parseMixed(fs, args, noticeUsage)
	if err != nil {
		return err
	}
	switch {
	case len(words) == 1 && words[0] == "ls":
		var page wire.NoticesPage
		if err := c.daemonCall(ctx, http.MethodGet, "/v1/notices", nil, &page); err != nil {
			return err
		}
		if *asJSON {
			return c.printJSON(page)
		}
		c.printNotices(page)
		return nil
	case len(words) == 3 && words[0] == "press":
		d, err := c.daemonClient()
		if err != nil {
			return err
		}
		press := wire.NoticePress{Button: words[2], Text: *text}
		err = d.withAgent(agentOf(c.env, "", "")).call(ctx, http.MethodPost, "/v1/notices/"+url.PathEscape(words[1])+"/press", press, nil)
		if err != nil {
			return &exitError{1, err}
		}
		fmt.Fprintln(c.out, "Done.")
		return nil
	case len(words) == 1 && words[0] == "test":
		if err := c.daemonCall(ctx, http.MethodPost, "/v1/notices/test", struct{}{}, nil); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "Sent the test notice.")
		return nil
	}
	return &exitError{2, errors.New(noticeUsage)}
}

func buttonList(buttons []wire.NoticeButton) string {
	out := make([]string, len(buttons))
	for i, b := range buttons {
		out[i] = fmt.Sprintf("%s (%s)", b.ID, b.Label)
	}
	return strings.Join(out, ", ")
}

func (c *cli) printNotices(page wire.NoticesPage) {
	if len(page.Notices) == 0 {
		fmt.Fprintln(c.out, "No notice is open.")
		return
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tTITLE\tBUTTONS")
	for _, n := range page.Notices {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", n.ID, strings.TrimSpace(n.Title+" "+n.Subtitle), buttonList(n.Buttons))
	}
	tw.Flush()
}

func (c *cli) light(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("light", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	words, err := parseMixed(fs, args, lightUsage)
	if err != nil {
		return err
	}
	if len(words) > 0 {
		return &exitError{2, errors.New(lightUsage)}
	}
	var light wire.StatusLight
	if err := c.daemonCall(ctx, http.MethodGet, "/v1/status-light", nil, &light); err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(light)
	}
	fmt.Fprintln(c.out, light.Label)
	return nil
}

func (c *cli) popover(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("popover", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	tab := fs.String("tab", "", "one tab: now, runs, work or limits")
	words, err := parseMixed(fs, args, popoverUsage)
	if err != nil {
		return err
	}
	if len(words) > 0 || *tab != "" && !slices.Contains([]string{"now", "runs", "work", "limits"}, *tab) {
		return &exitError{2, errors.New(popoverUsage)}
	}
	var page wire.Popover
	if err := c.daemonCall(ctx, http.MethodGet, "/v1/popover", nil, &page); err != nil {
		return err
	}
	if *tab != "" {
		page.Tabs = slices.DeleteFunc(page.Tabs, func(t wire.PopoverTab) bool { return t.ID != *tab })
	}
	if *asJSON {
		return c.printJSON(page)
	}
	c.printPopover(page)
	return nil
}

func (c *cli) printPopover(page wire.Popover) {
	for _, t := range page.Tabs {
		fmt.Fprintf(c.out, "== %s\n", t.Title)
		for _, s := range t.Sections {
			if s.Title != "" {
				fmt.Fprintln(c.out, s.Title)
			}
			if len(s.Rows) == 0 && s.Empty != "" {
				fmt.Fprintf(c.out, "  %s\n", s.Empty)
			}
			for _, r := range s.Rows {
				parts := slices.DeleteFunc([]string{r.Chip, r.Title, r.Detail, r.Note}, func(p string) bool { return p == "" })
				fmt.Fprintf(c.out, "  %s  [%s]\n", strings.Join(parts, " · "), r.ID)
				for _, bar := range r.Bars {
					fmt.Fprintf(c.out, "    %s %.0f%% · %s\n", bar.Label, bar.Percent, bar.Text)
				}
				if len(r.Buttons) > 0 {
					fmt.Fprintf(c.out, "    Buttons: %s\n", buttonList(r.Buttons))
				}
			}
			if s.More != nil {
				fmt.Fprintf(c.out, "  %s (%s)\n", s.More.Label, s.More.Route)
			}
		}
	}
}

func (c *cli) openIn(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("open-in", flag.ContinueOnError)
	var req wire.OpenInRequest
	fs.StringVar(&req.Session, "session", "", "the folder of a session")
	fs.StringVar(&req.Artifact, "artifact", "", "the draft folder of an artifact")
	fs.BoolVar(&req.Logs, "logs", false, "the log folder")
	fs.StringVar(&req.File, "file", "", "a path in the folder")
	words, err := parseMixed(fs, args, openInUsage)
	if err != nil {
		return err
	}
	if len(words) == 2 {
		req.Key = strings.ToUpper(words[1])
	}
	if len(words) < 1 || len(words) > 2 || words[0] != "finder" && words[0] != "terminal" {
		return &exitError{2, errors.New(openInUsage)}
	}
	req.In = words[0]
	return c.daemonCall(ctx, http.MethodPost, "/v1/open-in", req, nil)
}
