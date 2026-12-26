package automation

// The rules of autopilot (OVERSIRE-1097). Decide and SignalOf are pure: they read no clock, store or daemon.

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
)

// The states of an item record of autopilot.
const (
	itemRunning = "running"
	itemWaits   = "waits" // it asks a question, so it has no slot
	itemStopped = "stopped"
	itemMerged  = "merged"
	itemSkipped = "skipped"
)

// The reasons of a stop.
const (
	stopDecision      = "decision"
	stopBlocked       = "blocked"
	stopReviewGaps    = "review-gaps"
	stopStepEnded     = "step-ended"
	stopMergeConflict = "merge-conflict"
	stopAccountLimit  = "account-limit"
	stopStartFailed   = "start-failed"
	stopPlanReview    = "plan-review"
)

// SignalKind is what the home sees now for one tracked item.
type SignalKind string

const (
	SignalNone      SignalKind = ""
	SignalRunning   SignalKind = "running"
	SignalAsks      SignalKind = "asks"
	SignalGate      SignalKind = "gate"
	SignalGaps      SignalKind = "gaps"
	SignalEnded     SignalKind = "ended"
	SignalBlocked   SignalKind = "blocked"
	SignalLimited   SignalKind = "limited"
	SignalPlanReady SignalKind = "planReady"
	SignalCodeReady SignalKind = "codeReady"
	SignalConflict  SignalKind = "conflict"
	SignalMerged    SignalKind = "merged"
	SignalDone      SignalKind = "done"
	// SignalUnknown: a machine that can have the run or the review of the item does not answer.
	SignalUnknown SignalKind = "unknown"
)

// Signal is a kind with its details. Step is the runbook step, Agent the agent at its limit.
type Signal struct {
	Kind              SignalKind
	Step, Note, Agent string
}

// SignalOf gives the signal of an item from its run and its reviews. limited: its agent session is at a usage limit.
// done: the tracker shows Done. known: each machine that can have the run and the reviews answered.
func SignalOf(run *runbook.RunbookRun, plan, code *review.ReviewSummary, limited, done, known bool) Signal {
	switch {
	case done:
		return Signal{Kind: SignalDone}
	case !known:
		return Signal{Kind: SignalUnknown}
	case limited:
		return limitedSignal(run)
	}
	if run != nil {
		if s, ok := runSignal(run); ok {
			return s
		}
	}
	return reviewSignal(plan, code)
}

func limitedSignal(run *runbook.RunbookRun) Signal {
	s := Signal{Kind: SignalLimited}
	if run != nil {
		if def := run.Runbook.Step(run.Current); def != nil {
			s.Agent = def.Agent
		}
	}
	return s
}

// runSignal gives the signal of the run. It gives false when the run says nothing.
func runSignal(run *runbook.RunbookRun) (Signal, bool) {
	step := run.Current
	var last runbook.StepRun // the last round of the current step
	for _, r := range run.Steps {
		if r.Step == step {
			last = r
		}
	}
	switch run.State {
	case runbook.RunRunning:
		if last.State == runbook.StepAsks {
			return Signal{Kind: SignalAsks}, true
		}
		return Signal{Kind: SignalRunning}, true
	case runbook.RunGate:
		if step == "" && len(run.Runbook.Steps) > 0 {
			step = run.Runbook.Steps[0].ID
		}
		return Signal{Kind: SignalGate, Step: step}, true
	case runbook.RunPaused:
		switch last.State {
		case runbook.StepGaps:
			return Signal{Kind: SignalGaps, Step: step}, true
		case runbook.StepBlocked:
			return Signal{Kind: SignalBlocked, Step: step, Note: cmp.Or(last.Note, run.Reason)}, true
		case runbook.StepEnded, runbook.StepFailed:
			return Signal{Kind: SignalEnded, Step: step, Note: cmp.Or(last.Note, run.Reason)}, true
		}
		return Signal{Kind: SignalRunning}, true
	}
	return Signal{}, false
}

func reviewSignal(plan, code *review.ReviewSummary) Signal {
	for _, r := range []*review.ReviewSummary{plan, code} {
		if r == nil {
			continue
		}
		switch r.State {
		case review.ReviewReadyState:
			if r.Kind == review.ReviewPlan {
				return Signal{Kind: SignalPlanReady}
			}
			return Signal{Kind: SignalCodeReady}
		case review.ReviewConflict:
			return Signal{Kind: SignalConflict}
		case review.ReviewMerged:
			return Signal{Kind: SignalMerged}
		}
	}
	return Signal{Kind: SignalNone}
}

// Input is the state of one project, as Decide reads it.
type Input struct {
	Setting    *queue.QueueAutopilot
	Global     *queue.QueueAutopilotGlobal
	Now        time.Time
	Slots      int
	MayStart   bool            // the start rule of the project holds
	HoldNoSpec bool            // noSpec is "hold", not "plan"
	Order      []queue.Row     // the open items of the map, in queue order
	Scope      map[string]bool // the keys of the scope; nil is the whole project
	Items      []queue.QueueAutopilotItem
	Signals    map[string]Signal // by item key
	Limited    []Limit
	Agents     map[queue.Step][]string // the agents of the plan and the ship runbook
}

// ActionKind is what autopilot does with one item, or with its project.
type ActionKind string

const (
	ActStart   ActionKind = "start"
	ActApprove ActionKind = "approve" // approve the plan, then start Ship
	ActMerge   ActionKind = "merge"
	ActStop    ActionKind = "stop"
	ActBack    ActionKind = "back"   // a stopped or waiting item runs again
	ActWaits   ActionKind = "waits"  // the item asks a question and frees its slot
	ActFinish  ActionKind = "finish" // the item is merged or Done
	ActHolds   ActionKind = "holds"  // a step waits for the agents; no write
	ActTurnOff ActionKind = "turnOff"
)

// Action is one decision of a look.
type Action struct {
	Kind   ActionKind
	Key    string     // with holds: the first item that the hold stops
	Step   queue.Step // of a start, a stop and holds
	Why    string     // of a start: pinned, critical or slack
	Reason string     // of a stop and of turnOff
	Note   string     // of a stop
	Agents []string   // of holds
	Until  *time.Time // of holds: the latest end that is known
}

const scopeDone = "scope-done"

// live tells that the switch is on and that no pause holds.
func (in Input) live() bool {
	paused := func(until *time.Time) bool { return until != nil && until.After(in.Now) }
	return in.Setting != nil && in.Setting.Mode == "on" && !paused(in.Setting.PausedUntil) && (in.Global == nil || !paused(in.Global.PausedUntil))
}

// Decide gives the actions of one look: the items that run or wait, the stopped items, the new starts in the order
// of the map, the holds, and the end of a scope.
func Decide(in Input) []Action {
	r := newRuling(in)
	for _, item := range in.Items {
		if item.State == itemRunning || item.State == itemWaits {
			r.active(item)
		}
	}
	// A stopped item waits for you, unless it runs again or is finished.
	for _, item := range in.Items {
		if item.State == itemStopped {
			r.stopped(item)
		}
	}
	free, open, tracked := r.slots()
	inScope := r.starts(free, tracked)
	r.holds()
	// A scope that is done turns autopilot off. A pause keeps the switch as it is.
	if r.live && in.Scope != nil && inScope == 0 && !open {
		r.add(Action{Kind: ActTurnOff, Reason: scopeDone})
	}
	return r.out
}

// ruling is one call of Decide: its input and the actions so far.
type ruling struct {
	in      Input
	live    bool
	review  bool // a plan waits for the user
	limited map[string]bool
	held    map[queue.Step]map[string]bool
	heldKey map[queue.Step]string // the first item that each hold stops
	out     []Action
}

func newRuling(in Input) *ruling {
	r := &ruling{in: in, live: in.live(), review: in.Setting != nil && in.Setting.Plans == "review", limited: map[string]bool{},
		held: map[queue.Step]map[string]bool{}, heldKey: map[queue.Step]string{}}
	for _, l := range in.Limited {
		r.limited[l.Agent] = true
	}
	return r
}

func (r *ruling) add(a Action) { r.out = append(r.out, a) }

func (r *ruling) signal(key string) Signal { return r.in.Signals[strings.ToUpper(key)] }

// hold tells if an agent of the step is at its limit, and keeps the hold.
func (r *ruling) hold(step queue.Step, key string) bool {
	var agents []string
	for _, a := range r.in.Agents[step] {
		if r.limited[a] {
			agents = append(agents, a)
		}
	}
	if len(agents) == 0 {
		return false
	}
	if r.held[step] == nil {
		r.held[step], r.heldKey[step] = map[string]bool{}, key
	}
	for _, a := range agents {
		r.held[step][a] = true
	}
	return true
}

// active decides for an item that runs or waits.
func (r *ruling) active(item queue.QueueAutopilotItem) {
	k, s := item.Key, r.signal(item.Key)
	switch s.Kind {
	case SignalRunning:
		if item.State == itemWaits {
			r.add(Action{Kind: ActBack, Key: k})
		}
	case SignalAsks:
		if item.State == itemRunning {
			r.add(Action{Kind: ActWaits, Key: k})
		}
	case SignalPlanReady:
		switch {
		case r.review:
			r.add(Action{Kind: ActStop, Key: k, Step: queue.Step(item.Step), Reason: stopPlanReview, Note: "The plan waits for your review"})
		case r.live && !r.hold(queue.StepShip, k):
			r.add(Action{Kind: ActApprove, Key: k})
		}
	case SignalCodeReady:
		if r.live {
			r.add(Action{Kind: ActMerge, Key: k})
		}
	case SignalMerged, SignalDone:
		r.add(Action{Kind: ActFinish, Key: k})
	default:
		if a, ok := stopFor(item, s); ok {
			r.add(a)
		}
	}
}

// stopFor gives the stop that the signal of an item needs.
func stopFor(item queue.QueueAutopilotItem, s Signal) (Action, bool) {
	stop := func(step queue.Step, reason, note string) (Action, bool) {
		return Action{Kind: ActStop, Key: item.Key, Step: step, Reason: reason, Note: note}, true
	}
	step := queue.Step(item.Step)
	switch s.Kind {
	case SignalGate:
		return stop(step, stopDecision, s.Step+" waits for your decision")
	case SignalGaps:
		return stop(step, stopReviewGaps, s.Step+" still finds gaps after its rounds")
	case SignalEnded:
		return stop(step, stopStepEnded, cmp.Or(s.Note, s.Step+" ended with no verdict"))
	case SignalBlocked:
		return stop(step, stopBlocked, cmp.Or(s.Note, s.Step+" is blocked"))
	case SignalLimited:
		note := "An agent is at its account limit"
		if s.Agent != "" {
			note = s.Agent + " is at its account limit"
		}
		return stop(step, stopAccountLimit, note)
	case SignalConflict:
		return stop(queue.StepMerge, stopMergeConflict, "The code conflicts with the base branch")
	case SignalNone:
		if item.State == itemRunning {
			return stop(step, stopStepEnded, "The step ended with no verdict")
		}
	}
	return Action{}, false
}

func (r *ruling) stopped(item queue.QueueAutopilotItem) {
	switch r.signal(item.Key).Kind {
	case SignalRunning:
		r.add(Action{Kind: ActBack, Key: item.Key})
	case SignalMerged, SignalDone:
		r.add(Action{Kind: ActFinish, Key: item.Key})
	}
}

// slots gives the free slots, if an item is still open, and the state of each tracked item. Your own sessions do not
// count. An item that this look stops, waits or finishes frees its slot at once.
func (r *ruling) slots() (free int, open bool, tracked map[string]string) {
	gone := map[string]bool{}
	for _, a := range r.out {
		if a.Kind == ActStop || a.Kind == ActWaits || a.Kind == ActFinish {
			gone[strings.ToUpper(a.Key)] = true
		}
	}
	free = r.in.Slots
	tracked = map[string]string{} // key → state
	for _, item := range r.in.Items {
		key := strings.ToUpper(item.Key)
		tracked[key] = item.State
		if item.State == itemRunning && !gone[key] {
			free--
		}
		open = open || item.State == itemRunning || item.State == itemWaits || item.State == itemStopped
	}
	return free, open, tracked
}

// starts adds the new starts in the order of the map. It gives the count of rows in the scope.
func (r *ruling) starts(free int, tracked map[string]string) (inScope int) {
	for _, row := range r.in.Order {
		key := strings.ToUpper(row.Key)
		if r.in.Scope != nil && !r.in.Scope[key] {
			continue
		}
		inScope++
		step, ok := r.nextStep(row, tracked)
		if !ok || r.hold(step, row.Key) || !r.live || free <= 0 {
			continue
		}
		r.add(Action{Kind: ActStart, Key: row.Key, Step: step, Why: row.Why})
		free--
	}
	return inScope
}

// nextStep gives the step that a start of the row runs.
func (r *ruling) nextStep(row queue.Row, tracked map[string]string) (queue.Step, bool) {
	key := strings.ToUpper(row.Key)
	if !r.in.MayStart || row.Hold != "" || tracked[key] != "" || r.signal(key).Kind == SignalUnknown {
		return "", false
	}
	if parent := tracked[strings.ToUpper(row.Parent)]; parent != "" && parent != itemMerged {
		return "", false
	}
	if row.HasSpec {
		return queue.StepShip, true
	}
	return queue.StepPlan, !r.in.HoldNoSpec
}

// holds adds one action for each step that waits for the agents.
func (r *ruling) holds() {
	for _, step := range slices.Sorted(maps.Keys(r.held)) {
		a := Action{Kind: ActHolds, Key: r.heldKey[step], Step: step, Agents: slices.Sorted(maps.Keys(r.held[step]))}
		for _, l := range r.in.Limited {
			if r.held[step][l.Agent] && l.Until != nil && (a.Until == nil || l.Until.After(*a.Until)) {
				a.Until = l.Until
			}
		}
		r.add(a)
	}
}
