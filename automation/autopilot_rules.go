package automation

// The rules of autopilot (OVERSIRE-1097). Decide and SignalOf are pure: they read no clock, store or daemon.

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/queue"
	"github.com/oversire/cli/wire"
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
func SignalOf(run *wire.RunbookRun, plan, code *wire.ReviewSummary, limited, done, known bool) Signal {
	switch {
	case done:
		return Signal{Kind: SignalDone}
	case !known:
		return Signal{Kind: SignalUnknown}
	}
	var step string
	if run != nil {
		step = run.Current
	}
	if limited {
		s := Signal{Kind: SignalLimited}
		if run != nil {
			if def := run.Runbook.Step(step); def != nil {
				s.Agent = def.Agent
			}
		}
		return s
	}
	if run != nil {
		var last wire.StepRun // the last round of the current step
		for _, r := range run.Steps {
			if r.Step == step {
				last = r
			}
		}
		switch run.State {
		case wire.RunRunning:
			if last.State == wire.StepAsks {
				return Signal{Kind: SignalAsks}
			}
			return Signal{Kind: SignalRunning}
		case wire.RunGate:
			if step == "" && len(run.Runbook.Steps) > 0 {
				step = run.Runbook.Steps[0].ID
			}
			return Signal{Kind: SignalGate, Step: step}
		case wire.RunPaused:
			switch last.State {
			case wire.StepGaps:
				return Signal{Kind: SignalGaps, Step: step}
			case wire.StepBlocked:
				return Signal{Kind: SignalBlocked, Step: step, Note: cmp.Or(last.Note, run.Reason)}
			case wire.StepEnded, wire.StepFailed:
				return Signal{Kind: SignalEnded, Step: step, Note: cmp.Or(last.Note, run.Reason)}
			}
			return Signal{Kind: SignalRunning}
		}
	}
	for _, r := range []*wire.ReviewSummary{plan, code} {
		if r == nil {
			continue
		}
		switch r.State {
		case wire.ReviewReadyState:
			if r.Kind == wire.ReviewPlan {
				return Signal{Kind: SignalPlanReady}
			}
			return Signal{Kind: SignalCodeReady}
		case wire.ReviewConflict:
			return Signal{Kind: SignalConflict}
		case wire.ReviewMerged:
			return Signal{Kind: SignalMerged}
		}
	}
	return Signal{Kind: SignalNone}
}

// Input is the state of one project, as Decide reads it.
type Input struct {
	Setting    *wire.QueueAutopilot
	Global     *wire.QueueAutopilotGlobal
	Now        time.Time
	Slots      int
	MayStart   bool            // the start rule of the project holds
	HoldNoSpec bool            // noSpec is "hold", not "plan"
	Order      []queue.Row     // the open items of the map, in queue order
	Scope      map[string]bool // the keys of the scope; nil is the whole project
	Items      []wire.QueueAutopilotItem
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
	var out []Action
	live := in.live()
	review := in.Setting != nil && in.Setting.Plans == "review"
	limited := map[string]bool{}
	for _, l := range in.Limited {
		limited[l.Agent] = true
	}
	held := map[queue.Step]map[string]bool{}
	heldKey := map[queue.Step]string{} // the first item that each hold stops
	hold := func(step queue.Step, key string) bool {
		var agents []string
		for _, a := range in.Agents[step] {
			if limited[a] {
				agents = append(agents, a)
			}
		}
		if len(agents) == 0 {
			return false
		}
		if held[step] == nil {
			held[step], heldKey[step] = map[string]bool{}, key
		}
		for _, a := range agents {
			held[step][a] = true
		}
		return true
	}
	signal := func(key string) Signal { return in.Signals[strings.ToUpper(key)] }

	for _, item := range in.Items {
		if item.State != itemRunning && item.State != itemWaits {
			continue
		}
		k, s := item.Key, signal(item.Key)
		stop := func(step queue.Step, reason, note string) {
			out = append(out, Action{Kind: ActStop, Key: k, Step: step, Reason: reason, Note: note})
		}
		step := queue.Step(item.Step)
		switch s.Kind {
		case SignalRunning:
			if item.State == itemWaits {
				out = append(out, Action{Kind: ActBack, Key: k})
			}
		case SignalAsks:
			if item.State == itemRunning {
				out = append(out, Action{Kind: ActWaits, Key: k})
			}
		case SignalGate:
			stop(step, stopDecision, s.Step+" waits for your decision")
		case SignalGaps:
			stop(step, stopReviewGaps, s.Step+" still finds gaps after its rounds")
		case SignalEnded:
			stop(step, stopStepEnded, cmp.Or(s.Note, s.Step+" ended with no verdict"))
		case SignalBlocked:
			stop(step, stopBlocked, cmp.Or(s.Note, s.Step+" is blocked"))
		case SignalLimited:
			note := "An agent is at its account limit"
			if s.Agent != "" {
				note = s.Agent + " is at its account limit"
			}
			stop(step, stopAccountLimit, note)
		case SignalPlanReady:
			switch {
			case review:
				stop(step, stopPlanReview, "The plan waits for your review")
			case live && !hold(queue.StepShip, k):
				out = append(out, Action{Kind: ActApprove, Key: k})
			}
		case SignalCodeReady:
			if live {
				out = append(out, Action{Kind: ActMerge, Key: k})
			}
		case SignalConflict:
			stop(queue.StepMerge, stopMergeConflict, "The code conflicts with the base branch")
		case SignalMerged, SignalDone:
			out = append(out, Action{Kind: ActFinish, Key: k})
		case SignalNone:
			if item.State == itemRunning {
				stop(step, stopStepEnded, "The step ended with no verdict")
			}
		}
	}

	// A stopped item waits for you, unless it runs again or is finished.
	for _, item := range in.Items {
		if item.State != itemStopped {
			continue
		}
		switch signal(item.Key).Kind {
		case SignalRunning:
			out = append(out, Action{Kind: ActBack, Key: item.Key})
		case SignalMerged, SignalDone:
			out = append(out, Action{Kind: ActFinish, Key: item.Key})
		}
	}

	// Your own sessions do not count. An item that this look stops, waits or finishes frees its slot at once.
	gone := map[string]bool{}
	for _, a := range out {
		if a.Kind == ActStop || a.Kind == ActWaits || a.Kind == ActFinish {
			gone[strings.ToUpper(a.Key)] = true
		}
	}
	free, open := in.Slots, false
	tracked := map[string]string{} // key → state
	for _, item := range in.Items {
		key := strings.ToUpper(item.Key)
		tracked[key] = item.State
		if item.State == itemRunning && !gone[key] {
			free--
		}
		open = open || item.State == itemRunning || item.State == itemWaits || item.State == itemStopped
	}

	inScope := 0
	for _, row := range in.Order {
		key := strings.ToUpper(row.Key)
		if in.Scope != nil && !in.Scope[key] {
			continue
		}
		inScope++
		if !in.MayStart || row.Hold != "" || tracked[key] != "" || signal(key).Kind == SignalUnknown {
			continue
		}
		if parent := tracked[strings.ToUpper(row.Parent)]; parent != "" && parent != itemMerged {
			continue
		}
		step := queue.StepShip
		if !row.HasSpec {
			if in.HoldNoSpec {
				continue
			}
			step = queue.StepPlan
		}
		if hold(step, row.Key) || !live || free <= 0 {
			continue
		}
		out = append(out, Action{Kind: ActStart, Key: row.Key, Step: step, Why: row.Why})
		free--
	}
	for _, step := range slices.Sorted(maps.Keys(held)) {
		a := Action{Kind: ActHolds, Key: heldKey[step], Step: step, Agents: slices.Sorted(maps.Keys(held[step]))}
		for _, l := range in.Limited {
			if held[step][l.Agent] && l.Until != nil && (a.Until == nil || l.Until.After(*a.Until)) {
				a.Until = l.Until
			}
		}
		out = append(out, a)
	}

	// A scope that is done turns autopilot off. A pause keeps the switch as it is.
	if live && in.Scope != nil && inScope == 0 && !open {
		out = append(out, Action{Kind: ActTurnOff, Reason: scopeDone})
	}
	return out
}
