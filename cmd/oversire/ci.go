package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/gitremote"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage"
)

const ciUsage = `usage:
  oversire ci status [REF] [--repo R] [--fresh] [--json]
  oversire ci ls [--repo R | --all] [--branch B] [--sha S] [--pr N] [--workflow W] [--state S] [--limit N] [--json]
  oversire ci show RUN [--repo R] [--jobs] [--attempt N] [--fresh] [--json]
  oversire ci why RUN [--repo R] [--json]
  oversire ci explain RUN [--repo R] [--attempt N] [--job J] [--force | --cached] [--json]
  oversire ci logs RUN|JOB [--repo R] [--failed] [--lines N] [--fresh] [--json]
  oversire ci workflows [--repo R] [--fresh] [--json]
  oversire ci wait [REF] [--repo R] [--timeout 30m] [--until job|run|all] [--settle 60s] [--workflow W]... [--log-lines 40] [--json|--events]
  oversire ci wait [REF] [--repo R] --notify [--until job|run|all] [--timeout 30m] [--harness H] [--session S] [--json]
  oversire ci watches [--json]
  oversire ci rerun RUN|JOB-URL [--repo R] [--failed | --job JOB] [--wait] [--timeout 30m] [--json]
  oversire ci cancel RUN [--repo R] [--json]
  oversire ci dispatch WORKFLOW [--repo R] [--ref REF] [-f key=value]... [--wait] [--timeout 30m] [--json]
  oversire ci approve RUN [--repo R] [--env NAME]... [--comment TEXT] [--json]
  oversire ci ignore RUN [--repo R] [--off] [--json]
  oversire ci stats [--repo R] [--days 7|30] [--report] [--json]
  oversire ci digest [--json]
ignore hides a failed or stuck run from the status light. --off shows the run again. stats shows the CI use of all repos; --repo limits the tables to one repo.
REF is a SHA, a branch, #PR, a PR URL or a run URL. The default is HEAD. R is owner/name; the default is the origin of the git folder.
RUN is a run id or a run URL. The writes take --harness H and --session ID. The default ref of dispatch is the branch with an upstream, else the default branch.
Exit codes of wait: 0 success, 1 failed or cancelled, 2 usage, 3 no daemon or the daemon is not ready, 4 timeout, 5 no runs.
Exit codes of the writes: 0 ok (also when nothing changed), 1 refused or failed, 2 usage, 3 no daemon, no app or home offline; with --wait the codes of wait.
With --notify, wait ends at once with exit 0 and OverSire types the result into the agent session when the runs end.
If the runs have ended already, --notify works as a normal wait. It gives exit 2 for a session that cannot take text.
--until tells when wait ends: job (the default) at the first failed job, also while other jobs run; run at the first failed run; all when all runs and checks end. A cancelled job does not end the wait.
GitHub reruns the failed jobs of a run only after the run ends. After an early end, push a fix, or wait with --until run.`

// Exit codes of ci wait.
const (
	exitCIFailed     = 1
	exitCIUsage      = 2
	exitCINoSource   = 3
	exitCITimeout    = 4
	exitCINoRuns     = 5
	maxCIPoll        = 300 * time.Second
	ciWatchEvery     = 2 * time.Minute
	ciWatchCall      = 10 * time.Second
	ciHTTPTimeout    = 330 * time.Second
	defaultCILogs    = 40
	defaultCITimeout = 30 * time.Minute
)

// ciStaleGrace is how long wait accepts stale answers before it exits with 3.
var ciStaleGrace = 2 * time.Minute

// ciStalePoll is the poll time of wait while the answers are stale.
const ciStalePoll = 30 * time.Second

func ciUsageErr() error { return &exitError{exitCIUsage, errors.New(ciUsage)} }

// ci reads the CI state from the daemon and sends the CI writes to it.
func (c *cli) ci(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return ciUsageErr()
	}
	run, ok := map[string]func(context.Context, []string) error{
		"status": c.ciStatus, "ls": c.ciLs, "show": c.ciShow, "why": c.ciWhy, "explain": c.ciExplain, "logs": c.ciLogs,
		"workflows": c.ciWorkflows, "wait": c.ciWait, "watches": c.ciWatches, "rerun": c.ciRerun, "cancel": c.ciCancel,
		"dispatch": c.ciDispatch, "approve": c.ciApprove, "ignore": c.ciIgnore, "stats": c.ciStats, "digest": c.ciDigest,
	}[args[0]]
	if !ok {
		return ciUsageErr()
	}
	return run(ctx, args[1:])
}

// ciClient calls the CI routes of the daemon. Its HTTP client waits longer than a long poll.
type ciClient struct{ d daemonClient }

func newCIClient(d daemonClient) ciClient {
	d.http = &http.Client{Timeout: ciHTTPTimeout}
	return ciClient{d}
}

// get calls a CI route. A daemon that does not answer, or an app that is not open, gives exit 3.
func (cl ciClient) get(ctx context.Context, path string, q url.Values, out any) error {
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return cl.call(ctx, http.MethodGet, path, nil, out)
}

// post sends a JSON body to a CI route. Errors map as for get, and a 504 gives exit 4.
func (cl ciClient) post(ctx context.Context, path string, body, out any) error {
	err := cl.call(ctx, http.MethodPost, path, body, out)
	var de *daemonError
	if errors.As(err, &de) && de.Status == http.StatusGatewayTimeout {
		return &exitError{exitCITimeout, err}
	}
	return err
}

func (cl ciClient) call(ctx context.Context, method, path string, body, out any) error {
	err := cl.d.call(ctx, method, path, body, out)
	var de *daemonError
	switch {
	case errors.Is(err, sessionbook.ErrNoDaemon):
		return &exitError{exitCINoSource, err}
	case errors.As(err, &de) && de.Status == http.StatusServiceUnavailable:
		return &exitError{exitCINoSource, err}
	}
	return err
}

func (cl ciClient) Explain(ctx context.Context, id string, req checks.CIExplainRequest) (e checks.CIExplanation, err error) {
	err = cl.post(ctx, "/v1/ci/runs/"+url.PathEscape(id)+"/explain", req, &e)
	return e, err
}

// Saved gives the saved explanation of a run. It starts no AI job.
func (cl ciClient) Saved(ctx context.Context, id string, req checks.CIExplainRequest) (e checks.CIExplanation, err error) {
	q := url.Values{"repo": {req.Repo}}
	if req.Attempt > 0 {
		q.Set("attempt", strconv.Itoa(req.Attempt))
	}
	if req.Job != "" {
		q.Set("job", req.Job)
	}
	err = cl.get(ctx, "/v1/ci/runs/"+url.PathEscape(id)+"/explain", q, &e)
	return e, err
}

func repoQuery(repo string, fresh bool) url.Values {
	q := url.Values{"repo": {repo}}
	if fresh {
		q.Set("fresh", "1")
	}
	return q
}

func (cl ciClient) Status(ctx context.Context, repo, ref string, fresh bool) (r checks.CIRollup, err error) {
	q := repoQuery(repo, fresh)
	q.Set("ref", ref)
	err = cl.get(ctx, "/v1/ci/status", q, &r)
	return r, err
}

func (cl ciClient) Runs(ctx context.Context, q url.Values) (p checks.CIRunsPage, err error) {
	err = cl.get(ctx, "/v1/ci/runs", q, &p)
	return p, err
}

func (cl ciClient) Run(ctx context.Context, repo, id string, attempt int, fresh bool) (a checks.CIRunAnswer, err error) {
	q := repoQuery(repo, fresh)
	if attempt > 0 {
		q.Set("attempt", strconv.Itoa(attempt))
	}
	err = cl.get(ctx, "/v1/ci/runs/"+url.PathEscape(id), q, &a)
	return a, err
}

func (cl ciClient) Failures(ctx context.Context, repo, id string) (a checks.CIFailuresAnswer, err error) {
	err = cl.get(ctx, "/v1/ci/runs/"+url.PathEscape(id)+"/failures", repoQuery(repo, false), &a)
	return a, err
}

func (cl ciClient) Log(ctx context.Context, repo, job string, lines int, fresh bool) (v checks.CILogView, err error) {
	q := repoQuery(repo, fresh)
	if lines > 0 {
		q.Set("lines", strconv.Itoa(lines))
	}
	err = cl.get(ctx, "/v1/ci/jobs/"+url.PathEscape(job)+"/log", q, &v)
	return v, err
}

func (cl ciClient) Workflows(ctx context.Context, repo string, fresh bool) (w checks.CIWorkflows, err error) {
	err = cl.get(ctx, "/v1/ci/workflows", repoQuery(repo, fresh), &w)
	return w, err
}

// waitQuery holds the parameters of one long poll.
type waitQuery struct {
	Repo, Ref, Since string
	Timeout, Settle  time.Duration
	Until            checks.CIWaitUntil
	Started          time.Time
	Workflows        []string
}

func (cl ciClient) Wait(ctx context.Context, w waitQuery) (r checks.CIRollup, err error) {
	q := url.Values{"repo": {w.Repo}, "ref": {w.Ref},
		"timeout": {strconv.Itoa(int(w.Timeout / time.Second))}, "settle": {strconv.Itoa(int(w.Settle / time.Second))},
		"started": {strconv.FormatInt(w.Started.Unix(), 10)}, "until": {string(cmp.Or(w.Until, checks.CIUntilJob))}}
	if w.Since != "" {
		q.Set("since", w.Since)
	}
	for _, name := range w.Workflows {
		q.Add("workflow", name)
	}
	err = cl.get(ctx, "/v1/ci/wait", q, &r)
	return r, err
}

// AddWatch asks home to keep the CI data of a ref fresh.
func (cl ciClient) AddWatch(ctx context.Context, req checks.CIWatchRequest) (a checks.CIWatchAnswer, err error) {
	err = cl.post(ctx, "/v1/ci/watches", req, &a)
	return a, err
}

// Notify asks the local daemon to type the result into the agent session when the CI ends.
func (cl ciClient) Notify(ctx context.Context, req checks.CIWatchRequest) (a checks.CIWatchAnswer, err error) {
	err = cl.post(ctx, "/v1/ci/notify", req, &a)
	return a, err
}

// statsDays reads --days. The stats routes take 7 or 30.
func statsDays(days int) (string, error) {
	if days != 7 && days != 30 {
		return "", &exitError{exitCIUsage, errors.New("Give --days as 7 or 30.")}
	}
	return strconv.Itoa(days), nil
}

// ciStats prints the CI use of the repos of the home daemon.
func (c *cli) ciDigest(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ci digest", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	words, err := parseMixed(fs, args, ciUsage)
	if err != nil {
		return err
	}
	if len(words) != 0 {
		return ciUsageErr()
	}
	var d work.CIDigest
	if err := c.daemonCall(ctx, http.MethodGet, "/v1/ci/digest", nil, &d); err != nil {
		return err
	}
	switch {
	case *asJSON:
		return c.printJSON(d)
	case d.Day == "":
		fmt.Fprintln(c.out, "There is no digest.")
		return nil
	}
	fmt.Fprintf(c.out, "Digest of %s\n", d.Day)
	if d.Summary != "" {
		fmt.Fprintf(c.out, "%s\n\n", d.Summary)
	}
	for _, f := range d.Facts {
		fmt.Fprintln(c.out, f)
	}
	return nil
}

func (c *cli) ciStats(ctx context.Context, args []string) error {
	var days *int
	var report *bool
	_, repoFlag, asJSON, pos, err := c.ciFlags("stats", args, func(fs *flag.FlagSet) {
		days = fs.Int("days", 7, "7 or 30")
		report = fs.Bool("report", false, "print the Markdown report for an agent")
	})
	if err != nil || len(pos) > 0 {
		return ciUsageErr()
	}
	q := url.Values{}
	d, err := statsDays(*days)
	if err != nil {
		return err
	}
	q.Set("days", d)
	if *report {
		q.Set("report", "1")
	}
	repo := ""
	if *repoFlag != "" {
		if repo, err = c.ciRepo(ctx, *repoFlag); err != nil {
			return err
		}
		q.Set("org", strings.SplitN(repo, "/", 2)[0])
	}
	dc, err := c.daemonClient()
	if err != nil {
		return err
	}
	var s checks.CIStats
	if err := newCIClient(dc).get(ctx, "/v1/ci/stats", q, &s); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(s)
	}
	if *report {
		fmt.Fprint(c.out, s.Report)
		return nil
	}
	c.printCIStats(s, repo)
	return nil
}

func (c *cli) printCIStats(s checks.CIStats, repo string) {
	cur, prev := s.Current, s.Previous
	fmt.Fprintf(c.out, "CI in the last %d days: %d runs, %.0f min, %.0f%% passed, median %.1f min, p90 %.1f min, %d reruns, %d hung.\n",
		s.Days, cur.Runs, cur.Minutes, cur.PassRate*100, cur.MedianMinutes, cur.P90Minutes, cur.Reruns, cur.Hung)
	fmt.Fprintf(c.out, "Before that: %d runs, %.0f min, %.0f%% passed, %d reruns, %d hung.\n",
		prev.Runs, prev.Minutes, prev.PassRate*100, prev.Reruns, prev.Hung)
	if w := s.RunnerWait; w.P90Seconds > 0 {
		fmt.Fprintf(c.out, "Runner wait: median %.0f s, p90 %.0f s.\n", w.MedianSeconds, w.P90Seconds)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "\nREPO\tRUNS\tMIN\tPASS\tMEDIAN\tP90\tFINDINGS")
	for _, r := range s.Repos {
		if repo == "" || r.Repo == repo {
			fmt.Fprintf(tw, "%s\t%d\t%.0f\t%.0f%%\t%.1f\t%.1f\t%d\n", r.Repo, r.Runs, r.Minutes, r.PassRate*100, r.MedianMinutes, r.P90Minutes, r.Findings)
		}
	}
	fmt.Fprintln(tw, "\nWORKFLOW\tREPO\tRUNS\tMIN\tFAILED")
	for _, w := range s.Workflows {
		if repo == "" || w.Repo == repo {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%.0f\t%d\n", w.Workflow, w.Repo, w.Runs, w.Minutes, w.Failed)
		}
	}
	tw.Flush()
}

// gitDir reads the repo and the commit of a git folder. run is injected for tests.
type gitDir struct {
	dir string
	run func(ctx context.Context, dir string, args ...string) (string, error)
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

// Repo gives owner/name from the origin remote.
func (g gitDir) Repo(ctx context.Context) (string, error) {
	out, err := g.run(ctx, g.dir, "remote", "get-url", "origin")
	if repo, ok := gitremote.ParseRemote(out); err == nil && ok {
		return repo, nil
	}
	return "", errors.New("Cannot read the repo from the origin remote. Give it with --repo owner/name.")
}

// Head gives the SHA of HEAD.
func (g gitDir) Head(ctx context.Context) (string, error) {
	out, err := g.run(ctx, g.dir, "rev-parse", "HEAD")
	if err != nil || out == "" {
		return "", errors.New("Cannot read HEAD. Give the ref.")
	}
	return out, nil
}

func (c *cli) ciFlags(name string, args []string, setup func(fs *flag.FlagSet)) (*flag.FlagSet, *string, *bool, []string, error) {
	fs := flag.NewFlagSet("ci "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo := fs.String("repo", "", "owner/name")
	asJSON := fs.Bool("json", false, "print JSON")
	if setup != nil {
		setup(fs)
	}
	pos, err := workerParse(fs, args)
	return fs, repo, asJSON, pos, err
}

// ciRepo gives the repo of --repo, or of the git folder. A value account:path gives path.
func (c *cli) ciRepo(ctx context.Context, flagRepo string) (string, error) {
	if flagRepo != "" {
		if i := strings.Index(flagRepo, ":"); i >= 0 && !strings.Contains(flagRepo[:i], "/") {
			flagRepo = flagRepo[i+1:]
		}
		if !strings.Contains(flagRepo, "/") {
			return "", &exitError{exitCIUsage, errors.New("Give the repo as owner/name.")}
		}
		return flagRepo, nil
	}
	return c.gitDir().Repo(ctx)
}

func (c *cli) gitDir() gitDir {
	wd, _ := c.workdir()
	return gitDir{dir: wd, run: c.gitRun()}
}

// ciRef gives the ref argument, or the SHA of HEAD.
func (c *cli) ciRef(ctx context.Context, pos []string) (string, error) {
	switch len(pos) {
	case 0:
		return c.gitDir().Head(ctx)
	case 1:
		return pos[0], nil
	}
	return "", ciUsageErr()
}

var (
	runIDRe = regexp.MustCompile(`^[0-9]+$`)
	jobURL  = regexp.MustCompile(`/job/([0-9]+)`)
)

// ciRunID reads a run id or a run URL.
func ciRunID(s string) (string, error) {
	r, err := ci.ParseRef(s)
	if err != nil || r.Kind != ci.RefRun {
		return "", &exitError{exitCIUsage, errors.New("Give a run id or a run URL.")}
	}
	return r.Value, nil
}

func ciJobID(s string) (string, error) {
	if m := jobURL.FindStringSubmatch(s); m != nil {
		return m[1], nil
	}
	if runIDRe.MatchString(s) {
		return s, nil
	}
	return "", &exitError{exitCIUsage, errors.New("Give a job id or a job URL.")}
}

// ciSetup gives the client and the repo of a command.
func (c *cli) ciSetup(ctx context.Context, flagRepo string) (ciClient, string, error) {
	repo, err := c.ciRepo(ctx, flagRepo)
	if err != nil {
		return ciClient{}, "", err
	}
	d, err := c.daemonClient()
	if err != nil {
		return ciClient{}, "", err
	}
	return newCIClient(d), repo, nil
}

func (c *cli) ciJSON(v any) error {
	enc := json.NewEncoder(c.out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (c *cli) ciPrinter() ciPrinter {
	now := c.clock
	if now == nil {
		now = time.Now
	}
	return ciPrinter{w: c.out, now: now, loc: c.zone}
}

func (c *cli) ciStatus(ctx context.Context, args []string) error {
	var fresh *bool
	_, repoFlag, asJSON, pos, err := c.ciFlags("status", args, func(fs *flag.FlagSet) { fresh = fs.Bool("fresh", false, "fetch now") })
	if err != nil {
		return &exitError{exitCIUsage, err}
	}
	ref, err := c.ciRef(ctx, pos)
	if err != nil {
		return err
	}
	cl, repo, err := c.ciSetup(ctx, *repoFlag)
	if err != nil {
		return err
	}
	r, err := cl.Status(ctx, repo, ref, *fresh)
	if err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(r)
	}
	return c.ciPrinter().Rollup(r)
}

func (c *cli) ciLs(ctx context.Context, args []string) error {
	var branch, sha, workflow, state *string
	var pr, limit *int
	var all *bool
	_, repoFlag, asJSON, pos, err := c.ciFlags("ls", args, func(fs *flag.FlagSet) {
		all = fs.Bool("all", false, "list the runs of all tracked repos")
		branch, sha = fs.String("branch", "", "branch"), fs.String("sha", "", "commit SHA")
		workflow, state = fs.String("workflow", "", "workflow name"), fs.String("state", "", "pending, running, success, failure or cancelled")
		pr, limit = fs.Int("pr", 0, "PR number"), fs.Int("limit", 0, "the most runs")
	})
	if err != nil || len(pos) > 0 || *all && *repoFlag != "" {
		return ciUsageErr()
	}
	q := url.Values{}
	var cl ciClient
	if *all {
		d, err := c.daemonClient()
		if err != nil {
			return err
		}
		cl = newCIClient(d)
	} else {
		var repo string
		if cl, repo, err = c.ciSetup(ctx, *repoFlag); err != nil {
			return err
		}
		q.Set("repo", repo)
	}
	for k, v := range map[string]string{"branch": *branch, "sha": *sha, "workflow": *workflow, "state": *state} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if *pr > 0 {
		q.Set("pr", strconv.Itoa(*pr))
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	p, err := cl.Runs(ctx, q)
	if err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(p)
	}
	return c.ciPrinter().Runs(p)
}

func (c *cli) ciShow(ctx context.Context, args []string) error {
	var jobs, fresh *bool
	var attempt *int
	_, repoFlag, asJSON, pos, err := c.ciFlags("show", args, func(fs *flag.FlagSet) {
		jobs, fresh = fs.Bool("jobs", false, "print the jobs"), fs.Bool("fresh", false, "fetch now")
		attempt = fs.Int("attempt", 0, "the attempt")
	})
	if err != nil || len(pos) != 1 {
		return ciUsageErr()
	}
	id, err := ciRunID(pos[0])
	if err != nil {
		return err
	}
	cl, repo, err := c.ciSetup(ctx, *repoFlag)
	if err != nil {
		return err
	}
	a, err := cl.Run(ctx, repo, id, *attempt, *fresh)
	if err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(a)
	}
	return c.ciPrinter().Run(a, repo, *jobs)
}

func (c *cli) ciWhy(ctx context.Context, args []string) error {
	_, repoFlag, asJSON, pos, err := c.ciFlags("why", args, nil)
	if err != nil || len(pos) != 1 {
		return ciUsageErr()
	}
	id, err := ciRunID(pos[0])
	if err != nil {
		return err
	}
	cl, repo, err := c.ciSetup(ctx, *repoFlag)
	if err != nil {
		return err
	}
	a, err := cl.Failures(ctx, repo, id)
	if err != nil {
		return err
	}
	a.Failures = cl.withTails(ctx, repo, a.Failures, defaultCILogs)
	if *asJSON {
		return c.ciJSON(a)
	}
	return c.ciPrinter().Failures(a, repo)
}

func (c *cli) ciExplain(ctx context.Context, args []string) error {
	f := c.newAppFlags("ci explain")
	repoFlag := f.fs.String("repo", "", "owner/name")
	attempt := f.fs.Int("attempt", 0, "the attempt")
	job := f.fs.String("job", "", "a job id")
	force := f.fs.Bool("force", false, "ask the AI engine again")
	cached := f.fs.Bool("cached", false, "print the saved answer only; no AI job")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 || *attempt < 0 || *cached && *force {
		return ciUsageErr()
	}
	id, err := ciRunID(pos[0])
	if err != nil {
		return err
	}
	cl, repo, err := c.ciSetup(ctx, *repoFlag)
	if err != nil {
		return err
	}
	req := checks.CIExplainRequest{Repo: repo, Attempt: *attempt, Job: *job, Force: *force, Agent: f.agent()}
	var e checks.CIExplanation
	if *cached {
		e, err = cl.Saved(ctx, id, req)
	} else {
		e, err = cl.Explain(ctx, id, req)
	}
	if err != nil {
		return err
	}
	if *f.json {
		return c.ciJSON(e)
	}
	return c.ciPrinter().Explanation(e)
}

func (c *cli) ciLogs(ctx context.Context, args []string) error {
	var failed, fresh *bool
	var lines *int
	_, repoFlag, asJSON, pos, err := c.ciFlags("logs", args, func(fs *flag.FlagSet) {
		failed, fresh = fs.Bool("failed", false, "the argument is a run; print the log of each failed job"), fs.Bool("fresh", false, "fetch now")
		lines = fs.Int("lines", 0, "the last N lines; 0 is the daemon default")
	})
	if err != nil || len(pos) != 1 || *lines < 0 {
		return ciUsageErr()
	}
	cl, repo, err := c.ciSetup(ctx, *repoFlag)
	if err != nil {
		return err
	}
	var views []checks.CILogView
	if *failed {
		id, err := ciRunID(pos[0])
		if err != nil {
			return err
		}
		if views, err = cl.failedLogs(ctx, repo, id, *lines, *fresh); err != nil {
			return err
		}
		if len(views) == 0 {
			fmt.Fprintf(c.out, "Run %s has no failed job.\n", id)
		}
	} else {
		id, err := ciJobID(pos[0])
		if err != nil {
			return err
		}
		v, err := cl.Log(ctx, repo, id, *lines, *fresh)
		if err != nil {
			return err
		}
		views = append(views, v)
	}
	if *asJSON {
		return c.ciJSON(views)
	}
	for _, v := range views {
		if *failed {
			fmt.Fprintf(c.out, "== job %s ==\n", v.JobID)
		}
		for _, l := range v.Lines {
			fmt.Fprintln(c.out, l)
		}
	}
	return nil
}

func (c *cli) ciWorkflows(ctx context.Context, args []string) error {
	var fresh *bool
	_, repoFlag, asJSON, pos, err := c.ciFlags("workflows", args, func(fs *flag.FlagSet) { fresh = fs.Bool("fresh", false, "fetch now") })
	if err != nil || len(pos) > 0 {
		return ciUsageErr()
	}
	cl, repo, err := c.ciSetup(ctx, *repoFlag)
	if err != nil {
		return err
	}
	w, err := cl.Workflows(ctx, repo, *fresh)
	if err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(w)
	}
	return c.ciPrinter().Workflows(w)
}

// failedLogs gives the log of each failed job of a run.
func (cl ciClient) failedLogs(ctx context.Context, repo, run string, lines int, fresh bool) ([]checks.CILogView, error) {
	a, err := cl.Failures(ctx, repo, run)
	if err != nil {
		return nil, err
	}
	var views []checks.CILogView
	for _, f := range a.Failures {
		v, err := cl.Log(ctx, repo, f.JobID, lines, fresh)
		if err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, nil
}

// withTails adds the end of the job log to each failure that has none. A failed log call keeps the failure as it is.
func (cl ciClient) withTails(ctx context.Context, repo string, fs []checks.CIFailureView, lines int) []checks.CIFailureView {
	out := make([]checks.CIFailureView, len(fs))
	for i, f := range fs {
		if len(f.LogTail) == 0 && f.JobID != "" && lines > 0 {
			if v, err := cl.Log(ctx, repo, f.JobID, lines, false); err == nil {
				f.LogTail = v.Lines
			}
		}
		if lines > 0 && len(f.LogTail) > lines {
			f.LogTail = f.LogTail[len(f.LogTail)-lines:]
		}
		out[i] = f
	}
	return out
}

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// ciWait blocks until the CI of a ref ends. It prints the progress, and the failures at the end.
func (c *cli) ciWait(ctx context.Context, args []string) error {
	var timeout, settle *time.Duration
	var events, notify *bool
	var logLines *int
	var harness, session, untilFlag *string
	var workflows stringList
	_, repoFlag, asJSON, pos, err := c.ciFlags("wait", args, func(fs *flag.FlagSet) {
		timeout = fs.Duration("timeout", defaultCITimeout, "the longest wait")
		settle = fs.Duration("settle", time.Minute, "how long to wait for a first run")
		untilFlag, events = fs.String("until", string(checks.CIUntilJob), "job, run or all"), fs.Bool("events", false, "print one JSON line for each change")
		logLines = fs.Int("log-lines", defaultCILogs, "log lines for each failed job")
		notify = fs.Bool("notify", false, "end at once; OverSire types the result into this agent session")
		harness, session = fs.String("harness", "", "the harness of this agent"), fs.String("session", "", "the harness session id of this agent")
		fs.Var(&workflows, "workflow", "only this workflow; repeat for more")
	})
	if err != nil || *timeout <= 0 || *settle < 0 || *logLines < 0 || *asJSON && *events || *notify && (*events || len(workflows) > 0) {
		return ciUsageErr()
	}
	until, err := checks.ParseCIWaitUntil(*untilFlag)
	if err != nil {
		return ciUsageErr()
	}
	ref, err := c.ciRef(ctx, pos)
	if err != nil {
		return err
	}
	cl, repo, err := c.ciSetup(ctx, *repoFlag)
	if err != nil {
		return err
	}
	w := ciWaiter{cl: cl, c: c, repo: repo, ref: ref, timeout: *timeout, settle: *settle, until: until,
		workflows: workflows, logLines: *logLines, json: *asJSON, events: *events, pr: c.ciPrinter()}
	if *notify {
		return w.notify(ctx, *harness, *session)
	}
	return w.run(ctx)
}

// ciWatches lists the watches of the group and the notify jobs of this machine.
func (c *cli) ciWatches(ctx context.Context, args []string) error {
	_, _, asJSON, pos, err := c.ciFlags("watches", args, nil)
	if err != nil || len(pos) > 0 {
		return ciUsageErr()
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	cl := newCIClient(d)
	out := struct {
		Watches []checks.CIWatch `json:"watches"`
		Notify  []ci.NotifyJob   `json:"notify"`
	}{[]checks.CIWatch{}, []ci.NotifyJob{}}
	if err := cl.get(ctx, "/v1/ci/watches", nil, &out.Watches); err != nil {
		return err
	}
	if err := cl.get(ctx, "/v1/ci/notify", nil, &out.Notify); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(out)
	}
	c.ciPrinter().Watches(out.Watches, out.Notify)
	return nil
}

// ciWaiter holds the state of one ci wait.
type ciWaiter struct {
	cl              ciClient
	c               *cli
	repo, ref       string
	timeout, settle time.Duration
	until           checks.CIWaitUntil
	workflows       []string
	logLines        int
	json, events    bool
	pr              ciPrinter
	prev            *checks.CIRollup
	shown           string
	staleSince      time.Time
	watched         time.Time
}

// watch asks home to keep the CI data of the ref fresh. It repeats at most each ciWatchEvery, so a restart of home does no harm.
// An error is ignored: an old home has no route.
func (w *ciWaiter) watch(ctx context.Context, deadline time.Time) {
	if !w.watched.IsZero() && time.Since(w.watched) < ciWatchEvery {
		return
	}
	w.watched = time.Now()
	ttl := min(max(int(time.Until(deadline).Round(time.Second)/time.Second)+60, 60), 7200)
	ctx, cancel := context.WithTimeout(ctx, ciWatchCall)
	defer cancel()
	_, _ = w.cl.AddWatch(ctx, checks.CIWatchRequest{Repo: w.repo, Ref: w.ref, TTL: ttl})
}

// notify queues the result for this agent session. If the CI has ended, it works as a wait.
func (w *ciWaiter) notify(ctx context.Context, harness, session string) error {
	target, err := w.c.ciNotifyTarget(harness, session)
	if err != nil {
		return err
	}
	ttl := int(w.timeout / time.Second)
	if ttl < 60 || ttl > 7200 {
		return &exitError{exitCIUsage, errors.New("With --notify, give --timeout from 1m to 2h.")}
	}
	req := checks.CIWatchRequest{Repo: w.repo, Ref: w.ref, TTL: ttl, Notify: target}
	if w.until != checks.CIUntilJob {
		req.Until = w.until
	}
	ans, err := w.cl.Notify(ctx, req)
	var de *daemonError
	if errors.As(err, &de) && de.Status == http.StatusUnprocessableEntity {
		return &exitError{exitCIUsage, err}
	}
	if err != nil {
		return err
	}
	if ans.Done && ans.Rollup != nil {
		if w.json {
			if err := w.c.ciJSON(ans); err != nil {
				return err
			}
			return ciExit(*ans.Rollup, w.ref)
		}
		return w.finish(ctx, *ans.Rollup)
	}
	if w.json {
		return w.c.ciJSON(ans)
	}
	fmt.Fprintln(w.c.out, "OverSire sends the result into this session when the runs end. Do other work now.")
	return nil
}

// ciNotifyTarget gives the agent session that gets the result of notify.
func (c *cli) ciNotifyTarget(harness, session string) (*checks.CINotifyTarget, error) {
	target := &checks.CINotifyTarget{Session: c.env("OVERSIRE_SESSION"), PaneKey: c.orcaEnv("ORCA_PANE_KEY"), Harness: harness, HarnessSession: session}
	if h := c.agentSession().harness; target.Session == "" && target.PaneKey == "" &&
		(h == (hooks.OpenCode{}).Name() || h == (hooks.OpenCode{Agent: "opencode2"}).Name()) {
		return nil, &exitError{exitCIUsage, errors.New("OpenCode does not give its Orca pane, so OverSire cannot type the result into this session. Use oversire ci wait without --notify.")}
	}
	if target.Session == "" && target.PaneKey == "" {
		return nil, &exitError{exitCIUsage, errors.New("This is not an agent session of OverSire. Use oversire ci wait without --notify.")}
	}
	if target.HarnessSession == "" {
		as := c.agentSession()
		target.HarnessSession, target.Harness = as.id, cmp.Or(target.Harness, as.harness)
	}
	return target, nil
}

// ciExit gives the exit code for a rollup that has ended.
func ciExit(r checks.CIRollup, ref string) error {
	switch r.State {
	case checks.CISuccess:
		return nil
	case checks.CINone:
		return &exitError{exitCINoRuns, errors.New("No CI run started for " + ref + ".")}
	}
	return &exitError{exitCIFailed, errSilent}
}

func (w *ciWaiter) run(ctx context.Context) error {
	started := time.Now()
	defer func() { w.c.reportSpan(ctx, usage.SpanRemote, "ci", "oversire ci wait", "", started, time.Now()) }()
	deadline := started.Add(w.timeout)
	var since string
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return w.timedOut()
		}
		w.watch(ctx, deadline)
		poll := min(maxCIPoll, max(left.Round(time.Second), time.Second))
		if !w.staleSince.IsZero() {
			poll = min(poll, ciStalePoll)
		}
		began := time.Now()
		roll, err := w.cl.Wait(ctx, waitQuery{Repo: w.repo, Ref: w.ref, Since: since, Timeout: poll, Settle: w.settle,
			Until: w.until, Started: started, Workflows: w.workflows})
		if err != nil {
			return err
		}
		if err := w.checkStale(roll); err != nil {
			return err
		}
		if w.prev == nil || roll.Rev != since {
			w.progress(roll)
		}
		since, w.prev = roll.Rev, &roll
		if roll.Done {
			return w.finish(ctx, roll)
		}
		// An answer that comes at once must not spin.
		if gap := waitFloor - time.Since(began); gap > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(min(gap, max(time.Until(deadline), 0))):
			}
		}
	}
}

// checkStale gives exit 3 when the answers stay stale for ciStaleGrace.
func (w *ciWaiter) checkStale(r checks.CIRollup) error {
	if !r.Stale {
		w.staleSince = time.Time{}
		return nil
	}
	if w.staleSince.IsZero() {
		w.staleSince = time.Now()
	}
	if time.Since(w.staleSince) >= ciStaleGrace {
		return &exitError{exitCINoSource, errors.New("The daemon does not poll the CI, so the CI state is old. Run oversire status, or check CI on the web.")}
	}
	return nil
}

func (w *ciWaiter) progress(r checks.CIRollup) {
	switch {
	case w.events:
		for _, e := range ciEvents(w.prev, r, w.pr.now()) {
			w.c.ciJSONLine(e)
		}
	case !w.json:
		w.shown = w.pr.Progress(w.prev, r, w.shown)
	}
}

func (w *ciWaiter) timedOut() error {
	state := checks.CINone
	if w.prev != nil {
		state = w.prev.State
	}
	if w.json && w.prev != nil {
		_ = w.c.ciJSON(w.prev)
	}
	return &exitError{exitCITimeout, fmt.Errorf("Timed out after %s. The CI state is %s.", w.timeout, state)}
}

// finish prints the end of the wait and gives the exit code.
func (w *ciWaiter) finish(ctx context.Context, r checks.CIRollup) error {
	switch r.State {
	case checks.CISuccess:
		return w.report(r, nil)
	case checks.CINone:
		err := w.report(r, nil)
		if err == nil {
			err = &exitError{exitCINoRuns, errors.New("No CI run started for " + w.ref + ".")}
		}
		return err
	}
	fails := w.cl.failuresOf(ctx, r, w.logLines)
	if err := w.report(r, fails); err != nil {
		return err
	}
	return &exitError{exitCIFailed, errSilent}
}

// failuresOf gives the failures of the failed runs of r, with log tails. A run with no conclusion counts when a job failed.
func (cl ciClient) failuresOf(ctx context.Context, r checks.CIRollup, lines int) []checks.CIFailureView {
	var out []checks.CIFailureView
	for _, run := range r.Runs {
		if !ciRunFailed(run) {
			continue
		}
		fs := run.Failures
		if len(fs) == 0 {
			if a, err := cl.Failures(ctx, r.Repo, run.ID); err == nil {
				fs = a.Failures
			}
		}
		if run.Conclusion == "" {
			fs = withFailedJobs(fs, run)
		}
		out = append(out, cl.withTails(ctx, r.Repo, fs, lines)...)
	}
	return out
}

// withFailedJobs adds a view for each failed job of run that has none.
func withFailedJobs(fs []checks.CIFailureView, run checks.CIRunView) []checks.CIFailureView {
	fs = slices.Clone(fs)
	for _, j := range run.FailedJobs() {
		if !slices.ContainsFunc(fs, func(f checks.CIFailureView) bool { return f.JobID == j.ID }) {
			fs = append(fs, checks.CIFailureView{Job: j.Name, JobID: j.ID, Messages: []string{}, URL: j.URL})
		}
	}
	return fs
}

func (w *ciWaiter) report(r checks.CIRollup, fails []checks.CIFailureView) error {
	switch {
	case w.json:
		for i := range r.Runs {
			r.Runs[i].Failures = nil
		}
		return w.c.ciJSON(struct {
			checks.CIRollup
			FailureViews []checks.CIFailureView `json:"failureViews,omitempty"`
		}{r, fails})
	case w.events:
		for _, f := range fails {
			w.c.ciJSONLine(ciEvent{Type: "failure", At: ciEventTime("", w.pr.now()), Job: f.Job, JobID: f.JobID, Step: f.Step, Messages: f.Messages, LogTail: f.LogTail, URL: f.URL})
		}
		return nil
	}
	_ = w.pr.Rollup(r)
	for _, f := range fails {
		w.pr.Failure(f, r.Repo)
	}
	for _, ck := range r.Checks {
		if ciFailedState(string(ck.State)) {
			fmt.Fprintf(w.c.out, "FAILED check %s %s\n", ck.Name, ck.URL)
		}
	}
	if names := ciOpenNames(r); len(names) > 0 {
		ref := w.ref
		if strings.ContainsAny(ref, "# ") {
			ref = "'" + ref + "'"
		}
		fmt.Fprintf(w.c.out, "Still running: %s.\n", strings.Join(names, "; "))
		fmt.Fprintf(w.c.out, "Next: push a fix now, or wait for the end: oversire ci wait %s --repo %s --until run\n", ref, r.Repo)
	}
	return nil
}

func (c *cli) ciJSONLine(v any) { _ = json.NewEncoder(c.out).Encode(v) }

// ciFailedState tells if a conclusion or state is a failure.
func ciFailedState(s string) bool {
	switch s {
	case "failure", "timed_out", "startup_failure", "cancelled":
		return true
	}
	return false
}

// ciEvent is one line of ci wait --events.
type ciEvent struct {
	Type     string    `json:"type"`
	At       time.Time `json:"at,omitzero"`
	Run      string    `json:"run,omitempty"`
	Workflow string    `json:"workflow,omitempty"`
	Job      string    `json:"job,omitempty"`
	JobID    string    `json:"jobId,omitempty"`
	Step     string    `json:"step,omitempty"`
	State    string    `json:"state,omitempty"`
	Done     *bool     `json:"done,omitempty"`
	Failed   *int      `json:"failed,omitempty"`
	Total    *int      `json:"total,omitempty"`
	Messages []string  `json:"messages,omitempty"`
	LogTail  []string  `json:"logTail,omitempty"`
	URL      string    `json:"url,omitempty"`

	secs int // the run time for the text line
	tie  int // sort order at one time: 0 run not ended, 1 job, 2 run ended
}

func jobState(j checks.CIJob) string {
	if j.Conclusion != "" {
		return j.Conclusion
	}
	return j.Status
}

func runState(r checks.CIRunView) string {
	if r.Conclusion != "" {
		return r.Conclusion
	}
	return r.Status
}

// ciRunFailed tells if a run failed. A run with no conclusion has failed when a job failed.
func ciRunFailed(r checks.CIRunView) bool {
	return ciFailedState(r.Conclusion) || r.Conclusion == "" && len(r.FailedJobs()) > 0
}

// ciCounts gives the failed and the total number of runs and checks.
func ciCounts(r checks.CIRollup) (failed, total int) {
	for _, run := range r.Runs {
		total++
		if ciRunFailed(run) {
			failed++
		}
	}
	for _, ck := range r.Checks {
		total++
		if ciFailedState(string(ck.State)) {
			failed++
		}
	}
	return failed, total
}

// ciEvents gives the changes from prev to next: run and job lines in time order, then one rollup line.
// A nil prev is the first answer. It gives the current state only, with no missed states.
// seen is the time of the answer. It stands in for a change time that GitHub did not give.
func ciEvents(prev *checks.CIRollup, next checks.CIRollup, seen time.Time) []ciEvent {
	d := newCIDiff(prev, seen)
	var out []ciEvent
	for _, r := range next.Runs {
		out = append(out, d.runEvents(r)...)
		for _, j := range r.Jobs {
			out = append(out, d.jobEvents(r, j)...)
		}
	}
	slices.SortStableFunc(out, func(a, b ciEvent) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.tie, b.tie))
	})
	failed, total := ciCounts(next)
	roll := ciEvent{Type: "rollup", At: ciEventTime("", seen), State: string(next.State), Done: &next.Done, Failed: &failed, Total: &total}
	changed := len(out) > 0 || prev == nil || prev.State != next.State || prev.Done != next.Done
	if !changed {
		pf, pt := ciCounts(*prev)
		changed = pf != failed || pt != total
	}
	if changed {
		out = append(out, roll)
	}
	return out
}

// ciWas is the state of a run or a job in the answer before.
type ciWas struct {
	state string
	rank  int
}

// ciDiff compares the runs and the jobs of an answer with the answer before.
type ciDiff struct {
	first      bool // there is no answer before
	seen       time.Time
	runs, jobs map[string]ciWas
}

func newCIDiff(prev *checks.CIRollup, seen time.Time) ciDiff {
	d := ciDiff{first: prev == nil, seen: seen, runs: map[string]ciWas{}, jobs: map[string]ciWas{}}
	if prev == nil {
		return d
	}
	for _, r := range prev.Runs {
		d.runs[r.ID] = ciWas{runState(r), ciRank(r.Status, r.Conclusion)}
		for _, j := range r.Jobs {
			d.jobs[r.ID+"/"+j.ID] = ciWas{jobState(j), ciRank(j.Status, j.Conclusion)}
		}
	}
	return d
}

// change tells if a line prints, if the start was missed, and the time of the current state.
// times holds the time of each rank; times[1] is the start.
func (d ciDiff) change(o ciWas, known bool, state string, cur int, times [3]string) (print, missed bool, at time.Time) {
	if known && o.state == state {
		return false, false, time.Time{}
	}
	missed = !d.first && cur == 2 && (!known || o.rank < 1) && times[1] != ""
	t := times[cur]
	if known && o.rank == cur {
		t = ""
	}
	return true, missed, ciEventTime(t, d.seen)
}

// runEvents gives the lines of a run that changed.
func (d ciDiff) runEvents(r checks.CIRunView) []ciEvent {
	flow := cmp.Or(r.Workflow, r.Name)
	cur := ciRank(r.Status, r.Conclusion)
	o, known := d.runs[r.ID]
	ok, missed, at := d.change(o, known, runState(r), cur, [3]string{r.StartedAt, r.StartedAt, r.UpdatedAt})
	if !ok {
		return nil
	}
	var out []ciEvent
	if missed {
		out = append(out, ciEvent{Type: "run", At: ciEventTime(r.StartedAt, d.seen), Run: r.ID, Workflow: flow, State: "in_progress", URL: r.URL})
	}
	e := ciEvent{Type: "run", At: at, Run: r.ID, Workflow: flow, State: runState(r), URL: r.URL}
	if cur == 2 {
		e.tie, e.secs = 2, r.DurationS
	}
	return append(out, e)
}

// jobEvents gives the lines of a job that changed.
func (d ciDiff) jobEvents(r checks.CIRunView, j checks.CIJob) []ciEvent {
	flow := cmp.Or(r.Workflow, r.Name)
	cur := ciRank(j.Status, j.Conclusion)
	o, known := d.jobs[r.ID+"/"+j.ID]
	ok, missed, at := d.change(o, known, jobState(j), cur, [3]string{j.CreatedAt, j.StartedAt, j.CompletedAt})
	if !ok {
		return nil
	}
	var out []ciEvent
	if missed {
		out = append(out, ciEvent{Type: "job", At: ciEventTime(j.StartedAt, d.seen), Run: r.ID, Workflow: flow, Job: j.Name, JobID: j.ID, State: "in_progress", URL: j.URL, tie: 1})
	}
	e := ciEvent{Type: "job", At: at, Run: r.ID, Workflow: flow, Job: j.Name, JobID: j.ID, State: jobState(j), URL: j.URL, tie: 1}
	if cur == 2 {
		e.secs = jobSeconds(j)
	}
	if checks.CIFailedConclusion(j.Conclusion) {
		if i := slices.IndexFunc(j.Steps, func(s checks.CIStep) bool { return checks.CIFailedConclusion(s.Conclusion) }); i >= 0 {
			e.Step = j.Steps[i].Name
		}
	}
	return append(out, e)
}

// ciRank gives 0 before the start, 1 when started and 2 when ended.
func ciRank(status, conclusion string) int {
	switch {
	case conclusion != "" || status == "completed":
		return 2
	case status == "in_progress":
		return 1
	}
	return 0
}

// ciEventTime parses an RFC 3339 time as UTC to the second. It gives seen when s is empty or bad.
func ciEventTime(s string, seen time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Truncate(time.Second)
	}
	return seen.UTC().Truncate(time.Second)
}

// ciStateWord gives the symbol and the word of a run or job state.
func ciStateWord(state string) (symbol, word string) {
	switch {
	case state == "in_progress":
		return "▶", "started"
	case state == "success":
		return "✓", "success"
	case checks.CIFailedConclusion(state):
		return "✗", strings.ReplaceAll(state, "_", " ")
	case slices.Contains([]string{"cancelled", "skipped", "neutral", "action_required", "stale", "completed"}, state):
		return "–", strings.ReplaceAll(state, "_", " ")
	}
	return "·", state
}

// ciPrinter prints the answers as text.
type ciPrinter struct {
	w   io.Writer
	now func() time.Time
	loc *time.Location // nil is time.Local
}

// Fresh prints a line when the answer is old or the quota is low.
func (p ciPrinter) Fresh(f checks.CIFreshness) {
	if f.Stale && !f.AsOf.IsZero() {
		fmt.Fprintf(p.w, "The CI state is %d min old. The daemon does not poll it. Run: oversire status\n", int(p.now().Sub(f.AsOf)/time.Minute))
	} else if f.Stale {
		fmt.Fprintln(p.w, "The CI state is old. The daemon does not poll it. Run: oversire status")
	}
	if f.Degraded {
		fmt.Fprintln(p.w, "The GitHub quota is low. OverSire fetches less.")
	}
}

// Watches prints the watches of the group and the notify jobs of this machine.
func (p ciPrinter) Watches(ws []checks.CIWatch, jobs []ci.NotifyJob) {
	if len(ws) == 0 && len(jobs) == 0 {
		fmt.Fprintln(p.w, "No watches and no notify jobs.")
		return
	}
	for _, x := range ws {
		name := x.Branch
		if x.SHA != "" {
			name = short(x.SHA)
		}
		line := fmt.Sprintf("watch %s  %s", x.Repo, name)
		if x.PR > 0 {
			line += fmt.Sprintf("  #%d", x.PR)
		}
		if x.Machine != "" {
			line += "  " + x.Machine
		}
		fmt.Fprintln(p.w, line+p.ends(x.ExpiresAt))
	}
	for _, j := range jobs {
		exp := j.ExpiresAt
		fmt.Fprintf(p.w, "notify %s  %s  session %s%s\n", j.Request.Repo, j.Request.Ref, j.Session, p.ends(&exp))
	}
}

func (p ciPrinter) ends(t *time.Time) string {
	if t == nil {
		return ""
	}
	return fmt.Sprintf("  ends in %d min", max(int(t.Sub(p.now())/time.Minute), 0))
}

func ciDuration(s int) string {
	if s <= 0 {
		return ""
	}
	return (time.Duration(s) * time.Second).String()
}

func short(sha string) string { return sha[:min(len(sha), 7)] }

func (p ciPrinter) runLine(r checks.CIRunView) string {
	name := r.Workflow
	if name == "" {
		name = r.Name
	}
	s := fmt.Sprintf("run %s  %s  %s", r.ID, name, runState(r))
	if d := ciDuration(r.DurationS); d != "" {
		s += "  " + d
	}
	if d := ciDuration(r.ETAS); d != "" && r.Conclusion == "" {
		s += "  eta " + d
	}
	return s
}

func (p ciPrinter) Rollup(r checks.CIRollup) error {
	p.Fresh(r.CIFreshness)
	fmt.Fprintf(p.w, "%s %s (%s): %s\n", r.Repo, short(r.SHA), r.Ref, r.State)
	for _, run := range r.Runs {
		fmt.Fprintf(p.w, "  %s  %s\n", p.runLine(run), run.URL)
	}
	for _, ck := range r.Checks {
		fmt.Fprintf(p.w, "  check %s  %s  %s\n", ck.Name, ck.State, ck.URL)
	}
	if r.State == checks.CINone {
		fmt.Fprintln(p.w, "  No CI run found for this commit.")
	}
	return nil
}

// ciOpenItem is a run or check that has not ended. eta is " (eta 2m0s)" or empty.
type ciOpenItem struct{ name, eta string }

// ciOpen lists the runs with no conclusion, with their running jobs and the count of queued jobs, and the checks that are pending or running.
func ciOpen(r checks.CIRollup) []ciOpenItem {
	var out []ciOpenItem
	for _, run := range r.Runs {
		if run.Conclusion != "" {
			continue
		}
		name := run.Workflow
		if name == "" {
			name = run.Name
		}
		var jobs []string
		queued := 0
		for _, j := range run.Jobs {
			switch {
			case j.Conclusion != "":
			case j.Status == "in_progress":
				jobs = append(jobs, j.Name)
			default:
				queued++
			}
		}
		if len(jobs) > 0 {
			name += " › " + strings.Join(jobs, ", ")
		}
		if queued > 0 {
			name += fmt.Sprintf(" (+%d queued)", queued)
		}
		it := ciOpenItem{name: name}
		if d := ciDuration(run.ETAS); d != "" {
			it.eta = " (eta " + d + ")"
		}
		out = append(out, it)
	}
	for _, ck := range r.Checks {
		if ck.State == checks.CICheckPending || ck.State == checks.CICheckRunning {
			out = append(out, ciOpenItem{name: ck.Name})
		}
	}
	return out
}

// ciOpenNames names the runs and checks that have not ended, in rollup order.
func ciOpenNames(r checks.CIRollup) []string {
	var out []string
	for _, it := range ciOpen(r) {
		out = append(out, it.name)
	}
	return out
}

// ciJobCounts counts the units of a rollup: each job, a run with no jobs data, and each check.
func ciJobCounts(r checks.CIRollup) (done, failed, total int) {
	for _, run := range r.Runs {
		if len(run.Jobs) == 0 {
			total++
			if run.Conclusion != "" {
				done++
			}
			if ciFailedState(run.Conclusion) {
				failed++
			}
			continue
		}
		for _, j := range run.Jobs {
			total++
			if j.Conclusion != "" || run.Conclusion != "" {
				done++
			}
			if checks.CIFailedConclusion(j.Conclusion) {
				failed++
			}
		}
	}
	for _, ck := range r.Checks {
		total++
		if ck.State != checks.CICheckPending && ck.State != checks.CICheckRunning {
			done++
		}
		if ciFailedState(string(ck.State)) {
			failed++
		}
	}
	return done, failed, total
}

// Events prints one line for each run and job event, in the given order.
func (p ciPrinter) Events(es []ciEvent) {
	loc := cmp.Or(p.loc, time.Local)
	for _, e := range es {
		if e.Type != "run" && e.Type != "job" {
			continue
		}
		symbol, word := ciStateWord(e.State)
		name := "run " + e.Workflow
		if e.Type == "job" {
			name = e.Workflow + " › " + e.Job
		}
		line := fmt.Sprintf("%s  %s %-9s  %s", e.At.In(loc).Format("15:04:05"), symbol, word, name)
		if d := ciDuration(e.secs); d != "" {
			line += "  " + d
		}
		if e.Step != "" {
			line += "  step " + e.Step
		}
		fmt.Fprintln(p.w, line)
	}
}

// jobSeconds gives the run time of a job in seconds, or 0 when a time is missing.
func jobSeconds(j checks.CIJob) int {
	start, err1 := time.Parse(time.RFC3339, j.StartedAt)
	end, err2 := time.Parse(time.RFC3339, j.CompletedAt)
	if err1 != nil || err2 != nil || !end.After(start) {
		return 0
	}
	return int(end.Sub(start) / time.Second)
}

// Progress prints one line for each run or job state change since prev, also on the first answer.
// Then it prints one wait line that names the open runs and checks.
// It skips the wait line when its key is shown. The key is the line with no ETA, so a new ETA alone prints nothing.
func (p ciPrinter) Progress(prev *checks.CIRollup, r checks.CIRollup, shown string) string {
	p.Fresh(r.CIFreshness)
	p.Events(ciEvents(prev, r, p.now()))
	done, failed, total := ciJobCounts(r)
	var open, keys []string
	for _, it := range ciOpen(r) {
		keys = append(keys, it.name)
		open = append(open, it.name+it.eta)
	}
	unit := "jobs"
	if total == 1 {
		unit = "job"
	}
	head := fmt.Sprintf("%s: %d of %d %s done, %d failed", r.State, done, total, unit, failed)
	key := head
	if len(keys) > 0 {
		key += "; waiting on " + strings.Join(keys, "; ")
	}
	if key == shown {
		return shown
	}
	if len(open) > 0 {
		head += "; waiting on " + strings.Join(open, "; ")
	}
	fmt.Fprintln(p.w, head)
	return key
}

func (p ciPrinter) Runs(page checks.CIRunsPage) error {
	p.Fresh(page.CIFreshness)
	if len(page.Runs) == 0 {
		fmt.Fprintln(p.w, "No runs found.")
	}
	for _, r := range page.Runs {
		if page.Repo == "" { // the list of all repos
			fmt.Fprintf(p.w, "%s  ", r.Repo)
		}
		fmt.Fprintf(p.w, "%s  %s  %s  %s  %s\n", p.runLine(r), short(r.SHA), r.Branch, r.UpdatedAt, r.URL)
	}
	return nil
}

func (p ciPrinter) Run(a checks.CIRunAnswer, repo string, jobs bool) error {
	p.Fresh(a.CIFreshness)
	r := a.Run
	fmt.Fprintf(p.w, "%s  attempt %d  %s %s\n  %s\n", p.runLine(r), r.Attempt, short(r.SHA), r.Branch, r.URL)
	if jobs {
		for _, j := range r.Jobs {
			fmt.Fprintf(p.w, "  job %s  %s  %s\n", j.ID, j.Name, jobState(j))
			for _, s := range j.Steps {
				fmt.Fprintf(p.w, "    step %s  %s\n", s.Name, ciStepState(s))
			}
		}
	}
	for _, f := range r.Failures {
		p.Failure(f, repo)
	}
	return nil
}

func ciStepState(s checks.CIStep) string {
	if s.Conclusion != "" {
		return s.Conclusion
	}
	return s.Status
}

// Failure prints one failed job and the command that reads its log.
func (p ciPrinter) Failure(f checks.CIFailureView, repo string) {
	fmt.Fprintf(p.w, "FAILED job %s", f.Job)
	if f.Step != "" {
		fmt.Fprintf(p.w, ", step %s", f.Step)
	}
	fmt.Fprintln(p.w)
	for _, m := range f.Messages {
		fmt.Fprintf(p.w, "  %s\n", m)
	}
	if len(f.LogTail) > 0 {
		fmt.Fprintln(p.w, "  Log:")
		for _, l := range f.LogTail {
			fmt.Fprintf(p.w, "    %s\n", l)
		}
	}
	if f.URL != "" {
		fmt.Fprintf(p.w, "  %s\n", f.URL)
	}
	if f.JobID != "" && repo != "" {
		fmt.Fprintf(p.w, "  Next: oversire ci logs %s --repo %s\n", f.JobID, repo)
	}
}

func (p ciPrinter) Failures(a checks.CIFailuresAnswer, repo string) error {
	p.Fresh(a.CIFreshness)
	if len(a.Failures) == 0 {
		fmt.Fprintf(p.w, "Run %s has no failed job.\n", a.Run)
	}
	for _, f := range a.Failures {
		p.Failure(f, repo)
	}
	if len(a.Failures) > 0 {
		fmt.Fprintf(p.w, "Next: oversire ci explain %s --repo %s\n", a.Run, repo)
	}
	return nil
}

// Explanation prints the cause, the fix, the confidence and the next command.
func (p ciPrinter) Explanation(e checks.CIExplanation) error {
	fix := e.Fix
	if fix == "" {
		fix = "none"
	}
	origin := "new"
	if e.Source == "cache" {
		origin = "cache"
	}
	fmt.Fprintf(p.w, "Cause: %s\nFix: %s\nConfidence: %s (%s)\n", e.Cause, fix, e.Confidence, origin)
	if e.Job != "" {
		fmt.Fprintf(p.w, "Next: oversire ci logs %s --repo %s\n", e.Job, e.Repo)
	} else {
		fmt.Fprintf(p.w, "Next: oversire ci logs %s --failed --repo %s\n", e.Run, e.Repo)
	}
	return nil
}

func (p ciPrinter) Workflows(w checks.CIWorkflows) error {
	p.Fresh(w.CIFreshness)
	for _, wf := range w.Workflows {
		fmt.Fprintf(p.w, "%s  %s  %s  %s\n", wf.ID, wf.Name, wf.State, wf.Path)
	}
	return nil
}

// ciHelp is the part of the main usage text for ci.
const ciHelp = `  oversire ci status [REF] [--repo R] [--fresh] [--json]
                                                       show the CI state of a commit, branch or PR (default: HEAD)
  oversire ci ls [--all] [--branch B] [--sha S] [--pr N] [--workflow W] [--state S] [--limit N] [--json]
                                                       list the CI runs of the repo, or of all tracked repos
  oversire ci show RUN [--jobs] [--attempt N] [--fresh] [--json]  show a run, with its jobs and failures
  oversire ci why RUN [--json]                         show why a run failed: job, step, messages and log tail
  oversire ci explain RUN [--attempt N] [--job J] [--force | --cached] [--json]  explain a failed run: cause, fix, confidence (uses the AI engine of the daemon)
  oversire ci logs RUN|JOB [--failed] [--lines N] [--fresh] [--json]  print the tail of a job log
  oversire ci workflows [--fresh] [--json]             list the workflows of the repo
  oversire ci wait [REF] [--timeout 30m] [--until job|run|all] [--settle 60s] [--workflow W]... [--log-lines 40] [--json|--events]
                                                       block until the CI ends or a job fails (exit 0 pass, 1 fail, 3 no daemon, 4 timeout, 5 no runs)
  oversire ci watches [--json]                         list the CI watches of the group and the notify jobs of this machine
  oversire ci rerun RUN [--failed | --job JOB] [--wait]  run a CI run, its failed jobs or one job again
  oversire ci cancel RUN                               cancel a CI run
  oversire ci dispatch WORKFLOW [--ref REF] [-f key=value]... [--wait]
                                                       start a workflow on a ref (default: the branch with an upstream)
  oversire ci approve RUN [--env NAME]... [--comment TEXT]  approve the deployments that wait on a run
  oversire ci ignore RUN [--off]                       hide a failed or stuck run from the status light, or show it again
  oversire ci stats [--days 7|30] [--report] [--json]  show the CI use of all repos: time, pass rate, reruns, hung runs
  oversire ci digest [--json]                          show the digest of the morning
                  all ci commands take --repo owner/name; the default is the origin of the git folder
`
