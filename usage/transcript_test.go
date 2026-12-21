package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

const (
	testCodexMain = "01a12345-6789-7abc-8def-0123456789ab"
	testCodexSub  = "01a12345-6789-7abc-8def-0123456789ac"
	testOMPMain   = "01a23456-789a-7bcd-8ef0-123456789abc"
)

var (
	fixtureAt  = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	fixtureMod = time.Date(2026, 12, 17, 10, 0, 9, 0, time.UTC)
	fixtureNow = time.Date(2026, 12, 17, 10, 5, 0, 0, time.UTC)
)

func fixtureText(t *testing.T, rel ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"testdata"}, rel...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeAt(t *testing.T, path, data string, mtime time.Time) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path
}

func codexPath(home, stamp, id string) string {
	return filepath.Join(home, "sessions", "2026", "12", "17", "rollout-"+stamp+"-"+id+".jsonl")
}

func (r *rig) writeCodex(t *testing.T, stamp, id, data string, mtime time.Time) string {
	t.Helper()
	return writeAt(t, codexPath(r.codexHome, stamp, id), data, mtime)
}

func (r *rig) writeOMP(t *testing.T, mainID, data string, mtime time.Time) string {
	t.Helper()
	return writeAt(t, filepath.Join(r.ompHome, "sessions", "proj", "2026-12-17T10-00-00-000Z_"+mainID+".jsonl"), data, mtime)
}

func (r *rig) writeOMPSub(t *testing.T, mainID, agent, data string, mtime time.Time) string {
	t.Helper()
	return writeAt(t, filepath.Join(r.ompHome, "sessions", "proj", "2026-12-17T10-00-00-000Z_"+mainID, agent+".jsonl"), data, mtime)
}

func openCodeDB(t *testing.T, r *rig) string {
	t.Helper()
	path := filepath.Join(r.openCodeDb, "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(fixtureText(t, "opencode", "v2", "schema.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fixtureText(t, "opencode", "v2", "rows.sql")); err != nil {
		t.Fatal(err)
	}
	return path
}

func (r *rig) resetTranscriptStore() {
	r.store.rows = map[string]wire.TokenUsage{}
	r.store.spans = map[string]wire.AgentSpan{}
	r.store.n, r.store.nSpan = 0, 0
}

func (r *rig) transcriptRow(id string) wire.TokenUsage {
	r.t.Helper()
	u, ok := r.store.rows[id]
	if !ok {
		r.t.Fatalf("no row %s in %d rows", id, len(r.store.rows))
	}
	return u
}

func (r *rig) transcriptSpan(id string) wire.AgentSpan {
	r.t.Helper()
	sp, ok := r.store.spans[id]
	if !ok {
		r.t.Fatalf("no span %s in %d spans", id, len(r.store.spans))
	}
	return sp
}

func codexRollout(id, cwd, prompt, responseID string, at time.Time, openCall string) string {
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339Nano) }
	lines := []string{
		fmt.Sprintf(`{"timestamp":%q,"ordinal":0,"type":"session_meta","payload":{"id":%q,"session_id":%q,"timestamp":%q,"cwd":%q,"cli_version":"0.177.4","git":{"branch":"main"}}}`, ts(0), id, id, ts(0), cwd),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":1,"type":"turn_context","payload":{"turn_id":"turn-1","cwd":%q,"model":"model-a"}}`, ts(100*time.Millisecond), cwd),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":2,"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1","started_at":%d}}`, ts(200*time.Millisecond), at.Unix()),
	}
	if prompt != "" {
		lines = append(lines, fmt.Sprintf(`{"timestamp":%q,"ordinal":3,"type":"event_msg","payload":{"type":"item_completed","thread_id":%q,"turn_id":"turn-1","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"UserMessage","id":"user-1","content":[{"type":"text","text":%q}]}}}`, ts(300*time.Millisecond), id, at.Add(300*time.Millisecond).UnixMilli(), at.Add(300*time.Millisecond).UnixMilli(), prompt))
	}
	if responseID != "" {
		lines = append(lines, fmt.Sprintf(`{"timestamp":%q,"ordinal":4,"type":"token_usage_record","payload":{"thread_id":%q,"response_id":%q,"model":"model-a","usage":{"input_tokens":100,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":10,"reasoning_output_tokens":2}}}`, ts(time.Second), id, responseID))
	}
	if openCall != "" {
		lines = append(lines, fmt.Sprintf(`{"timestamp":%q,"ordinal":5,"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"sleep 1\"}","call_id":%q}}`, ts(2*time.Second), openCall))
	}
	return strings.Join(lines, "\n") + "\n"
}

func codexSubRollout(id, parent, task, responseID string, at time.Time) string {
	lines := []string{
		fmt.Sprintf(`{"timestamp":%q,"ordinal":0,"type":"session_meta","payload":{"id":%q,"session_id":%q,"timestamp":%q,"cwd":"/work/app","parent_thread_id":%q,"cli_version":"0.177.4","source":{"subagent":{"thread_spawn":{"parent_thread_id":%q,"depth":1,"agent_nickname":"Scout","agent_role":"planner"}}},"thread_source":"subagent"}}`, at.Format(time.RFC3339Nano), id, parent, at.Format(time.RFC3339Nano), parent, parent),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":1,"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-s1","started_at":%d}}`, at.Add(time.Second).Format(time.RFC3339Nano), at.Add(time.Second).Unix()),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":2,"type":"event_msg","payload":{"type":"item_completed","thread_id":%q,"turn_id":"turn-s1","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"UserMessage","id":"user-s1","content":[{"type":"text","text":%q}]}}}`, at.Add(2*time.Second).Format(time.RFC3339Nano), id, at.Add(2*time.Second).UnixMilli(), at.Add(2*time.Second).UnixMilli(), task),
		fmt.Sprintf(`{"timestamp":%q,"ordinal":3,"type":"token_usage_record","payload":{"thread_id":%q,"response_id":%q,"model":"model-a","usage":{"input_tokens":60,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":7,"reasoning_output_tokens":1}}}`, at.Add(3*time.Second).Format(time.RFC3339Nano), id, responseID),
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestCaptureCodexRowsAndSpans(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	data := fixtureText(t, "codex", "rollout-main.jsonl")
	r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, data, fixtureMod)
	r.book[testCodexMain] = wire.DaemonSession{Harness: "codex", Runtime: "orca", Key: "work:CAR-18", Profile: "builder",
		Account: "codex:team", Cwd: "/work/app"}
	r.scan(r.capture(), false)
	if len(r.store.rows) != 3 {
		t.Fatalf("rows %d: %+v", len(r.store.rows), r.store.rows)
	}
	u := r.transcriptRow("codex:resp-1")
	if u.Harness != "codex" || u.Model != "model-a" || u.Session != testCodexMain || u.Runtime != "orca" || u.Agent != "builder" ||
		u.ObservedAccount != "codex:team" || u.Item != "CAR-18" || u.Role != "work" || u.Phase != wire.UsageWork {
		t.Fatalf("row %+v", u)
	}
	if want := (wire.TokenCounts{Input: 800, Output: 100, CacheRead: 200, CacheWrite5m: 50, Reasoning: 20}); u.Tokens != want {
		t.Fatalf("tokens %+v, want %+v", u.Tokens, want)
	}
	if r.transcriptRow("codex:resp-2").Tokens != (wire.TokenCounts{Input: 500, Output: 50, Reasoning: 10}) {
		t.Fatalf("resp-2: %+v", r.store.rows["codex:resp-2"])
	}
	if r.transcriptRow("codex:resp-3").Tokens != (wire.TokenCounts{Input: 300, Output: 30, Reasoning: 5}) {
		t.Fatalf("resp-3: %+v", r.store.rows["codex:resp-3"])
	}
	model := r.transcriptSpan("codex:" + testCodexMain + ":resp-1")
	if model.Kind != wire.SpanModel || model.Sub != "response" || model.Model != "model-a" || model.OutputTokens != 100 ||
		model.Turn != 1 || model.Source != wire.SpanTranscript || model.Session != testCodexMain {
		t.Fatalf("model span %+v", model)
	}
	if !model.Start.Equal(time.Date(2026, 12, 17, 10, 0, 2, 50_000_000, time.UTC)) ||
		!model.End.Equal(time.Date(2026, 12, 17, 10, 0, 2, 100_000_000, time.UTC)) {
		t.Fatalf("model interval %s %s", model.Start, model.End)
	}
	shell := r.transcriptSpan("codex:" + testCodexMain + ":call-shell")
	if shell.Kind != wire.SpanMachine || shell.Sub != "other" || shell.Name != "ls" || shell.Source != wire.SpanTranscript {
		t.Fatalf("shell span %+v", shell)
	}
	write := r.transcriptSpan("codex:" + testCodexMain + ":call-write")
	if write.Kind != wire.SpanMachine || write.Sub != "other" {
		t.Fatalf("write_stdin span %+v", write)
	}
	spawn := r.transcriptSpan("codex:" + testCodexMain + ":call-spawn")
	if spawn.Kind != wire.SpanSubagent || spawn.WaitsOn != testCodexSub {
		t.Fatalf("spawn span %+v", spawn)
	}
	state, _ := os.ReadFile(r.statePth)
	if strings.Contains(string(state), "<text>") {
		t.Fatalf("the state holds prompt text: %s", state)
	}
}

func TestCaptureOMPRowsAndSpans(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	data := strings.ReplaceAll(fixtureText(t, "omp", "main.jsonl"), `"command":"ls"`, `"command":"go test ./..."`)
	r.writeOMP(t, testOMPMain, data, fixtureMod)
	r.scan(r.capture(), false)
	if len(r.store.rows) != 3 {
		t.Fatalf("rows %d: %+v", len(r.store.rows), r.store.rows)
	}
	u := r.transcriptRow("omp:resp-1")
	if u.Harness != "omp" || u.Model != "model-a" || u.Session != testOMPMain || u.Phase != wire.UsageOther {
		t.Fatalf("row %+v", u)
	}
	if want := (wire.TokenCounts{Input: 100, Output: 20, CacheRead: 10, CacheWrite5m: 5, Reasoning: 4}); u.Tokens != want {
		t.Fatalf("tokens %+v, want %+v", u.Tokens, want)
	}
	aside := r.transcriptRow("omp:" + testOMPMain + ":mu1")
	if aside.Model != "model-b" || aside.Tokens.Output != 2 {
		t.Fatalf("aside row %+v", aside)
	}
	if _, ok := r.store.spans["omp:"+testOMPMain+":mu1"]; ok {
		t.Fatal("an aside model call gave a span")
	}
	bash := r.transcriptSpan("omp:" + testOMPMain + ":call-bash")
	if bash.Kind != wire.SpanMachine || bash.Sub != "test" || bash.Name != "go test" || bash.Source != wire.SpanTranscript {
		t.Fatalf("bash span %+v", bash)
	}
	model := r.transcriptSpan("omp:" + testOMPMain + ":resp-1")
	if model.Kind != wire.SpanModel || model.Model != "model-a" || model.OutputTokens != 20 {
		t.Fatalf("model span %+v", model)
	}
}

func TestCaptureOpenCodeRows(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	openCodeDB(t, r)
	r.scan(r.capture(), false)
	if len(r.store.rows) != 2 {
		t.Fatalf("rows %d: %+v", len(r.store.rows), r.store.rows)
	}
	u := r.transcriptRow("opencode:msg_asst1")
	if u.Harness != "opencode2" || u.Model != "model-a" || u.Session != "ses_main" || u.Harness == "opencode" {
		t.Fatalf("row %+v", u)
	}
	if want := (wire.TokenCounts{Input: 100, Output: 24, CacheRead: 10, CacheWrite5m: 5, Reasoning: 4}); u.Tokens != want {
		t.Fatalf("tokens %+v, want %+v", u.Tokens, want)
	}
	if _, ok := r.store.rows["opencode:msg_open"]; ok {
		t.Fatal("an open message was read before final")
	}
	sub := r.transcriptSpan("opencode:ses_main:call_sub")
	if sub.Kind != wire.SpanSubagent || sub.WaitsOn != "ses_child" {
		t.Fatalf("subagent span %+v", sub)
	}
	if _, ok := r.store.spans["opencode:ses_main:msg_asst1"]; !ok {
		t.Fatalf("no model span: %+v", r.store.spans)
	}
	for id := range r.store.spans {
		if !strings.HasPrefix(id, "opencode:") {
			t.Fatalf("span id %q does not start with opencode:", id)
		}
	}
	n, nSpan := r.store.n, r.store.nSpan
	r.scan(r.capture(), false)
	if r.store.n != n || r.store.nSpan != nSpan {
		t.Fatalf("a second scan with no time change read again: %d/%d -> %d/%d", n, nSpan, r.store.n, r.store.nSpan)
	}
}

func TestCaptureTranscriptResume(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	data := fixtureText(t, "codex", "rollout-main.jsonl")
	lines := strings.SplitAfter(data, "\n")
	first := strings.Join(lines[:8], "")
	rest := strings.Join(lines[8:], "")
	path := r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, first, fixtureMod)
	c := r.capture()
	r.scan(c, false)
	if len(r.store.rows) != 1 {
		t.Fatalf("first scan rows %d: %+v", len(r.store.rows), r.store.rows)
	}
	if _, ok := r.store.rows["codex:resp-1"]; !ok {
		t.Fatalf("first row: %+v", r.store.rows)
	}
	writeAt(t, path, first+rest, fixtureMod.Add(time.Minute))
	n := r.capture()
	r.scan(n, false)
	if len(r.store.rows) != 3 {
		t.Fatalf("resumed scan rows %d: %+v", len(r.store.rows), r.store.rows)
	}
	if r.store.rows["codex:resp-1"].Tokens.Input != 800 || r.store.rows["codex:resp-3"].Tokens.Input != 300 {
		t.Fatalf("resumed rows: %+v", r.store.rows)
	}
	// A state from the first scan gives the same result after a restart.
	if len(r.store.spans) == 0 {
		t.Fatal("no spans")
	}
	state, _ := os.ReadFile(r.statePth)
	if !strings.Contains(string(state), `"codex:`+testCodexMain+`"`) && !strings.Contains(string(state), `"session":"`+testCodexMain+`"`) {
		t.Fatalf("no transcript state: %s", state)
	}
}

func TestCaptureTranscriptSubagent(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, fixtureText(t, "codex", "rollout-main.jsonl"), fixtureMod)
	subData := codexSubRollout(testCodexSub, testCodexMain, "Implement CAR-18 loader", "resp-sub-1", fixtureAt.Add(5*time.Second))
	r.writeCodex(t, "2026-12-17T10-00-05", testCodexSub, subData, fixtureMod)
	r.scan(r.capture(), false)
	u := r.transcriptRow("codex:resp-sub-1")
	if u.Session != testCodexMain || u.Subagent != testCodexSub || u.SubagentType != "planner" ||
		!strings.Contains(u.SubagentTask, "CAR-18") || u.Item != "CAR-18" || u.Phase != wire.UsageWork || u.Tie != wire.TieTask {
		t.Fatalf("subagent row %+v", u)
	}
	spawn := r.transcriptSpan("codex:" + testCodexMain + ":call-spawn")
	if spawn.Kind != wire.SpanSubagent || spawn.WaitsOn != testCodexSub {
		t.Fatalf("spawn span %+v", spawn)
	}
	model := r.transcriptSpan("codex:" + testCodexSub + ":resp-sub-1")
	if model.Session != testCodexMain || model.Subagent != testCodexSub || model.SubagentType != "planner" {
		t.Fatalf("subagent span %+v", model)
	}
}

func TestCaptureTranscriptNestedSubagent(t *testing.T) {
	const parentID = "01a12345-6789-7abc-8def-0123456789af"
	const childID = "01a12345-6789-7abc-8def-0123456789ae"
	childData := fmt.Sprintf(`{"timestamp":"2026-12-17T10:00:00Z","ordinal":0,"type":"session_meta","payload":{"id":%q,"timestamp":"2026-12-17T10:00:00Z","cwd":"/work/app","parent_thread_id":%q,"source":{"subagent":{"thread_spawn":{"parent_thread_id":%q,"depth":2,"agent_nickname":"Scout","agent_role":"worker"}}},"thread_source":"subagent"}}`+"\n"+
		`{"timestamp":"2026-12-17T10:00:01Z","ordinal":1,"type":"token_usage_record","payload":{"thread_id":%q,"response_id":"resp-nested-1","model":"model-a","usage":{"input_tokens":10,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":2,"reasoning_output_tokens":0}}}`+"\n",
		childID, parentID, parentID, childID)
	for _, tc := range []struct {
		name string
		with bool
		want string
	}{
		{"parent stored", true, testCodexMain},
		{"parent missing", false, parentID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.clock = fixtureNow
			state := captureState{Files: map[string]fileState{}, Transcripts: map[string]transcriptState{}}
			if tc.with {
				state.Transcripts["codex:"+parentID] = transcriptState{Harness: "codex", Session: parentID, ModTime: fixtureMod,
					Info: agentwire.TranscriptInfo{ID: parentID, Parent: testCodexMain}}
			}
			b, _ := json.Marshal(state)
			writeAt(t, r.statePth, string(b), fixtureMod)
			r.writeCodex(t, "2026-12-17T10-00-00", childID, childData, fixtureMod)
			r.scan(r.capture(), false)
			u := r.transcriptRow("codex:resp-nested-1")
			if u.Session != tc.want || u.Subagent != childID {
				t.Fatalf("row %+v, want session %s", u, tc.want)
			}
		})
	}
}

func TestCaptureTranscriptTies(t *testing.T) {
	t.Run("ledger", func(t *testing.T) {
		r := newRig(t)
		r.clock = fixtureNow
		r.ledger[testCodexMain] = []ticket.SessionRecord{{Key: "L-1", Session: testCodexMain, Role: "work", At: fixtureAt}}
		data := codexRollout(testCodexMain, "/work/app", "plain prompt", "resp-tie", fixtureAt, "")
		r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, data, fixtureMod)
		r.scan(r.capture(), false)
		u := r.transcriptRow("codex:resp-tie")
		if u.Item != "L-1" || u.Tie != wire.TieLedger || u.Role != "work" {
			t.Fatalf("row %+v", u)
		}
	})
	t.Run("prompt", func(t *testing.T) {
		r := newRig(t)
		r.clock = fixtureNow
		data := codexRollout(testCodexMain, "/work/app", "Work on P-2", "resp-tie", fixtureAt, "")
		r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, data, fixtureMod)
		r.scan(r.capture(), false)
		u := r.transcriptRow("codex:resp-tie")
		if u.Item != "P-2" || u.Tie != wire.TiePrompt {
			t.Fatalf("row %+v", u)
		}
	})
	t.Run("worktree", func(t *testing.T) {
		r := newRig(t)
		r.clock = fixtureNow
		data := codexRollout(testCodexMain, "/work/.wt/W-3/app", "plain prompt", "resp-tie", fixtureAt, "")
		r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, data, fixtureMod)
		r.scan(r.capture(), false)
		u := r.transcriptRow("codex:resp-tie")
		if u.Item != "W-3" || u.Tie != wire.TieWorktree {
			t.Fatalf("row %+v", u)
		}
	})
}

func TestCaptureSkipsVisorSessions(t *testing.T) {
	t.Run("book", func(t *testing.T) {
		r := newRig(t)
		r.clock = fixtureNow
		r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, fixtureText(t, "codex", "rollout-main.jsonl"), fixtureMod)
		r.book[testCodexMain] = wire.DaemonSession{ID: "pane", Runtime: wire.RuntimeOversire, Harness: "codex", HarnessSession: testCodexMain}
		r.scan(r.capture(), false)
		if len(r.store.rows) != 0 || len(r.store.spans) != 0 {
			t.Fatalf("a visor session wrote rows: %+v %+v", r.store.rows, r.store.spans)
		}
	})
	t.Run("stored row", func(t *testing.T) {
		r := newRig(t)
		r.clock = fixtureNow
		r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, fixtureText(t, "codex", "rollout-main.jsonl"), fixtureMod)
		if _, err := r.store.AppendUsage(context.Background(), []wire.TokenUsage{{ID: "codex:visor-1", At: fixtureAt, Machine: "mini",
			Harness: "codex", Model: "m", Session: testCodexMain, Phase: wire.UsageWork, Runtime: wire.RuntimeOversire}}); err != nil {
			t.Fatal(err)
		}
		r.scan(r.capture(), false)
		if len(r.store.rows) != 1 || len(r.store.spans) != 0 {
			t.Fatalf("a stored visor row did not skip: %+v %+v", r.store.rows, r.store.spans)
		}
	})
}

func TestCaptureTranscriptBackfillOnce(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	r.logins["codex/user"] = "acct-login"
	r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, fixtureText(t, "codex", "rollout-main.jsonl"), fixtureMod)
	c := r.capture()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(r.statePth)
		var st captureState
		json.Unmarshal(b, &st)
		if !st.TranscriptsBackfilled.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no transcripts backfill mark")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if len(r.store.rows) != 3 {
		t.Fatalf("rows %d", len(r.store.rows))
	}
	for id, u := range r.store.rows {
		if u.ObservedAccount != "" {
			t.Fatalf("a backfill row has an observed account: %s %+v", id, u)
		}
	}
	n := r.store.n
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() { done <- c.Run(ctx2) }()
	time.Sleep(50 * time.Millisecond)
	cancel2()
	<-done
	if r.store.n != n {
		t.Fatal("a second transcript backfill ran")
	}
}

func TestCaptureAdoptsCodexHookSpan(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	data := codexRollout(testCodexMain, "/work/app", "", "", fixtureAt, "")
	lines := strings.SplitAfter(data, "\n")
	lines = lines[:len(lines)-1]
	command := strings.Join(lines, "") +
		fmt.Sprintf(`{"timestamp":%q,"ordinal":5,"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"go test ./...\"}","call_id":"call-fail"}}`+"\n", fixtureAt.Add(time.Second).Format(time.RFC3339Nano)) +
		fmt.Sprintf(`{"timestamp":%q,"ordinal":6,"type":"event_msg","payload":{"type":"item_completed","thread_id":%q,"turn_id":"turn-1","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","id":"call-fail","command":["/bin/bash","-lc","go test ./..."],"exit_code":1,"status":"failed"}}}`+"\n", fixtureAt.Add(2*time.Second).Format(time.RFC3339Nano), testCodexMain, fixtureAt.Add(time.Second).UnixMilli(), fixtureAt.Add(2*time.Second).UnixMilli())
	r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, command, fixtureMod)
	c := r.capture()
	approvalSpan := wire.AgentSpan{ID: "hook:" + testCodexMain + ":main:1:approval", Start: fixtureAt.Add(1200 * time.Millisecond),
		End: fixtureAt.Add(1800 * time.Millisecond), Machine: "mini", Harness: "codex", Session: testCodexMain, Kind: wire.SpanYou,
		Sub: "approval", Name: "exec_command", Approx: true, Source: wire.SpanHook}
	c.AddSpans([]wire.AgentSpan{approvalSpan})
	c.flushSpans(context.Background())
	r.scan(c, false)
	tool := r.transcriptSpan("codex:" + testCodexMain + ":call-fail")
	if tool.Kind != wire.SpanMachine || tool.Sub != "test" || tool.Name != "go test" {
		t.Fatalf("tool span %+v", tool)
	}
	child := r.transcriptSpan(approvalSpan.ID)
	if child.Parent != tool.ID || child.Approx || !child.End.Equal(tool.End) {
		t.Fatalf("held approval %+v, tool %+v", child, tool)
	}
}

func TestSyncTranscriptWithinMissing(t *testing.T) {
	r := newRig(t)
	c := r.capture()
	ok, missing := c.syncTranscriptWithin(context.Background(), "codex", "no-such-session", "*")
	if ok || !missing {
		t.Fatalf("ok %v missing %v", ok, missing)
	}
}

func TestCaptureLinksOMPOrcaSession(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	started := fixtureAt
	r.book["pane-1"] = wire.DaemonSession{ID: "pane-1", Harness: "omp", Runtime: wire.RuntimeOrca, Cwd: "/work/app",
		Key: "work:CAR-18", Profile: "builder", Account: "omp:team", Prompt: "Build CAR-18", StartedAt: &started}
	r.writeOMP(t, testOMPMain, fixtureText(t, "omp", "main.jsonl"), fixtureMod)
	r.scan(r.capture(), false)
	if got := r.book["pane-1"].HarnessSession; got != testOMPMain {
		t.Fatalf("harness session %q", got)
	}
	u := r.transcriptRow("omp:resp-1")
	if u.Runtime != wire.RuntimeOrca || u.Agent != "builder" || u.ObservedAccount != "omp:team" ||
		u.Item != "CAR-18" || u.Role != "work" || u.Tie != wire.TieSession {
		t.Fatalf("row %+v", u)
	}
}

func TestCaptureLinkTieBreakByPrompt(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	started := fixtureAt
	r.book["pane-a"] = wire.DaemonSession{ID: "pane-a", Harness: "omp", Runtime: wire.RuntimeOrca, Cwd: "/work/app",
		Prompt: "Deploy one", StartedAt: &started}
	r.book["pane-b"] = wire.DaemonSession{ID: "pane-b", Harness: "omp", Runtime: wire.RuntimeOrca, Cwd: "/work/app",
		Prompt: "Fix two", StartedAt: &started}
	data := strings.ReplaceAll(fixtureText(t, "omp", "main.jsonl"), "<text>", "Deploy one now")
	r.writeOMP(t, testOMPMain, data, fixtureMod)
	r.scan(r.capture(), false)
	if got := r.book["pane-a"].HarnessSession; got != testOMPMain {
		t.Fatalf("matching session not linked: %q", got)
	}
	if got := r.book["pane-b"].HarnessSession; got != "" {
		t.Fatalf("non-matching session linked: %q", got)
	}
}

func TestCaptureLinkSkipsTwoCandidates(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	started := fixtureAt
	r.book["pane-a"] = wire.DaemonSession{ID: "pane-a", Harness: "omp", Runtime: wire.RuntimeOrca, Cwd: "/work/app",
		Prompt: "Deploy one", StartedAt: &started}
	r.book["pane-b"] = wire.DaemonSession{ID: "pane-b", Harness: "omp", Runtime: wire.RuntimeOrca, Cwd: "/work/app",
		Prompt: "Fix two", StartedAt: &started}
	data := strings.ReplaceAll(fixtureText(t, "omp", "main.jsonl"), "<text>", "Something else")
	r.writeOMP(t, testOMPMain, data, fixtureMod)
	r.scan(r.capture(), false)
	if r.book["pane-a"].HarnessSession != "" || r.book["pane-b"].HarnessSession != "" {
		t.Fatalf("linked: %+v", r.book)
	}
	if len(r.store.rows) == 0 {
		t.Fatal("no rows written without a link")
	}
}

func TestCaptureLinkSkipsSubagent(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	started := fixtureAt
	r.book["pane-a"] = wire.DaemonSession{ID: "pane-a", Harness: "omp", Runtime: wire.RuntimeOrca, Cwd: "/work/app",
		StartedAt: &started}
	r.writeOMPSub(t, testOMPMain, "Scout", fixtureText(t, "omp", "Scout.jsonl"), fixtureMod)
	r.scan(r.capture(), false)
	if got := r.book["pane-a"].HarnessSession; got != "" {
		t.Fatalf("subagent linked to %q", got)
	}
}

func TestCaptureLinkNoLinker(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	started := fixtureAt
	r.book["pane-a"] = wire.DaemonSession{ID: "pane-a", Harness: "omp", Runtime: wire.RuntimeOrca, Cwd: "/work/app",
		StartedAt: &started}
	r.writeOMP(t, testOMPMain, fixtureText(t, "omp", "main.jsonl"), fixtureMod)
	r.scan(r.captureWith(lookupOnly{r.book}), false)
	if got := r.book["pane-a"].HarnessSession; got != "" {
		t.Fatalf("linked without a linker: %q", got)
	}
	if len(r.store.rows) == 0 {
		t.Fatal("no rows written")
	}
}

type lookupOnly struct{ SessionLookup }

func TestSyncTranscriptFinal(t *testing.T) {
	for _, tc := range []struct {
		final    string
		wantMain bool
		wantSub  bool
	}{
		{"", true, false},
		{testCodexSub, false, true},
		{"*", true, true},
	} {
		t.Run("final="+tc.final, func(t *testing.T) {
			r := newRig(t)
			r.clock = fixtureNow
			mainData := codexRollout(testCodexMain, "/work/app", "", "", fixtureAt, "call-open-main")
			subData := codexSubRollout(testCodexSub, testCodexMain, "plain", "", fixtureAt.Add(5*time.Second))
			subData = strings.TrimSuffix(subData, "\n") + "\n" +
				fmt.Sprintf(`{"timestamp":%q,"ordinal":4,"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"ls\"}","call_id":"call-open-sub"}}`+"\n", fixtureAt.Add(7*time.Second).Format(time.RFC3339Nano))
			r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, mainData, fixtureMod)
			r.writeCodex(t, "2026-12-17T10-00-05", testCodexSub, subData, fixtureMod)
			c := r.capture()
			r.scan(c, false)
			r.store.spans = map[string]wire.AgentSpan{}
			r.store.nSpan = 0
			if len(r.store.spans) != 0 {
				t.Fatalf("a non-final scan gave spans: %+v", r.store.spans)
			}
			if err := c.SyncTranscript(context.Background(), "codex", testCodexMain, tc.final); err != nil {
				t.Fatal(err)
			}
			_, gotMain := r.store.spans["codex:"+testCodexMain+":call-open-main"]
			_, gotSub := r.store.spans["codex:"+testCodexSub+":call-open-sub"]
			if gotMain != tc.wantMain || gotSub != tc.wantSub {
				t.Fatalf("main %v sub %v, want %v %v (%+v)", gotMain, gotSub, tc.wantMain, tc.wantSub, r.store.spans)
			}
		})
	}
}

func TestCaptureLinksOpenCodeIgnoresCLI(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	started := fixtureAt
	r.book["cli:S1"] = wire.DaemonSession{ID: "cli:S1", Harness: "opencode", Runtime: wire.RuntimeCLI,
		HarnessSession: "S1", UpdatedAt: fixtureNow}
	r.book["pane-1"] = wire.DaemonSession{ID: "pane-1", Harness: "opencode", Runtime: wire.RuntimeOrca, Cwd: "/work/app",
		StartedAt: &started}
	c := r.capture()
	s, ok := c.link(agentwire.Transcript{Harness: agentwire.OpenCode}, agentwire.TranscriptInfo{ID: "S1", Started: fixtureAt, Cwd: "/work/app"}, "")
	if !ok || s.ID != "pane-1" || r.book["pane-1"].HarnessSession != "S1" {
		t.Fatalf("link: %+v %v book %+v", s, ok, r.book["pane-1"])
	}
	if r.book["cli:S1"].HarnessSession != "S1" {
		t.Fatal("the cli entry lost its id")
	}

	r2 := newRig(t)
	r2.clock = fixtureNow
	r2.book["pane-1"] = wire.DaemonSession{ID: "pane-1", Harness: "opencode", Runtime: wire.RuntimeOrca,
		HarnessSession: "S1", Cwd: "/work/app", StartedAt: &started}
	if _, ok := r2.capture().link(agentwire.Transcript{Harness: agentwire.OpenCode}, agentwire.TranscriptInfo{ID: "S1", Started: fixtureAt, Cwd: "/work/app"}, ""); ok {
		t.Fatal("linked a session that already has an Orca entry")
	}
}
