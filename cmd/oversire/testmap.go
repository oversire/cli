package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/checks"
)

const testmapUsage = `Usage:
  oversire testmap show [--repo OWNER/NAME] [--json]   show the test map of a repo
  oversire testmap explain [--json] -- <command>       show the tests that the map selects for a command, with no run
  oversire testmap refresh [--repo OWNER/NAME]         read the build graphs of this checkout again
  oversire testmap history [--repo OWNER/NAME] [--limit N] [--json]   list the revisions of the map
  oversire testmap show --revision N [--repo OWNER/NAME] [--json]     show one old revision
  oversire testmap outline [--repo OWNER/NAME] [--json]               list the paths of this checkout, for a draft
  oversire testmap set --file F [--repo OWNER/NAME] [--base N] [--project P] [--json]   write the map as a new revision
  oversire testmap restore N [--repo OWNER/NAME] [--base N] [--project P] [--json]     write an old revision as a new revision
  oversire testmap propose --file F --mode draft|check [--repo OWNER/NAME] [--base N] [--engine E] [--project P] [--json]
  oversire testmap decide accept|reject [--file F] [--repo OWNER/NAME] [--base N] [--project P] [--json]
  A map file is JSON: {"state": "active", "suites": [...]}. "state" is only for set; the default is the state of the map.
  A proposal file holds "suites" and optional "notes". The file of decide holds the edited "suites" of the proposal.
  --base is the revision that you edit. The default is the revision now. A newer revision gives a conflict. A file name - reads stdin.
  Edit a map in the web UI: the settings of the project, section Tests.`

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
	case "history":
		return c.testmapHistory(ctx, args[1:])
	case "outline":
		return c.testmapOutline(ctx, args[1:])
	case "set":
		return c.testmapSet(ctx, args[1:])
	case "restore":
		return c.testmapRestore(ctx, args[1:])
	case "propose":
		return c.testmapPropose(ctx, args[1:])
	case "ask":
		return c.testmapAsk(ctx, args[1:])
	case "decide":
		return c.testmapDecide(ctx, args[1:])
	case "help", "--help", "-h":
		fmt.Fprintln(c.out, testmapUsage)
		return nil
	}
	return testmapUsageErr()
}

func (c *cli) testmapFlags(name string, args []string, setup ...func(fs *flag.FlagSet)) (repo *string, asJSON *bool, rest []string, err error) {
	fs := flag.NewFlagSet("testmap "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo, asJSON = fs.String("repo", "", ""), fs.Bool("json", false, "")
	for _, f := range setup {
		f(fs)
	}
	var pos []string
	if name == "explain" { // the flags end at the first argument: the test command can hold flags
		err = fs.Parse(args)
		pos = fs.Args()
	} else {
		pos, err = workerParse(fs, args)
	}
	if err != nil {
		return nil, nil, nil, testmapUsageErr()
	}
	return repo, asJSON, pos, nil
}

func (c *cli) testmapShow(ctx context.Context, args []string) error {
	var rev *int
	flagRepo, asJSON, rest, err := c.testmapFlags("show", args, func(fs *flag.FlagSet) { rev = fs.Int("revision", 0, "") })
	if err != nil || len(rest) > 0 || *rev < 0 {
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
	if *rev > 0 {
		return c.testmapRevision(ctx, d, repo, *rev, *asJSON)
	}
	var page checks.TestMapsPage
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
	return c.printTestMap(v)
}

// printTestMap prints a map with its suites.
func (c *cli) printTestMap(v checks.TestMapView) error {
	fmt.Fprintf(c.out, "%s  rev %d  %s\n", v.Repo, v.Revision, v.State)
	if v.Pending != nil {
		fmt.Fprintf(c.out, "An AI draft waits for approval (%d suites).\n", len(v.Pending.Suites))
	}
	if err := c.printSuites(v.Suites, v.Graphs); err != nil {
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

// printSuites prints each suite with its unit count and its rules.
func (c *cli) printSuites(suites []checks.TestMapSuite, graphs []checks.TestGraph) error {
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, s := range suites {
		units := len(s.Units)
		for _, g := range graphs {
			if g.Suite == s.ID {
				units += len(g.Units)
			}
		}
		fmt.Fprintf(tw, "\nsuite %s\t%d units\t%d rules\n", s.ID, units, len(s.Rules))
		for _, r := range s.Rules {
			target := string(r.Target)
			if r.Target == checks.TargetUnits {
				target = strings.Join(r.Units, ", ")
			}
			fmt.Fprintf(tw, "  %s\t-> %s\t%s\n", r.Glob, target, r.Source)
		}
	}
	return tw.Flush()
}

func (c *cli) testmapExplain(ctx context.Context, args []string) error {
	_, asJSON, rest, err := c.testmapFlags("explain", args)
	if err != nil || len(rest) == 0 {
		return testmapUsageErr()
	}
	if err := c.refuseFolder(); err != nil {
		return err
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
	var sel checks.VerifySelection
	if err := d.call(ctx, http.MethodPost, "/v1/test-maps/explain", checks.TestMapExplain{Dir: wd, Argv: rest}, &sel); err != nil {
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
	var v checks.TestMapView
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

// testmapView gives the map of repo, or a zero map when repo has none.
func (c *cli) testmapView(ctx context.Context, d daemonClient, repo string) (checks.TestMapView, error) {
	var page checks.TestMapsPage
	if err := d.call(ctx, http.MethodGet, "/v1/test-maps?"+url.Values{"repo": {repo}}.Encode(), nil, &page); err != nil || len(page.Maps) == 0 {
		return checks.TestMapView{}, err
	}
	return page.Maps[0], nil
}

// testmapBase gives the revision that a write edits: --base, else the revision now.
func (c *cli) testmapBase(ctx context.Context, d daemonClient, repo string, base int) (checks.TestMapView, error) {
	v, err := c.testmapView(ctx, d, repo)
	if err != nil {
		return v, err
	}
	if base >= 0 {
		v.Revision = base
	}
	return v, nil
}

// testmapFile reads a JSON file (or - for stdin) into out.
func (c *cli) testmapFile(path string, out any) error {
	body, err := c.readBody(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(body), out); err != nil {
		return &exitError{2, fmt.Errorf("The file is not valid JSON: %v", err)}
	}
	return nil
}

func (c *cli) testmapRevision(ctx context.Context, d daemonClient, repo string, rev int, asJSON bool) error {
	var r checks.TestMapRevision
	q := url.Values{"repo": {repo}, "rev": {strconv.Itoa(rev)}}
	if err := d.call(ctx, http.MethodGet, "/v1/test-maps/revision?"+q.Encode(), nil, &r); err != nil {
		return err
	}
	if asJSON {
		return c.ciJSON(r)
	}
	fmt.Fprintf(c.out, "%s  rev %d  %s  %s  %s\n", r.Repo, r.Revision, r.Action, r.Actor, r.At.Local().Format("Jan 2 15:04"))
	if r.Summary != "" {
		fmt.Fprintln(c.out, r.Summary)
	}
	return c.printSuites(r.Map.Suites, nil)
}

func (c *cli) testmapHistory(ctx context.Context, args []string) error {
	var limit *int
	flagRepo, asJSON, rest, err := c.testmapFlags("history", args, func(fs *flag.FlagSet) { limit = fs.Int("limit", 0, "") })
	if err != nil || len(rest) > 0 || *limit < 0 {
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
	q := url.Values{"repo": {repo}}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	var h checks.TestMapHistory
	if err := d.call(ctx, http.MethodGet, "/v1/test-maps/history?"+q.Encode(), nil, &h); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(h)
	}
	if len(h.Revisions) == 0 {
		fmt.Fprintf(c.out, "%s has no revisions.\n", repo)
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "REV\tAT\tACTION\tACTOR\tSUMMARY")
	for _, r := range h.Revisions {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", r.Revision, r.At.Local().Format("Jan 2 15:04"), r.Action, r.Actor, r.Summary)
	}
	return tw.Flush()
}

func (c *cli) testmapOutline(ctx context.Context, args []string) error {
	flagRepo, asJSON, rest, err := c.testmapFlags("outline", args)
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
	var o checks.TestMapOutline
	if err := d.call(ctx, http.MethodGet, "/v1/test-maps/outline?"+url.Values{"repo": {repo}}.Encode(), nil, &o); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(o)
	}
	fmt.Fprintf(c.out, "%s  %d paths in %d folders", o.Repo, len(o.Paths), len(o.Dirs))
	if o.Truncated {
		fmt.Fprint(c.out, " (the list is cut)")
	}
	fmt.Fprintln(c.out)
	for _, g := range []struct {
		name  string
		lines []string
	}{{"Manifests", o.Manifests}, {"CI commands", o.CICommands}} {
		if len(g.lines) > 0 {
			fmt.Fprintf(c.out, "%s:\n  %s\n", g.name, strings.Join(g.lines, "\n  "))
		}
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, dir := range o.Dirs {
		fmt.Fprintf(tw, "  %s\t%d files\n", dir.Dir, dir.Files)
	}
	return tw.Flush()
}

// testmapWrite is the shared flags and setup of the commands that change a map.
type testmapWrite struct {
	project            *string
	asJSON             *bool
	base               *int
	file, mode, engine *string
	d                  daemonClient
	view               checks.TestMapView
	pos                []string
	reponame           string
}

func (c *cli) testmapWriteSetup(ctx context.Context, name string, args []string, setup func(fs *flag.FlagSet, w *testmapWrite)) (*testmapWrite, error) {
	w := &testmapWrite{}
	flagRepo, asJSON, pos, err := c.testmapFlags(name, args, func(fs *flag.FlagSet) {
		w.project, w.base, w.file = fs.String("project", "", ""), fs.Int("base", -1, ""), fs.String("file", "", "")
		if setup != nil {
			setup(fs, w)
		}
	})
	if err != nil {
		return nil, err
	}
	w.asJSON, w.pos = asJSON, pos
	if w.reponame, err = c.ciRepo(ctx, *flagRepo); err != nil {
		return nil, err
	}
	if w.d, err = c.daemonClient(); err != nil {
		return nil, err
	}
	return w, nil
}

// loadBase reads the map now and applies --base.
func (c *cli) loadBase(ctx context.Context, w *testmapWrite) error {
	var err error
	w.view, err = c.testmapBase(ctx, w.d, w.reponame, *w.base)
	return err
}

// send posts or puts body and prints the new map.
func (c *cli) testmapSend(ctx context.Context, w *testmapWrite, method, path string, q url.Values, body any) error {
	var m checks.TestMap
	q.Set("repo", w.reponame)
	if err := w.d.call(ctx, method, path+"?"+q.Encode(), body, &m); err != nil {
		return err
	}
	if *w.asJSON {
		return c.ciJSON(m)
	}
	fmt.Fprintf(c.out, "%s: revision %d, %s, %d suites.", m.Repo, m.Revision, m.State, len(m.Suites))
	if m.Pending != nil {
		fmt.Fprintf(c.out, " A proposal (%s) waits.", m.Pending.Mode)
	}
	fmt.Fprintln(c.out)
	return nil
}

// mapFile is the JSON file of set, propose and decide.
type mapFile struct {
	State  checks.TestMapState   `json:"state"`
	Suites []checks.TestMapSuite `json:"suites"`
	Notes  []string              `json:"notes"`
}

func (c *cli) testmapSet(ctx context.Context, args []string) error {
	w, err := c.testmapWriteSetup(ctx, "set", args, nil)
	if err != nil {
		return err
	}
	if len(w.pos) > 0 || *w.file == "" || *w.base < -1 {
		return testmapUsageErr()
	}
	var f mapFile
	if err := c.testmapFile(*w.file, &f); err != nil {
		return err
	}
	if err := c.loadBase(ctx, w); err != nil {
		return err
	}
	if f.State == "" {
		if f.State = w.view.State; f.State == "" {
			f.State = checks.TestMapActive
		}
	}
	return c.testmapSend(ctx, w, http.MethodPut, "/v1/test-maps", url.Values{}, checks.TestMapPut{Base: w.view.Revision, State: f.State, Suites: f.Suites, Project: *w.project})
}

func (c *cli) testmapRestore(ctx context.Context, args []string) error {
	w, err := c.testmapWriteSetup(ctx, "restore", args, nil)
	if err != nil {
		return err
	}
	if len(w.pos) != 1 || *w.base < -1 {
		return testmapUsageErr()
	}
	rev, err := strconv.Atoi(w.pos[0])
	if err != nil || rev < 1 {
		return testmapUsageErr()
	}
	if err := c.loadBase(ctx, w); err != nil {
		return err
	}
	return c.testmapSend(ctx, w, http.MethodPost, "/v1/test-maps/restore", url.Values{}, checks.TestMapRestore{Revision: rev, Base: w.view.Revision, Project: *w.project})
}

func (c *cli) testmapPropose(ctx context.Context, args []string) error {
	w, err := c.testmapWriteSetup(ctx, "propose", args, func(fs *flag.FlagSet, w *testmapWrite) {
		w.mode, w.engine = fs.String("mode", "", ""), fs.String("engine", "", "")
	})
	if err != nil {
		return err
	}
	if len(w.pos) > 0 || *w.file == "" || *w.base < -1 || *w.mode != "draft" && *w.mode != "check" {
		return testmapUsageErr()
	}
	var f mapFile
	if err := c.testmapFile(*w.file, &f); err != nil {
		return err
	}
	if err := c.loadBase(ctx, w); err != nil {
		return err
	}
	p := checks.TestMapProposal{Mode: *w.mode, Base: w.view.Revision, Suites: f.Suites, Notes: f.Notes, Engine: *w.engine}
	q := url.Values{}
	if *w.project != "" {
		q.Set("project", *w.project)
	}
	return c.testmapSend(ctx, w, http.MethodPost, "/v1/test-maps/proposal", q, p)
}

func (c *cli) testmapAsk(ctx context.Context, args []string) error {
	var mode *string
	repo, asJSON, rest, err := c.testmapFlags("ask", args, func(fs *flag.FlagSet) { mode = fs.String("mode", "draft", "") })
	if err != nil || len(rest) > 1 || *mode != "draft" && *mode != "check" {
		return testmapUsageErr()
	}
	if len(rest) == 1 {
		repo = &rest[0]
	}
	w := &testmapWrite{asJSON: asJSON}
	if w.reponame, err = c.ciRepo(ctx, *repo); err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	w.d = d.slow() // the AI engine answers after more than the usual limit
	return c.testmapSend(ctx, w, http.MethodPost, "/v1/test-maps/ask", url.Values{"mode": {*mode}}, nil)
}

func (c *cli) testmapDecide(ctx context.Context, args []string) error {
	w, err := c.testmapWriteSetup(ctx, "decide", args, nil)
	if err != nil {
		return err
	}
	if len(w.pos) != 1 || *w.base < -1 || w.pos[0] != "accept" && w.pos[0] != "reject" {
		return testmapUsageErr()
	}
	body := checks.TestMapDecide{Approve: w.pos[0] == "accept", Project: *w.project}
	if *w.file != "" {
		var f mapFile
		if err := c.testmapFile(*w.file, &f); err != nil {
			return err
		}
		body.Suites = f.Suites
	}
	if err := c.loadBase(ctx, w); err != nil {
		return err
	}
	body.Base = w.view.Revision
	return c.testmapSend(ctx, w, http.MethodPost, "/v1/test-maps/decide", url.Values{}, body)
}

// testmapHelp is the part of the main usage text for testmap.
const testmapHelp = `  oversire testmap show [--repo OWNER/NAME] [--json]   show the test map of a repo
  oversire testmap explain [--json] -- CMD             show the tests that the map selects for a command
  oversire testmap refresh [--repo OWNER/NAME]         read the build graphs of this checkout again
  oversire testmap history [--limit N] [--json]        list the revisions of the map
  oversire testmap show --revision N [--json]          show one old revision of the map
  oversire testmap outline [--json]                    list the paths of this checkout, for an AI draft
  oversire testmap set --file F [--base N] [--project P]  write the map from a JSON file as a new revision
  oversire testmap restore N [--base N] [--project P]  write an old revision as a new revision
  oversire testmap propose --file F --mode draft|check [--base N] [--engine E]  put a change of the map up for approval
  oversire testmap decide accept|reject [--file F] [--base N]  accept or reject the proposal (--file: the edited suites)
  oversire testmap ask [OWNER/NAME] [--mode draft|check]  ask the AI engine for a proposal
`
