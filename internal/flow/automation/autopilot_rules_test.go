package automation_test

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

// decideAt is Monday 21 December 2026, 09:20 UTC.
var decideAt = time.Date(2026, 12, 21, 9, 20, 0, 0, time.UTC)

type signals = map[string]automation.Signal

type decideIn = automation.Input

type actions = []automation.Action

func apKey(n int) string { return fmt.Sprintf("OVERSIRE-%d", n) }

func rowsOf(ns ...int) []queue.Row {
	var out []queue.Row
	for _, n := range ns {
		out = append(out, queue.Row{Key: apKey(n), HasSpec: true, Why: "critical"})
	}
	return out
}

func noSpec(n int) queue.Row { return queue.Row{Key: apKey(n), Why: "slack"} }

func record(n int, step queue.Step, state string) queue.QueueAutopilotItem {
	return queue.QueueAutopilotItem{Key: apKey(n), Step: string(step), State: state}
}

func start(n int) automation.Action {
	return automation.Action{Kind: automation.ActStart, Key: apKey(n), Step: queue.StepShip, Why: "critical"}
}

func startPlan(n int) automation.Action {
	return automation.Action{Kind: automation.ActStart, Key: apKey(n), Step: queue.StepPlan, Why: "slack"}
}

func on(kind automation.ActionKind, n int) automation.Action {
	return automation.Action{Kind: kind, Key: apKey(n)}
}

func stopped(n int, step queue.Step, reason, note string) automation.Action {
	return automation.Action{Kind: automation.ActStop, Key: apKey(n), Step: step, Reason: reason, Note: note}
}

func holds(n int, until *time.Time, agents ...string) automation.Action {
	return automation.Action{Kind: automation.ActHolds, Key: apKey(n), Step: queue.StepShip, Agents: agents, Until: until}
}

func signalFor(n int, kind automation.SignalKind) signals {
	return signals{apKey(n): {Kind: kind}}
}

func TestDecide(t *testing.T) {
	later := func(d time.Duration) *time.Time { at := decideAt.Add(d); return &at }
	turnOff := automation.Action{Kind: automation.ActTurnOff, Reason: "scope-done"}
	paused := func(d time.Duration) *queue.QueueAutopilotGlobal {
		return &queue.QueueAutopilotGlobal{PausedUntil: later(d)}
	}
	twoRunning := func(in *decideIn) {
		in.Order = rowsOf(1, 2, 3)
		in.Items = []queue.QueueAutopilotItem{record(1, "plan", "running"), record(2, "ship", "running")}
		in.Signals = signals{apKey(1): {Kind: automation.SignalDone}, apKey(2): {Kind: automation.SignalCodeReady}}
	}
	// one has the record 1 in the state, with the signal.
	one := func(step queue.Step, state string, s automation.Signal) func(*decideIn) {
		return func(in *decideIn) {
			in.Items = []queue.QueueAutopilotItem{record(1, step, state)}
			in.Signals = signals{apKey(1): s}
		}
	}
	// scoped has the scope of item 1.
	scoped := func(order []queue.Row, then ...func(*decideIn)) func(*decideIn) {
		return func(in *decideIn) {
			in.Order, in.Scope = order, map[string]bool{apKey(1): true}
			for _, f := range then {
				f(in)
			}
		}
	}
	shipAgents := map[queue.Step][]string{queue.StepShip: {"claude", "claude-max"}, queue.StepPlan: {"codex"}}
	limited := func(until *time.Time) []automation.Limit {
		return []automation.Limit{{Agent: "claude-max", Until: until}}
	}
	ahead := []automation.Limit{{Agent: "claude", Why: "ahead", Until: later(time.Hour)}}
	sub := rowsOf(1, 2, 3, 4, 5, 6)
	sub[1].Parent, sub[3].Hold = apKey(1), "waits on OVERSIRE-9"
	subScope := map[string]bool{apKey(1): true, apKey(2): true, apKey(3): true, apKey(4): true, apKey(6): true}
	heldRow := rowsOf(2, 1)
	heldRow[1].Hold = "session runs"

	type decideCase struct {
		name string
		set  func(*decideIn)
		want actions
	}
	cases := []decideCase{
		{"the ready items in map order up to the slots", func(in *decideIn) { in.Order = rowsOf(1, 2, 3, 4) }, actions{start(1), start(2)}},
		{"four slots", func(in *decideIn) { in.Order, in.Slots = rowsOf(1, 2, 3, 4), 4 }, actions{start(1), start(2), start(3), start(4)}},
		{"no switch", func(in *decideIn) { in.Order, in.Setting = rowsOf(1, 2), nil }, nil},
		{"an item with no spec needs a plan first", func(in *decideIn) { in.Order = []queue.Row{noSpec(1), rowsOf(2)[0]} }, actions{startPlan(1), start(2)}},
		{"the project holds an item with no spec", func(in *decideIn) { in.Order, in.Slots, in.HoldNoSpec = []queue.Row{noSpec(1), rowsOf(2)[0]}, 1, true }, actions{start(2)}},
		{"a paused project", func(in *decideIn) { twoRunning(in); in.Setting.PausedUntil = later(time.Hour) }, actions{on(automation.ActFinish, 1)}},
		{"a project that is off", func(in *decideIn) { twoRunning(in); in.Setting.Mode = "off" }, actions{on(automation.ActFinish, 1)}},
		{"a pause of all projects", func(in *decideIn) { twoRunning(in); in.Global = paused(time.Hour) }, actions{on(automation.ActFinish, 1)}},
		{"a pause that ended", func(in *decideIn) { in.Order, in.Global = rowsOf(1), paused(-time.Minute) }, actions{start(1)}},
		{"a passed plan", func(in *decideIn) {
			one("plan", "running", automation.Signal{Kind: automation.SignalPlanReady})(in)
			in.Order = rowsOf(1)
		},
			actions{on(automation.ActApprove, 1)}},
		{"a passed plan that the user reviews", func(in *decideIn) {
			one("plan", "running", automation.Signal{Kind: automation.SignalPlanReady})(in)
			in.Setting.Plans = "review"
		}, actions{stopped(1, "plan", "plan-review", "The plan waits for your review")}},
		{"a passed ship", one("ship", "running", automation.Signal{Kind: automation.SignalCodeReady}), actions{on(automation.ActMerge, 1)}},
		{"a merged ship", one("ship", "running", automation.Signal{Kind: automation.SignalMerged}), actions{on(automation.ActFinish, 1)}},
		{"no run and no review", one("plan", "running", automation.Signal{}), actions{stopped(1, "plan", "step-ended", "The step ended with no verdict")}},
		{"a stopped item stays stopped", one("ship", "stopped", automation.Signal{Kind: automation.SignalGate, Step: "review"}), nil},
		{"a stopped item with no signal", one("ship", "stopped", automation.Signal{}), nil},
		{"a stopped item runs again", one("ship", "stopped", automation.Signal{Kind: automation.SignalRunning}), actions{on(automation.ActBack, 1)}},
		{"a stopped item is Done", one("ship", "stopped", automation.Signal{Kind: automation.SignalDone}), actions{on(automation.ActFinish, 1)}},
		{"a question frees the slot", func(in *decideIn) {
			one("ship", "running", automation.Signal{Kind: automation.SignalAsks})(in)
			in.Order, in.Slots = rowsOf(2), 1
		}, actions{on(automation.ActWaits, 1), start(2)}},
		{"the answer came", one("ship", "waits", automation.Signal{Kind: automation.SignalRunning}), actions{on(automation.ActBack, 1)}},
		{"a limited agent holds the starts that use it", func(in *decideIn) {
			in.Order, in.Limited, in.Agents = []queue.Row{rowsOf(1)[0], noSpec(2)}, limited(later(time.Hour)), shipAgents
		}, actions{startPlan(2), holds(1, later(time.Hour), "claude-max")}},
		{"no agent is limited", func(in *decideIn) { in.Order, in.Agents = []queue.Row{rowsOf(1)[0], noSpec(2)}, shipAgents },
			actions{start(1), startPlan(2)}},
		{"a limit with no reset time", func(in *decideIn) { in.Order, in.Limited, in.Agents = rowsOf(1), limited(nil), shipAgents },
			actions{holds(1, nil, "claude-max")}},
		{"a limited ship agent holds the approval of a plan", func(in *decideIn) {
			one("plan", "running", automation.Signal{Kind: automation.SignalPlanReady})(in)
			in.Limited, in.Agents = limited(later(time.Hour)), shipAgents
		}, actions{holds(1, later(time.Hour), "claude-max")}},
		{"a pace hold names the first held item", func(in *decideIn) { in.Order, in.Limited, in.Agents = rowsOf(1, 2), ahead, shipAgents },
			actions{holds(1, later(time.Hour), "claude")}},
		{"work that runs goes on when the pace holds", func(in *decideIn) {
			one("ship", "running", automation.Signal{Kind: automation.SignalRunning})(in)
			in.Order, in.Slots, in.Limited, in.Agents = rowsOf(2), 1, ahead, shipAgents
		}, actions{holds(2, later(time.Hour), "claude")}},
		{"tracked items and the sub-items of a tracked plan", func(in *decideIn) {
			in.Order, in.Scope, in.Slots = sub, subScope, 4
			in.Items = []queue.QueueAutopilotItem{record(1, "plan", "running"), record(3, "ship", "skipped")}
			in.Signals = signalFor(1, automation.SignalRunning)
		}, actions{start(6)}},
		{"a merged plan frees its sub-item", func(in *decideIn) {
			in.Order, in.Scope, in.Slots = sub, subScope, 4
			in.Items = []queue.QueueAutopilotItem{record(1, "plan", "merged")}
		}, actions{start(2), start(3), start(6)}},
		{"a scope that is done", scoped(rowsOf(2)), actions{turnOff}},
		{"a scope with a candidate", scoped(rowsOf(1)), actions{start(1)}},
		{"a scope with a stopped item", scoped(rowsOf(2), one("ship", "stopped", automation.Signal{})), nil},
		{"a scope with a held row", scoped(heldRow), nil},
		{"a scope and a pause", scoped(rowsOf(2), func(in *decideIn) { in.Global = paused(time.Hour) }), nil},
		{"the start rule does not hold", func(in *decideIn) { in.Order, in.MayStart = rowsOf(1, 2), false }, nil},
		{"the end of a scope needs no start rule", scoped(rowsOf(2), func(in *decideIn) { in.MayStart = false }), actions{turnOff}},
		{"unknown: a running item keeps its slot", func(in *decideIn) {
			one("ship", "running", automation.Signal{Kind: automation.SignalUnknown})(in)
			in.Order, in.Slots = rowsOf(2), 1
		}, nil},
		{"unknown: a merge stays", one("merge", "running", automation.Signal{Kind: automation.SignalUnknown}), nil},
		{"unknown: a stopped item stays", one("ship", "stopped", automation.Signal{Kind: automation.SignalUnknown}), nil},
		{"unknown: a row does not start", func(in *decideIn) { in.Order, in.Signals = rowsOf(1, 2), signalFor(1, automation.SignalUnknown) },
			actions{start(2)}},
	}
	// Each stop rule stops only its item, and the slot goes on.
	for _, c := range []struct {
		signal             automation.Signal
		step               queue.Step
		reason, note, name string
	}{
		{automation.Signal{Kind: automation.SignalGate, Step: "review-plan"}, "ship", "decision", "review-plan waits for your decision", "gate"},
		{automation.Signal{Kind: automation.SignalGaps, Step: "review"}, "ship", "review-gaps", "review still finds gaps after its rounds", "gaps"},
		{automation.Signal{Kind: automation.SignalEnded, Step: "plan", Note: "the session ended"}, "ship", "step-ended", "the session ended", "ended"},
		{automation.Signal{Kind: automation.SignalEnded, Step: "plan"}, "ship", "step-ended", "plan ended with no verdict", "ended, no note"},
		{automation.Signal{Kind: automation.SignalBlocked, Step: "implement", Note: "tests fail"}, "ship", "blocked", "tests fail", "blocked"},
		{automation.Signal{Kind: automation.SignalBlocked, Step: "implement"}, "ship", "blocked", "implement is blocked", "blocked, no note"},
		{automation.Signal{Kind: automation.SignalLimited, Agent: "claude-max"}, "ship", "account-limit", "claude-max is at its account limit", "limited"},
		{automation.Signal{Kind: automation.SignalLimited}, "ship", "account-limit", "An agent is at its account limit", "limited, no agent"},
		{automation.Signal{Kind: automation.SignalConflict}, "merge", "merge-conflict", "The code conflicts with the base branch", "conflict"},
	} {
		cases = append(cases, decideCase{"stop: " + c.name, func(in *decideIn) {
			one("ship", "running", c.signal)(in)
			in.Order, in.Slots = rowsOf(1, 2), 1
		}, actions{stopped(1, c.step, c.reason, c.note), start(2)}})
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := decideIn{Setting: &queue.QueueAutopilot{Mode: "on"}, Now: decideAt, Slots: 2, MayStart: true}
			c.set(&in)
			if got := automation.Decide(in); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestSignalOf(t *testing.T) {
	run := func(state runbook.RunState, step string, last runbook.StepState, reason, note string) *runbook.RunbookRun {
		r := &runbook.RunbookRun{State: state, Current: step, Reason: reason, Runbook: settings.Runbook{Steps: []settings.RunbookStep{
			{ID: "plan", Agent: "claude-max"}, {ID: "review-plan", Agent: "claude"}}}}
		if last != "" {
			r.Steps = []runbook.StepRun{{Step: step, State: last, Note: note}}
		}
		return r
	}
	in := func(state runbook.RunState, last runbook.StepState) *runbook.RunbookRun {
		return run(state, "plan", last, "", "")
	}
	rev := func(kind review.ReviewKind, state review.ReviewState) *review.ReviewSummary {
		return &review.ReviewSummary{Kind: kind, State: state}
	}
	planReady, codeReady := rev(review.ReviewPlan, review.ReviewReadyState), rev(review.ReviewCode, review.ReviewReadyState)
	sig := func(kind automation.SignalKind) automation.Signal { return automation.Signal{Kind: kind} }
	at := func(kind automation.SignalKind, step, note string) automation.Signal {
		return automation.Signal{Kind: kind, Step: step, Note: note}
	}
	for _, c := range []struct {
		name                   string
		run                    *runbook.RunbookRun
		plan, code             *review.ReviewSummary
		limited, done, unknown bool
		want                   automation.Signal
	}{
		{name: "nothing", want: sig(automation.SignalNone)},
		{name: "done", done: true, want: sig(automation.SignalDone)},
		{name: "done wins over all", run: in(runbook.RunRunning, ""), plan: planReady, done: true, unknown: true, want: sig(automation.SignalDone)},
		{name: "unknown", run: in(runbook.RunRunning, ""), code: codeReady, unknown: true, want: sig(automation.SignalUnknown)},
		{name: "running", run: in(runbook.RunRunning, ""), want: sig(automation.SignalRunning)},
		{name: "working", run: in(runbook.RunRunning, runbook.StepWorking), want: sig(automation.SignalRunning)},
		{name: "asks", run: in(runbook.RunRunning, runbook.StepAsks), want: sig(automation.SignalAsks)},
		{name: "gate", run: in(runbook.RunGate, ""), want: at(automation.SignalGate, "plan", "")},
		{name: "gaps", run: in(runbook.RunPaused, runbook.StepGaps), want: at(automation.SignalGaps, "plan", "")},
		{name: "blocked", run: run(runbook.RunPaused, "plan", runbook.StepBlocked, "", "tests fail"), want: at(automation.SignalBlocked, "plan", "tests fail")},
		{name: "ended", run: run(runbook.RunPaused, "plan", runbook.StepEnded, "the session ended", ""), want: at(automation.SignalEnded, "plan", "the session ended")},
		{name: "failed", run: in(runbook.RunPaused, runbook.StepFailed), want: at(automation.SignalEnded, "plan", "")},
		{name: "paused, the step waits", run: in(runbook.RunPaused, runbook.StepWaits), want: sig(automation.SignalRunning)},
		{name: "paused, no step run", run: in(runbook.RunPaused, ""), want: sig(automation.SignalRunning)},
		{name: "limited", run: run(runbook.RunRunning, "review-plan", "", "", ""), limited: true, want: automation.Signal{Kind: automation.SignalLimited, Agent: "claude"}},
		{name: "limited, no run", limited: true, want: sig(automation.SignalLimited)},
		{name: "a passed plan", run: in(runbook.RunDone, ""), plan: planReady, want: sig(automation.SignalPlanReady)},
		{name: "a plan review of a run that runs", run: in(runbook.RunRunning, ""), plan: planReady, want: sig(automation.SignalRunning)},
		{name: "code ready", code: codeReady, want: sig(automation.SignalCodeReady)},
		{name: "conflict", code: rev(review.ReviewCode, review.ReviewConflict), want: sig(automation.SignalConflict)},
		{name: "merged", code: rev(review.ReviewCode, review.ReviewMerged), want: sig(automation.SignalMerged)},
		{name: "code that waits", code: rev(review.ReviewCode, review.ReviewWaiting), want: sig(automation.SignalNone)},
		{name: "the plan comes before the code", plan: planReady, code: codeReady, want: sig(automation.SignalPlanReady)},
		{name: "a failed run with ready code", run: in(runbook.RunFailed, ""), code: codeReady, want: sig(automation.SignalCodeReady)},
		{name: "a stopped run with merged code", run: in(runbook.RunStopped, ""), code: rev(review.ReviewCode, review.ReviewMerged), want: sig(automation.SignalMerged)},
	} {
		if got := automation.SignalOf(c.run, c.plan, c.code, c.limited, c.done, !c.unknown); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// paceAccounts is the accounts page that the pace reads.
type paceAccounts struct{ page agent.AgentAccountsPage }

func (a *paceAccounts) Page() agent.AgentAccountsPage            { return a.page }
func (*paceAccounts) ReachAt(string, string, float64) *time.Time { return nil }

type paceRows struct{}

func (paceRows) AddFor(context.Context, session.DaemonSession, event.Draft) {}

func TestLimits(t *testing.T) {
	at := func(minutes int) *time.Time { v := decideAt.Add(time.Duration(minutes) * time.Minute); return &v }
	// account has one window of 5 hours, read now.
	account := func(id string, used float64, resetIn int, level agent.AgentLimitLevel) agent.AgentAccount {
		return agent.AgentAccount{ID: "opencode-" + id, Harness: "opencode", Plan: "glm-coding-max", Machines: []string{"mbp"}, ReadAt: decideAt,
			Source: agent.AgentSourceProbe, Level: level, Limits: &agent.AgentLimits{Windows: []agent.AgentLimitWindow{
				{Key: "custom", Minutes: 300, UsedPercent: used, ResetsAt: at(resetIn), Level: level}}}}
	}
	full := account("full", 100, 60, agent.AgentLevelReached)
	ahead := account("ahead", 45, 193, agent.AgentLevelOK)
	stale := account("stale", 20, 193, agent.AgentLevelOK)
	stale.ReadAt = decideAt.Add(-31 * time.Minute)
	for _, c := range []struct {
		name     string
		accounts []agent.AgentAccount
		agents   []string // that use each account
		want     []string // agent why account
		until    *time.Time
	}{
		{"a limit wins over the pace", []agent.AgentAccount{ahead, full}, []string{"claude"}, []string{"claude limit opencode-full"}, at(60)},
		{"a limit holds each agent of the account", []agent.AgentAccount{full}, []string{"claude", "claude-max"},
			[]string{"claude limit opencode-full", "claude-max limit opencode-full"}, at(60)},
		{"the pace", []agent.AgentAccount{ahead}, []string{"claude"}, []string{"claude ahead opencode-ahead"}, nil},
		{"an old pace page", []agent.AgentAccount{stale}, []string{"claude"}, []string{"claude failed opencode-stale"}, nil},
		{"an account that no agent uses", []agent.AgentAccount{full, ahead}, nil, nil, nil},
		{"an account with room", []agent.AgentAccount{account("free", 5, 193, agent.AgentLevelOK)}, []string{"claude"}, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, err := corestore.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			page := agent.AgentAccountsPage{Accounts: c.accounts}
			clock := func() time.Time { return decideAt }
			book := pace.NewBook(pace.BookOptions{Settings: pace.NewStore(db, clock), Accounts: &paceAccounts{page},
				Events: paceRows{}, DB: db, Clock: clock})
			got := automation.Limits(page, book, func(agent.AgentAccount) []string { return c.agents }, decideAt)
			var lines []string
			for _, l := range got {
				lines = append(lines, strings.Join([]string{l.Agent, l.Why, l.Account}, " "))
			}
			if !slices.Equal(lines, c.want) {
				t.Fatalf("got %v, want %v", lines, c.want)
			}
			for _, l := range got {
				switch {
				case l.Why == "failed" && l.Until != nil, l.Why == "ahead" && (l.Until == nil || !l.Until.After(decideAt) || l.Window != "custom"):
					t.Errorf("limit %+v", l)
				case c.until != nil && (l.Until == nil || !l.Until.Equal(*c.until)):
					t.Errorf("until %v, want %v", l.Until, c.until)
				}
			}
		})
	}
}
