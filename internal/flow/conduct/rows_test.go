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
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/usagetest"
)

type rowSessions map[string]session.DaemonSession

func (b rowSessions) Get(id string) (session.DaemonSession, bool) { s, ok := b[id]; return s, ok }

func itemRows(t *testing.T, st *usage.Events, key string) []event.Record {
	t.Helper()
	p, err := st.Log().Query(context.Background(), event.EventQuery{Item: key, Tree: true})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := event.LoadCatalog()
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

func rowKinds(rows []event.Record) []string {
	var out []string
	for _, e := range rows {
		out = append(out, e.Kind)
	}
	return out
}

func TestWriterFillsTheRow(t *testing.T) {
	sessions := rowSessions{"s1": {ID: "s1", Key: "work:OVERSIRE-380", Harness: "claude", Model: "opus", Repo: "oversire/cli", Cwd: "/x"}}
	st, w := usagetest.OpenWriter(t, sessions, "me@example.com")
	if _, err := st.SetLinks(context.Background(), []source.ItemLink{{Item: "OVERSIRE-380", Parent: "OVERSIRE-377"}}); err != nil {
		t.Fatal(err)
	}
	w.AddSession(context.Background(), "s1", event.Draft{ID: "t:1", Kind: session.KindTurnStarted, ActorType: event.ActorAgent, Via: "hook", Summary: "Turn 1 started",
		Payload: json.RawMessage(`{"turn":1}`)})
	w.AddSession(context.Background(), "", event.Draft{ID: "t:2", Kind: session.KindPromptSubmitted, Item: "OVERSIRE-380", ActorType: event.ActorHuman, Via: "hook", Summary: "hi", Private: true,
		Payload: json.RawMessage(`{"turn":1}`)})
	delete(sessions, "s1")
	w.AddSession(context.Background(), "s1", event.Draft{ID: "t:3", Kind: session.KindSessionEnded, ActorType: event.ActorSystem, Via: "hook", Summary: "Session ended"})
	w.AddSession(context.Background(), "", event.Draft{ID: "t:bad", Kind: "nodot", ActorType: event.ActorHuman, Via: "hook"})
	w.Flush(context.Background())

	rows := itemRows(t, st, "OVERSIRE-377")
	if len(rows) != 3 {
		t.Fatalf("rows %v", rowKinds(rows))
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
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	r := session.NewSessionRows(w)
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	s := session.DaemonSession{ID: "s2", Key: "work:OVERSIRE-12", Harness: "codex", Runtime: "orca", Sources: []string{"orca"}, StartedAt: &t0}
	step := func(min int, phase session.SessionPhase, reason session.SessionReason, action string) {
		s.State, s.Reason, s.StateSince = phase, reason, t0.Add(time.Duration(min)*time.Minute)
		r.OnSend(s, cmp.Or(action, string(phase)), s.StateSince)
	}
	step(0, session.PhaseWorking, "", "")
	step(5, session.PhaseWaiting, session.ReasonPermission, "")
	step(7, session.PhaseWorking, "", "")
	step(9, session.PhaseDone, "", "")
	step(10, session.PhaseDone, "", "removed")
	hooked := s
	hooked.ID, hooked.Sources = "s3", []string{string(session.SessionSourceHook)}
	r.OnSend(hooked, string(session.PhaseWorking), t0)
	w.Flush(context.Background())

	got := rowKinds(itemRows(t, st, "OVERSIRE-12"))
	want := []string{session.KindSessionStarted, session.KindTurnStarted, session.KindWaitStarted, session.KindWaitEnded, session.KindTurnEnded, session.KindSessionEnded}
	if len(got) != len(want) {
		t.Fatalf("kinds %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("kinds %v, want %v", got, want)
		}
	}
	// itemRows also checks the rows against the catalog.
	ended := itemRows(t, st, "OVERSIRE-12")[4]
	var p struct {
		Runtime string `json:"runtime"`
	}
	if err := json.Unmarshal(ended.Payload, &p); err != nil || p.Runtime != "orca" {
		t.Errorf("turn.ended payload %s", ended.Payload)
	}
}

func TestRunbookRows(t *testing.T) {
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	r := runbook.NewRunRows(w)
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(4 * time.Minute)
	run := runbook.RunbookRun{ID: "r1", Item: session.ItemRef{Key: "OVERSIRE-9"}, Machine: "mini", Started: t0, Updated: t0,
		Runbook: settings.Runbook{ID: "ship", Name: "Ship", Steps: []settings.RunbookStep{{ID: "plan", Name: "Plan"}, {ID: "code"}}},
		Steps:   []runbook.StepRun{{Step: "plan", Round: 1, State: runbook.StepWaits}}}
	r.OnChange(context.Background(), run)
	run.Steps[0].State, run.Steps[0].Started = runbook.StepWorking, &t0
	r.OnChange(context.Background(), run)
	r.OnChange(context.Background(), run)
	run.Steps[0].State, run.Steps[0].Ended = runbook.StepPass, &t1
	run.Steps = append(run.Steps, runbook.StepRun{Step: "code", Round: 1, State: runbook.StepSkipped})
	r.OnChange(context.Background(), run)
	w.Flush(context.Background())

	rows := itemRows(t, st, "OVERSIRE-9")
	got := rowKinds(rows)
	want := []string{launch.KindPlanStarted, runbook.KindRunbookStepStarted, runbook.KindRunbookStepEnded, runbook.KindRunbookStepEnded}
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
var conductKinds = []string{conduct.KindConductStarted, conduct.KindConductWorkerStarted, conduct.KindConductWorkerReported,
	conduct.KindConductMerged, conduct.KindConductPaused, conduct.KindConductResumed, conduct.KindConductFinished}

// eventFixture reads a fixture of contract/fixtures/event.
func eventFixture(t *testing.T, kind string) event.Record {
	t.Helper()
	var e event.Record
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "fixtures", "event", kind+".json"))
	if err != nil || json.Unmarshal(b, &e) != nil {
		t.Fatalf("%s: %v", kind, err)
	}
	return e
}

func TestConductRows(t *testing.T) {
	st, w := usagetest.OpenWriter(t, nil, "flarco@gmail.com")
	r := conduct.NewRows(w)
	t0 := time.Date(2026, 12, 21, 20, 10, 0, 0, time.UTC)
	const conductor, worker = "opencode/ses_d69f83e8", "opencode/ses_d69e0177"
	run := conduct.ConductRun{ID: "r-4a44bd", Scope: conduct.ConductScope{Kind: conduct.ConductEpic, Project: "OVERSIRE", ShortID: "4a44bd", Item: "EPIC-7C21B1F0C2D4", Title: "Critical path"},
		Machine: "mbp", Repos: []string{"oversire", "cli", "cloud"}, Slots: 4, Workers: conduct.ConductSubagent,
		Conductor: conduct.ConductConductor{Session: "ses_d69f83e8", Harness: "opencode", Model: "glm-5.4"}, State: conduct.ConductRunning, Started: t0,
		Tickets: []conduct.ConductWorker{
			{Key: "OVERSIRE-1068", Parent: "OVERSIRE-1064", Kind: conduct.ConductSubagent, State: conduct.WorkerOpen},
			{Key: "OVERSIRE-1071", Parent: "OVERSIRE-1070", Kind: conduct.ConductSubagent, State: conduct.WorkerOpen},
			{Key: "OVERSIRE-1091", Parent: "OVERSIRE-1090", Kind: conduct.ConductSubagent, State: conduct.WorkerOpen},
			{Key: "OVERSIRE-1082", Parent: "OVERSIRE-1078", Kind: conduct.ConductSubagent, State: conduct.WorkerOpen},
		},
		Log: []conduct.ConductLogLine{{At: t0, Kind: conduct.KindConductStarted, Text: "Run started: 4 leaf tickets on epic-4a44bd.", ActorType: event.ActorHuman}}}
	r.OnChange(run)
	// Each step adds its line, changes the run, and tells the change.
	step := func(min int, l conduct.ConductLogLine, f func(r *conduct.ConductRun, at time.Time)) {
		at := t0.Add(time.Duration(min) * time.Minute)
		run.Log = append(run.Log, l)
		run.Log[len(run.Log)-1].At = at
		f(&run, at)
		r.OnChange(run)
	}
	step(8, conduct.ConductLogLine{Kind: conduct.KindConductWorkerStarted, Key: "OVERSIRE-1068", ActorType: event.ActorAgent, Actor: conductor}, func(r *conduct.ConductRun, at time.Time) {
		w := &r.Tickets[0]
		w.State, w.Subagent, w.Harness, w.Model, w.Started = conduct.WorkerWorking, "ses_d69e0185", "opencode", "glm-5.4", &at
	})
	step(54, conduct.ConductLogLine{Kind: conduct.KindConductWorkerReported, Key: "OVERSIRE-1071", ActorType: event.ActorAgent, Actor: worker, Text: "1071 reported."}, func(r *conduct.ConductRun, at time.Time) {
		w := &r.Tickets[1]
		w.State, w.Subagent, w.Reported = conduct.WorkerReported, "ses_d69e0177", &at
		w.Report = &conduct.ConductReport{Verdict: "done", Note: "The runs page reads the frames of the daemon.", Commits: map[string]string{"cli": "e2f3107", "oversire": "4042809", "cloud": "5dfcb52"},
			Tests: []conduct.ConductTest{{Cmd: "swift test --filter ContractTests", Passed: 25}, {Cmd: "go test ./wire/", Passed: 875}}}
	})
	step(70, conduct.ConductLogLine{Kind: conduct.KindConductMerged, Key: "OVERSIRE-1071", ActorType: event.ActorAgent, Actor: conductor}, func(r *conduct.ConductRun, at time.Time) {
		w := &r.Tickets[1]
		w.State, w.Merged = conduct.WorkerMerged, &at
		w.Merge = &conduct.ConductMerge{State: "merged", Commits: map[string]string{"oversire": "9a1c7e2", "cli": "b03d91a", "cloud": "77e0f4c"}, Gate: &conduct.ConductGate{Gate: 2, State: "passed"}}
	})
	step(76, conduct.ConductLogLine{Kind: conduct.KindConductPaused, ActorType: event.ActorHuman}, func(r *conduct.ConductRun, _ time.Time) {
		r.State, r.Reason = conduct.ConductPaused, "Paused by you."
	})
	step(90, conduct.ConductLogLine{Kind: conduct.KindConductResumed, ActorType: event.ActorAgent, Actor: conductor}, func(r *conduct.ConductRun, _ time.Time) {
		r.State, r.Reason = conduct.ConductRunning, ""
	})
	step(243, conduct.ConductLogLine{Kind: conduct.KindConductFinished, ActorType: event.ActorAgent, Actor: conductor}, func(r *conduct.ConductRun, at time.Time) {
		r.State, r.Ended, r.Tickets[0].State, r.Tickets[2].State, r.Tickets[3].State = conduct.ConductDone, &at, conduct.WorkerMerged, conduct.WorkerMerged, conduct.WorkerSkipped
		r.Finish = &conduct.ConductFinish{Gate: &conduct.ConductGate{Gate: 3, State: "passed"}, Main: map[string]string{"oversire": "3f9b2c81da"}, At: at}
	})
	w.Flush(context.Background())

	// The run rows are on the epic; the ticket rows are on their ticket. Each is the row of its contract fixture.
	rows := map[string]event.Record{}
	for _, key := range []string{"EPIC-7C21B1F0C2D4", "OVERSIRE-1068", "OVERSIRE-1071"} {
		for _, e := range itemRows(t, st, key) { // itemRows also checks the rows against the catalog.
			rows[e.Kind] = e
		}
	}
	for _, kind := range conductKinds {
		want := eventFixture(t, kind)
		got, ok := rows[kind]
		if !ok {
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
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	r := conduct.NewRows(w)
	t0 := time.Date(2026, 12, 21, 20, 10, 0, 0, time.UTC)
	run := conduct.ConductRun{ID: "r-a", Scope: conduct.ConductScope{Kind: conduct.ConductParent, Key: "OVERSIRE-1097", Item: "OVERSIRE-1097"}, Machine: "mbp",
		State: conduct.ConductRunning, Started: t0, Log: []conduct.ConductLogLine{{At: t0, Kind: conduct.KindConductStarted, ActorType: event.ActorHuman}}}
	r.OnChange(run)
	r.OnChange(run)
	conduct.NewRows(w).OnChange(run) // a restart: the ids are the same, so the store drops the rows.
	run.Log = append(run.Log,
		conduct.ConductLogLine{At: t0, Text: "1091 parked before its tests.", ActorType: event.ActorSystem, Actor: "oversire"},
		conduct.ConductLogLine{At: t0.Add(time.Minute), Kind: conduct.KindConductPaused, Text: "Run paused.", ActorType: event.ActorHuman})
	r.OnChange(run)
	w.Flush(context.Background())

	// A line with no kind writes no row.
	if got := rowKinds(itemRows(t, st, "OVERSIRE-1097")); !slices.Equal(got, []string{conduct.KindConductStarted, conduct.KindConductPaused}) {
		t.Fatalf("kinds %v", got)
	}
}

func TestConductRowsFinishOutcome(t *testing.T) {
	for _, c := range []struct {
		name, outcome string
		state         conduct.ConductState
		finish        *conduct.ConductFinish
	}{
		{"merged", "merged", conduct.ConductDone, &conduct.ConductFinish{Main: map[string]string{"cli": "abc"}}},
		{"stopped by you", "stopped", conduct.ConductStopped, nil},
		{"waits for you", "waiting", conduct.ConductWaiting, nil},
		{"mode stop", "waiting", conduct.ConductDone, &conduct.ConductFinish{Stopped: true}},
		{"gate 3 failed", "failed", conduct.ConductStopped, &conduct.ConductFinish{Stopped: true, Gate: &conduct.ConductGate{State: "failed"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, w := usagetest.OpenWriter(t, nil, "me@example.com")
			conduct.NewRows(w).OnChange(conduct.ConductRun{ID: "r", Scope: conduct.ConductScope{Kind: conduct.ConductParent, Key: "OVERSIRE-1097", Item: "OVERSIRE-1097"},
				State: c.state, Finish: c.finish, Tickets: []conduct.ConductWorker{{Key: "OVERSIRE-1101", State: conduct.WorkerMerged}, {Key: "OVERSIRE-1100", State: conduct.WorkerWorking}},
				Log: []conduct.ConductLogLine{{Kind: conduct.KindConductFinished, ActorType: event.ActorHuman}}})
			w.Flush(context.Background())
			rows := itemRows(t, st, "OVERSIRE-1097")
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
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	t0 := time.Date(2026, 12, 21, 18, 50, 0, 0, time.UTC)
	const conductor = "claude/9a1f3c2e-7b4d-4e0a-8c15-2d6b7f9e1a24"
	run := conduct.ConductRun{ID: "oversire-1097", Scope: conduct.ConductScope{Kind: conduct.ConductParent, Project: "OVERSIRE", Key: "OVERSIRE-1097", Item: "OVERSIRE-1097"},
		Machine: "mini", Repos: []string{"oversire", "cli"}, Slots: 2, Workers: conduct.ConductSession, Conductor: conduct.ConductConductor{Session: "9a1f", Harness: "claude"},
		State: conduct.ConductPaused, Reason: "Paused: gate 2 failed on OVERSIRE-1101.", Started: t0,
		Tickets: []conduct.ConductWorker{
			{Key: "OVERSIRE-1101", Parent: "OVERSIRE-1097", Kind: conduct.ConductSession, State: conduct.WorkerReported, Session: "c2a8", Harness: "codex",
				Report: &conduct.ConductReport{Verdict: "blocked", Commits: map[string]string{"oversire": "d7e8f90", "cli": "1a2b3c4"}, Differs: []conduct.ConductDiffer{{File: "a.md"}}, Open: []string{"a manual check"},
					Tests: []conduct.ConductTest{{Cmd: "go test ./wire/", Passed: 5, Failed: 2}}}},
			{Key: "OVERSIRE-1100", Kind: conduct.ConductSession, State: conduct.WorkerMerged, Merge: &conduct.ConductMerge{State: "merged", Commits: map[string]string{"cli": "abc1234"}}},
		},
		Log: []conduct.ConductLogLine{
			{At: t0, Kind: conduct.KindConductWorkerReported, Key: "OVERSIRE-1101", Text: "1101 reported: done, 9 commits, gate 1: 1 passed.", ActorType: event.ActorAgent, Actor: "codex/c2a8"},
			{At: t0, Kind: conduct.KindConductMerged, Key: "OVERSIRE-1100", Text: "1100 merged.", ActorType: event.ActorAgent, Actor: conductor},
			{At: t0, Kind: conduct.KindConductWorkerStarted, Key: "OVERSIRE-9", ActorType: event.ActorAgent, Actor: conductor},
			{At: t0, Kind: conduct.KindConductPaused, Text: "Run paused.", ActorType: event.ActorHuman},
		}}
	conduct.NewRows(w).OnChange(run)
	w.Flush(context.Background())

	tree := itemRows(t, st, "OVERSIRE-1097")
	if got := rowKinds(tree); !slices.Equal(got, []string{conduct.KindConductWorkerReported, conduct.KindConductPaused}) {
		t.Fatalf("kinds %v", got)
	}
	reported, paused := tree[0], tree[1]
	// The payload comes from the report of the ticket, not from the text of the line.
	if reported.Item != "OVERSIRE-1101" || reported.ParentItem != "OVERSIRE-1097" || reported.Machine != "mini" || reported.ActorType != event.ActorAgent ||
		reported.Actor != "codex/c2a8" || reported.Via != "cli" || reported.Summary != "Worker reported OVERSIRE-1101: blocked, 5 passed, 2 failed" ||
		string(reported.Payload) != `{"commits":2,"differs":1,"failed":2,"open":1,"passed":5,"run":"oversire-1097","verdict":"blocked"}` {
		t.Errorf("reported %+v %s", reported.EventDraft, reported.Payload)
	}
	if paused.Item != "OVERSIRE-1097" || paused.ParentItem != "" || paused.ActorType != event.ActorHuman || paused.Actor != "me@example.com" ||
		string(paused.Payload) != `{"reason":"Paused: gate 2 failed on OVERSIRE-1101.","run":"oversire-1097"}` {
		t.Errorf("paused %+v %s", paused.EventDraft, paused.Payload)
	}
	// A line about a ticket that the run does not have writes no row.
	if got := itemRows(t, st, "OVERSIRE-9"); len(got) != 0 {
		t.Errorf("a ticket that the run does not have: %+v", got)
	}
	// A ticket with no parent, and a merge with no gate.
	merged := itemRows(t, st, "OVERSIRE-1100")
	if len(merged) != 1 || merged[0].ParentItem != "" || merged[0].Summary != "Ticket merged: OVERSIRE-1100 (cli), gate 2 skipped" ||
		string(merged[0].Payload) != `{"gate":"skipped","repos":["cli"],"run":"oversire-1097"}` {
		t.Errorf("merged %+v %s", merged, merged[0].Payload)
	}
}

func TestSessionStartedNamesTheAgentAndTheEnvKeys(t *testing.T) {
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	s := session.DaemonSession{ID: "s4", Key: "work:OVERSIRE-13", Harness: "claude", Runtime: "oversire", Profile: "claude-glm",
		DefinedAccount: "claude:zai", EnvKeys: []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"}, Sources: []string{"wire"}, StartedAt: &t0, State: session.PhaseWorking, StateSince: t0}
	session.NewSessionRows(w).OnSend(s, string(session.PhaseWorking), t0)
	w.Flush(context.Background())
	rows := itemRows(t, st, "OVERSIRE-13")
	if len(rows) == 0 || rows[0].Kind != session.KindSessionStarted {
		t.Fatalf("rows %v", rowKinds(rows))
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
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	r := worker.NewRows(w)
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	rec := worker.Record{Session: "w1", Key: "work:OVERSIRE-12", Harness: "codex", Model: "gpt-5", Overseer: "ov1"}
	started := worker.Change{Kind: worker.KindWorkerStarted, Record: rec, Actor: worker.ActorOverseer, Session: "ov1", At: at,
		Payload: map[string]any{"session": "w1", "harness": "codex", "model": "gpt-5", "reused": false}}
	r.OnChange(started)
	r.OnChange(started)
	r.OnChange(worker.Change{Kind: worker.KindWorkerAnswered, Record: rec, Actor: worker.ActorOverseer, Session: "ov1", At: at.Add(time.Minute),
		Payload: map[string]any{"request": "permission", "allow": true}})
	r.OnChange(worker.Change{Kind: worker.KindWorkerNudged, Record: rec, Actor: worker.ActorOverseer, Session: "ov1", At: at.Add(2 * time.Minute),
		Payload: map[string]any{"how": "interrupt"}})
	r.OnChange(worker.Change{Kind: worker.KindWorkerEscalated, Record: rec, Actor: worker.ActorSystem, Session: "ov1", At: at.Add(3 * time.Minute),
		Payload: map[string]any{"reason": "budget", "question": "Answer to give it 3 h more."}})
	r.OnChange(worker.Change{Kind: worker.KindWorkerDone, Record: rec, Actor: worker.ActorWorker, Session: "w1", At: at.Add(4 * time.Minute),
		Payload: map[string]any{"verdict": "done", "note": "Tests pass."}})
	// A worker that did no work after the continues of the pace asks the user (OVERSIRE-1148).
	r.OnChange(worker.Change{Kind: worker.KindWorkerEscalated, Record: rec, Actor: worker.ActorSystem, Session: "ov1", At: at.Add(5 * time.Minute),
		Payload: map[string]any{"reason": "pace", "question": "No work after 3 continues."}})
	w.Flush(context.Background())

	rows := itemRows(t, st, "OVERSIRE-12")
	want := []string{worker.KindWorkerStarted, worker.KindWorkerAnswered, worker.KindWorkerNudged, worker.KindWorkerEscalated, worker.KindWorkerDone,
		worker.KindWorkerEscalated}
	if got := rowKinds(rows); len(got) != len(want) {
		t.Fatalf("kinds %v, want %v", got, want)
	}
	for i, k := range want {
		if rows[i].Kind != k {
			t.Fatalf("kinds %v, want %v", rowKinds(rows), want)
		}
	}
	checks := []struct {
		actorType               event.ActorType
		actor, session, summary string
	}{
		{event.ActorAgent, "claude", "ov1", "Worker started: codex"},
		{event.ActorAgent, "claude", "ov1", "Worker permission answered"},
		{event.ActorAgent, "claude", "ov1", "Worker interrupted"},
		{event.ActorSystem, "oversire", "ov1", "Worker escalated to you: time budget"},
		{event.ActorAgent, "codex/gpt-5", "w1", "Worker done"},
		{event.ActorSystem, "oversire", "ov1", "Needs you: no work after the continues of the pace"},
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
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	s := session.DaemonSession{ID: "t1:l1", Key: "work:A-1", Harness: "claude", Runtime: "orca"}
	orders.NewClaimRows(w).OnClaim(session.Claim{Session: s, Previous: "plan:A-1", Freed: []string{"t2:l1"}, Changed: true}, "new")
	w.Flush(context.Background())
	rows := itemRows(t, st, "A-1")
	if len(rows) != 1 {
		t.Fatalf("rows %v", rowKinds(rows))
	}
	e := rows[0]
	if e.Kind != session.KindSessionClaimed || e.Item != "A-1" || e.Session != "work:A-1" || e.Actor != "claude" || e.ActorType != event.ActorAgent {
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
	cat, err := event.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if p := cat.Problems(e.EventDraft); len(p) > 0 {
		t.Errorf("problems %v", p)
	}
}

func TestSessionRowsWaitEndCause(t *testing.T) {
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	r := session.NewSessionRows(w)
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	s := session.DaemonSession{ID: "s4", Key: "work:OVERSIRE-14", Harness: "codex", Runtime: "orca", Sources: []string{"orca"}, StartedAt: &t0}
	step := func(min int, phase session.SessionPhase, reason session.SessionReason, action string) {
		s.State, s.Reason, s.StateSince = phase, reason, t0.Add(time.Duration(min)*time.Minute)
		r.OnSend(s, cmp.Or(action, string(phase)), s.StateSince)
	}
	step(0, session.PhaseWorking, "", "")
	step(1, session.PhaseWaiting, session.ReasonPermission, "")
	step(2, session.PhaseWorking, "", "")
	step(3, session.PhaseDone, session.ReasonQuestion, "")
	step(4, session.PhaseWorking, "", "")
	step(5, session.PhaseWaiting, session.ReasonPermission, "")
	step(6, session.PhaseDone, "", "")
	step(7, session.PhaseWaiting, session.ReasonQuestion, "")
	step(8, session.PhaseWaiting, session.ReasonQuestion, "removed")
	w.Flush(context.Background())

	var causes, turnEnd []string
	for _, e := range itemRows(t, st, "OVERSIRE-14") {
		var p struct {
			Cause     string `json:"cause"`
			AtTurnEnd bool   `json:"atTurnEnd"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		switch e.Kind {
		case session.KindWaitEnded:
			causes = append(causes, p.Cause)
		case session.KindWaitStarted:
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
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	t0 := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	s := session.DaemonSession{ID: "s5", Key: "work:OVERSIRE-14", Harness: "codex", Runtime: "orca", Sources: []string{"orca"}, StartedAt: &t0, State: session.PhaseWorking, StateSince: t0}
	r := session.NewSessionRows(w)
	// An auto change of an unknown session makes no session.started row.
	r.OnSend(s, session.ActionAuto, t0)
	r.OnSend(s, string(session.PhaseWorking), t0)
	r.OnSend(s, session.ActionAuto, t0.Add(time.Minute))
	w.Flush(context.Background())
	got := rowKinds(itemRows(t, st, "OVERSIRE-14"))
	if want := []string{session.KindSessionStarted, session.KindTurnStarted}; !slices.Equal(got, want) {
		t.Fatalf("kinds %v, want %v", got, want)
	}
}

type fakeFiller struct{ calls []session.DaemonSession }

func (f *fakeFiller) Fill(_ context.Context, d *event.Draft, s session.DaemonSession) {
	f.calls = append(f.calls, s)
	if d.Kind == session.KindTurnEnded {
		d.Payload = json.RawMessage(`{"turn":1,"tools":0,"tokens":{"input":1,"output":2,"cacheRead":3,"cacheWrite5m":4,"cacheWrite1h":5,"reasoning":0}}`)
	}
}

func TestWriterFillsTokens(t *testing.T) {
	st, w := usagetest.OpenWriter(t, nil, "me@example.com")
	f := &fakeFiller{}
	w.WithTokens(f)
	s := session.DaemonSession{ID: "s1", Key: "work:OVERSIRE-380", Harness: "claude", HarnessSession: "hs-1"}
	w.AddFor(context.Background(), s, event.Draft{ID: "t:1", Kind: session.KindTurnEnded, ActorType: event.ActorAgent, Via: "hook", Summary: "Turn 1 ended",
		Payload: json.RawMessage(`{"turn":1,"tools":0}`)})
	w.AddFor(context.Background(), s, event.Draft{ID: "t:2", Kind: session.KindTurnStarted, ActorType: event.ActorAgent, Via: "hook", Summary: "Turn 2 started",
		Payload: json.RawMessage(`{"turn":2}`)})
	w.Flush(context.Background())
	rows := itemRows(t, st, "OVERSIRE-380")
	if len(rows) != 2 || len(f.calls) != 2 || f.calls[0].HarnessSession != "hs-1" {
		t.Fatalf("rows %d, calls %+v", len(rows), f.calls)
	}
	for _, e := range rows {
		hasTokens := strings.Contains(string(e.Payload), `"tokens"`)
		if hasTokens != (e.Kind == session.KindTurnEnded) {
			t.Errorf("%s payload %s", e.Kind, e.Payload)
		}
	}
}

type rowSink []event.Draft

func (s *rowSink) Append(_ context.Context, drafts []event.Draft) ([]event.Record, error) {
	*s = append(*s, drafts...)
	return nil, nil
}

// git and $USER can both be empty, and a system caller can give no via. Such a row must not be lost.
func TestARowWithNoNameIsKept(t *testing.T) {
	t.Setenv("USER", "")
	var got rowSink
	w := session.NewWriter(&got, nil, rowSessions{}, "mini", "", nil)
	row := event.Draft{ID: "t:1", Kind: settings.KindSettingsChanged, ActorType: event.ActorHuman, Via: "cli", Summary: "Changed"}
	w.AddSession(context.Background(), "", row)
	row.ID, row.ActorType, row.Via = "t:2", event.ActorSystem, ""
	w.AddSession(context.Background(), "", row)
	w.Flush(context.Background())
	if len(got) != 2 || got[0].Actor != "user" || got[1].Via != "daemon" {
		t.Fatalf("rows %+v", got)
	}
}

func TestARowHasTheTraceOfTheContext(t *testing.T) {
	var got rowSink
	w := session.NewWriter(&got, nil, rowSessions{}, "mini", "me@example.com", nil)
	ctx := obs.WithTrace(context.Background(), "0123456789abcdef0123456789abcdef")
	row := event.Draft{ID: "t:1", Kind: session.KindSessionEnded, ActorType: event.ActorSystem, Via: "hook", Summary: "Session ended"}
	w.AddSession(ctx, "", row)
	row.ID, row.Trace = "t:2", "ffffffffffffffffffffffffffffffff" // a row with a trace keeps it
	w.AddFor(ctx, session.DaemonSession{}, row)
	w.Flush(context.Background())
	if len(got) != 2 || got[0].Trace != "0123456789abcdef0123456789abcdef" || got[1].Trace != "ffffffffffffffffffffffffffffffff" {
		t.Fatalf("rows %+v", got)
	}
}
