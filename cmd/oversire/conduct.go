package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/wire"
)

// conductUsage is the usage text of `oversire conduct`.
const conductUsage = `usage:
  oversire conduct status [RUN] [--json]
  oversire conduct pause|resume|stop [RUN]
RUN is a run id, for example r-4a44bd. Without RUN: the open run of the session that runs the command, else the only open run.
Exit codes: 0 ok, 1 refused or failed, 2 usage, 3 no daemon.`

var errNoOpenRun = errors.New("No run is open.")

// conduct runs `oversire conduct <status|pause|resume|stop>`.
func (c *cli) conduct(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(conductUsage)}
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "status":
		return c.conductStatus(ctx, rest)
	case "pause", "resume", "stop":
		return c.conductSimple(ctx, verb, rest)
	}
	return &exitError{2, fmt.Errorf("unknown conduct command %q\n%s", verb, conductUsage)}
}

// openRuns reads the runs that go on.
func (c *cli) openRuns(ctx context.Context, d daemonClient) ([]wire.ConductRun, error) {
	var runs []wire.ConductRun
	err := d.call(ctx, http.MethodGet, "/v1/runs?open=1", nil, &runs)
	return runs, err
}

// pickRun gives the open run of the session, else the only open run. ok is false when there are 0 or many.
func pickRun(runs []wire.ConductRun, session string) (wire.ConductRun, bool) {
	if session != "" {
		if i := slices.IndexFunc(runs, func(r wire.ConductRun) bool { return r.Conductor.Session == session }); i >= 0 {
			return runs[i], true
		}
	}
	if len(runs) == 1 {
		return runs[0], true
	}
	return wire.ConductRun{}, false
}

// conductRun gives the run ref. An empty ref gives the open run of the session, else the only open run.
func (c *cli) conductRun(ctx context.Context, d daemonClient, ref string) (wire.ConductRun, error) {
	if ref != "" {
		var r wire.ConductRun
		err := d.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(ref), nil, &r)
		return r, err
	}
	runs, err := c.openRuns(ctx, d)
	if err != nil {
		return wire.ConductRun{}, err
	}
	if r, ok := pickRun(runs, c.agentSession().id); ok {
		return r, nil
	}
	if len(runs) == 0 {
		return wire.ConductRun{}, &exitError{2, errNoOpenRun}
	}
	ids := make([]string, len(runs))
	for i := range runs {
		ids[i] = runs[i].ID
	}
	return wire.ConductRun{}, &exitError{2, fmt.Errorf("Give the run: %s.", strings.Join(ids, ", "))}
}

// conductStatus runs `oversire conduct status [RUN] [--json]`. With no RUN and many open runs, it lists them.
func (c *cli) conductStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print the run as JSON")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) > 1 {
		err = errors.New("give at most one run")
	}
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		r, err := c.conductRun(ctx, d, pos[0])
		if err != nil {
			return conductErr(err)
		}
		return c.printConductRun(r, *asJSON)
	}
	runs, err := c.openRuns(ctx, d)
	if err != nil {
		return conductErr(err)
	}
	if r, ok := pickRun(runs, c.agentSession().id); ok {
		return c.printConductRun(r, *asJSON)
	}
	switch {
	case len(runs) == 0:
		return &exitError{2, errNoOpenRun}
	case *asJSON:
		return c.printJSON(runs)
	}
	fmt.Fprintf(c.out, "%d open runs.\n", len(runs))
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN\tSCOPE\tSTATE\tWORKERS\tUPDATED")
	for _, r := range runs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d of %d slots\t%s\n", r.ID, conductScopeLabel(r.Scope), r.State, busyTickets(r), r.Slots, c.clockTime(&r.Updated))
	}
	return tw.Flush()
}

// conductSimple runs `oversire conduct pause|resume|stop [RUN]`.
func (c *cli) conductSimple(ctx context.Context, verb string, args []string) error {
	if len(args) > 1 || len(args) == 1 && strings.HasPrefix(args[0], "-") {
		return &exitError{2, fmt.Errorf("usage: oversire conduct %s [RUN]", verb)}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	ref := ""
	if len(args) == 1 {
		ref = args[0]
	}
	picked, err := c.conductRun(ctx, d, ref)
	if err != nil {
		return conductErr(err)
	}
	// A fresh value: an answer without a reason must not keep the reason of the old run.
	var r wire.ConductRun
	if err := d.call(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(picked.ID)+"/"+verb, nil, &r); err != nil {
		return conductErr(err)
	}
	line := fmt.Sprintf("%s is %s.", r.ID, r.State)
	if r.Reason != "" {
		line += " " + r.Reason
	}
	fmt.Fprintln(c.out, line)
	return nil
}

// conductErr maps a failed call: exit 3 with no daemon or an old daemon, exit 2 for a bad request.
func conductErr(err error) error {
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return &exitError{3, errors.New("The daemon has no run routes. Update it: oversire update")}
	}
	return agentErr(err)
}

func (c *cli) printConductRun(r wire.ConductRun, asJSON bool) error {
	if asJSON {
		return c.printJSON(r)
	}
	fmt.Fprintf(c.out, "%s %s · %s\n", r.ID, conductScopeLabel(r.Scope), r.State)
	scope := fmt.Sprintf("%d tickets", len(r.Tickets))
	if r.Scope.Kind == wire.ConductEpic {
		parents := map[string]bool{}
		for _, t := range r.Tickets {
			parents[t.Parent] = true
		}
		scope = fmt.Sprintf("%d leaf tickets in %d parent", len(r.Tickets), len(parents))
		if len(parents) != 1 {
			scope += "s"
		}
	}
	fmt.Fprintf(c.out, "  scope    %s · %s\n", scope, strings.Join(r.Repos, ", "))
	fmt.Fprintf(c.out, "  branch   %s from main in each repo\n", r.Branch)
	workers := "subagents of the conductor"
	if r.Workers == wire.ConductSession {
		workers = "session workers (" + strings.Join(slices.DeleteFunc([]string{r.Agent, r.AgentAccount}, func(s string) bool { return s == "" }), ", ") + ")"
	}
	fmt.Fprintf(c.out, "  workers  %s · slots %d\n", workers, r.Slots)
	if r.Tokens != nil {
		fmt.Fprintf(c.out, "  tokens   %s in + out, %d%% conductor\n", tokens(r.Tokens.Input+r.Tokens.Output), conductorShare(r))
	}
	fmt.Fprintf(c.out, "  gates    1 localized · 2 %s · 3 full suites and selftest%s, then %s\n", conductMergeGate(r.Gates.Merge),
		conductExtra(r.Gates.Extra), conductFinish(r.Gates.Finish))
	if who := strings.Join(slices.DeleteFunc([]string{r.Conductor.Harness, r.Conductor.Model, r.Conductor.Session}, func(s string) bool { return s == "" }), " "); who != "" {
		fmt.Fprintf(c.out, "  conductor %s\n", who)
	}
	fmt.Fprintf(c.out, "  machine  %s · %s\n", r.Machine, r.Root)
	if r.Reason != "" {
		fmt.Fprintf(c.out, "  reason   %s\n", r.Reason)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TICKET\tSTATE\tKIND\tSESSION\tSTARTED\tUNTIL\tTOKENS\tTITLE")
	for _, t := range r.Tickets {
		session := t.Subagent
		if t.Kind == wire.ConductSession {
			session = t.Session
		}
		used := "-"
		if t.Tokens != nil {
			used = tokens(t.Tokens.Input + t.Tokens.Output)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.Key, t.State, t.Kind, dash(session), c.clockTime(t.Started), c.clockTime(t.Until), used, t.Title)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(r.Log) > 0 {
		fmt.Fprintln(c.out, "Log")
		for _, l := range r.Log[max(0, len(r.Log)-10):] {
			fmt.Fprintf(c.out, "  %s  %s\n", c.clockTime(&l.At), l.Text)
		}
	}
	return nil
}

// conductScopeLabel names the scope of a run: epic 4a44bd "Title", or parent OVERSIRE-1097 "Title".
func conductScopeLabel(s wire.ConductScope) string {
	kind, name := "parent", s.Key
	if s.Kind == wire.ConductEpic {
		kind, name = "epic", cmp.Or(s.ShortID, s.Epic)
	}
	return kind + " " + name + " " + fmt.Sprintf("%q", s.Title)
}

// conductMergeGate, conductExtra and conductFinish name the gates of a run.
func conductMergeGate(g wire.ConductMergeGate) string {
	switch g {
	case wire.MergeGateEach:
		return "after each merge"
	case wire.MergeGateOff:
		return "off"
	}
	return "after merges that touch merged files"
}

func conductExtra(extra []string) string {
	if len(extra) == 0 {
		return ""
	}
	return fmt.Sprintf(" (+%d extra checks)", len(extra))
}

func conductFinish(f wire.ConductFinishMode) string {
	if f == wire.FinishStop {
		return "stop for you"
	}
	return "merge to main"
}

// busyTickets counts the tickets that hold a slot.
func busyTickets(r wire.ConductRun) int {
	n := 0
	for _, t := range r.Tickets {
		if t.State.Slot() {
			n++
		}
	}
	return n
}

// conductorShare is the part of the input and output tokens of the run that the conductor used, in percent.
// The run is the conductor and its workers, so the rest is the part of the workers.
func conductorShare(r wire.ConductRun) int {
	var workers int64
	for _, t := range r.Tickets {
		if t.Tokens != nil {
			workers += t.Tokens.Input + t.Tokens.Output
		}
	}
	total := r.Tokens.Input + r.Tokens.Output
	if total <= workers {
		return 0
	}
	return int(100 * (total - workers) / total)
}

// clockTime gives a time as "01-02 15:04" in the zone of the printed clock times. A nil time is "-".
func (c *cli) clockTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	loc := c.zone
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format("01-02 15:04")
}

// conductHelp is the part of the main usage text for conduct.
const conductHelp = `  oversire conduct status [RUN] [--json]              show a run, or list the open runs
  oversire conduct pause|resume|stop [RUN]            hold the new starts of a run, go on, or end the run
`

func init() {
	addFamily(family{name: "conduct", order: 312, usage: conductHelp, run: (*cli).conduct})
}
