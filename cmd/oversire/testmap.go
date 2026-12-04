package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/wire"
)

const testmapUsage = `Usage:
  oversire testmap show [--repo OWNER/NAME] [--json]   show the test map of a repo
  oversire testmap explain [--json] -- <command>       show the tests that the map selects for a command, with no run
  oversire testmap refresh [--repo OWNER/NAME]         read the build graphs of this checkout again
  Edit a map in the app: Settings › Projects › <project> › Tests.`

func testmapUsageErr() error { return &exitError{2, errors.New(testmapUsage)} }

func (c *cli) testmap(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return testmapUsageErr()
	}
	switch args[0] {
	case "show":
		return c.testmapShow(ctx, args[1:])
	case "explain":
		return c.testmapExplain(ctx, args[1:])
	case "refresh":
		return c.testmapRefresh(ctx, args[1:])
	case "help", "--help", "-h":
		fmt.Fprintln(c.out, testmapUsage)
		return nil
	}
	return testmapUsageErr()
}

func (c *cli) testmapFlags(name string, args []string) (repo *string, asJSON *bool, rest []string, err error) {
	fs := flag.NewFlagSet("testmap "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo, asJSON = fs.String("repo", "", ""), fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return nil, nil, nil, testmapUsageErr()
	}
	return repo, asJSON, fs.Args(), nil
}

func (c *cli) testmapShow(ctx context.Context, args []string) error {
	flagRepo, asJSON, rest, err := c.testmapFlags("show", args)
	if err != nil || len(rest) > 0 {
		return testmapUsageErr()
	}
	repo, err := c.ciRepo(ctx, *flagRepo)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page wire.TestMapsPage
	if err := d.call(ctx, http.MethodGet, "/v1/test-maps?"+url.Values{"repo": {repo}}.Encode(), nil, &page); err != nil {
		return err
	}
	if len(page.Maps) == 0 {
		if *asJSON {
			return c.ciJSON(nil)
		}
		fmt.Fprintf(c.out, "%s has no test map. The first Verify run in a checkout makes one.\n", repo)
		return nil
	}
	v := page.Maps[0]
	if *asJSON {
		return c.ciJSON(v)
	}
	fmt.Fprintf(c.out, "%s  rev %d  %s\n", v.Repo, v.Revision, v.State)
	if v.Pending != nil {
		fmt.Fprintf(c.out, "An AI draft waits for approval (%d suites).\n", len(v.Pending.Suites))
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, s := range v.Suites {
		units := len(s.Units)
		for _, g := range v.Graphs {
			if g.Suite == s.ID {
				units += len(g.Units)
			}
		}
		fmt.Fprintf(tw, "\nsuite %s\t%d units\t%d rules\n", s.ID, units, len(s.Rules))
		for _, r := range s.Rules {
			target := string(r.Target)
			if r.Target == wire.TargetUnits {
				target = strings.Join(r.Units, ", ")
			}
			fmt.Fprintf(tw, "  %s\t-> %s\t%s\n", r.Glob, target, r.Source)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if u := v.Unmapped; u != nil && u.Files > 0 {
		var dirs []string
		for _, d := range u.Dirs {
			dirs = append(dirs, d.Dir)
		}
		fmt.Fprintf(c.out, "\nUnmapped: %d files in %s. A change there runs all tests.\n", u.Files, strings.Join(dirs, ", "))
	}
	if n := len(v.Suspects); n > 0 {
		fmt.Fprintf(c.out, "%d map errors in 35 days.\n", n)
	}
	return nil
}

func (c *cli) testmapExplain(ctx context.Context, args []string) error {
	_, asJSON, rest, err := c.testmapFlags("explain", args)
	if err != nil || len(rest) == 0 {
		return testmapUsageErr()
	}
	wd, err := c.workdir()
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	d.http = &http.Client{Timeout: 5 * time.Minute}
	var sel wire.VerifySelection
	if err := d.call(ctx, http.MethodPost, "/v1/test-maps/explain", wire.TestMapExplain{Dir: wd, Argv: rest}, &sel); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(sel)
	}
	fmt.Fprintf(c.out, "Mode: %s", sel.Mode)
	if sel.Suite != "" {
		fmt.Fprintf(c.out, "  suite %s  rev %d", sel.Suite, sel.Revision)
	}
	fmt.Fprintln(c.out)
	if sel.Reason != "" {
		fmt.Fprintln(c.out, sel.Reason)
	}
	if len(sel.Argv) > 0 {
		fmt.Fprintf(c.out, "Command: %s\n", strings.Join(sel.Argv, " "))
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, u := range sel.Units {
		pass := ""
		if u.PassAt != nil {
			pass = "passed on " + u.PassMachine + " at " + u.PassAt.Local().Format("Jan 2 15:04")
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", u.Name, u.State, pass)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if sel.Unmapped > 0 {
		fmt.Fprintf(c.out, "%d unmapped files are in each unit key.\n", sel.Unmapped)
	}
	return nil
}

func (c *cli) testmapRefresh(ctx context.Context, args []string) error {
	flagRepo, _, rest, err := c.testmapFlags("refresh", args)
	if err != nil || len(rest) > 0 {
		return testmapUsageErr()
	}
	repo, err := c.ciRepo(ctx, *flagRepo)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	d.http = &http.Client{Timeout: 5 * time.Minute} // a graph build can take minutes
	var v wire.TestMapView
	if err := d.call(ctx, http.MethodPost, "/v1/test-maps/refresh?"+url.Values{"repo": {repo}}.Encode(), struct{}{}, &v); err != nil {
		return err
	}
	units := 0
	for _, g := range v.Graphs {
		units += len(g.Units)
	}
	fmt.Fprintf(c.out, "%s: %d graphs, %d units", repo, len(v.Graphs), units)
	if v.Unmapped != nil {
		fmt.Fprintf(c.out, ", %d unmapped files", v.Unmapped.Files)
	}
	fmt.Fprintln(c.out, ".")
	return nil
}

// testmapHelp is the part of the main usage text for testmap.
const testmapHelp = `  oversire testmap show [--repo OWNER/NAME] [--json]   show the test map of a repo
  oversire testmap explain [--json] -- CMD             show the tests that the map selects for a command
  oversire testmap refresh [--repo OWNER/NAME]         read the build graphs of this checkout again
`

func init() {
	addFamily(family{name: "testmap", order: 240, usage: testmapHelp, run: (*cli).testmap})
}
