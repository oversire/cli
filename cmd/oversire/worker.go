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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/code/wtgroup"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/worker"
	sessionbook "github.com/oversire/cli/internal/session"
)

const workerUsage = `usage:
  oversire worker start <KEY> (--harness H | --agent A) [--model M] [--dir D] [--plan FILE] [--session ID] [--budget-time 3h] [--run R] [--machine M] [--root PATH]
  oversire worker read <id or KEY> [--reader NAME] [--limit N] [--json]
  oversire worker wait (<id or KEY> | --run R) [--reader NAME] [--timeout 8m]
  oversire worker brief <id or KEY>
  oversire worker send <id or KEY> "<text>"
  oversire worker answer <id or KEY> --permission P --allow|--deny
  oversire worker answer <id or KEY> --question Q "<text>"
  oversire worker interrupt <id or KEY>
  oversire worker escalate <id or KEY> ["<question>"]
  oversire worker stop <id or KEY>
  oversire worker done --verdict done|blocked [--note "<text>"] [--report-file FILE]   (the worker runs it, in its group)

Exit codes of start: 0 started or live, 1 failed, 2 usage, 3 no daemon, 4 held by the pace.`

// worker drives the worker sessions of the daemon, through the loopback API.
func (c *cli) worker(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(workerUsage)}
	}
	switch args[0] {
	case "read":
		return c.workerRead(ctx, args[1:])
	case "wait":
		return c.workerWait(ctx, args[1:])
	case "brief":
		return c.workerBrief(ctx, args[1:])
	case "start":
		return c.workerStart(ctx, args[1:])
	case "done":
		return c.workerDone(ctx, args[1:])
	case "escalate":
		return c.workerEscalate(ctx, args[1:])
	case "send":
		return c.workerSend(ctx, args[1:])
	case "answer":
		return c.workerAnswer(ctx, args[1:])
	case "interrupt":
		return c.workerAction(ctx, "interrupt", args[1:], "Interrupted the worker.")
	case "stop":
		return c.workerAction(ctx, "stop", args[1:], "Stopped the worker.")
	}
	return &exitError{2, errors.New(workerUsage)}
}

// Exit codes of worker wait. 0 is a wake, 3 is the end of the timeout.
const exitWaitTimeout = 3

// The other exit codes of a worker command that need a daemon. 3: no daemon answers. 4: the pace holds the start.
const (
	exitNoDaemon = 3
	exitPaceHeld = 4
)

// startErr gives exit 3 when no daemon answers, as limitsErr does for limits.
func startErr(err error) error {
	if errors.Is(err, sessionbook.ErrNoDaemon) {
		return &exitError{exitNoDaemon, err}
	}
	return err
}

// heldMessage is the text of a start that the pace holds: the hold, and when to start again.
func heldMessage(h pace.PaceHold, now time.Time) string {
	again := "Start again later."
	if h.Until != nil {
		at := h.Until.In(time.Local)
		clock := at.Format("15:04")
		if at.Format("2006-01-02") != now.In(time.Local).Format("2006-01-02") {
			clock = at.Format("Mon 2 Jan 15:04")
		}
		again = "Start again after " + clock + "."
	}
	return "Held by the pace: " + strings.TrimSuffix(h.Text, ".") + ". " + again
}

// waitFloor is the least time between two wait calls that answer none.
var waitFloor = time.Second

// The longest timeout of worker wait. A Bash call of an agent stops after 10 min.
const (
	defaultWaitTimeout = 8 * time.Minute
	maxWaitTimeout     = 9 * time.Minute
)

// workerRef parses the flags of fs and the id of the worker, which stands before or after the flags.
func workerRef(fs *flag.FlagSet, args []string) (string, error) {
	var ref string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		ref, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return "", &exitError{2, err}
	}
	if ref == "" && fs.NArg() == 1 {
		ref = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return "", &exitError{2, errors.New(workerUsage)}
	}
	return ref, nil
}

func workerPath(ref string) string { return "/v1/workers/" + url.PathEscape(ref) }

// workerRead prints the turns after the cursor of the reader, then moves the cursor.
// When the print fails, the cursor stays.
func (c *cli) workerRead(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker read", flag.ContinueOnError)
	fs.SetOutput(c.out)
	reader := fs.String("reader", "overseer", "the name of the reader; each reader has its own cursor")
	limit := fs.Int("limit", 0, "the most turns to read; 0 is the daemon default")
	asJSON := fs.Bool("json", false, "print the raw turns as JSON")
	ref, err := workerRef(fs, args)
	if err != nil {
		return err
	}
	if ref == "" || *reader == "" || *limit < 0 {
		return &exitError{2, errors.New(workerUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	return c.showRead(ctx, d, ref, *reader, *limit, *asJSON)
}

// showRead reads the new turns, prints them and moves the cursor.
func (c *cli) showRead(ctx context.Context, d daemonClient, ref, reader string, limit int, asJSON bool) error {
	r, err := fetchRead(ctx, d, ref, reader, limit)
	if err != nil {
		return err
	}
	if asJSON {
		err = json.NewEncoder(c.out).Encode(r.Turns)
	} else {
		err = worker.Fold{}.Write(c.out, r)
	}
	if err != nil {
		return err
	}
	return d.call(ctx, "PUT", workerPath(ref)+"/cursors/"+url.PathEscape(reader), worker.Cursor{Seq: r.Next}, nil)
}

// fetchRead gets the new turns of the reader. It does not move the cursor.
func fetchRead(ctx context.Context, d daemonClient, ref, reader string, limit int) (worker.Read, error) {
	q := url.Values{"reader": {reader}}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var r worker.Read
	err := d.call(ctx, "GET", workerPath(ref)+"/read?"+q.Encode(), nil, &r)
	return r, err
}

// workerWait blocks until the worker needs an action, then prints the new turns as worker read
// does. The daemon holds each call for at most 25 s, so the loop calls it again. At the timeout
// it prints the header of the unread turns and exits with 3.
// With --run it waits on each session worker of the run that works or is parked: the first wake
// wins, and the ticket key comes before the read. A worker on another machine has no record here:
// the command reads the run until its ticket leaves working, then prints the new state of the ticket.
func (c *cli) workerWait(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker wait", flag.ContinueOnError)
	fs.SetOutput(c.out)
	reader := fs.String("reader", "overseer", "the name of the reader; each reader has its own cursor")
	timeout := fs.Duration("timeout", defaultWaitTimeout, "the longest wait, up to "+maxWaitTimeout.String())
	run := fs.String("run", "", "the conductor run: wait on each session worker of the run that works or is parked")
	ref, err := workerRef(fs, args)
	if err != nil {
		return err
	}
	if (ref == "") != (*run != "") || *reader == "" || *timeout <= 0 || *timeout > maxWaitTimeout {
		return &exitError{2, errors.New(workerUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	deadline := time.Now().Add(*timeout)
	got := waited{ref: ref}
	if *run != "" {
		if got, err = c.waitRun(ctx, d, *run, *reader, deadline); err != nil {
			return err
		}
		if got.ref == "" && got.text == "" {
			fmt.Fprintf(c.out, "No session worker of the run %s works or is parked.\n", *run)
			return nil
		}
	} else if got.wake, err = c.waitOne(ctx, d, ref, *reader, deadline); err != nil {
		return err
	}
	return c.workerWoke(ctx, d, got, *reader)
}

// workerWoke prints the end of a wait: the new state, the header of the unread turns at the timeout, or the read.
func (c *cli) workerWoke(ctx context.Context, d daemonClient, got waited, reader string) error {
	if got.text != "" {
		// A worker on another machine has no turns here: the run says its new state, or that it works on.
		fmt.Fprintf(c.out, "%s\n%s\n", got.key, got.text)
		if got.wake.Reason == worker.WakeNone {
			return &exitError{exitWaitTimeout, errSilent}
		}
		return nil
	}
	if got.wake.Reason == worker.WakeNone {
		// The header of a read shows the unread turns. The wake header has no reader.
		r, err := fetchRead(ctx, d, got.ref, reader, worker.MaxLimit)
		if err != nil {
			return err
		}
		if got.key != "" {
			fmt.Fprintln(c.out, got.key)
		}
		if err := (worker.Fold{}).WriteHeader(c.out, r.Header); err != nil {
			return err
		}
		return &exitError{exitWaitTimeout, errSilent}
	}
	if got.wake.Reason == worker.WakeStall {
		fmt.Fprintln(c.out, "Stalled: the worker made no turn for too long.")
	}
	if got.key != "" {
		fmt.Fprintln(c.out, got.key)
	}
	return c.showRead(ctx, d, got.ref, reader, 0, false)
}

// waited is the end of the wait on one worker of a run. text is the new state of a worker on another machine,
// which has no session here.
type waited struct {
	key, ref, text string
	wake           worker.Wake
	err            error
}

// waitRun waits on each session worker of the run that works or is parked. The first answer wins: a wake, or an
// error. When each wait ends at the deadline, it gives the first of them. An empty ref means that no session worker
// of the run works or is parked. A worker on another machine has no record here: the run says when it reports.
func (c *cli) waitRun(ctx context.Context, d daemonClient, run, reader string, deadline time.Time) (waited, error) {
	var r conduct.ConductRun
	if err := d.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(run), nil, &r); err != nil {
		return waited{}, conductErr(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan waited, len(r.Tickets))
	waiting := 0
	for _, w := range r.Tickets {
		if w.Kind != conduct.ConductSession || w.Session == "" {
			continue
		}
		if w.Machine != "" {
			// A parked worker on another machine stays so until the conductor continues it there.
			if w.State == conduct.WorkerWorking {
				waiting++
				go func() {
					x, err := c.waitRemote(ctx, d, run, w.Key, w.Machine, deadline)
					x.err = err
					results <- x
				}()
			}
			continue
		}
		if w.State == conduct.WorkerWorking || w.State == conduct.WorkerParked {
			waiting++
			go func() {
				wake, err := c.waitOne(ctx, d, w.Session, reader, deadline)
				results <- waited{key: w.Key, ref: w.Session, wake: wake, err: err}
			}()
		}
	}
	first := waited{}
	for range waiting {
		x := <-results
		if x.err != nil || x.wake.Reason != worker.WakeNone {
			return x, x.err
		}
		if first.ref == "" && first.text == "" {
			first = x
		}
	}
	return first, nil
}

// waitRemote waits until a worker of the run on another machine stops working, or the deadline comes. The reason
// is done at a new state of the ticket (reported, blocked or something else); at the deadline it is none, and the
// text says that the worker works on.
func (c *cli) waitRemote(ctx context.Context, d daemonClient, run, key, machine string, deadline time.Time) (waited, error) {
	path := "/v1/runs/" + url.PathEscape(run)
	for {
		var r conduct.ConductRun
		if err := d.call(ctx, http.MethodGet, path, nil, &r); err != nil {
			return waited{}, conductErr(err)
		}
		if i := slices.IndexFunc(r.Tickets, func(w conduct.ConductWorker) bool { return w.Key == key }); i >= 0 && r.Tickets[i].State != conduct.WorkerWorking {
			w := r.Tickets[i]
			x := waited{key: key, wake: worker.Wake{Reason: worker.WakeDone}}
			switch w.State {
			case conduct.WorkerReported:
				x.text = key + " reported done on " + machine + "."
			case conduct.WorkerBlocked:
				x.text = key + " reported blocked on " + machine + "."
			case conduct.WorkerParked:
				x.text = fmt.Sprintf("%s is parked on %s until %s.", key, machine, c.clockTime(w.Until))
			default:
				x.text = fmt.Sprintf("%s is %s on %s.", key, w.State, machine)
			}
			return x, nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return waited{key: key, text: fmt.Sprintf("The worker works on %s.", machine), wake: worker.Wake{Reason: worker.WakeNone}}, nil
		}
		// A call that answers none at once must not spin.
		select {
		case <-ctx.Done():
			return waited{}, ctx.Err()
		case <-time.After(min(waitFloor, left)):
		}
	}
}

// waitOne blocks until the worker needs an action or the deadline comes. The reason is none at the deadline.
func (c *cli) waitOne(ctx context.Context, d daemonClient, ref, reader string, deadline time.Time) (worker.Wake, error) {
	var last worker.Wake
	for {
		left := time.Until(deadline).Round(time.Millisecond)
		if left <= 0 {
			return last, nil
		}
		q := url.Values{"max": {min(left, worker.MaxWait).String()}}
		began := time.Now()
		if err := d.call(ctx, "GET", workerPath(ref)+"/wait?"+q.Encode(), nil, &last); err != nil {
			return worker.Wake{}, err
		}
		if last.Reason != worker.WakeNone {
			return last, nil
		}
		// A call that answers none at once must not spin.
		if gap := waitFloor - time.Since(began); gap > 0 {
			select {
			case <-ctx.Done():
				return worker.Wake{}, ctx.Err()
			case <-time.After(min(gap, time.Until(deadline))):
			}
		}
	}
}

// workerBrief prints the summary of a run for a new overseer.
func (c *cli) workerBrief(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker brief", flag.ContinueOnError)
	fs.SetOutput(c.out)
	ref, err := workerRef(fs, args)
	if err != nil {
		return err
	}
	if ref == "" {
		return &exitError{2, errors.New(workerUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var b worker.Brief
	if err := d.call(ctx, "GET", workerPath(ref)+"/brief", nil, &b); err != nil {
		return err
	}
	return worker.Fold{}.WriteBrief(c.out, b)
}

// workerParse parses fs with the flags and the arguments in any order. It gives the arguments.
func workerParse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, &exitError{2, err}
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// workerStartCall is one call of worker start.
type workerStartCall struct {
	key, harness, agent, model, dir, plan, session, run, machine, root string
	budget                                                             time.Duration
	remote                                                             bool
	account, effort                                                    string // of the OverSire agent
}

func (c *cli) workerStartParse(args []string) (*workerStartCall, error) {
	a := &workerStartCall{}
	fs := flag.NewFlagSet("worker start", flag.ContinueOnError)
	fs.SetOutput(c.out)
	fs.StringVar(&a.harness, "harness", "", "the agent CLI of the worker, for example codex")
	fs.StringVar(&a.agent, "agent", "", "the OverSire agent of the worker: it gives the CLI, the model, the effort and the account")
	fs.StringVar(&a.model, "model", "", "the model of the worker")
	fs.StringVar(&a.dir, "dir", "", "the folder of the worker; the default is the worktree group .wt/<key> of the workspace, or the group of the run; not for a worker on another machine")
	fs.StringVar(&a.plan, "plan", "", "the file with the plan of the worker; the default in a run is <Files>/prompts/<KEY>.md")
	fs.StringVar(&a.session, "session", c.agentSession().id, "the session id of the overseer")
	fs.DurationVar(&a.budget, "budget-time", worker.DefaultBudget, "the time budget of the worker")
	fs.StringVar(&a.run, "run", "", "the conductor run of the ticket; the ticket is in the state starting")
	fs.StringVar(&a.machine, "machine", c.machine(), "the machine of the worker; another machine of the group needs --run and a run that lists it")
	fs.StringVar(&a.root, "root", "", "the workspace root on the other machine; the default is the root of the run")
	pos, err := workerParse(fs, args)
	if err != nil {
		return nil, err
	}
	a.remote = a.machine != c.machine()
	if len(pos) != 1 || (a.harness != "" && a.agent != "") || a.budget <= 0 || a.root != "" && !a.remote {
		return nil, &exitError{2, errors.New(workerUsage)}
	}
	if a.session == "" {
		return nil, &exitError{2, errors.New("Give the session id of the overseer with --session, or set CLAUDE_CODE_SESSION_ID, CODEX_THREAD_ID or OPENCODE_SESSION_ID.")}
	}
	if a.remote && (a.run == "" || a.dir != "") {
		return nil, &exitError{2, errors.New("A worker on another machine is a worker of a run: give --run. Give no --dir: the folder is <root>/.wt/<key> on that machine.")}
	}
	a.key = strings.ToUpper(pos[0])
	return a, nil
}

// workerStartTicket reads the run of the call and its ticket, which must be starting. With no --run, both are empty.
func (c *cli) workerStartTicket(ctx context.Context, d daemonClient, a *workerStartCall) (conduct.ConductRun, conduct.ConductWorker, error) {
	var run conduct.ConductRun
	var none conduct.ConductWorker
	if a.run == "" {
		return run, none, nil
	}
	if err := d.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(a.run), nil, &run); err != nil {
		return run, none, conductErr(err)
	}
	i := slices.IndexFunc(run.Tickets, func(t conduct.ConductWorker) bool { return t.Key == a.key })
	if i < 0 {
		return run, none, &exitError{1, fmt.Errorf("The run %s has no ticket %s.", run.ID, a.key)}
	}
	w := run.Tickets[i]
	if w.State != conduct.WorkerStarting {
		return run, none, &exitError{1, fmt.Errorf("%s is %s in the run %s. Run conduct next first.", a.key, w.State, run.ID)}
	}
	if a.agent == "" && a.harness == "" {
		a.agent = run.Agent
	}
	return run, w, nil
}

// workerStartAgent takes the CLI, the model, the effort and the account of the agent. The call must end with a CLI.
func (c *cli) workerStartAgent(ctx context.Context, d daemonClient, a *workerStartCall) error {
	if a.agent != "" {
		var v agentdef.AgentView
		if err := d.call(ctx, http.MethodGet, "/v1/agents/"+url.PathEscape(a.agent), nil, &v); err != nil {
			return agentErr(err)
		}
		a.harness, a.account, a.effort = v.Def.CLI, v.Def.Account, v.Def.Effort
		if a.model == "" {
			a.model = v.Def.Model
		}
		if a.harness == "" {
			return &exitError{1, fmt.Errorf("The agent %s has no CLI. Give --harness.", a.agent)}
		}
	}
	if a.harness == "" {
		return &exitError{2, errors.New(workerUsage)}
	}
	return nil
}

// workerFolder gives the folder of a worker on this machine: --dir, else the group of the run, else .wt/<key>.
func (c *cli) workerFolder(a *workerStartCall, wd, group string) string {
	folder := cmp.Or(a.dir, group)
	switch {
	case folder == "":
		return filepath.Join(c.sweepRoot(), ".wt", strings.ToLower(a.key))
	case !filepath.IsAbs(folder):
		return filepath.Join(wd, folder)
	}
	return folder
}

// workerPlan reads the plan file: --plan, else the prompt of the ticket in the files of the run. No file is no plan.
func workerPlan(a *workerStartCall, wd, files string) (string, error) {
	file := a.plan
	if file == "" && files != "" {
		file = filepath.Join(files, "prompts", a.key+".md")
	}
	if file == "" {
		return "", nil
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(wd, file)
	}
	b, err := os.ReadFile(file)
	return string(b), err
}

// workerPost asks the daemon to start the worker. It reads the body of a 409 itself: a hold of the pace comes in it.
func (c *cli) workerPost(ctx context.Context, d daemonClient, req worker.StartRequest) (worker.Started, error) {
	var got worker.Started
	body, err := json.Marshal(req)
	if err != nil {
		return got, err
	}
	resp, err := d.do(ctx, "POST", "/v1/workers", body)
	if err != nil {
		return got, startErr(d.noAnswer())
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var held worker.HeldReply
	if resp.StatusCode == http.StatusConflict && json.Unmarshal(data, &held) == nil && held.Held.Account != "" {
		fmt.Fprintln(c.out, heldMessage(held.Held, time.Now()))
		return got, &exitError{exitPaceHeld, errSilent}
	}
	if resp.StatusCode/100 != 2 {
		return got, startErr(d.statusError(resp, data))
	}
	if err := json.Unmarshal(data, &got); err != nil {
		return got, fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	return got, nil
}

// workerStart starts the worker session of an item. The overseer runs it.
// With --run, the item is a ticket of a conductor run that starts: the folder, the plan and the agent come
// from the run, and the run learns the session (OVERSIRE-1156).
// With --machine M and --run, the worker runs on another machine of the group that the run lists: the daemon of M
// fetches the run branch, makes the group there and starts the session. The group of the ticket on this machine
// goes first, so that the branch of the ticket can come back here (OVERSIRE-1158).
func (c *cli) workerStart(ctx context.Context, args []string) error {
	a, err := c.workerStartParse(args)
	if err != nil {
		return err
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
	run, ticket, err := c.workerStartTicket(ctx, d, a)
	if err != nil {
		return err
	}
	if err := c.workerStartAgent(ctx, d, a); err != nil {
		return err
	}
	if a.remote {
		return c.workerStartThere(ctx, d, run, ticket, a.machine, cmp.Or(a.root, run.Root), a.harness, a.model, a.effort, a.account, a.session)
	}
	folder := c.workerFolder(a, wd, ticket.Group)
	text, err := workerPlan(a, wd, run.Files)
	if err != nil {
		return err
	}
	got, err := c.workerPost(ctx, d, worker.StartRequest{Key: a.key, Harness: a.harness, Model: a.model, Effort: a.effort, Dir: folder, Plan: text,
		Overseer: a.session, Budget: a.budget, Account: a.account, Run: a.run})
	if err != nil {
		return err
	}
	if a.run != "" {
		p := conduct.ConductWorkerPatch{State: conduct.WorkerWorking, Kind: conduct.ConductSession, Session: got.Record.Session, Harness: a.harness, Model: a.model, Account: a.account}
		if err := d.call(ctx, http.MethodPatch, "/v1/runs/"+url.PathEscape(a.run)+"/workers/"+url.PathEscape(a.key), p, nil); err != nil {
			return conductErr(err)
		}
	}
	if got.Reused {
		fmt.Fprintf(c.out, "The worker %s for %s is live. You oversee it now.\n", got.Record.Session, a.key)
		return nil
	}
	fmt.Fprintf(c.out, "Started the worker %s for %s in %s.\n", got.Record.Session, a.key, folder)
	return nil
}

// workerStartThere starts the session worker of a ticket of a run on another machine of the group. The run grants
// the machine (workerMachines). The prompt is rendered again with the paths of that machine, the group of the ticket
// on this machine goes, then the daemon asks the daemon of that machine (POST /v1/conduct/remote-workers), and
// the run learns the session, the machine and the root.
func (c *cli) workerStartThere(ctx context.Context, d daemonClient, run conduct.ConductRun, w conduct.ConductWorker, machine, root, harness, model, effort, account, session string) error {
	if !slices.Contains(run.WorkerMachines, machine) {
		return &exitError{1, fmt.Errorf("The run %s does not let workers run on %s. Start the run with --worker-machines %s.", run.ID, machine, machine)}
	}
	item := startItem(run, w)
	folder := filepath.Join(root, ".wt", strings.ToLower(w.Key))
	// The worker cannot read the run folder from that machine.
	prompt, err := c.workerPrompt(ctx, c.newAppFlags("worker start"), run, item, folder, true)
	if err != nil {
		return err
	}
	if _, err := wtgroup.New(proc.Local{}).RemoveMixed(ctx, run.Root, w.Group, item.Repos, w.Branch, run.Branch); err != nil {
		return &exitError{1, err}
	}
	var got conduct.RemoteStarted
	body := conduct.RemoteWorker{RemoteStart: conduct.RemoteStart{Run: run.ID, Key: w.Key, Root: root, Harness: harness, Model: model, Effort: effort, Account: account,
		Prompt: prompt, Overseer: session}, Machine: machine}
	if err := d.call(ctx, http.MethodPost, "/v1/conduct/remote-workers", body, &got); err != nil {
		return conductErr(err)
	}
	p := conduct.ConductWorkerPatch{State: conduct.WorkerWorking, Kind: conduct.ConductSession, Session: got.Session, Harness: harness, Model: model, Account: account,
		Machine: machine, Root: root}
	if err := d.call(ctx, http.MethodPatch, "/v1/runs/"+url.PathEscape(run.ID)+"/workers/"+url.PathEscape(w.Key), p, nil); err != nil {
		return conductErr(err)
	}
	fmt.Fprintf(c.out, "Started the worker %s for %s on %s in %s.\n", got.Session, w.Key, machine, folder)
	return nil
}

// workerVerdict is one call of worker done.
type workerVerdict struct{ key, verdict, note, report string }

func (c *cli) workerDoneParse(args []string) (workerVerdict, error) {
	var v workerVerdict
	fs := flag.NewFlagSet("worker done", flag.ContinueOnError)
	fs.SetOutput(c.out)
	fs.StringVar(&v.verdict, "verdict", "", "done or blocked")
	fs.StringVar(&v.note, "note", "", "one line for the overseer (300 characters at most)")
	fs.StringVar(&v.report, "report-file", "", "the JSON report of a worker of a run; a ticket of an open run needs it")
	pos, err := workerParse(fs, args)
	if err != nil {
		return v, err
	}
	if len(pos) > 0 || (v.verdict != "done" && v.verdict != "blocked") {
		return v, &exitError{2, errors.New(workerUsage)}
	}
	wd, err := c.workdir()
	if err != nil {
		return v, err
	}
	_, name, ok := sessionbook.GroupOf(wd)
	if !ok {
		return v, &exitError{2, errors.New("Run the command in a worktree group .wt/<key>.")}
	}
	v.key = strings.ToUpper(name)
	if r := []rune(v.note); len(r) > 300 {
		v.note = string(r[:300])
	}
	return v, nil
}

// workerReport checks the report file and sends it to the open run of the ticket, the first of runs.
func (c *cli) workerReport(ctx context.Context, d daemonClient, v workerVerdict, runs []conduct.ConductRun) error {
	if len(runs) > 0 && v.report == "" {
		return &exitError{2, fmt.Errorf("Give --report-file: %s is a ticket of the open run %s.", v.key, runs[0].ID)}
	}
	if v.report == "" {
		return nil
	}
	b, err := os.ReadFile(v.report)
	if err != nil {
		return err
	}
	var rep conduct.ConductReport
	if err := app.Decode(b, &rep); err != nil {
		return &exitError{2, fmt.Errorf("The file %s is not a report: %v", v.report, err)}
	}
	rep.Verdict, rep.Note = v.verdict, v.note
	if len(runs) == 0 {
		return nil
	}
	path := "/v1/runs/" + url.PathEscape(runs[0].ID) + "/workers/" + url.PathEscape(v.key)
	if err := d.call(ctx, http.MethodPost, path+"/report", rep, nil); err != nil {
		return conductErr(err)
	}
	return nil
}

// workerDone reports the end of the work. The worker agent runs it in its worktree group.
// A worker of a run reports with a JSON file: the report goes to the run, then the worker session of the key
// gets the verdict (OVERSIRE-1156).
func (c *cli) workerDone(ctx context.Context, args []string) error {
	v, err := c.workerDoneParse(args)
	if err != nil {
		return err
	}
	// The daemon learns the actor from the agent header: the rows of the report name the worker.
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	var runs []conduct.ConductRun
	if err := d.call(ctx, http.MethodGet, "/v1/runs?open=1&worker="+url.QueryEscape(v.key), nil, &runs); err != nil {
		return conductErr(err)
	}
	if err := c.workerReport(ctx, d, v, runs); err != nil {
		return err
	}
	// A subagent of a conductor has no worker session: the 404 of its done route is fine.
	body := map[string]string{"verdict": v.verdict, "note": v.note}
	if err := d.call(ctx, http.MethodPost, workerPath(v.key)+"/done", body, nil); err != nil {
		var de *daemonError
		if !errors.As(err, &de) || de.Status != http.StatusNotFound {
			return err
		}
	}
	next := ""
	if len(runs) > 0 {
		next = " The conductor reads the report."
		if v.verdict == "done" {
			next = " The conductor merges."
		}
	}
	fmt.Fprintf(c.out, "Reported %s for %s.%s\n", v.verdict, v.key, next)
	return nil
}

// workerEscalate asks the user. With no question, the open ask of the worker goes to the user.
func (c *cli) workerEscalate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker escalate", flag.ContinueOnError)
	fs.SetOutput(c.out)
	pos, err := workerParse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return &exitError{2, errors.New(workerUsage)}
	}
	question := ""
	if len(pos) == 2 {
		question = pos[1]
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, "POST", workerPath(pos[0])+"/escalate", map[string]string{"question": question}, nil); err != nil {
		return err
	}
	if question == "" {
		fmt.Fprintln(c.out, "Showed the open ask of the worker to the user.")
	} else {
		fmt.Fprintln(c.out, "Asked the user. The answer goes to the worker.")
	}
	return nil
}

// workerSend gives text to the worker.
func (c *cli) workerSend(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker send", flag.ContinueOnError)
	fs.SetOutput(c.out)
	pos, err := workerParse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 || strings.TrimSpace(pos[1]) == "" {
		return &exitError{2, errors.New(workerUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, "POST", workerPath(pos[0])+"/send", map[string]string{"text": pos[1]}, nil); err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Sent the text to the worker.")
	return nil
}

// workerAnswer answers the open permission or question of the worker.
func (c *cli) workerAnswer(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker answer", flag.ContinueOnError)
	fs.SetOutput(c.out)
	permission := fs.String("permission", "", "the id of the permission to answer")
	allow := fs.Bool("allow", false, "allow the permission")
	deny := fs.Bool("deny", false, "deny the permission")
	question := fs.String("question", "", "the id of the question to answer")
	pos, err := workerParse(fs, args)
	if err != nil {
		return err
	}
	a := worker.Answer{Permission: *permission, Question: *question}
	switch {
	case len(pos) < 1 || (*permission == "") == (*question == ""):
		return &exitError{2, errors.New(workerUsage)}
	case *permission != "":
		if len(pos) != 1 || *allow == *deny {
			return &exitError{2, errors.New(workerUsage)}
		}
		a.Allow = allow
	default:
		if len(pos) != 2 || strings.TrimSpace(pos[1]) == "" || *allow || *deny {
			return &exitError{2, errors.New(workerUsage)}
		}
		a.Text = pos[1]
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, "POST", workerPath(pos[0])+"/answer", a, nil); err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Answered the worker.")
	return nil
}

// workerAction runs a verb that takes only the worker: interrupt or stop.
func (c *cli) workerAction(ctx context.Context, verb string, args []string, done string) error {
	fs := flag.NewFlagSet("worker "+verb, flag.ContinueOnError)
	fs.SetOutput(c.out)
	pos, err := workerParse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return &exitError{2, errors.New(workerUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, "POST", workerPath(pos[0])+"/"+verb, nil, nil); err != nil {
		return err
	}
	fmt.Fprintln(c.out, done)
	return nil
}

// workerHelp is the part of the main usage text for worker.
const workerHelp = `  oversire worker start <KEY> (--harness H | --agent A) [--model M] [--dir D] [--plan FILE] [--session ID] [--budget-time 3h] [--run R] [--machine M] [--root PATH]
                                                       start the worker session of an item and oversee it (the overseer runs it; exit 4: held by the pace)
  oversire worker send <id|KEY> "<text>"              give a text to the worker
  oversire worker answer <id|KEY> --permission P --allow|--deny | --question Q "<text>"
                                                       answer the open permission or question of the worker
  oversire worker interrupt <id|KEY>                  stop the current turn of the worker
  oversire worker escalate <id|KEY> ["<question>"]    ask the user; with no question, show the open ask of the worker
  oversire worker stop <id|KEY>                       end the worker session
  oversire worker done --verdict done|blocked [--note <text>] [--report-file FILE]
                                                       report the end of the work (the worker runs it, in its group)
  oversire worker read <id|KEY> [--reader NAME] [--limit N] [--json]
                                                       show the new turns of a worker session since the last read
  oversire worker wait (<id|KEY> | --run R) [--reader NAME] [--timeout 8m]
                                                       block until the worker needs an action, then show the new turns (exit 3: timeout)
  oversire worker brief <id|KEY>                       show the plan, decisions, last report, failed tools and diff of a worker
`
