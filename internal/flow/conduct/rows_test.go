package conduct_test

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/wire"
)

type book map[string]wire.DaemonSession

func (b book) Get(id string) (wire.DaemonSession, bool) { s, ok := b[id]; return s, ok }

func open(t *testing.T) (*usage.Events, *session.Writer) {
	t.Helper()
	return openWith(t, nil, "me@example.com")
}

func openWith(t *testing.T, sessions session.RowSessions, human string) (*usage.Events, *session.Writer) {
	t.Helper()
	st := usagetest.Open(t, time.Now)
	runs := func(run string) string {
		if run == "r1" {
			return "OVERSIRE-9"
		}
		return ""
	}
	return st, session.NewWriter(st, event.NewResolver(st.Log(), runs), sessions, "mini", human, nil)
}

func item(t *testing.T, st *usage.Events, key string) []wire.Event {
	t.Helper()
	p, err := st.Log().Query(context.Background(), wire.EventQuery{Item: key, Tree: true})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range p.Events {
		if pr := cat.Problems(e.EventDraft); len(pr) > 0 {
			t.Errorf("%s: %v", e.ID, pr)
		}
	}
	return p.Events
}

func kinds(rows []wire.Event) []string {
	var out []string
	for _, e := range rows {
		out = append(out, e.Kind)
	}
	return out
}

func TestWriterFillsTheRow(t *testing.T) {
	sessions := book{"s1": {ID: "s1", Key: "work:OVERSIRE-380", Harness: "claude", Model: "opus", Repo: "oversire/cli", Cwd: "/x"}}
	st, w := openWith(t, sessions, "me@example.com")
	if _, err := st.SetLinks(context.Background(), []wire.ItemLink{{Item: "OVERSIRE-380", Parent: "OVERSIRE-377"}}); err != nil {
		t.Fatal(err)
	}
	w.AddSession(context.Background(), "s1", wire.EventDraft{ID: "t:1", Kind: wire.KindTurnStarted, ActorType: wire.ActorAgent, Via: "hook", Summary: "Turn 1 started",
		Payload: json.RawMessage(`{"turn":1}`)})
	w.AddSession(context.Background(), "", wire.EventDraft{ID: "t:2", Kind: wire.KindPromptSubmitted, Item: "OVERSIRE-380", ActorType: wire.ActorHuman, Via: "hook", Summary: "hi", Private: true,
		Payload: json.RawMessage(`{"turn":1}`)})
	delete(sessions, "s1")
	w.AddSession(context.Background(), "s1", wire.EventDraft{ID: "t:3", Kind: wire.KindSessionEnded, ActorType: wire.ActorSystem, Via: "hook", Summary: "Session ended"})
	w.AddSession(context.Background(), "", wire.EventDraft{ID: "t:bad", Kind: "nodot", ActorType: wire.ActorHuman, Via: "hook"})
	w.Flush(context.Background())

	rows := item(t, st, "OVERSIRE-377")
	if len(rows) != 3 {
		t.Fatalf("rows %v", kinds(rows))
	}
	if e := rows[2]; e.Item != "OVERSIRE-380" || e.Session != "work:OVERSIRE-380" || e.Actor != "oversire" {
		t.Errorf("end row of a dropped session %+v", e.EventDraft)
	}
	a := rows[0]
	if a.Item != "OVERSIRE-380" || a.ParentItem != "OVERSIRE-377" || a.Session != "work:OVERSIRE-380" || a.Repo != "oversire/cli" ||
		a.Machine != "mini" || a.Actor != "claude/opus" || a.OnBehalf != "me@example.com" || a.At.IsZero() {
		t.Errorf("filled %+v", a.EventDraft)
	}
	if rows[1].Actor != "me@example.com" {
		t.Errorf("human actor %q", rows[1].Actor)
	}
}

func TestSessionRows(t *testing.T) {
	st, w := open(t)
	r := session.NewSessionRows(w)
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	s := wire.DaemonSession{ID: "s2", Key: "work:OVERSIRE-12", Harness: "codex", Runtime: "orca", Sources: []string{"orca"}, StartedAt: &t0}
	step := func(min int, phase wire.SessionPhase, reason wire.SessionReason, action string) {
		s.State, s.Reason, s.StateSince = phase, reason, t0.Add(time.Duration(min)*time.Minute)
		r.OnSend(s, cmp.Or(action, string(phase)), s.StateSince)
	}
	step(0, wire.PhaseWorking, "", "")
	step(5, wire.PhaseWaiting, wire.ReasonPermission, "")
	step(7, wire.PhaseWorking, "", "")
	step(9, wire.PhaseDone, "", "")
	step(10, wire.PhaseDone, "", "removed")
	hooked := s
	hooked.ID, hooked.Sources = "s3", []string{string(wire.SessionSourceHook)}
	r.OnSend(hooked, string(wire.PhaseWorking), t0)
	w.Flush(context.Background())

	got := kinds(item(t, st, "OVERSIRE-12"))
	want := []string{wire.KindSessionStarted, wire.KindTurnStarted, wire.KindWaitStarted, wire.KindWaitEnded, wire.KindTurnEnded, wire.KindSessionEnded}
	if len(got) != len(want) {
		t.Fatalf("kinds %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("kinds %v, want %v", got, want)
		}
	}
	// item also checks the rows against the catalog.
	ended := item(t, st, "OVERSIRE-12")[4]
	var p struct {
		Runtime string `json:"runtime"`
	}
	if err := json.Unmarshal(ended.Payload, &p); err != nil || p.Runtime != "orca" {
		t.Errorf("turn.ended payload %s", ended.Payload)
	}
}

func TestRunbookRows(t *testing.T) {
	st, w := open(t)
	r := runbook.NewRunRows(w)
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(4 * time.Minute)
	run := wire.RunbookRun{ID: "r1", Item: wire.ItemRef{Key: "OVERSIRE-9"}, Machine: "mini", Started: t0, Updated: t0,
		Runbook: wire.Runbook{ID: "ship", Name: "Ship", Steps: []wire.RunbookStep{{ID: "plan", Name: "Plan"}, {ID: "code"}}},
		Steps:   []wire.StepRun{{Step: "plan", Round: 1, State: wire.StepWaits}}}
	r.OnChange(context.Background(), run)
	run.Steps[0].State, run.Steps[0].Started = wire.StepWorking, &t0
	r.OnChange(context.Background(), run)
	r.OnChange(context.Background(), run)
	run.Steps[0].State, run.Steps[0].Ended = wire.StepPass, &t1
	run.Steps = append(run.Steps, wire.StepRun{Step: "code", Round: 1, State: wire.StepSkipped})
	r.OnChange(context.Background(), run)
	w.Flush(context.Background())

	rows := item(t, st, "OVERSIRE-9")
	got := kinds(rows)
	want := []string{wire.KindPlanStarted, wire.KindRunbookStepStarted, wire.KindRunbookStepEnded, wire.KindRunbookStepEnded}
	if len(got) != len(want) {
		t.Fatalf("kinds %v, want %v", got, want)
	}
	var p struct {
		State       string `json:"state"`
		DurationSec int    `json:"durationSec"`
		Index       int    `json:"index"`
	}
	if err := json.Unmarshal(rows[2].Payload, &p); err != nil || p.State != "pass" || p.DurationSec != 240 {
		t.Errorf("ended payload %s", rows[2].Payload)
	}
	if err := json.Unmarshal(rows[3].Payload, &p); err != nil || p.Index != 1 {
		t.Errorf("skipped payload %s", rows[3].Payload)
	}
}

// conductKinds are the kinds of the rows of a conductor run, in the order of the run.
var conductKinds = []string{wire.KindConductStarted, wire.KindConductWorkerStarted, wire.KindConductWorkerReported,
	wire.KindConductMerged, wire.KindConductPaused, wire.KindConductResumed, wire.KindConductFinished}

// eventFixture reads a fixture of contract/fixtures/event.
func eventFixture(t *testing.T, kind string) wire.Event {
	t.Helper()
	var e wire.Event
	b, err := os.ReadFile(filepath.Join("..", "contract", "fixtures", "event", kind+".json"))
	if err != nil || json.Unmarshal(b, &e) != nil {
		t.Fatalf("%s: %v", kind, err)
	}
	return e
}

func TestConductRows(t *testing.T) {
	st, w := openWith(t, nil, "flarco@gmail.com")
	r := conduct.NewRows(w)
	t0 := time.Date(2026, 12, 21, 20, 10, 0, 0, time.UTC)
	const conductor, worker = "opencode/ses_d69f83e8", "opencode/ses_d69e0177"
	run := wire.ConductRun{ID: "r-4a44bd", Scope: wire.ConductScope{Kind: wire.ConductEpic, Project: "OVERSIRE", ShortID: "4a44bd", Item: "EPIC-7C21B1F0C2D4", Title: "Critical path"},
		Machine: "mbp", Repos: []string{"oversire", "cli", "cloud"}, Slots: 4, Workers: wire.ConductSubagent,
		Conductor: wire.ConductConductor{Session: "ses_d69f83e8", Harness: "opencode", Model: "glm-5.4"}, State: wire.ConductRunning, Started: t0,
		Tickets: []wire.ConductWorker{
			{Key: "OVERSIRE-1068", Parent: "OVERSIRE-1064", Kind: wire.ConductSubagent, State: wire.WorkerOpen},
			{Key: "OVERSIRE-1071", Parent: "OVERSIRE-1070", Kind: wire.ConductSubagent, State: wire.WorkerOpen},
			{Key: "OVERSIRE-1091", Parent: "OVERSIRE-1090", Kind: wire.ConductSubagent, State: wire.WorkerOpen},
			{Key: "OVERSIRE-1082", Parent: "OVERSIRE-1078", Kind: wire.ConductSubagent, State: wire.WorkerOpen},
		},
		Log: []wire.ConductLogLine{{At: t0, Kind: wire.KindConductStarted, Text: "Run started: 4 leaf tickets on epic-4a44bd.", ActorType: wire.ActorHuman}}}
	r.OnChange(run)
	// Each step adds its line, changes the run, and tells the change.
	step := func(min int, l wire.ConductLogLine, f func(r *wire.ConductRun, at time.Time)) {
		at := t0.Add(time.Duration(min) * time.Minute)
		run.Log = append(run.Log, l)
		run.Log[len(run.Log)-1].At = at
		f(&run, at)
		r.OnChange(run)
	}
	step(8, wire.ConductLogLine{Kind: wire.KindConductWorkerStarted, Key: "OVERSIRE-1068", ActorType: wire.ActorAgent, Actor: conductor}, func(r *wire.ConductRun, at time.Time) {
		w := &r.Tickets[0]
		w.State, w.Subagent, w.Harness, w.Model, w.Started = wire.WorkerWorking, "ses_d69e0185", "opencode", "glm-5.4", &at
	})
	step(54, wire.ConductLogLine{Kind: wire.KindConductWorkerReported, Key: "OVERSIRE-1071", ActorType: wire.ActorAgent, Actor: worker, Text: "1071 reported."}, func(r *wire.ConductRun, at time.Time) {
		w := &r.Tickets[1]
		w.State, w.Subagent, w.Reported = wire.WorkerReported, "ses_d69e0177", &at
		w.Report = &wire.ConductReport{Verdict: "done", Note: "The runs page reads the frames of the daemon.", Commits: map[string]string{"cli": "e2f3107", "oversire": "4042809", "cloud": "5dfcb52"},
			Tests: []wire.ConductTest{{Cmd: "swift test --filter ContractTests", Passed: 25}, {Cmd: "go test ./wire/", Passed: 875}}}
	})
	step(70, wire.ConductLogLine{Kind: wire.KindConductMerged, Key: "OVERSIRE-1071", ActorType: wire.ActorAgent, Actor: conductor}, func(r *wire.ConductRun, at time.Time) {
		w := &r.Tickets[1]
		w.State, w.Merged = wire.WorkerMerged, &at
		w.Merge = &wire.ConductMerge{State: "merged", Commits: map[string]string{"oversire": "9a1c7e2", "cli": "b03d91a", "cloud": "77e0f4c"}, Gate: &wire.ConductGate{Gate: 2, State: "passed"}}
	})
	step(76, wire.ConductLogLine{Kind: wire.KindConductPaused, ActorType: wire.ActorHuman}, func(r *wire.ConductRun, _ time.Time) {
		r.State, r.Reason = wire.ConductPaused, "Paused by you."
	})
	step(90, wire.ConductLogLine{Kind: wire.KindConductResumed, ActorType: wire.ActorAgent, Actor: conductor}, func(r *wire.ConductRun, _ time.Time) {
		r.State, r.Reason = wire.ConductRunning, ""
	})
	step(243, wire.ConductLogLine{Kind: wire.KindConductFinished, ActorType: wire.ActorAgent, Actor: conductor}, func(r *wire.ConductRun, at time.Time) {
		r.State, r.Ended, r.Tickets[0].State, r.Tickets[2].State, r.Tickets[3].State = wire.ConductDone, &at, wire.WorkerMerged, wire.WorkerMerged, wire.WorkerSkipped
		r.Finish = &wire.ConductFinish{Gate: &wire.ConductGate{Gate: 3, State: "passed"}, Main: map[string]string{"oversire": "3f9b2c81da"}, At: at}
	})
	w.Flush(context.Background())

	// The run rows are on the epic; the ticket rows are on their ticket. Each is the row of its contract fixture.
	rows := map[string]wire.Event{}
	for _, key := range []string{"EPIC-7C21B1F0C2D4", "OVERSIRE-1068", "OVERSIRE-1071"} {
		for _, e := range item(t, st, key) { // item also checks the rows against the catalog.
			rows[e.Kind] = e
		}
	}
	for _, kind := range conductKinds {
		want, got := eventFixture(t, kind), wire.Event{}
		var ok bool
		if got, ok = rows[kind]; !ok {
			t.Errorf("no row %s", kind)
			continue
		}
		var gotPayload, wantPayload any
		_ = json.Unmarshal(got.Payload, &gotPayload)
		_ = json.Unmarshal(want.Payload, &wantPayload)
		if got.Item != want.Item || got.ParentItem != want.ParentItem || got.Machine != want.Machine || got.ActorType != want.ActorType ||
			got.Actor != want.Actor || got.OnBehalf != want.OnBehalf || got.Via != want.Via || got.Summary != want.Summary || !got.At.Equal(want.At) ||
			!reflect.DeepEqual(gotPayload, wantPayload) {
			t.Errorf("%s:\n got %+v %s\nwant %+v %s", kind, got.EventDraft, got.Payload, want.EventDraft, want.Payload)
		}
	}
}

func TestConductRowsWriteEachLineOnce(t *testing.T) {
	st, w := open(t)
	r := conduct.NewRows(w)
	t0 := time.Date(2026, 12, 21, 20, 10, 0, 0, time.UTC)
	run := wire.ConductRun{ID: "r-a", Scope: wire.ConductScope{Kind: wire.ConductParent, Key: "OVERSIRE-1097", Item: "OVERSIRE-1097"}, Machine: "mbp",
		State: wire.ConductRunning, Started: t0, Log: []wire.ConductLogLine{{At: t0, Kind: wire.KindConductStarted, ActorType: wire.ActorHuman}}}
	r.OnChange(run)
	r.OnChange(run)
	conduct.NewRows(w).OnChange(run) // a restart: the ids are the same, so the store drops the rows.
	run.Log = append(run.Log,
		wire.ConductLogLine{At: t0, Text: "1091 parked before its tests.", ActorType: wire.ActorSystem, Actor: "oversire"},
		wire.ConductLogLine{At: t0.Add(time.Minute), Kind: wire.KindConductPaused, Text: "Run paused.", ActorType: wire.ActorHuman})
	r.OnChange(run)
	w.Flush(context.Background())

	// A line with no kind writes no row.
	if got := kinds(item(t, st, "OVERSIRE-1097")); !slices.Equal(got, []string{wire.KindConductStarted, wire.KindConductPaused}) {
		t.Fatalf("kinds %v", got)
	}
}

func TestConductRowsFinishOutcome(t *testing.T) {
	for _, c := range []struct {
		name, outcome string
		state         wire.ConductState
		finish        *wire.ConductFinish
	}{
		{"merged", "merged", wire.ConductDone, &wire.ConductFinish{Main: map[string]string{"cli": "abc"}}},
		{"stopped by you", "stopped", wire.ConductStopped, nil},
		{"waits for you", "waiting", wire.ConductWaiting, nil},
		{"mode stop", "waiting", wire.ConductDone, &wire.ConductFinish{Stopped: true}},
		{"gate 3 failed", "failed", wire.ConductStopped, &wire.ConductFinish{Stopped: true, Gate: &wire.ConductGate{State: "failed"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, w := open(t)
			conduct.NewRows(w).OnChange(wire.ConductRun{ID: "r", Scope: wire.ConductScope{Kind: wire.ConductParent, Key: "OVERSIRE-1097", Item: "OVERSIRE-1097"},
				State: c.state, Finish: c.finish, Tickets: []wire.ConductWorker{{Key: "OVERSIRE-1101", State: wire.WorkerMerged}, {Key: "OVERSIRE-1100", State: wire.WorkerWorking}},
				Log: []wire.ConductLogLine{{Kind: wire.KindConductFinished, ActorType: wire.ActorHuman}}})
			w.Flush(context.Background())
			rows := item(t, st, "OVERSIRE-1097")
			word := c.outcome
			if word == "merged" {
				word = "merged to main"
			}
			if len(rows) != 1 || rows[0].Summary != "Run finished: "+word+", 1 of 2 tickets merged" ||
				!strings.Contains(string(rows[0].Payload), `"outcome":"`+c.outcome+`"`) {
				t.Fatalf("%+v %s", rows, rows[0].Payload)
			}
		})
	}
}

func TestConductRowsUseTheTicketAndItsParent(t *testing.T) {
	st, w := open(t)
	t0 := time.Date(2026, 12, 21, 18, 50, 0, 0, time.UTC)
	const conductor = "claude/9a1f3c2e-7b4d-4e0a-8c15-2d6b7f9e1a24"
	run := wire.ConductRun{ID: "oversire-1097", Scope: wire.ConductScope{Kind: wire.ConductParent, Project: "OVERSIRE", Key: "OVERSIRE-1097", Item: "OVERSIRE-1097"},
		Machine: "mini", Repos: []string{"oversire", "cli"}, Slots: 2, Workers: wire.ConductSession, Conductor: wire.ConductConductor{Session: "9a1f", Harness: "claude"},
		State: wire.ConductPaused, Reason: "Paused: gate 2 failed on OVERSIRE-1101.", Started: t0,
		Tickets: []wire.ConductWorker{
			{Key: "OVERSIRE-1101", Parent: "OVERSIRE-1097", Kind: wire.ConductSession, State: wire.WorkerReported, Session: "c2a8", Harness: "codex",
				Report: &wire.ConductReport{Verdict: "blocked", Commits: map[string]string{"oversire": "d7e8f90", "cli": "1a2b3c4"}, Differs: []wire.ConductDiffer{{File: "a.md"}}, Open: []string{"a manual check"},
					Tests: []wire.ConductTest{{Cmd: "go test ./wire/", Passed: 5, Failed: 2}}}},
			{Key: "OVERSIRE-1100", Kind: wire.ConductSession, State: wire.WorkerMerged, Merge: &wire.ConductMerge{State: "merged", Commits: map[string]string{"cli": "abc1234"}}},
		},
		Log: []wire.ConductLogLine{
			{At: t0, Kind: wire.KindConductWorkerReported, Key: "OVERSIRE-1101", Text: "1101 reported: done, 9 commits, gate 1: 1 passed.", ActorType: wire.ActorAgent, Actor: "codex/c2a8"},
			{At: t0, Kind: wire.KindConductMerged, Key: "OVERSIRE-1100", Text: "1100 merged.", ActorType: wire.ActorAgent, Actor: conductor},
			{At: t0, Kind: wire.KindConductWorkerStarted, Key: "OVERSIRE-9", ActorType: wire.ActorAgent, Actor: conductor},
			{At: t0, Kind: wire.KindConductPaused, Text: "Run paused.", ActorType: wire.ActorHuman},
		}}
	conduct.NewRows(w).OnChange(run)
	w.Flush(context.Background())

	tree := item(t, st, "OVERSIRE-1097")
	if got := kinds(tree); !slices.Equal(got, []string{wire.KindConductWorkerReported, wire.KindConductPaused}) {
		t.Fatalf("kinds %v", got)
	}
	reported, paused := tree[0], tree[1]
	// The payload comes from the report of the ticket, not from the text of the line.
	if reported.Item != "OVERSIRE-1101" || reported.ParentItem != "OVERSIRE-1097" || reported.Machine != "mini" || reported.ActorType != wire.ActorAgent ||
		reported.Actor != "codex/c2a8" || reported.Via != "cli" || reported.Summary != "Worker reported OVERSIRE-1101: blocked, 5 passed, 2 failed" ||
		string(reported.Payload) != `{"commits":2,"differs":1,"failed":2,"open":1,"passed":5,"run":"oversire-1097","verdict":"blocked"}` {
		t.Errorf("reported %+v %s", reported.EventDraft, reported.Payload)
	}
	if paused.Item != "OVERSIRE-1097" || paused.ParentItem != "" || paused.ActorType != wire.ActorHuman || paused.Actor != "me@example.com" ||
		string(paused.Payload) != `{"reason":"Paused: gate 2 failed on OVERSIRE-1101.","run":"oversire-1097"}` {
		t.Errorf("paused %+v %s", paused.EventDraft, paused.Payload)
	}
	// A line about a ticket that the run does not have writes no row.
	if got := item(t, st, "OVERSIRE-9"); len(got) != 0 {
		t.Errorf("a ticket that the run does not have: %+v", got)
	}
	// A ticket with no parent, and a merge with no gate.
	merged := item(t, st, "OVERSIRE-1100")
	if len(merged) != 1 || merged[0].ParentItem != "" || merged[0].Summary != "Ticket merged: OVERSIRE-1100 (cli), gate 2 skipped" ||
		string(merged[0].Payload) != `{"gate":"skipped","repos":["cli"],"run":"oversire-1097"}` {
		t.Errorf("merged %+v %s", merged, merged[0].Payload)
	}
}

func TestSessionStartedNamesTheAgentAndTheEnvKeys(t *testing.T) {
	st, w := open(t)
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	s := wire.DaemonSession{ID: "s4", Key: "work:OVERSIRE-13", Harness: "claude", Runtime: "oversire", Profile: "claude-glm",
		DefinedAccount: "claude:zai", EnvKeys: []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"}, Sources: []string{"wire"}, StartedAt: &t0, State: wire.PhaseWorking, StateSince: t0}
	session.NewSessionRows(w).OnSend(s, string(wire.PhaseWorking), t0)
	w.Flush(context.Background())
	rows := item(t, st, "OVERSIRE-13")
	if len(rows) == 0 || rows[0].Kind != wire.KindSessionStarted {
		t.Fatalf("rows %v", kinds(rows))
	}
	var pl struct {
		Agent   string   `json:"agent"`
		Profile string   `json:"profile"`
		Account string   `json:"definedAccount"`
		EnvKeys []string `json:"envKeys"`
	}
	if err := json.Unmarshal(rows[0].Payload, &pl); err != nil || pl.Account != "claude:zai" || pl.Agent != "claude-glm" || pl.Profile != "claude-glm" || len(pl.EnvKeys) != 2 || pl.EnvKeys[0] != "ANTHROPIC_AUTH_TOKEN" {
		t.Fatalf("payload %s, %v", rows[0].Payload, err)
	}
}

func TestWorkerRowsWriteEachChangeOnce(t *testing.T) {
	st, w := open(t)
	r := worker.NewRows(w)
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	rec := worker.Record{Session: "w1", Key: "work:OVERSIRE-12", Harness: "codex", Model: "gpt-5", Overseer: "ov1"}
	started := worker.Change{Kind: wire.KindWorkerStarted, Record: rec, Actor: worker.ActorOverseer, Session: "ov1", At: at,
		Payload: map[string]any{"session": "w1", "harness": "codex", "model": "gpt-5", "reused": false}}
	r.OnChange(started)
	r.OnChange(started)
	r.OnChange(worker.Change{Kind: wire.KindWorkerAnswered, Record: rec, Actor: worker.ActorOverseer, Session: "ov1", At: at.Add(time.Minute),
		Payload: map[string]any{"request": "permission", "allow": true}})
	r.OnChange(worker.Change{Kind: wire.KindWorkerNudged, Record: rec, Actor: worker.ActorOverseer, Session: "ov1", At: at.Add(2 * time.Minute),
		Payload: map[string]any{"how": "interrupt"}})
	r.OnChange(worker.Change{Kind: wire.KindWorkerEscalated, Record: rec, Actor: worker.ActorSystem, Session: "ov1", At: at.Add(3 * time.Minute),
		Payload: map[string]any{"reason": "budget", "question": "Answer to give it 3 h more."}})
	r.OnChange(worker.Change{Kind: wire.KindWorkerDone, Record: rec, Actor: worker.ActorWorker, Session: "w1", At: at.Add(4 * time.Minute),
		Payload: map[string]any{"verdict": "done", "note": "Tests pass."}})
	// A worker that did no work after the continues of the pace asks the user (OVERSIRE-1148).
	r.OnChange(worker.Change{Kind: wire.KindWorkerEscalated, Record: rec, Actor: worker.ActorSystem, Session: "ov1", At: at.Add(5 * time.Minute),
		Payload: map[string]any{"reason": "pace", "question": "No work after 3 continues."}})
	w.Flush(context.Background())

	rows := item(t, st, "OVERSIRE-12")
	want := []string{wire.KindWorkerStarted, wire.KindWorkerAnswered, wire.KindWorkerNudged, wire.KindWorkerEscalated, wire.KindWorkerDone,
		wire.KindWorkerEscalated}
	if got := kinds(rows); len(got) != len(want) {
		t.Fatalf("kinds %v, want %v", got, want)
	}
	for i, k := range want {
		if rows[i].Kind != k {
			t.Fatalf("kinds %v, want %v", kinds(rows), want)
		}
	}
	checks := []struct {
		actorType               wire.ActorType
		actor, session, summary string
	}{
		{wire.ActorAgent, "claude", "ov1", "Worker started: codex"},
		{wire.ActorAgent, "claude", "ov1", "Worker permission answered"},
		{wire.ActorAgent, "claude", "ov1", "Worker interrupted"},
		{wire.ActorSystem, "oversire", "ov1", "Worker escalated to you: time budget"},
		{wire.ActorAgent, "codex/gpt-5", "w1", "Worker done"},
		{wire.ActorSystem, "oversire", "ov1", "Needs you: no work after the continues of the pace"},
	}
	for i, c := range checks {
		row := rows[i]
		if row.ActorType != c.actorType || row.Actor != c.actor || row.Session != c.session || row.Summary != c.summary {
			t.Errorf("row %d %s: %s %s %s %q", i, row.Kind, row.ActorType, row.Actor, row.Session, row.Summary)
		}
	}
	if string(rows[4].Payload) == "" || !strings.Contains(string(rows[4].Payload), "Tests pass.") || strings.Contains(rows[4].Summary, "Tests") {
		t.Errorf("done payload %s summary %q", rows[4].Payload, rows[4].Summary)
	}
}

func TestClaimRowFollowsTheCatalog(t *testing.T) {
	st, w := open(t)
	s := wire.DaemonSession{ID: "t1:l1", Key: "work:A-1", Harness: "claude", Runtime: "orca"}
	orders.NewClaimRows(w).OnClaim(session.Claim{Session: s, Previous: "plan:A-1", Freed: []string{"t2:l1"}, Changed: true}, "new")
	w.Flush(context.Background())
	rows := item(t, st, "A-1")
	if len(rows) != 1 {
		t.Fatalf("rows %v", kinds(rows))
	}
	e := rows[0]
	if e.Kind != wire.KindSessionClaimed || e.Item != "A-1" || e.Session != "work:A-1" || e.Actor != "claude" || e.ActorType != wire.ActorAgent {
		t.Errorf("row %+v", e.EventDraft)
	}
	var pl struct {
		Key, Role, Runtime, Previous string
		Freed                        []string
	}
	if err := json.Unmarshal(e.Payload, &pl); err != nil || pl.Key != "work:A-1" || pl.Role != "new" || pl.Runtime != "orca" ||
		pl.Previous != "plan:A-1" || len(pl.Freed) != 1 {
		t.Errorf("payload %s, %v", e.Payload, err)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if p := cat.Problems(e.EventDraft); len(p) > 0 {
		t.Errorf("problems %v", p)
	}
}

func TestSessionRowsWaitEndCause(t *testing.T) {
	st, w := open(t)
	r := session.NewSessionRows(w)
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	s := wire.DaemonSession{ID: "s4", Key: "work:OVERSIRE-14", Harness: "codex", Runtime: "orca", Sources: []string{"orca"}, StartedAt: &t0}
	step := func(min int, phase wire.SessionPhase, reason wire.SessionReason, action string) {
		s.State, s.Reason, s.StateSince = phase, reason, t0.Add(time.Duration(min)*time.Minute)
		r.OnSend(s, cmp.Or(action, string(phase)), s.StateSince)
	}
	step(0, wire.PhaseWorking, "", "")
	step(1, wire.PhaseWaiting, wire.ReasonPermission, "")
	step(2, wire.PhaseWorking, "", "")
	step(3, wire.PhaseDone, wire.ReasonQuestion, "")
	step(4, wire.PhaseWorking, "", "")
	step(5, wire.PhaseWaiting, wire.ReasonPermission, "")
	step(6, wire.PhaseDone, "", "")
	step(7, wire.PhaseWaiting, wire.ReasonQuestion, "")
	step(8, wire.PhaseWaiting, wire.ReasonQuestion, "removed")
	w.Flush(context.Background())

	var causes, turnEnd []string
	for _, e := range item(t, st, "OVERSIRE-14") {
		var p struct {
			Cause     string `json:"cause"`
			AtTurnEnd bool   `json:"atTurnEnd"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		switch e.Kind {
		case wire.KindWaitEnded:
			causes = append(causes, p.Cause)
		case wire.KindWaitStarted:
			turnEnd = append(turnEnd, strconv.FormatBool(p.AtTurnEnd))
		}
	}
	if strings.Join(causes, " ") != "answer answer agent sessionEnd" {
		t.Errorf("causes %v", causes)
	}
	if strings.Join(turnEnd, " ") != "false true false false" {
		t.Errorf("atTurnEnd %v", turnEnd)
	}
}

func TestSessionRowsIgnoreAutoChange(t *testing.T) {
	st, w := open(t)
	t0 := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	s := wire.DaemonSession{ID: "s5", Key: "work:OVERSIRE-14", Harness: "codex", Runtime: "orca", Sources: []string{"orca"}, StartedAt: &t0, State: wire.PhaseWorking, StateSince: t0}
	r := session.NewSessionRows(w)
	// An auto change of an unknown session makes no session.started row.
	r.OnSend(s, session.ActionAuto, t0)
	r.OnSend(s, string(wire.PhaseWorking), t0)
	r.OnSend(s, session.ActionAuto, t0.Add(time.Minute))
	w.Flush(context.Background())
	got := kinds(item(t, st, "OVERSIRE-14"))
	if want := []string{wire.KindSessionStarted, wire.KindTurnStarted}; !slices.Equal(got, want) {
		t.Fatalf("kinds %v, want %v", got, want)
	}
}

type fakeFiller struct{ calls []wire.DaemonSession }

func (f *fakeFiller) Fill(_ context.Context, d *wire.EventDraft, s wire.DaemonSession) {
	f.calls = append(f.calls, s)
	if d.Kind == wire.KindTurnEnded {
		d.Payload = json.RawMessage(`{"turn":1,"tools":0,"tokens":{"input":1,"output":2,"cacheRead":3,"cacheWrite5m":4,"cacheWrite1h":5,"reasoning":0}}`)
	}
}

func TestWriterFillsTokens(t *testing.T) {
	st, w := open(t)
	f := &fakeFiller{}
	w.WithTokens(f)
	s := wire.DaemonSession{ID: "s1", Key: "work:OVERSIRE-380", Harness: "claude", HarnessSession: "hs-1"}
	w.AddFor(context.Background(), s, wire.EventDraft{ID: "t:1", Kind: wire.KindTurnEnded, ActorType: wire.ActorAgent, Via: "hook", Summary: "Turn 1 ended",
		Payload: json.RawMessage(`{"turn":1,"tools":0}`)})
	w.AddFor(context.Background(), s, wire.EventDraft{ID: "t:2", Kind: wire.KindTurnStarted, ActorType: wire.ActorAgent, Via: "hook", Summary: "Turn 2 started",
		Payload: json.RawMessage(`{"turn":2}`)})
	w.Flush(context.Background())
	rows := item(t, st, "OVERSIRE-380")
	if len(rows) != 2 || len(f.calls) != 2 || f.calls[0].HarnessSession != "hs-1" {
		t.Fatalf("rows %d, calls %+v", len(rows), f.calls)
	}
	for _, e := range rows {
		hasTokens := strings.Contains(string(e.Payload), `"tokens"`)
		if hasTokens != (e.Kind == wire.KindTurnEnded) {
			t.Errorf("%s payload %s", e.Kind, e.Payload)
		}
	}
}

type sink []wire.EventDraft

func (s *sink) Append(_ context.Context, drafts []wire.EventDraft) ([]wire.Event, error) {
	*s = append(*s, drafts...)
	return nil, nil
}

// git and $USER can both be empty, and a system caller can give no via. Such a row must not be lost.
func TestARowWithNoNameIsKept(t *testing.T) {
	t.Setenv("USER", "")
	var got sink
	w := session.NewWriter(&got, nil, book{}, "mini", "", nil)
	row := wire.EventDraft{ID: "t:1", Kind: wire.KindSettingsChanged, ActorType: wire.ActorHuman, Via: "cli", Summary: "Changed"}
	w.AddSession(context.Background(), "", row)
	row.ID, row.ActorType, row.Via = "t:2", wire.ActorSystem, ""
	w.AddSession(context.Background(), "", row)
	w.Flush(context.Background())
	if len(got) != 2 || got[0].Actor != "user" || got[1].Via != "daemon" {
		t.Fatalf("rows %+v", got)
	}
}

func TestARowHasTheTraceOfTheContext(t *testing.T) {
	var got sink
	w := session.NewWriter(&got, nil, book{}, "mini", "me@example.com", nil)
	ctx := obs.WithTrace(context.Background(), "0123456789abcdef0123456789abcdef")
	row := wire.EventDraft{ID: "t:1", Kind: wire.KindSessionEnded, ActorType: wire.ActorSystem, Via: "hook", Summary: "Session ended"}
	w.AddSession(ctx, "", row)
	row.ID, row.Trace = "t:2", "ffffffffffffffffffffffffffffffff" // a row with a trace keeps it
	w.AddFor(ctx, wire.DaemonSession{}, row)
	w.Flush(context.Background())
	if len(got) != 2 || got[0].Trace != "0123456789abcdef0123456789abcdef" || got[1].Trace != "ffffffffffffffffffffffffffffffff" {
		t.Fatalf("rows %+v", got)
	}
}
