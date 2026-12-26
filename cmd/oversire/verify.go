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
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

const verifyUsage = `Usage:
  oversire verify [--full] [--fresh] [--json] -- <command>   run a test command through the Verify broker
  oversire verify ls [--repo OWNER/NAME] [--state STATE] [--limit N] [--json]
  oversire verify show RUN [--log [--tail BYTES]] [--json]
  oversire verify again RUN [--fresh] [--full]   run the command of an ended run again, in its folder
  oversire verify cancel RUN
  oversire verify slots [N] [--take-remote on|off]   show or set the slots of this machine
  oversire verify slots --all   show the slots and the runs of each machine of the group
  oversire verify order [MACHINE...] [--clear] [--json]   show or set the machine order of the group for Verify runs
  oversire verify place [heavy|all|none] [--json]   show or set which runs go to other machines
  oversire verify findings [--state S]... [--repo R]... [--json]   list the CI waste that the daemon found
  oversire verify findings fix ID [--mode item|session] [--project P]   make an item for a finding (not for agents)
  oversire verify findings rank [--json]                            rank the findings with the AI again
  oversire verify stats [--days 7|30] [--org O] [--json]   show the use of Verify
  oversire verify repo [--repo R] [--push-check warn|block|off] [--cover JOB=[DIR:]CMD]... [--uncover JOB]
                       [--env NAME]... [--link OWNER/NAME|../DIR|none]... [--prepare CMD|none]
                       [--pin TOOL@VERSION|none]... [--unpin TOOL]... [--wrap PATH|none]... [--unwrap PATH]... [--os any|mac|linux|windows[,...]|none] [--json]   show or change the settings of a repo
  oversire verify statuses [REF] [--repo R] [--json]   list the commit statuses that OverSire posted
  oversire verify push-check <remote> <url>   the pre-push hook: check for a full pass of each pushed tree
  oversire verify push-check status [--json]   show the pre-push hook of each repo
  The exit code is the exit code of the command. A timeout gives 124. A cancel gives 130.`

const (
	exitVerifyUsage     = 2
	exitVerifyTimedOut  = 124
	exitVerifyInterrupt = 130
	verifyLogWait       = 30 * time.Second
	verifyRunWait       = 30 * time.Second
	verifyCallSlack     = 10 * time.Second
	verifyIdle          = 100 * time.Millisecond
)

// verifySubmitWait is the wait for the POST of a run: the daemon makes the key and the test map before it answers.
var verifySubmitWait = 2 * time.Minute

// errVerifySlow: the daemon took the POST of a run but did not answer in verifySubmitWait.
var errVerifySlow = errors.New("the daemon did not answer in time")

// verifyAsk ends the text of a broken Verify. The gate text does not name the escape; only this text does.
const verifyAsk = "If Verify stays broken, ask the user. The user can allow " + verify.Escape + "."

// verifyBroken adds verifyAsk to an error of the broker that is not the result of the command.
func verifyBroken(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w\n%s", err, verifyAsk)
}

func verifyUsageErr() error { return &exitError{exitVerifyUsage, errors.New(verifyUsage)} }

// verifyClient calls the Verify routes. A call has no total timeout: each long poll gets its wait plus a margin.
type verifyClient struct{ d daemonClient }

func (c *cli) verifyClient() (verifyClient, error) {
	d, err := c.daemonClient()
	if err != nil {
		return verifyClient{}, err
	}
	d.http = &http.Client{}
	d.maxBody = 4 << 20
	return verifyClient{d}, nil
}

func (cl verifyClient) call(ctx context.Context, method, path string, wait time.Duration, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, wait+verifyCallSlack)
	defer cancel()
	return cl.d.call(ctx, method, path, body, out)
}

func (cl verifyClient) post(ctx context.Context, req checks.VerifyRequest) (a checks.VerifyRunAnswer, err error) {
	pctx, cancel := context.WithTimeout(ctx, verifySubmitWait)
	defer cancel()
	err = cl.d.call(pctx, http.MethodPost, "/v1/verify/runs", req, &a)
	if err != nil && ctx.Err() == nil && errors.Is(pctx.Err(), context.DeadlineExceeded) {
		return a, errVerifySlow
	}
	return a, err
}

func (cl verifyClient) run(ctx context.Context, id string, wait time.Duration) (r checks.VerifyRun, err error) {
	path := "/v1/verify/runs/" + url.PathEscape(id)
	if wait > 0 {
		path += "?wait=" + wait.String()
	}
	err = cl.call(ctx, http.MethodGet, path, wait, nil, &r)
	return r, err
}

func (cl verifyClient) log(ctx context.Context, id string, after, tail int64, wait time.Duration) (l checks.VerifyLog, err error) {
	path := fmt.Sprintf("/v1/verify/runs/%s/log?after=%d&wait=%s", url.PathEscape(id), after, wait)
	if tail > 0 {
		path += fmt.Sprintf("&tail=%d", tail)
	}
	err = cl.call(ctx, http.MethodGet, path, wait, nil, &l)
	return l, err
}

func (cl verifyClient) load(ctx context.Context) (l checks.VerifyLoad, err error) {
	err = cl.call(ctx, http.MethodGet, "/v1/verify/load", 0, nil, &l)
	return l, err
}

func (cl verifyClient) leave(id, waiter string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = cl.d.call(ctx, http.MethodDelete, "/v1/verify/runs/"+url.PathEscape(id)+"/waiters/"+url.PathEscape(waiter), nil, nil)
}

func (c *cli) verify(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "ls":
			return c.verifyLs(ctx, args[1:])
		case "show":
			return c.verifyShow(ctx, args[1:])
		case "again":
			return c.verifyAgain(ctx, args[1:])
		case "cancel":
			return c.verifyCancel(ctx, args[1:])
		case "slots":
			return c.verifySlots(ctx, args[1:])
		case "order":
			return c.verifyOrder(ctx, args[1:])
		case "place":
			return c.verifyPlace(ctx, args[1:])
		case "push-check":
			return c.verifyPushCheck(ctx, args[1:])
		case "repo":
			return c.verifyRepo(ctx, args[1:])
		case "statuses":
			return c.verifyStatuses(ctx, args[1:])
		case "findings":
			return c.verifyFindings(ctx, args[1:])
		case "stats":
			return c.verifyStats(ctx, args[1:])
		}
	}
	return c.verifyRun(ctx, args)
}

func (c *cli) verifyRun(ctx context.Context, args []string) error {
	begun := time.Now()
	flags, argv := args, []string(nil)
	for i, a := range args {
		if a == "--" {
			flags, argv = args[:i], args[i+1:]
			break
		}
	}
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	full, fresh, asJSON := fs.Bool("full", false, ""), fs.Bool("fresh", false, ""), fs.Bool("json", false, "")
	if err := fs.Parse(flags); err != nil || fs.NArg() > 0 || len(argv) == 0 {
		return verifyUsageErr()
	}
	if c.env("OVERSIRE_VERIFY") == "off" {
		return c.verifyDirect(ctx, argv)
	}
	if t := c.clientTarget(); t != "" {
		fmt.Fprintf(c.stderr(), "Verify: this CLI is a client of %s; the command runs directly on this machine.\n", t)
		return c.verifyDirect(ctx, argv)
	}
	dir, err := c.workdir()
	if err != nil {
		return err
	}
	if tool, hidden := verify.HidesExit(argv); hidden {
		fmt.Fprintf(c.stderr(), "Verify: this script hides the exit code of `%s`, so its pass is not cached. Keep the pipe outside: oversire verify -- %s ... | tail\n", tool, tool)
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	a, err := cl.post(ctx, checks.VerifyRequest{Argv: argv, Dir: dir, Env: envMap(os.Environ()), Full: *full, Fresh: *fresh, Session: c.env("OVERSIRE_SESSION"), Item: c.verifyItem()})
	if err != nil {
		return c.verifyUnsent(ctx, argv, err)
	}
	if a.Answer == checks.VerifyCached {
		return c.verifyCached(a, *asJSON)
	}
	return c.verifyFollow(ctx, cl, a, !*asJSON, begun)
}

// verifyItem gives the item of the session that asks, or "".
func (c *cli) verifyItem() string {
	if c.paths.Dir == "" {
		return ""
	}
	item, _ := c.ledger().Current(cmp.Or(c.agentSession().id, c.env("OVERSIRE_SESSION")))
	return item
}

// verifyUnsent ends a run that the daemon did not take. With no daemon or a slow one, the command runs directly.
func (c *cli) verifyUnsent(ctx context.Context, argv []string, err error) error {
	if ctx.Err() != nil {
		return &exitError{exitVerifyInterrupt, errors.New("Verify: stopped.")}
	}
	if errors.Is(err, errVerifySlow) {
		fmt.Fprintf(c.stderr(), "Verify: the daemon did not answer in %s; the command runs directly. %s\n", verifySubmitWait, verifyAsk)
		return c.verifyDirect(ctx, argv)
	}
	if errors.Is(err, session.ErrNoDaemon) {
		fmt.Fprintln(c.stderr(), "Verify: no daemon; the command runs directly. "+verifyAsk)
		return c.verifyDirect(ctx, argv)
	}
	var de *daemonError
	if errors.As(err, &de) && de.Status == http.StatusConflict {
		return err // the repo settings refuse the run: Verify is not broken
	}
	return verifyBroken(err)
}

func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			m[k] = v
		}
	}
	return m
}

func (c *cli) verifyCached(a checks.VerifyRunAnswer, asJSON bool) error {
	if asJSON {
		return c.ciJSON(a)
	}
	r := a.Run
	at := ""
	if r.EndedAt != nil {
		at = " at " + r.EndedAt.Local().Format("15:04")
	}
	fmt.Fprintf(c.stderr(), "Verify: passed on %s%s (%s), same input. Use --fresh to run again.\n", r.Machine, at, verifyDuration(r.DurationMs))
	return nil
}

// verifyFollow waits for the run. With stream, it prints the log while the run goes on. begun is the start of the command.
func (c *cli) verifyFollow(ctx context.Context, cl verifyClient, a checks.VerifyRunAnswer, stream bool, begun time.Time) error {
	id := a.Run.ID
	if stream && a.Run.Machine != "" && a.Run.Requester != "" && a.Run.Machine != a.Run.Requester {
		fmt.Fprintf(c.stderr(), "Verify: runs on %s.\n", a.Run.Machine)
	}
	if stream && a.Run.State == checks.VerifyQueued {
		c.tellQueue(ctx, cl)
	}
	var err error
	if stream {
		err = c.streamVerify(ctx, cl, id)
	} else {
		err = cl.waitDone(ctx, id)
	}
	if err != nil {
		if ctx.Err() != nil {
			cl.leave(id, a.Waiter)
			return &exitError{exitVerifyInterrupt, errors.New("Verify: stopped. The run stays for other requests.")}
		}
		return verifyBroken(err)
	}
	r, err := cl.run(ctx, id, 0)
	if err != nil {
		return verifyBroken(err)
	}
	c.reportVerify(ctx, r, begun)
	if !stream {
		if err := c.ciJSON(checks.VerifyRunAnswer{Run: r, Answer: a.Answer, Waiter: a.Waiter}); err != nil {
			return err
		}
		if r.State == checks.VerifyPassed {
			return nil
		}
		return &exitError{verifyExit(r), errSilent}
	}
	return c.verifyResult(r)
}

// tellQueue prints how many runs are ahead of a queued run.
func (c *cli) tellQueue(ctx context.Context, cl verifyClient) {
	if l, err := cl.load(ctx); err == nil {
		if n := l.Running + l.Queued - 1; n > 0 {
			fmt.Fprintf(c.stderr(), "Verify: queued (%d ahead)\n", n)
		}
	}
}

// streamVerify prints the log of a run until the run ends.
func (c *cli) streamVerify(ctx context.Context, cl verifyClient, id string) error {
	var after int64
	var told time.Time
	for {
		l, err := cl.log(ctx, id, after, 0, verifyLogWait)
		if err != nil {
			return err
		}
		_, _ = io.WriteString(c.out, l.Data)
		after = l.Next
		if !l.Done && l.Data == "" {
			c.tellStall(ctx, cl, id, &told)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(verifyIdle):
			}
		}
		if l.Done {
			return nil
		}
	}
}

// waitDone polls a run until it ends.
func (cl verifyClient) waitDone(ctx context.Context, id string) error {
	for {
		r, err := cl.run(ctx, id, verifyRunWait)
		if err != nil {
			return err
		}
		if r.State.Done() {
			return nil
		}
	}
}

// tellStall prints one line to stderr when the run has a new stall mark. told is the start of the last mark that it printed.
func (c *cli) tellStall(ctx context.Context, cl verifyClient, id string, told *time.Time) {
	r, err := cl.run(ctx, id, 0)
	if err != nil || !r.Stalled() || r.Stall.Since.Equal(*told) {
		return
	}
	*told = r.Stall.Since
	fmt.Fprintf(c.stderr(), "Verify: stalled on %s. %s\n", r.Machine, r.Stall.Hint)
}

// reportVerify reports the wait of a run: on another machine a remote span until the end, else the local queue
// when it is 1 s or more. A run that was queued before this command counts from the start of the command.
func (c *cli) reportVerify(ctx context.Context, r checks.VerifyRun, begun time.Time) {
	from := r.QueuedAt
	if begun.After(from) {
		from = begun
	}
	name := "oversire verify"
	if r.Tool != "" {
		name += " -- " + r.Tool
	}
	switch {
	case r.Machine != "" && r.Machine != r.Requester:
		if r.EndedAt != nil && r.EndedAt.After(from) {
			c.reportSpan(ctx, usage.SpanRemote, "verify", name, r.Machine, from, *r.EndedAt)
		}
	case r.StartedAt != nil && r.StartedAt.Sub(from) >= time.Second:
		c.reportSpan(ctx, usage.SpanMachine, "queue", name, "", from, *r.StartedAt)
	}
}

func verifyExit(r checks.VerifyRun) int {
	switch {
	case r.State == checks.VerifyPassed:
		return 0
	case r.State == checks.VerifyTimedOut:
		return exitVerifyTimedOut
	case r.State == checks.VerifyFailed && r.Exit != nil && *r.Exit > 0:
		return *r.Exit
	}
	return 1
}

func (c *cli) verifyResult(r checks.VerifyRun) error {
	switch r.State {
	case checks.VerifyPassed:
		return nil
	case checks.VerifyFailed:
		if r.Exit != nil && *r.Exit == 0 && r.Reason != "" {
			break
		}
		return &exitError{verifyExit(r), errSilent}
	}
	msg := "Verify: the run " + string(r.State) + "."
	if r.Reason != "" {
		msg = "Verify: " + r.Reason
	}
	if r.State == checks.VerifyError {
		return &exitError{verifyExit(r), verifyBroken(errors.New(msg))}
	}
	return &exitError{verifyExit(r), errors.New(msg)}
}

// verifyDirect runs the command with the stdio of this process, with no broker.
func (c *cli) verifyDirect(ctx context.Context, argv []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = c.in, c.out, c.stderr()
	if c.wd != "" {
		cmd.Dir = c.wd
	}
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ee):
		return &exitError{max(ee.ExitCode(), 1), errSilent}
	}
	return &exitError{127, err}
}

// verifyState gives the state column of a run. A stalled run is "running, stalled".
func verifyState(r checks.VerifyRun) string {
	if r.Stalled() {
		return "running, stalled"
	}
	return string(r.State)
}

func verifyDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Second {
		return "under 1s"
	}
	return d.Round(time.Second).String()
}

func (c *cli) verifyLs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify ls", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo, state := fs.String("repo", "", ""), fs.String("state", "", "")
	limit, asJSON := fs.Int("limit", 20, ""), fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *limit < 0 {
		return verifyUsageErr()
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	q := url.Values{"limit": {strconv.Itoa(*limit)}}
	if *repo != "" {
		q.Set("repo", *repo)
	}
	if *state != "" {
		q.Set("state", *state)
	}
	var page checks.VerifyRunsPage
	if err := cl.call(ctx, http.MethodGet, "/v1/verify/runs?"+q.Encode(), 0, nil, &page); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(page)
	}
	if len(page.Runs) == 0 {
		fmt.Fprintln(c.out, "No runs.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, r := range page.Runs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, verifyState(r), r.Repo, r.Tool, verifyDuration(r.DurationMs), r.QueuedAt.Local().Format("Jan 2 15:04"))
	}
	return tw.Flush()
}

// verifySlots shows or sets the slots and the take-remote switch of this machine.
func (c *cli) verifySlots(ctx context.Context, args []string) error {
	if slices.Equal(args, []string{"--all"}) {
		return c.verifyMachines(ctx)
	}
	slots, take, ok := verifySlotWords(args)
	if !ok {
		return verifyUsageErr()
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	var cur checks.VerifyMachineSettings
	if err := cl.call(ctx, http.MethodGet, "/v1/verify/machine", 0, nil, &cur); err != nil {
		return err
	}
	if slots > 0 || take != "" {
		if slots > 0 {
			cur.Slots = slots
		}
		if take != "" {
			cur.TakeRemote = take == "on"
		}
		if err := cl.call(ctx, http.MethodPut, "/v1/verify/machine", 0, cur, &cur); err != nil {
			return err
		}
	}
	state := "off"
	if cur.TakeRemote {
		state = "on"
	}
	fmt.Fprintf(c.out, "Verify: %d slots. Take runs from other machines: %s.\n", cur.Slots, state)
	return nil
}

// verifySlotWords reads [N] [--take-remote on|off]. 0 and "" are not given.
func verifySlotWords(args []string) (slots int, take string, ok bool) {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--take-remote" && i+1 < len(args):
			i++
			take = args[i]
		case strings.HasPrefix(a, "--take-remote="):
			take = strings.TrimPrefix(a, "--take-remote=")
		case slots == 0:
			n, err := strconv.Atoi(a)
			if err != nil || n < 1 {
				return 0, "", false
			}
			slots = n
		default:
			return 0, "", false
		}
	}
	return slots, take, take == "" || take == "on" || take == "off"
}

// verifyOrder shows or sets the machine order of the group. The daemon of the group home keeps it.
func (c *cli) verifyOrder(ctx context.Context, args []string) error {
	var asJSON, clear bool
	var machines []string
	for _, a := range args {
		switch {
		case a == "--json":
			asJSON = true
		case a == "--clear":
			clear = true
		case strings.HasPrefix(a, "-"):
			return verifyUsageErr()
		default:
			machines = append(machines, a)
		}
	}
	if clear && len(machines) > 0 {
		return verifyUsageErr()
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	return c.verifyPlacement(ctx, cl, asJSON, clear || len(machines) > 0, func(p *checks.VerifyPlacement) {
		p.Order = append([]string{}, machines...)
	})
}

// verifyPlace shows or sets which runs go to other machines.
func (c *cli) verifyPlace(ctx context.Context, args []string) error {
	var asJSON bool
	var place checks.VerifyPlace
	for _, a := range args {
		switch v := checks.VerifyPlace(a); {
		case a == "--json":
			asJSON = true
		case place == "" && (v == checks.VerifyPlaceHeavy || v == checks.VerifyPlaceAll || v == checks.VerifyPlaceNone):
			place = v
		default:
			return verifyUsageErr()
		}
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	return c.verifyPlacement(ctx, cl, asJSON, place != "", func(p *checks.VerifyPlacement) { p.Place = place })
}

// verifyPlacement reads the placement. With set, it applies change and sends the whole placement back.
func (c *cli) verifyPlacement(ctx context.Context, cl verifyClient, asJSON, set bool, change func(*checks.VerifyPlacement)) error {
	var p checks.VerifyPlacement
	if err := cl.call(ctx, http.MethodGet, "/v1/verify/placement", 0, nil, &p); err != nil {
		return err
	}
	if set {
		change(&p)
		if err := cl.call(ctx, http.MethodPut, "/v1/verify/placement", 0, checks.VerifyPlacement{Order: p.Order, Place: p.Place}, &p); err != nil {
			return err
		}
	}
	if asJSON {
		return c.printJSON(p)
	}
	order := "none (the old rule)"
	if len(p.Order) > 0 {
		order = strings.Join(p.Order, ", ")
	}
	fmt.Fprintf(c.out, "Verify order: %s. Send runs to other machines: %s.\n", order, p.Place)
	return nil
}

func (c *cli) verifyShow(ctx context.Context, args []string) error {
	w, ok := verifyShowWords(args)
	if !ok {
		return verifyUsageErr()
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	if w.log {
		return c.printVerifyLog(ctx, cl, w.id, w.tail)
	}
	r, err := cl.run(ctx, w.id, 0)
	if err != nil {
		return err
	}
	if w.asJSON {
		return c.ciJSON(r)
	}
	c.printVerifyRun(r)
	return nil
}

// verifyShowArgs is what `oversire verify show` asks for.
type verifyShowArgs struct {
	id          string
	log, asJSON bool
	tail        int64
}

// verifyShowWords reads RUN [--log [--tail BYTES]] [--json].
func verifyShowWords(args []string) (verifyShowArgs, bool) {
	var w verifyShowArgs
	var pos []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--log":
			w.log = true
		case "--json":
			w.asJSON = true
		case "--tail":
			i++
			if i < len(args) {
				w.tail, _ = strconv.ParseInt(args[i], 10, 64)
			}
			if w.tail <= 0 {
				return w, false
			}
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) != 1 || strings.HasPrefix(pos[0], "-") || w.tail > 0 && !w.log {
		return w, false
	}
	w.id = pos[0]
	return w, true
}

// printVerifyLog prints the log that the run has now. tail limits the first part.
func (c *cli) printVerifyLog(ctx context.Context, cl verifyClient, id string, tail int64) error {
	var after int64
	for {
		l, err := cl.log(ctx, id, after, tail, 0)
		if err != nil {
			return err
		}
		_, _ = io.WriteString(c.out, l.Data)
		after, tail = l.Next, 0
		if l.Done || l.Data == "" {
			return nil
		}
	}
}

func (c *cli) printVerifyRun(r checks.VerifyRun) {
	fmt.Fprintf(c.out, "run %s  %s  %s\n", r.ID, r.State, r.Repo)
	fmt.Fprintf(c.out, "tool %s  machine %s  duration %s\n", r.Tool, r.Machine, verifyDuration(r.DurationMs))
	if r.Command != "" {
		fmt.Fprintf(c.out, "command %s\n", r.Command)
	}
	if r.Key != "" {
		fmt.Fprintf(c.out, "key %s\n", r.Key[:min(len(r.Key), 12)])
	}
	if a := r.Answers; a != nil {
		fmt.Fprintf(c.out, "answers ran %d, shared %d, cached %d\n", a.Ran, a.Shared, a.Cached)
	}
	if r.Reason != "" {
		fmt.Fprintf(c.out, "reason %s\n", r.Reason)
	}
	if r.Stalled() {
		idle := time.Since(r.Stall.Since).Milliseconds()
		fmt.Fprintf(c.out, "stalled since %s (%s) on %s: %s\n", r.Stall.Since.Local().Format("15:04"), verifyDuration(idle), r.Machine, r.Stall.Hint)
	}
	for _, t := range r.FailedTests {
		fmt.Fprintf(c.out, "failed %s\n", t)
	}
}

// verifyAgain runs the command of an ended run again, and follows it as `verify -- <command>` does.
func (c *cli) verifyAgain(ctx context.Context, args []string) error {
	begun := time.Now()
	var in checks.VerifyAgain
	var pos []string
	for _, a := range args {
		switch a {
		case "--fresh":
			in.Fresh = true
		case "--full":
			in.Full = true
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) != 1 || strings.HasPrefix(pos[0], "-") {
		return verifyUsageErr()
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	var a checks.VerifyRunAnswer
	if err := cl.call(ctx, http.MethodPost, "/v1/verify/runs/"+url.PathEscape(pos[0])+"/again", verifySubmitWait, in, &a); err != nil {
		return err
	}
	if a.Answer == checks.VerifyCached {
		return c.verifyCached(a, false)
	}
	return c.verifyFollow(ctx, cl, a, true, begun)
}

// verifyMachines prints the load of each machine of the group.
func (c *cli) verifyMachines(ctx context.Context) error {
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	var out checks.VerifyMachines
	if err := cl.call(ctx, http.MethodGet, "/v1/verify/machines", verifyRunWait, nil, &out); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "MACHINE\tSTATE\tSLOTS\tRUNNING\tQUEUED\tTAKES REMOTE")
	for _, m := range out.Machines {
		l := m.Load
		if l == nil {
			fmt.Fprintf(tw, "%s\toffline\t-\t-\t-\t-\n", m.Machine)
			continue
		}
		takes := "off"
		switch {
		case l.Refuses != "":
			takes = "no: " + l.Refuses
		case l.TakeRemote:
			takes = "on"
		}
		fmt.Fprintf(tw, "%s\tonline\t%d\t%d\t%d\t%s\n", m.Machine, l.Slots, l.Running, l.Queued, takes)
	}
	return tw.Flush()
}

func (c *cli) verifyCancel(ctx context.Context, args []string) error {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return verifyUsageErr()
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	var r checks.VerifyRun
	if err := cl.call(ctx, http.MethodPost, "/v1/verify/runs/"+url.PathEscape(args[0])+"/cancel", 15*time.Second, struct{}{}, &r); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "run %s: %s\n", r.ID, r.State)
	return nil
}

// verifyStats prints the use of Verify on the home daemon.
func (c *cli) verifyStats(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify stats", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	days, org, asJSON := fs.Int("days", 7, ""), fs.String("org", "", ""), fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return verifyUsageErr()
	}
	n, err := statsDays(*days)
	if err != nil {
		return err
	}
	q := url.Values{"days": {n}}
	if *org != "" {
		q.Set("org", *org)
	}
	cl, err := c.verifyClient()
	if err != nil {
		return err
	}
	var s checks.VerifyStats
	if err := cl.call(ctx, http.MethodGet, "/v1/verify/stats?"+q.Encode(), 0, nil, &s); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(s)
	}
	return c.printVerifyStats(s)
}

// printVerifyStats prints the use of Verify as text.
func (c *cli) printVerifyStats(s checks.VerifyStats) error {
	fmt.Fprintf(c.out, "Verify in the last %d days: %d requests, %d ran, %d cached, %d shared, %.0f min saved.\n",
		s.Days, s.Requests, s.Ran, s.Cached, s.Shared, s.SavedSeconds/60)
	fmt.Fprintf(c.out, "Before that: %d requests, %d ran, %d cached, %d shared.\n", s.Previous.Requests, s.Previous.Ran, s.Previous.Cached, s.Previous.Shared)
	w := s.Waits
	fmt.Fprintf(c.out, "Waits: median %.0f s, p90 %.0f s, %d over 5 min, peak queue %d.\n", w.MedianSeconds, w.P90Seconds, w.Over5Min, w.PeakQueue)
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "\nMACHINE\tSLOTS USED")
	for _, sl := range s.Slots {
		fmt.Fprintf(tw, "%s\t%.1f of %d\n", sl.Machine, sl.Used, sl.Total)
	}
	fmt.Fprintln(tw, "\nREPO\tREQUESTS\tCACHED\tMEDIAN S\tMAP")
	for _, r := range s.Repos {
		fmt.Fprintf(tw, "%s\t%d\t%.0f%%\t%.0f\t%s\n", r.Repo, r.Requests, r.CachedRate*100, r.MedianSeconds, r.MapKind)
	}
	if err := tw.Flush(); err != nil || s.Bypass == nil {
		return err
	}
	return c.printVerifyBypass(*s.Bypass)
}

// printVerifyBypass prints what the agents ran out of Verify.
func (c *cli) printVerifyBypass(b checks.VerifyBypass) error {
	all, share := b.Verified+b.Local, 0.0
	if all > 0 {
		share = float64(b.Verified) / float64(all) * 100
	}
	fmt.Fprintf(c.out, "\nAgents: %d test and build commands, %d through Verify (%.0f%%), %d local, %d of them with %s. The gate refused %d.\n",
		all, b.Verified, share, b.Local, b.Escapes, verify.Escape, b.Refused)
	if b.HookBypasses > 0 {
		fmt.Fprintf(c.out, "Git commands that skip the git hooks: %d.\n", b.HookBypasses)
	}
	if b.UnseenTurns > 0 {
		fmt.Fprintf(c.out, "The hooks did not see %d agent turns in Orca. Run `oversire hooks status`.\n", b.UnseenTurns)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	for _, list := range []struct {
		head, empty string
		rows        []checks.VerifyBypassRow
	}{{"AGENT", "(unknown)", b.Agents}, {"REPO", "(no repo)", b.Repos}} {
		fmt.Fprintf(tw, "\n%s\tVERIFY\tLOCAL\tESCAPES\tHOOKS\tREFUSED\tNOT SEEN\n", list.head)
		for _, r := range list.rows {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%d\n", cmp.Or(r.Name, list.empty), r.Verified, r.Local, r.Escapes, r.HookBypasses, r.Refused, r.UnseenTurns)
		}
	}
	return tw.Flush()
}

// verifyHelp is the part of the main usage text for verify.
const verifyHelp = `  oversire verify [--full] [--fresh] [--json] -- CMD   run a test command through the Verify broker (queue, one run for each key, cached pass)
  oversire verify ls [--repo OWNER/NAME] [--state STATE] [--limit N] [--json]
                                                       list the runs of the ledger
  oversire verify show RUN [--log [--tail BYTES]] [--json]  show a run or its log
  oversire verify again RUN [--fresh] [--full]         run the command of an ended run again, in its folder
  oversire verify cancel RUN                           cancel a run
  oversire verify slots [N] [--take-remote on|off]     show or set the slots of this machine
  oversire verify slots --all                          show the slots and the runs of each machine of the group
  oversire verify order [MACHINE...] [--clear] [--json]
                                                       show or set the machine order of the group for Verify runs
  oversire verify place [heavy|all|none] [--json]      show or set which runs go to other machines
  oversire verify repo [--repo R] [--push-check warn|block|off] [--cover JOB=[DIR:]CMD]... [--uncover JOB] [--env NAME]... [--link OWNER/NAME|../DIR|none]... [--prepare CMD|none] [--pin TOOL@VERSION|none]... [--unpin TOOL]... [--wrap PATH|none]... [--unwrap PATH]... [--os any|mac|linux|windows[,...]|none] [--json]
                                                       show or change the settings of a repo
  oversire verify statuses [REF] [--repo R] [--json]   list the commit statuses that OverSire posted
  oversire verify push-check <remote> <url> | status [--json]
                                                       the pre-push hook: check each pushed tree for a full pass, or show the hook of each repo
  oversire verify findings [--state S]... [--repo R]... [--json]  list the CI waste that the daemon found
  oversire verify findings show ID | ignore ID --reason R [--days N|--always] | state ID STATE | run
  oversire verify findings rank [--json]  rank the findings and write the What changed note with the AI again
  oversire verify findings fix ID [--mode item|session] [--project P]  make an item for a finding, and start the Fix runbook (not for agents)
  oversire verify stats [--days 7|30] [--json]         show the use of Verify: requests, cache hits, saved time, waits
`
