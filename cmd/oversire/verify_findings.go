package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/finding"
)

const findingsUsage = `usage:
  oversire verify findings [--state S]... [--repo R]... [--org O]... [--limit N] [--json]
  oversire verify findings show ID [--prompt] [--json]
  oversire verify findings ignore ID --reason TEXT [--days N | --always] [--json]
  oversire verify findings state ID new|open|inProgress [--item KEY] [--session ID] [--json]
  oversire verify findings run [--json]
  oversire verify findings rank [--json]
  oversire verify findings fix ID [--mode item|session] [--project P] [--json]
A finding is a pattern of CI waste that the home daemon found in 30 days of history. The daemon runs the detectors each hour.
rank asks the AI engine to rank the findings again and to write the What changed note. The daemon does it each Monday.
fix makes a tracker item for the finding. The mode session (default) also starts the Fix runbook. A human runs it, not an agent.
The list has the What changed note of the weekly AI job above it.
show prints the rank, the reason and the fix steps of the weekly AI job, and the links of the fix. --prompt prints only the
text of "Copy prompt".
The state inProgress needs --item or --session, or a link that the finding has.
--by agent marks a change as one of an agent. The default is agent in an agent session (CLAUDE_CODE_SESSION_ID, CODEX_THREAD_ID or OPENCODE_SESSION_ID), else human.`

func findingsUsageErr() error { return &exitError{2, errors.New(findingsUsage)} }

// verifyFindings holds the commands of `oversire verify findings`.
func (c *cli) verifyFindings(ctx context.Context, rest []string) error {
	if len(rest) > 0 {
		switch rest[0] {
		case "show":
			return c.findingShow(ctx, rest[1:])
		case "ignore":
			return c.findingIgnore(ctx, rest[1:])
		case "state":
			return c.findingState(ctx, rest[1:])
		case "run":
			return c.findingRun(ctx, rest[1:])
		case "rank":
			return c.findingRank(ctx, rest[1:])
		case "fix":
			return c.findingFix(ctx, rest[1:])
		}
	}
	return c.findingList(ctx, rest)
}

func (c *cli) findingFlags(name string, args []string, setup func(fs *flag.FlagSet)) (*flag.FlagSet, *bool, *string, []string, error) {
	fs := flag.NewFlagSet("verify findings "+name, flag.ContinueOnError)
	fs.SetOutput(new(strings.Builder))
	asJSON := fs.Bool("json", false, "print JSON")
	by := fs.String("by", c.defaultBy(), "human or agent")
	if setup != nil {
		setup(fs)
	}
	pos, err := workerParse(fs, args)
	return fs, asJSON, by, pos, err
}

func (c *cli) defaultBy() string {
	if c.agentSession().id != "" {
		return string(checks.ByAgent)
	}
	return string(checks.ByHuman)
}

func (c *cli) findingList(ctx context.Context, args []string) error {
	var states, repos, orgs stringList
	var limit *int
	_, asJSON, _, pos, err := c.findingFlags("", args, func(fs *flag.FlagSet) {
		fs.Var(&states, "state", "new, open, inProgress, fixed or ignored")
		fs.Var(&repos, "repo", "owner/name")
		fs.Var(&orgs, "org", "owner")
		limit = fs.Int("limit", 0, "the most findings")
	})
	if err != nil || len(pos) > 0 {
		return findingsUsageErr()
	}
	q := url.Values{"state": states, "repo": repos, "org": orgs}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page checks.VerifyFindingsPage
	if err := d.call(ctx, http.MethodGet, "/v1/verify/findings?"+q.Encode(), nil, &page); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(page)
	}
	if err := c.printNote(ctx, d); err != nil {
		return err
	}
	if len(page.Findings) == 0 {
		fmt.Fprintln(c.out, "No findings.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSEVERITY\tSTATE\tMIN/30D\tREPO\tTITLE")
	for _, f := range page.Findings {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%.0f\t%s\t%s\n", f.ID, f.Severity, f.State, f.Minutes30d, f.Repo, f.Title)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if page.Next != "" {
		fmt.Fprintf(c.out, "More findings follow. Use --limit.\n")
	}
	return nil
}

// printNote prints the What changed note. A home with no note gives 404, and the list stands alone.
func (c *cli) printNote(ctx context.Context, d daemonClient) error {
	var n checks.VerifyNote
	err := d.call(ctx, http.MethodGet, "/v1/verify/note", nil, &n)
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "What changed (%s):\n%s\n\n", n.At.Format(time.DateOnly), strings.TrimSpace(n.Text))
	return nil
}

func (c *cli) findingID(args []string, setup func(fs *flag.FlagSet)) (id string, asJSON *bool, by *string, err error) {
	_, asJSON, by, pos, err := c.findingFlags("id", args, setup)
	if err != nil || len(pos) != 1 {
		return "", nil, nil, findingsUsageErr()
	}
	return pos[0], asJSON, by, nil
}

func (c *cli) findingShow(ctx context.Context, args []string) error {
	var prompt *bool
	id, asJSON, _, err := c.findingID(args, func(fs *flag.FlagSet) { prompt = fs.Bool("prompt", false, "print the text of Copy prompt") })
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var f checks.VerifyFinding
	if err := d.call(ctx, http.MethodGet, "/v1/verify/findings/"+url.PathEscape(id), nil, &f); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(f)
	}
	if *prompt {
		fmt.Fprintln(c.out, f.Prompt)
		return nil
	}
	c.printFinding(f)
	return nil
}

func (c *cli) printFinding(f checks.VerifyFinding) {
	fmt.Fprintf(c.out, "%s  %s  %s\n%s\n", f.ID, f.Severity, f.State, f.Title)
	fmt.Fprintf(c.out, "Repo: %s\nDetector: %s\nRule: %s\n", f.Repo, f.Detector, f.Rule)
	fmt.Fprintf(c.out, "Waste: %.0f min in 30 days (%d runs)\n", f.Minutes30d, f.Evidence.Count)
	if f.Evidence.Note != "" {
		fmt.Fprintln(c.out, f.Evidence.Note)
	}
	for _, r := range f.Evidence.Runs {
		fmt.Fprintf(c.out, "  %.1f min  %s\n", r.Minutes, r.URL)
	}
	if f.Reason != "" {
		fmt.Fprintf(c.out, "Reason: %s\n", f.Reason)
	}
	if f.Until != nil {
		fmt.Fprintf(c.out, "Ignored until: %s\n", f.Until.Format(time.RFC3339))
	}
	if f.AIAt != nil {
		fmt.Fprintf(c.out, "AI: rank %d, %s", f.Rank, f.AIAt.Format(time.RFC3339))
		if f.AIModel != "" {
			fmt.Fprintf(c.out, ", %s", f.AIModel)
		}
		fmt.Fprintln(c.out)
		if f.Why != "" {
			fmt.Fprintf(c.out, "Why: %s\n", f.Why)
		}
		if f.Fix != "" {
			fmt.Fprintf(c.out, "Fix: %s", f.Fix)
			if f.FixShape != "" {
				fmt.Fprintf(c.out, " (%s)", f.FixShape)
			}
			fmt.Fprintln(c.out)
		}
		for i, st := range f.Steps {
			fmt.Fprintf(c.out, "  %d. %s\n", i+1, st)
		}
		if f.Diff != "" {
			fmt.Fprintf(c.out, "Proposed change (proposed, not checked):\n%s", f.Diff)
			if !strings.HasSuffix(f.Diff, "\n") {
				fmt.Fprintln(c.out)
			}
		}
	}
	for _, l := range [][2]string{{"Item", f.Item}, {"Run", f.Run}, {"Session", f.Session}, {"PR", f.PR}} {
		if l[1] != "" {
			fmt.Fprintf(c.out, "%s: %s\n", l[0], l[1])
		}
	}
}

func (c *cli) setFindingState(ctx context.Context, id, by string, patch checks.VerifyFindingPatch, asJSON bool) error {
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var f checks.VerifyFinding
	if err := d.call(ctx, http.MethodPost, "/v1/verify/findings/"+url.PathEscape(id)+"/state?by="+url.QueryEscape(by), patch, &f); err != nil {
		return err
	}
	if asJSON {
		return c.ciJSON(f)
	}
	fmt.Fprintf(c.out, "%s is now %s.\n", f.ID, f.State)
	return nil
}

func (c *cli) findingIgnore(ctx context.Context, args []string) error {
	var reason *string
	var days *int
	var always *bool
	id, asJSON, by, err := c.findingID(args, func(fs *flag.FlagSet) {
		reason = fs.String("reason", "", "why the finding stays")
		days = fs.Int("days", 0, "ignore for this number of days")
		always = fs.Bool("always", false, "ignore with no end")
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(*reason) == "" || *always == (*days > 0) {
		return &exitError{2, errors.New("Give --reason and one of --days N or --always.")}
	}
	patch := checks.VerifyFindingPatch{State: checks.FindingIgnored, Reason: *reason}
	if !*always {
		until := time.Now().Add(time.Duration(*days) * 24 * time.Hour).UTC()
		patch.Until = &until
	}
	return c.setFindingState(ctx, id, *by, patch, *asJSON)
}

func (c *cli) findingState(ctx context.Context, args []string) error {
	var item, session *string
	_, asJSON, by, pos, err := c.findingFlags("state", args, func(fs *flag.FlagSet) {
		item = fs.String("item", "", "the tracker item that fixes the finding")
		session = fs.String("session", "", "the agent session that fixes the finding")
	})
	if err != nil || len(pos) != 2 {
		return findingsUsageErr()
	}
	patch := checks.VerifyFindingPatch{State: checks.VerifyFindingState(pos[1]), Item: *item, Session: *session}
	return c.setFindingState(ctx, pos[0], *by, patch, *asJSON)
}

func (c *cli) findingRun(ctx context.Context, args []string) error {
	_, asJSON, _, pos, err := c.findingFlags("run", args, nil)
	if err != nil || len(pos) > 0 {
		return findingsUsageErr()
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var rep finding.Report
	if err := d.call(ctx, http.MethodPost, "/v1/verify/findings/run", struct{}{}, &rep); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(rep)
	}
	if rep.Skipped != "" {
		fmt.Fprintln(c.out, rep.Skipped)
		return nil
	}
	fmt.Fprintf(c.out, "%d detectors found %d candidates: %d opened, %d opened again, %d fixed.\n", rep.Detectors, rep.Candidates, rep.Opened, rep.Changed, rep.Fixed)
	return nil
}

func (c *cli) findingRank(ctx context.Context, args []string) error {
	f := c.newAppFlags("verify findings rank")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 0 {
		return findingsUsageErr()
	}
	return c.runAction(ctx, f, "finding.rank", map[string]any{}, nil)
}

// findingFix makes an item for a finding, and with --mode session starts the Fix runbook. The app refuses an agent.
func (c *cli) findingFix(ctx context.Context, args []string) error {
	f := c.newAppFlags("verify findings fix")
	mode := f.fs.String("mode", "session", "item or session")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 || *mode != "item" && *mode != "session" {
		return findingsUsageErr()
	}
	in := map[string]any{"id": pos[0], "mode": *mode}
	if *f.project != "" {
		in["project"] = *f.project
	}
	return c.runAction(ctx, f, "finding.fix", in, nil)
}
