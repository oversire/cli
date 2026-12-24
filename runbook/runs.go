package runbook

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/wire"
)

const (
	readWait = 5 * time.Second
	actWait  = 30 * time.Second
)

// Runs reads the runbook runs of all machines of the group and controls them (OVERSIRE-1272). A run lives on the
// machine that runs its sessions, and that machine can be offline: Runs keeps the last known run of each item.
type Runs struct {
	g     *group.Store
	start *Starter
	books *Definitions

	mu   sync.Mutex
	last map[string]wire.RunbookRun // item key → the last known run
}

func NewRuns(g *group.Store, start *Starter, books *Definitions) *Runs {
	return &Runs{g: g, start: start, books: books, last: map[string]wire.RunbookRun{}}
}

// GroupRuns are the runs of one read of the group. Offline are the members that did not answer.
type GroupRuns struct {
	Runs    []wire.RunbookRun
	Offline []string
	unsure  []string // the members of Offline that can have a run
}

// Of gives the open run of key, else its newest run. It is not known when no answer has an open run and a machine that
// can have a run did not answer.
func (g GroupRuns) Of(key string) (run wire.RunbookRun, ok, known bool) {
	for _, r := range g.Runs {
		if strings.EqualFold(r.Item.Key, key) && (!ok || better(r, run)) {
			run, ok = r, true
		}
	}
	if (!ok || !run.State.Open()) && len(g.unsure) > 0 {
		return wire.RunbookRun{}, false, false
	}
	return run, ok, true
}

// better tells if a goes before b: an open run first, then the newer one.
func better(a, b wire.RunbookRun) bool {
	if a.State.Open() != b.State.Open() {
		return a.State.Open()
	}
	return a.Started.After(b.Started)
}

// All reads the runs of each member, in parallel.
func (r *Runs) All(ctx context.Context) GroupRuns {
	members := r.g.Members()
	if len(members) == 0 {
		members = []wire.GroupMember{r.g.Self()}
	}
	lists, errs := make([][]wire.RunbookRun, len(members)), make([]error, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, readWait)
			defer cancel()
			errs[i] = r.g.Call(ctx, m.Machine, http.MethodGet, "/v1/runbook-runs", nil, &lists[i])
		})
	}
	wg.Wait()

	// A machine can have a run when it is this one, the sessions machine, or one with an open run in the memory.
	can := map[string]bool{r.g.Self().Machine: true, r.start.o.Desk.Machine(): true}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, run := range r.last {
		if run.State.Open() {
			can[run.Machine] = true
		}
	}
	var out GroupRuns
	answered := map[string]bool{}
	for i, m := range members {
		if errs[i] != nil {
			out.Offline = append(out.Offline, m.Machine)
			if can[m.Machine] {
				out.unsure = append(out.unsure, m.Machine)
			}
			continue
		}
		answered[m.Machine] = true
		for _, run := range lists[i] {
			run.Machine = m.Machine
			out.Runs = append(out.Runs, run)
		}
	}
	maps.DeleteFunc(r.last, func(_ string, run wire.RunbookRun) bool { return answered[run.Machine] })
	for _, run := range out.Runs {
		if old, ok := r.last[run.Item.Key]; !ok || better(run, old) {
			r.last[run.Item.Key] = run
		}
	}
	return out
}

func (r *Runs) lastKnown(key string) (wire.RunbookRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.last[key]
	return run, ok
}

func (r *Runs) remember(run wire.RunbookRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last[run.Item.Key] = run
}

func offlineRun(machine, key string) error {
	return fmt.Errorf("%s is offline. The run of %s is there.", machine, key)
}

// Of gives the open run of the item, else its newest run. It gives an error when that is not known.
func (r *Runs) Of(ctx context.Context, key string) (wire.RunbookRun, bool, error) {
	all := r.All(ctx)
	run, ok, known := all.Of(key)
	if known {
		return run, ok, nil
	}
	if last, had := r.lastKnown(key); had && last.State.Open() {
		return run, false, offlineRun(last.Machine, key)
	}
	return run, false, fmt.Errorf("%s is offline. OverSire does not know if %s has a run there.", all.unsure[0], key)
}

// InUse tells why the runbook id cannot go: it has an open run, or a machine that can have one does not answer.
func (r *Runs) InUse(ctx context.Context, id string) error {
	all := r.All(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, run := range slices.AppendSeq(all.Runs, maps.Values(r.last)) {
		if run.State.Open() && run.Runbook.ID == id {
			return fmt.Errorf("%s has an open run of %s. Stop the run first.", run.Item.Key, run.Runbook.Name)
		}
	}
	if len(all.unsure) > 0 {
		return fmt.Errorf("%s is offline. OverSire does not know if a run there uses the runbook.", all.unsure[0])
	}
	return nil
}

// Actions gives the entries of the table that start, read and control the runs.
func (r *Runs) Actions() []action.Spec {
	str := func(name, help string) action.Arg { return action.Arg{Name: name, Type: action.String, Help: help} }
	key := action.Arg{Name: "key", Type: action.String, Help: "The item key, for example OVERSIRE-12.", Required: true}
	step := str("step", "A step id. Default: the current step.")
	control := func(verb, title string, kind action.Kind, help string, more ...action.Arg) action.Spec {
		return action.Spec{ID: "runbook." + verb, Title: title, Kind: kind, Command: "runbook " + verb, Help: help,
			Args: append([]action.Arg{key}, more...), Run: r.control(verb)}
	}
	stop := control("stop", "Stop runbook", action.Outward,
		"Stops the run of the item for good. The session of the live step stops too.")
	stop.HumanOnly = true
	done := control("markDone", "Mark step done", action.Change, "Ends the step for the agent, as `oversire step done` does. "+
		"`verdict`: pass or gaps for a review, done for the other steps, blocked to pause the run. `note`: one line.",
		step, str("verdict", "pass, gaps, done or blocked."), str("note", "One line."))
	done.Command, done.AppOnly = "", "copy of `step done`"
	return []action.Spec{
		{ID: "runbook.start", Title: "Run runbook", Kind: action.Outward, Command: "runbook start", HumanOnly: true, Run: r.begin,
			Help: "Starts a runbook run on the item, on the sessions machine. `id`: the runbook (default: the default of the " +
				"project). `at`: the first step; the steps before are skipped.",
			Args: []action.Arg{key, str("id", "The runbook id, for example ship."), str("at", "A step id."),
				str("in", "tab or workspace. Empty: the project setting."), str("root", "The Orca workspace folder.")}},
		{ID: "runbook.status", Title: "Runbook run", Kind: action.Read, Command: "runbook status", Args: []action.Arg{key}, Run: r.status,
			Help: "Reads the last runbook run of an item: its state, the current step, and each step with its rounds, verdict and note."},
		control("approve", "Approve step", action.Change, "Approves the gate of the run of the item: the step that waits starts."),
		control("pause", "Pause runbook", action.Change, "Pauses the run of the item. The live step goes on; the next step does not start."),
		control("resume", "Resume runbook", action.Change, "Resumes a paused run. After the round limit it runs one more fix and review round."),
		stop,
		control("retry", "Retry step", action.Change, "Runs the step again in a new session. `step`: default the current step.", step),
		control("skip", "Skip step", action.Change, "Skips the step and goes on with the next one. `step`: default the current step.", step),
		done,
	}
}

type runArgs struct{ Key, ID, At, In, Root, Step, Verdict, Note string }

func decodeRun(c action.Call) (in runArgs, err error) {
	if err := c.Decode(&in); err != nil {
		return in, err
	}
	if in.Key = strings.ToUpper(strings.TrimSpace(in.Key)); in.Key == "" {
		return in, action.NotAllowed("Give the key of an item, for example OVERSIRE-12.")
	}
	return in, nil
}

func (r *Runs) begin(ctx context.Context, c action.Call) (action.Answer, error) {
	in, err := decodeRun(c)
	if err != nil {
		return action.Answer{}, err
	}
	// A run that is not known does not stop the start: the sessions machine refuses a second open run.
	if run, ok, _ := r.All(ctx).Of(in.Key); ok && run.State.Open() {
		return action.Answer{}, action.NotAllowed("%s has an open run of %s. Stop it first.", in.Key, run.Runbook.Name)
	}
	run, err := r.start.Start(ctx, c.Who, in.Key, RunAsk{Runbook: in.ID, At: in.At, In: in.In, Root: in.Root})
	if err != nil {
		return action.Answer{}, err
	}
	r.remember(run)
	return runAnswer(run), nil
}

func (r *Runs) status(ctx context.Context, c action.Call) (action.Answer, error) {
	in, err := decodeRun(c)
	if err != nil {
		return action.Answer{}, err
	}
	run, ok, err := r.Of(ctx, in.Key)
	if err == nil && !ok {
		err = action.NotAllowed("%s has no runbook run.", in.Key)
	}
	if err != nil {
		return action.Answer{}, err
	}
	return runAnswer(run), nil
}

// control sends verb to the machine of the open run of the item.
func (r *Runs) control(verb string) func(context.Context, action.Call) (action.Answer, error) {
	return func(ctx context.Context, c action.Call) (action.Answer, error) {
		var none action.Answer
		in, err := decodeRun(c)
		if err != nil {
			return none, err
		}
		run, ok, err := r.Of(ctx, in.Key)
		if err != nil {
			return none, err
		}
		if !ok || !run.State.Open() {
			return none, action.NotAllowed("%s has no open runbook run.", in.Key)
		}
		path, body := "/v1/runbook-runs/"+url.PathEscape(run.ID)+"/"+verb, any(nil)
		if verb == "retry" || verb == "skip" || verb == "markDone" {
			id := in.Step
			if id == "" {
				id = run.Current
			}
			step := run.Runbook.Step(id)
			if step == nil {
				if id == "" {
					id = "that runs now"
				}
				return none, action.NotAllowed("%s has no step %s.", run.Runbook.Name, id)
			}
			path = "/v1/runbook-runs/" + url.PathEscape(run.ID) + "/steps/" + url.PathEscape(id) + "/" + verb
			if verb == "markDone" {
				done, err := stepDone(step.Review != nil, in.Verdict, in.Note)
				if err != nil {
					return none, err
				}
				path, body = strings.TrimSuffix(path, verb)+"done", done
			}
		}
		ctx, cancel := context.WithTimeout(ctx, actWait)
		defer cancel()
		var next wire.RunbookRun
		err = r.g.Call(ctx, run.Machine, http.MethodPost, path, body, &next)
		remote, answered := errors.AsType[*group.RemoteError](err)
		switch {
		case errors.Is(err, group.ErrOffline):
			return none, offlineRun(run.Machine, in.Key)
		case answered && remote.Code == http.StatusForbidden:
			return none, fmt.Errorf("The OverSire daemon on %s is too old for this. Run oversire update there.", run.Machine)
		case err != nil:
			return none, err
		}
		next.Machine = run.Machine
		r.remember(next)
		return runAnswer(next), nil
	}
}

// stepDone checks the verdict of a step that a person ends.
func stepDone(review bool, verdict, note string) (wire.StepDone, error) {
	v := wire.Verdict(strings.ToLower(verdict))
	if v == "" && !review {
		v = wire.VerdictDone
	}
	switch {
	case !slices.Contains([]wire.Verdict{wire.VerdictPass, wire.VerdictGaps, wire.VerdictDone, wire.VerdictBlocked}, v):
		if review {
			return wire.StepDone{}, action.NotAllowed("Give the verdict of the review: pass, gaps or blocked.")
		}
		return wire.StepDone{}, action.NotAllowed("The verdict must be done or blocked.")
	case review && v == wire.VerdictDone:
		return wire.StepDone{}, action.NotAllowed("A review ends with pass, gaps or blocked.")
	case !review && (v == wire.VerdictPass || v == wire.VerdictGaps):
		return wire.StepDone{}, action.NotAllowed("Only a review ends with pass or gaps.")
	}
	return wire.StepDone{Verdict: v, Note: note}, nil
}

type briefStep struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Agent   string `json:"agent"`
	State   string `json:"state"`
	Rounds  int    `json:"rounds,omitempty"`
	Note    string `json:"note,omitempty"`
	Minutes *int   `json:"minutes,omitempty"`
}

type briefRun struct {
	ID      string      `json:"id"`
	Key     string      `json:"key"`
	Runbook string      `json:"runbook"`
	State   string      `json:"state"`
	Machine string      `json:"machine"`
	Current string      `json:"current,omitempty"`
	Reason  string      `json:"reason,omitempty"`
	Steps   []briefStep `json:"steps"`
}

// runAnswer gives the line of a run, and its compact data with no prompts and no launch specs.
func runAnswer(r wire.RunbookRun) action.Answer {
	data := briefRun{ID: r.ID, Key: r.Item.Key, Runbook: r.Runbook.Name, State: string(r.State), Machine: r.Machine,
		Current: r.Current, Reason: r.Reason, Steps: []briefStep{}}
	step, state := "", ""
	for i, s := range r.Runbook.Steps {
		out := briefStep{ID: s.ID, Name: s.Name, Agent: s.Agent, State: string(wire.StepWaits)}
		var last *wire.StepRun
		rounds := 0
		for _, sr := range r.Steps {
			if sr.Step == s.ID {
				last, rounds = &sr, rounds+1
			}
		}
		if last != nil {
			out.State, out.Note = string(last.State), last.Note
			if rounds > 1 {
				out.Rounds = rounds
			}
			if last.Started != nil {
				end := time.Now()
				if last.Ended != nil {
					end = *last.Ended
				}
				minutes := int(end.Sub(*last.Started).Minutes())
				out.Minutes = &minutes
			}
		}
		if s.ID == r.Current {
			step = fmt.Sprintf(" %s (step %d of %d),", s.Name, i+1, len(r.Runbook.Steps))
			if last != nil {
				state = string(last.State)
			}
		}
		data.Steps = append(data.Steps, out)
	}
	word := string(r.State)
	switch r.State {
	case wire.RunRunning:
		if state != "" {
			word = state
		}
	case wire.RunGate:
		word = "waits for your approval"
	}
	line := fmt.Sprintf("%s on %s:%s %s.", r.Runbook.Name, r.Item.Key, step, word)
	if r.Reason != "" {
		line += " " + r.Reason
	}
	return action.Answer{Summary: line, Data: data}
}
