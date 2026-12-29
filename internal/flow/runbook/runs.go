package runbook

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

const (
	readWait = 5 * time.Second
	actWait  = 30 * time.Second
)

// The methods and the status code of HTTP that the calls use. Only the edges import net/http.
const (
	methodGet  = "GET"
	methodPost = "POST"

	statusForbidden = 403
)

// Runs reads the runbook runs of all machines of the group and controls them (OVERSIRE-1272). A run lives on the
// machine that runs its sessions, and that machine can be offline: Runs keeps the last known run of each item.
type Runs struct {
	g     *fleet.Roster
	start *Starter
	books *Definitions

	mu   sync.Mutex
	last map[string]RunbookRun // item key → the last known run
}

func NewRuns(g *fleet.Roster, start *Starter, books *Definitions) *Runs {
	return &Runs{g: g, start: start, books: books, last: map[string]RunbookRun{}}
}

// GroupRuns are the runs of one read of the group. Offline are the members that did not answer.
type GroupRuns struct {
	Runs    []RunbookRun
	Offline []string
	unsure  []string // the members of Offline that can have a run
}

// Of gives the open run of key, else its newest run. It is not known when no answer has an open run and a machine that
// can have a run did not answer.
func (g GroupRuns) Of(key string) (run RunbookRun, ok, known bool) {
	for _, r := range g.Runs {
		if strings.EqualFold(r.Item.Key, key) && (!ok || better(r, run)) {
			run, ok = r, true
		}
	}
	if (!ok || !run.State.Open()) && len(g.unsure) > 0 {
		return RunbookRun{}, false, false
	}
	return run, ok, true
}

// better tells if a goes before b: an open run first, then the newer one.
func better(a, b RunbookRun) bool {
	if a.State.Open() != b.State.Open() {
		return a.State.Open()
	}
	return a.Started.After(b.Started)
}

// All reads the runs of each member, in parallel.
func (r *Runs) All(ctx context.Context) GroupRuns {
	members := r.g.Members()
	if len(members) == 0 {
		members = []fleet.GroupMember{r.g.Self()}
	}
	lists, errs := make([][]RunbookRun, len(members)), make([]error, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, readWait)
			defer cancel()
			errs[i] = r.g.Call(ctx, m.Machine, methodGet, "/v1/runbook-runs", nil, &lists[i])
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
	maps.DeleteFunc(r.last, func(_ string, run RunbookRun) bool { return answered[run.Machine] })
	for _, run := range out.Runs {
		if old, ok := r.last[run.Item.Key]; !ok || better(run, old) {
			r.last[run.Item.Key] = run
		}
	}
	return out
}

func (r *Runs) lastKnown(key string) (RunbookRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.last[key]
	return run, ok
}

func (r *Runs) remember(run RunbookRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last[run.Item.Key] = run
}

func offlineRun(machine, key string) error {
	return fmt.Errorf("%s is offline. The run of %s is there.", machine, key) //nolint:staticcheck // a person reads the text
}

// Of gives the open run of the item, else its newest run. It gives an error when that is not known.
func (r *Runs) Of(ctx context.Context, key string) (RunbookRun, bool, error) {
	return r.In(r.All(ctx), key)
}

// In is Of on a read of the group that the caller has.
func (r *Runs) In(all GroupRuns, key string) (RunbookRun, bool, error) {
	run, ok, known := all.Of(key)
	if known {
		return run, ok, nil
	}
	if last, had := r.lastKnown(key); had && last.State.Open() {
		return run, false, offlineRun(last.Machine, key)
	}
	return run, false, fmt.Errorf("%s is offline. OverSire does not know if %s has a run there.", all.unsure[0], key) //nolint:staticcheck // a person reads the text
}

// InUse tells why the runbook id cannot go: it has an open run, or a machine that can have one does not answer.
func (r *Runs) InUse(ctx context.Context, id string) error {
	all := r.All(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, run := range slices.AppendSeq(all.Runs, maps.Values(r.last)) {
		if run.State.Open() && run.Runbook.ID == id {
			return fmt.Errorf("%s has an open run of %s. Stop the run first.", run.Item.Key, run.Runbook.Name) //nolint:staticcheck // a person reads the text
		}
	}
	if len(all.unsure) > 0 {
		return fmt.Errorf("%s is offline. OverSire does not know if a run there uses the runbook.", all.unsure[0]) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// Actions gives the entries of the table that start, read and control the runs.
func (r *Runs) Actions() []app.Action {
	str := func(name, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: app.ArgString, Help: help}
	}
	key := app.ActionArg{Name: "key", Type: app.ArgString, Help: "The item key, for example OVERSIRE-12.", Required: true}
	step := str("step", "A step id. Default: the current step.")
	control := func(verb, title string, kind app.ActionKind, help string, more ...app.ActionArg) app.Action {
		return app.Action{ID: "runbook." + verb, Title: title, Kind: kind, Command: "runbook " + verb, Help: help,
			Args: append([]app.ActionArg{key}, more...), Run: r.control(verb)}
	}
	stop := control("stop", "Stop runbook", app.ActionOutward,
		"Stops the run of the item for good. The session of the live step stops too.")
	stop.HumanOnly = true
	return []app.Action{
		{ID: "runbook.start", Title: "Run runbook", Kind: app.ActionOutward, Command: "runbook start", HumanOnly: true, Run: r.begin,
			Help: "Starts a runbook run on the item, on the sessions machine. `id`: the runbook (default: the default of the " +
				"project). `at`: the first step; the steps before are skipped.",
			Args: []app.ActionArg{key, str("id", "The runbook id, for example ship."), str("at", "A step id."),
				str("in", "tab or workspace. Empty: the project setting."), str("root", "The Orca workspace folder.")}},
		{ID: "runbook.status", Title: "Runbook run", Kind: app.ActionRead, Command: "runbook status", Args: []app.ActionArg{key}, Run: r.status,
			Help: "Reads the last runbook run of an item: its state, the current step, and each step with its rounds, verdict and note."},
		control("approve", "Approve step", app.ActionChange, "Approves the gate of the run of the item: the step that waits starts."),
		control("pause", "Pause runbook", app.ActionChange, "Pauses the run of the item. The live step goes on; the next step does not start."),
		control("resume", "Resume runbook", app.ActionChange, "Resumes a paused run. After the round limit it runs one more fix and review round."),
		stop,
		control("retry", "Retry step", app.ActionChange, "Runs the step again in a new session. `step`: default the current step.", step),
		control("skip", "Skip step", app.ActionChange, "Skips the step and goes on with the next one. `step`: default the current step.", step),
	}
}

type runArgs struct{ Key, ID, At, In, Root, Step string }

func decodeRun(c app.Call) (in runArgs, err error) {
	if err := c.Decode(&in); err != nil {
		return in, err
	}
	if in.Key = strings.ToUpper(strings.TrimSpace(in.Key)); in.Key == "" {
		return in, app.NotAllowed("Give the key of an item, for example OVERSIRE-12.")
	}
	return in, nil
}

func (r *Runs) begin(ctx context.Context, c app.Call) (app.Answer, error) {
	in, err := decodeRun(c)
	if err != nil {
		return app.Answer{}, err
	}
	// A run that is not known does not stop the start: the sessions machine refuses a second open run.
	if run, ok, _ := r.All(ctx).Of(in.Key); ok && run.State.Open() {
		return app.Answer{}, app.NotAllowed("%s has an open run of %s. Stop it first.", in.Key, run.Runbook.Name)
	}
	run, err := r.start.Start(ctx, c.Who, in.Key, RunAsk{Runbook: in.ID, At: in.At, In: in.In, Root: in.Root})
	if err != nil {
		return app.Answer{}, err
	}
	r.remember(run)
	return runAnswer(run), nil
}

func (r *Runs) status(ctx context.Context, c app.Call) (app.Answer, error) {
	in, err := decodeRun(c)
	if err != nil {
		return app.Answer{}, err
	}
	run, ok, err := r.Of(ctx, in.Key)
	if err == nil && !ok {
		err = app.NotAllowed("%s has no runbook run.", in.Key)
	}
	if err != nil {
		return app.Answer{}, err
	}
	return runAnswer(run), nil
}

// control sends verb to the machine of the open run of the item.
func (r *Runs) control(verb string) func(context.Context, app.Call) (app.Answer, error) {
	return func(ctx context.Context, c app.Call) (app.Answer, error) {
		var none app.Answer
		in, err := decodeRun(c)
		if err != nil {
			return none, err
		}
		run, ok, err := r.Of(ctx, in.Key)
		if err != nil {
			return none, err
		}
		if !ok || !run.State.Open() {
			return none, app.NotAllowed("%s has no open runbook run.", in.Key)
		}
		path := "/v1/runbook-runs/" + url.PathEscape(run.ID) + "/" + verb
		if verb == "retry" || verb == "skip" {
			id := in.Step
			if id == "" {
				id = run.Current
			}
			if run.Runbook.Step(id) == nil {
				if id == "" {
					id = "that runs now"
				}
				return none, app.NotAllowed("%s has no step %s.", run.Runbook.Name, id)
			}
			path = "/v1/runbook-runs/" + url.PathEscape(run.ID) + "/steps/" + url.PathEscape(id) + "/" + verb
		}
		ctx, cancel := context.WithTimeout(ctx, actWait)
		defer cancel()
		var next RunbookRun
		err = r.g.Call(ctx, run.Machine, methodPost, path, nil, &next)
		remote, answered := errors.AsType[*fleet.RemoteError](err)
		switch {
		case errors.Is(err, fleet.ErrDown):
			return none, offlineRun(run.Machine, in.Key)
		case answered && remote.Code == statusForbidden:
			return none, fmt.Errorf("The OverSire daemon on %s is too old for this. Run oversire update there.", run.Machine) //nolint:staticcheck // a person reads the text
		case err != nil:
			return none, err
		}
		next.Machine = run.Machine
		r.remember(next)
		return runAnswer(next), nil
	}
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
func runAnswer(r RunbookRun) app.Answer {
	data := briefRun{ID: r.ID, Key: r.Item.Key, Runbook: r.Runbook.Name, State: string(r.State), Machine: r.Machine,
		Current: r.Current, Reason: r.Reason, Steps: []briefStep{}}
	step, state := "", ""
	for i, s := range r.Runbook.Steps {
		out := briefStep{ID: s.ID, Name: s.Name, Agent: s.Agent, State: string(StepWaits)}
		var last *StepRun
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
	case RunRunning:
		if state != "" {
			word = state
		}
	case RunGate:
		word = "waits for your approval"
	}
	line := fmt.Sprintf("%s on %s:%s %s.", r.Runbook.Name, r.Item.Key, step, word)
	if r.Reason != "" {
		line += " " + r.Reason
	}
	return app.Answer{Summary: line, Data: data}
}
