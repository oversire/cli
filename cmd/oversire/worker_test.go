package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/flow/conduct"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/worker"
)

// waitFloor is short in the tests. The report route of a run is the route of `worker done` (OVERSIRE-1156), and the
// route of the start on another machine is the route of `worker start` (OVERSIRE-1158).
func init() {
	waitFloor = 5 * time.Millisecond
	coverRoute("POST /v1/runs/{id}/workers/{key}/report", "worker done")
	coverRoute("POST /v1/conduct/remote-workers", "worker start")
}

// workerDaemon serves the read and cursor routes of a worker. status is the code of the read.
type workerDaemon struct {
	mu     sync.Mutex
	status int
	read   worker.Read
	query  string
	puts   []string
	cursor []worker.Cursor
}

func (w *workerDaemon) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/workers/OVERSIRE-12/read":
		w.query = r.URL.RawQuery
		if w.status != 0 {
			rw.WriteHeader(w.status)
			json.NewEncoder(rw).Encode(map[string]string{"error": "The read failed."})
			return
		}
		json.NewEncoder(rw).Encode(w.read)
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/workers/OVERSIRE-12/cursors/"):
		var c worker.Cursor
		json.NewDecoder(r.Body).Decode(&c)
		w.puts = append(w.puts, r.URL.Path)
		w.cursor = append(w.cursor, c)
		rw.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(rw, r)
	}
}

func sampleRead() worker.Read {
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	return worker.Read{
		Header: worker.Header{Session: "s1", Key: "work:OVERSIRE-12", Harness: "codex", State: wire.PhaseWorking, First: 4, Last: 5},
		Turns: []wire.SessionTurn{
			{Seq: 4, Role: wire.RoleUser, At: at, Text: "Run the tests.", Origin: wire.OriginOverseer},
			{Seq: 5, Role: wire.RoleAssistant, At: at, Text: "I run them now."},
		},
		Next: 5,
	}
}

func TestWorkerReadPrintsTheFoldAndCommitsTheCursor(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &workerDaemon{read: sampleRead()}
	fakeDaemon(t, c, d)
	if err := c.worker(context.Background(), []string{"read", "OVERSIRE-12", "--reader", "main", "--limit", "50"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.HasPrefix(got, "work:OVERSIRE-12 | codex | working") || !strings.Contains(got, "turns 4-5") ||
		!strings.Contains(got, "[overseer] Run the tests.\n") || !strings.Contains(got, "I run them now.\n") {
		t.Fatalf("output:\n%s", got)
	}
	if d.query != "limit=50&reader=main" {
		t.Fatalf("query %q", d.query)
	}
	if len(d.puts) != 1 || d.puts[0] != "/v1/workers/OVERSIRE-12/cursors/main" || d.cursor[0].Seq != 5 {
		t.Fatalf("puts %v %v", d.puts, d.cursor)
	}
}

func TestWorkerReadUsesTheOverseerReaderByDefault(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &workerDaemon{read: sampleRead()}
	fakeDaemon(t, c, d)
	if err := c.worker(context.Background(), []string{"read", "OVERSIRE-12"}); err != nil {
		t.Fatal(err)
	}
	if d.query != "reader=overseer" || len(d.puts) != 1 || d.puts[0] != "/v1/workers/OVERSIRE-12/cursors/overseer" {
		t.Fatalf("%q %v", d.query, d.puts)
	}
}

func TestWorkerReadJSONPrintsTheRawTurns(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &workerDaemon{read: sampleRead()}
	fakeDaemon(t, c, d)
	if err := c.worker(context.Background(), []string{"read", "OVERSIRE-12", "--json"}); err != nil {
		t.Fatal(err)
	}
	var turns []wire.SessionTurn
	if err := json.Unmarshal(out.Bytes(), &turns); err != nil || len(turns) != 2 || turns[0].Origin != wire.OriginOverseer || turns[1].Seq != 5 {
		t.Fatalf("%v %s", err, out)
	}
	if len(d.puts) != 1 {
		t.Fatalf("puts %v", d.puts)
	}
}

func TestWorkerReadDoesNotCommitOnError(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &workerDaemon{status: http.StatusInternalServerError}
	fakeDaemon(t, c, d)
	err := c.worker(context.Background(), []string{"read", "OVERSIRE-12"})
	var de *daemonError
	if !errors.As(err, &de) || de.Status != 500 || len(d.puts) != 0 || out.Len() != 0 {
		t.Fatalf("%v %v %q", err, d.puts, out)
	}
}

func TestWorkerUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{nil, {"nope"}, {"read"}, {"read", "A", "B"}, {"read", "A", "--limit", "-1"}, {"read", "A", "--reader", ""}} {
		var e *exitError
		if err := c.worker(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

// waitDaemon serves wait, read, cursor and brief routes. waits gives the reasons of the wait calls in order; the last one repeats.
type waitDaemon struct {
	workerDaemon
	waits  []worker.WakeReason
	calls  int
	maxes  []string
	brief  worker.Brief
	header worker.Header
}

func (w *waitDaemon) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/v1/workers/OVERSIRE-12/wait":
		w.mu.Lock()
		reason := w.waits[min(w.calls, len(w.waits)-1)]
		w.calls++
		w.maxes = append(w.maxes, r.URL.Query().Get("max"))
		w.mu.Unlock()
		json.NewEncoder(rw).Encode(worker.Wake{Reason: reason, Header: w.header})
	case r.URL.Path == "/v1/workers/OVERSIRE-12/brief":
		json.NewEncoder(rw).Encode(w.brief)
	default:
		w.workerDaemon.ServeHTTP(rw, r)
	}
}

func TestWorkerWaitPrintsTheReadOnWake(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &waitDaemon{workerDaemon: workerDaemon{read: sampleRead()}, waits: []worker.WakeReason{worker.WakeNone, worker.WakeInput}}
	fakeDaemon(t, c, d)
	if err := c.worker(context.Background(), []string{"wait", "OVERSIRE-12", "--reader", "main"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.HasPrefix(got, "work:OVERSIRE-12 | codex | working") || !strings.Contains(got, "[overseer] Run the tests.\n") || strings.Contains(got, "Stalled") {
		t.Fatalf("output:\n%s", got)
	}
	if d.calls != 2 || d.maxes[0] != "25s" || len(d.puts) != 1 || d.puts[0] != "/v1/workers/OVERSIRE-12/cursors/main" || d.cursor[0].Seq != 5 {
		t.Fatalf("calls %d %v puts %v", d.calls, d.maxes, d.puts)
	}
}

func TestWorkerWaitSaysAStall(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &waitDaemon{workerDaemon: workerDaemon{read: sampleRead()}, waits: []worker.WakeReason{worker.WakeStall}}
	fakeDaemon(t, c, d)
	if err := c.worker(context.Background(), []string{"wait", "--timeout", "1m", "OVERSIRE-12"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "Stalled: ") || len(d.puts) != 1 {
		t.Fatalf("output:\n%s", out)
	}
}

func TestWorkerWaitExits3OnTimeout(t *testing.T) {
	c, out, _ := testCLI(t, "")
	hdr := worker.Header{Session: "s1", Key: "work:OVERSIRE-12", Harness: "codex", State: wire.PhaseWorking}
	read := worker.Read{Header: hdr, Turns: []wire.SessionTurn{{Seq: 4}, {Seq: 9}}, Next: 9}
	read.Header.First, read.Header.Last = 4, 9
	d := &waitDaemon{workerDaemon: workerDaemon{read: read}, waits: []worker.WakeReason{worker.WakeNone}, header: hdr}
	fakeDaemon(t, c, d)
	err := c.worker(context.Background(), []string{"wait", "OVERSIRE-12", "--timeout", "1s"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 3 || !errors.Is(err, errSilent) {
		t.Fatalf("err %v", err)
	}
	got := out.String()
	if got != "work:OVERSIRE-12 | codex | working | turns 4-9\n" || len(d.puts) != 0 {
		t.Fatalf("output %q puts %v", got, d.puts)
	}
}

func TestWorkerWaitRefusesBadUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, &waitDaemon{waits: []worker.WakeReason{worker.WakeInput}})
	for _, args := range [][]string{{"wait"}, {"wait", "X", "--timeout", "10m"}, {"wait", "X", "--timeout", "0s"}, {"brief"},
		{"wait", "--run", "r-4a44bd", "X"}, {"wait", "--run", "r-4a44bd", "--timeout", "0s"}} {
		var e *exitError
		if err := c.worker(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestWorkerBriefPrintsTheSections(t *testing.T) {
	c, out, _ := testCLI(t, "")
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	d := &waitDaemon{brief: worker.Brief{
		Header: worker.Header{Key: "work:OVERSIRE-12", State: wire.PhaseWaiting, Reason: wire.ReasonPermission, Request: "permission Bash npm test",
			Repos: []wire.ReviewRepo{{Name: "cli", Added: 10, Removed: 2, Files: 3}}},
		Plan:   "Build the thing.",
		Notes:  []wire.SessionTurn{{Seq: 3, Role: wire.RoleUser, At: at, Text: "Use sqlite.", Origin: wire.OriginOverseer}},
		Last:   "Part one is done.",
		Failed: []wire.SessionTurn{{Seq: 4, Role: wire.RoleTool, At: at, Tool: &wire.TurnTool{Name: "Bash", Status: wire.ToolFailed, Input: "go test", Summary: "FAIL"}}},
	}}
	fakeDaemon(t, c, d)
	if err := c.worker(context.Background(), []string{"brief", "OVERSIRE-12"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"## Plan\nBuild the thing.", "## Decisions\n[overseer] Use sqlite.", "## Last report\nPart one is done.",
		"## Failed tools\n✗ Bash go test\n    FAIL", "## Open request\npermission Bash npm test", "## Diff\ncli +10 -2, 3 files"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
}

func TestWorkerWaitKeepsAFloorBetweenNoneAnswers(t *testing.T) {
	old := waitFloor
	waitFloor = 100 * time.Millisecond
	t.Cleanup(func() { waitFloor = old })
	c, _, _ := testCLI(t, "")
	d := &waitDaemon{waits: []worker.WakeReason{worker.WakeNone}}
	fakeDaemon(t, c, d)
	err := c.worker(context.Background(), []string{"wait", "OVERSIRE-12", "--timeout", "450ms"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 3 {
		t.Fatalf("err %v", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.calls < 2 || d.calls > 6 {
		t.Fatalf("%d calls in 450ms with a 100ms floor", d.calls)
	}
}

// OVERSIRE-1156: one wait for each session worker of a run that works or is parked. The first wake wins.
func TestWorkerWaitRunWakesOnAnyWorker(t *testing.T) {
	c, out, _ := testCLI(t, "")
	// OVERSIRE-1068 works as the session w-a and never wakes. OVERSIRE-1091 is parked as w-b and wakes at its second
	// call. OVERSIRE-1098 is open: the command does not wait on it.
	run := conductRunOf("r-4a44bd", wire.ConductRunning, "ses_1", 0)
	run.Tickets[0].Kind, run.Tickets[0].Session = wire.ConductSession, "w-a"
	run.Tickets[1].Kind, run.Tickets[1].Session = wire.ConductSession, "w-b"
	// serve answers the read of the run and the worker routes of w-a and w-b.
	serve := func() *recorder {
		rec := &recorder{}
		rec.answer = func(w http.ResponseWriter, x call) bool {
			switch {
			case x.Path == "/v1/runs/r-4a44bd":
				json.NewEncoder(w).Encode(run)
			case strings.HasSuffix(x.Path, "/wait"):
				reason := worker.WakeNone
				if x.Path == workerPath("w-b")+"/wait" && rec.count(x.Path) >= 2 {
					reason = worker.WakeInput
				}
				json.NewEncoder(w).Encode(worker.Wake{Reason: reason})
			case strings.HasSuffix(x.Path, "/read"):
				id := strings.TrimSuffix(strings.TrimPrefix(x.Path, "/v1/workers/"), "/read")
				json.NewEncoder(w).Encode(worker.Read{Header: worker.Header{Session: id, Key: "work:" + strings.ToUpper(id), Harness: "codex", State: wire.PhaseWorking, First: 4, Last: 4},
					Turns: []wire.SessionTurn{{Seq: 4, Role: wire.RoleAssistant, Text: "The map is drawn."}}, Next: 4})
			case strings.Contains(x.Path, "/cursors/"):
				w.WriteHeader(http.StatusNoContent)
			default:
				return false
			}
			return true
		}
		fakeDaemon(t, c, rec)
		return rec
	}
	// The key of the ticket comes before the read of the worker that woke. Its cursor moved.
	rec := serve()
	if err := c.worker(context.Background(), []string{"wait", "--run", "r-4a44bd", "--reader", "main"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "OVERSIRE-1091\nwork:W-B | codex | working | turns 4-4\n\nThe map is drawn.\n" {
		t.Fatalf("output %q", got)
	}
	if rec.count(workerPath("w-b")+"/wait") != 2 || rec.count(workerPath("w-a")+"/wait") == 0 || rec.count(workerPath("w-a")+"/read") != 0 ||
		rec.one(t, workerPath("w-b")+"/cursors/main").Method != "PUT" {
		t.Fatalf("calls %+v", rec.calls)
	}
	// At the timeout, the key of a worker and the header of its unread turns come out, and the exit is 3.
	run.Tickets[1].State, rec = wire.WorkerOpen, serve()
	out.Reset()
	var e *exitError
	err := c.worker(context.Background(), []string{"wait", "--run", "r-4a44bd", "--reader", "main", "--timeout", "60ms"})
	if !errors.As(err, &e) || e.code != exitWaitTimeout || out.String() != "OVERSIRE-1068\nwork:W-A | codex | working | turns 4-4\n" {
		t.Fatalf("err %v, output %q", err, out)
	}
	// No session worker works or is parked: the command says so and exits with 0.
	run.Tickets[0].State, rec = wire.WorkerOpen, serve()
	out.Reset()
	if err := c.worker(context.Background(), []string{"wait", "--run", "r-4a44bd"}); err != nil || out.String() != "No session worker of the run r-4a44bd works or is parked.\n" || len(rec.calls) != 1 {
		t.Fatalf("%v %q %+v", err, out, rec.calls)
	}
}

// call is one request that a recording daemon saw.
type call struct {
	Method, Path, Query string
	Body                map[string]any
	Agent               string // the X-OverSire-Agent header of an agent that runs the command
}

// recorder answers a worker route with a fixed status and body, and keeps the calls. The list of the runs answers
// runs (none by default). answer can answer a call itself.
type recorder struct {
	mu     sync.Mutex
	calls  []call
	status int
	reply  any
	runs   []wire.ConductRun
	answer func(w http.ResponseWriter, c call) bool
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	var body map[string]any
	json.NewDecoder(req.Body).Decode(&body)
	c := call{req.Method, req.URL.Path, req.URL.RawQuery, body, req.Header.Get(webserver.AgentHeader)}
	r.mu.Lock()
	r.calls = append(r.calls, c)
	runs, answer := r.runs, r.answer
	r.mu.Unlock()
	switch {
	case c.Method == http.MethodGet && c.Path == "/v1/runs":
		json.NewEncoder(w).Encode(runs)
	case answer != nil && answer(w, c):
	case r.status != 0:
		w.WriteHeader(r.status)
		json.NewEncoder(w).Encode(map[string]string{"error": "The worker has an open escalation."})
	case r.reply == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		json.NewEncoder(w).Encode(r.reply)
	}
}

func (r *recorder) only(t *testing.T) call {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) != 1 {
		t.Fatalf("calls %+v", r.calls)
	}
	return r.calls[0]
}

// one gives the only call with that path.
func (r *recorder) one(t *testing.T, path string) call {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var got []call
	for _, c := range r.calls {
		if c.Path == path {
			got = append(got, c)
		}
	}
	if len(got) != 1 {
		t.Fatalf("calls %+v", r.calls)
	}
	return got[0]
}

// count gives how many calls went to the path.
func (r *recorder) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if c.Path == path {
			n++
		}
	}
	return n
}

// groupWD puts the folder of the command in the worktree group of the key.
func groupWD(t *testing.T, c *cli, key string) {
	t.Helper()
	c.wd = filepath.Join(t.TempDir(), ".wt", strings.ToLower(key), "cli")
}

func TestWorkerDoneUsesTheGroupKey(t *testing.T) {
	c, out, _ := testCLI(t, "")
	groupWD(t, c, "OVERSIRE-12")
	rec := &recorder{reply: worker.Record{Session: "s1"}}
	fakeDaemon(t, c, rec)
	if err := c.worker(context.Background(), []string{"done", "--verdict", "blocked", "--note", strings.Repeat("n", 400)}); err != nil {
		t.Fatal(err)
	}
	got := rec.one(t, "/v1/workers/OVERSIRE-12/done")
	note, _ := got.Body["note"].(string)
	if got.Method != "POST" || got.Body["verdict"] != "blocked" || len([]rune(note)) != 300 {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(out.String(), "Reported blocked for OVERSIRE-12.") {
		t.Fatalf("output %q", out)
	}
}

func TestWorkerDoneRefusesBadUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.wd = t.TempDir()
	fakeDaemon(t, c, &recorder{})
	for _, args := range [][]string{{"done", "--verdict", "done"}, {"done", "--verdict", "pass"}, {"done"}} {
		var e *exitError
		if err := c.worker(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

// OVERSIRE-1156: the report goes with the agent header, so that the daemon writes the actor of the report.
func TestWorkerDoneSendsTheAgentHeader(t *testing.T) {
	for _, tc := range []struct {
		env   map[string]string
		agent string
	}{{map[string]string{"OPENCODE_SESSION_ID": "ses_child"}, "opencode/ses_child"}, {nil, ""}} {
		c, _, _ := testCLI(t, "")
		groupWD(t, c, "OVERSIRE-12")
		agentEnv(c, tc.env)
		rec := &recorder{reply: worker.Record{Session: "s1"}}
		fakeDaemon(t, c, rec)
		if err := c.worker(context.Background(), []string{"done", "--verdict", "done"}); err != nil {
			t.Fatal(err)
		}
		if got := rec.one(t, "/v1/workers/OVERSIRE-12/done"); got.Agent != tc.agent || rec.one(t, "/v1/runs").Agent != tc.agent {
			t.Fatalf("%+v", got)
		}
	}
}

// reportJSON is the file of a report of a worker of a run, without the verdict and the note: the flags give them.
const reportJSON = `{"commits":{"cli":"9c41e07"},"tests":[{"cmd":"go test ./conduct/ -run TestStore","passed":12,"failed":1}],"differs":[],
"shots":0,"open":["The test TestStoreSavesARun fails until the parent run closes."]}`

// OVERSIRE-1156: a worker of a run sends its report to the open run of its key, then the verdict to its session.
func TestWorkerDoneSendsTheReportToTheRun(t *testing.T) {
	c, out, _ := testCLI(t, "")
	groupWD(t, c, "OVERSIRE-12")
	file := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(file, []byte(reportJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{runs: []wire.ConductRun{{ID: "r-4a44bd"}}, reply: worker.Record{Session: "s1"}}
	fakeDaemon(t, c, rec)
	args := []string{"done", "--verdict", "done", "--note", "Tests pass.", "--report-file", file}
	if err := c.worker(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	// The open run that has the key gets the report with the verdict and the note of the flags; the worker session
	// gets the verdict as before.
	if list := rec.one(t, "/v1/runs"); list.Method != "GET" || list.Query != "open=1&worker=OVERSIRE-12" {
		t.Fatalf("%+v", list)
	}
	got := rec.one(t, "/v1/runs/r-4a44bd/workers/OVERSIRE-12/report")
	test, _ := got.Body["tests"].([]any)[0].(map[string]any)
	if got.Method != "POST" || got.Body["verdict"] != "done" || got.Body["note"] != "Tests pass." || got.Body["commits"].(map[string]any)["cli"] != "9c41e07" ||
		got.Body["differs"] == nil || got.Body["shots"] != float64(0) || test["failed"] != float64(1) || got.Body["open"].([]any)[0] == "" {
		t.Fatalf("%+v", got)
	}
	if done := rec.one(t, "/v1/workers/OVERSIRE-12/done"); done.Body["verdict"] != "done" || done.Body["note"] != "Tests pass." {
		t.Fatalf("%+v", done)
	}
	if out.String() != "Reported done for OVERSIRE-12. The conductor merges.\n" {
		t.Fatalf("output %q", out)
	}
	// A subagent of the conductor has no worker session: the 404 of its done route is fine.
	rec.answer = func(w http.ResponseWriter, x call) bool {
		if x.Path != "/v1/workers/OVERSIRE-12/done" {
			return false
		}
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": "There is no worker session OVERSIRE-12."})
		return true
	}
	out.Reset()
	if err := c.worker(context.Background(), []string{"done", "--verdict", "blocked", "--report-file", file}); err != nil || out.String() != "Reported blocked for OVERSIRE-12. The conductor reads the report.\n" {
		t.Fatalf("%v %q", err, out)
	}
}

// OVERSIRE-1156: the report is the JSON file. A ticket of an open run does not take a note alone.
func TestWorkerDoneNeedsTheReportInARun(t *testing.T) {
	c, _, _ := testCLI(t, "")
	groupWD(t, c, "OVERSIRE-12")
	rec := &recorder{runs: []wire.ConductRun{{ID: "r-4a44bd"}}}
	fakeDaemon(t, c, rec)
	err := c.worker(context.Background(), []string{"done", "--verdict", "done", "--note", "Tests pass."})
	if exitCode(err) != 2 || err.Error() != "Give --report-file: OVERSIRE-12 is a ticket of the open run r-4a44bd." {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	if calls := len(rec.calls); calls != 1 {
		t.Fatalf("%d calls: the daemon got no report and no verdict", calls)
	}
}

// OVERSIRE-1156: the daemon reads the report strictly: a field that the contract does not know, or bad JSON, is a
// usage error. The daemon gets nothing then.
func TestWorkerDoneRefusesABadReport(t *testing.T) {
	for _, bad := range []string{`{"verdict":"done","extra":1}`, `{not json`, `{} {}`} {
		c, _, _ := testCLI(t, "")
		groupWD(t, c, "OVERSIRE-12")
		file := filepath.Join(t.TempDir(), "report.json")
		if err := os.WriteFile(file, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		rec := &recorder{runs: []wire.ConductRun{{ID: "r-4a44bd"}}, reply: worker.Record{Session: "s1"}}
		fakeDaemon(t, c, rec)
		err := c.worker(context.Background(), []string{"done", "--verdict", "done", "--report-file", file})
		if exitCode(err) != 2 || !strings.HasPrefix(err.Error(), "The file "+file+" is not a report: ") {
			t.Errorf("%s: exit %d: %v", bad, exitCode(err), err)
		}
		if len(rec.calls) != 1 {
			t.Errorf("%s: the daemon got %+v", bad, rec.calls)
		}
	}
}

func TestWorkerStartDefaultsTheDirToTheGroup(t *testing.T) {
	c, out, _ := testCLI(t, "")
	root := t.TempDir()
	c.wd = root
	rec := &recorder{reply: worker.Started{Record: worker.Record{Session: "s1"}}}
	fakeDaemon(t, c, rec)
	if err := c.worker(context.Background(), []string{"start", "OVERSIRE-12", "--harness", "codex", "--session", "ov1", "--budget-time", "2h", "--model", "gpt-5"}); err != nil {
		t.Fatal(err)
	}
	got := rec.only(t)
	if got.Path != "/v1/workers" || got.Body["dir"] != filepath.Join(root, ".wt", "oversire-12") || got.Body["key"] != "OVERSIRE-12" ||
		got.Body["harness"] != "codex" || got.Body["model"] != "gpt-5" || got.Body["overseer"] != "ov1" || got.Body["budget"] != float64(2*time.Hour) {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(out.String(), "Started the worker s1 for OVERSIRE-12") {
		t.Fatalf("output %q", out)
	}
}

func TestWorkerStartReadsThePlanFile(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = t.TempDir()
	if err := os.WriteFile(filepath.Join(c.wd, "plan.md"), []byte("# Plan\nBuild it.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{reply: worker.Started{Record: worker.Record{Session: "s1"}, Reused: true}}
	fakeDaemon(t, c, rec)
	dir := filepath.Join(c.wd, "abs", "dir")
	args := []string{"start", "OVERSIRE-12", "--harness", "codex", "--session", "ov1", "--plan", "plan.md", "--dir", dir}
	if err := c.worker(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	got := rec.only(t)
	if got.Body["plan"] != "# Plan\nBuild it.\n" || got.Body["dir"] != dir || got.Body["budget"] != float64(worker.DefaultBudget) {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(out.String(), "is live. You oversee it now.") {
		t.Fatalf("output %q", out)
	}
}

func TestWorkerStartUsesTheSessionOfTheEnv(t *testing.T) {
	for key, id := range map[string]string{"CLAUDE_CODE_SESSION_ID": "env-1", "CODEX_THREAD_ID": "x1"} {
		c, _, _ := testCLI(t, "")
		c.wd = t.TempDir()
		agentEnv(c, map[string]string{key: id})
		rec := &recorder{reply: worker.Started{}}
		fakeDaemon(t, c, rec)
		if err := c.worker(context.Background(), []string{"start", "--harness", "codex", "OVERSIRE-12"}); err != nil {
			t.Fatal(key, err)
		}
		if got := rec.only(t); got.Body["overseer"] != id {
			t.Fatalf("%s: %+v", key, got)
		}
	}
}

func TestWorkerStartRefusesBadUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.wd = t.TempDir()
	fakeDaemon(t, c, &recorder{})
	for _, args := range [][]string{{"start"}, {"start", "K-1"}, {"start", "K-1", "--harness", "codex"}, {"start", "--harness", "codex", "--session", "s"},
		{"start", "K-1", "K-2", "--harness", "codex", "--session", "s"}, {"start", "K-1", "--harness", "codex", "--session", "s", "--budget-time", "0s"}} {
		var e *exitError
		if err := c.worker(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestWorkerStartHeldExits4(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.wd = t.TempDir()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(worker.HeldReply{Error: "Claude Max …3f2a is ahead of its pace.", Held: wire.PaceHold{
			Account: "claude-0a1b2c3d4e5f60718293", State: wire.PaceAhead, Text: "Claude Max …3f2a is ahead of its pace."}})
	}))
	var e *exitError
	err := c.worker(context.Background(), []string{"start", "OVERSIRE-12", "--harness", "codex", "--session", "ov1"})
	if !errors.As(err, &e) || e.code != exitPaceHeld || !errors.Is(err, errSilent) || out.String() != "Held by the pace: Claude Max …3f2a is ahead of its pace. Start again later.\n" {
		t.Fatalf("err %v, output %q", err, out)
	}
	// A hold with a time names it. A 409 with no hold is the error of the daemon.
	now := time.Date(2026, 12, 21, 23, 0, 0, 0, time.Local)
	until, tomorrow := now.Add(12*time.Minute), now.Add(2*time.Hour)
	for _, c := range []struct {
		until *time.Time
		want  string
	}{
		{&until, "Held by the pace: Ahead. Start again after 23:12."},
		{&tomorrow, "Held by the pace: Ahead. Start again after Tue 22 Dec 01:00."},
		{nil, "Held by the pace: Ahead. Start again later."},
	} {
		if got := heldMessage(wire.PaceHold{Text: "Ahead.", Until: c.until}, now); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
	rec := &recorder{status: http.StatusConflict}
	fakeDaemon(t, c, rec)
	out.Reset()
	var de *daemonError
	if err := c.worker(context.Background(), []string{"start", "OVERSIRE-12", "--harness", "codex", "--session", "ov1"}); !errors.As(err, &de) || de.Status != 409 {
		t.Fatalf("a 409 with no hold is the error of the daemon: %v", err)
	}
}

func TestWorkerStartNoDaemonExits3(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.wd = t.TempDir()
	closedPort(t, c)
	var e *exitError
	err := c.worker(context.Background(), []string{"start", "OVERSIRE-12", "--harness", "codex", "--session", "ov1"})
	if !errors.As(err, &e) || e.code != exitNoDaemon || !errors.Is(err, session.ErrNoDaemon) {
		t.Fatalf("err %v", err)
	}
}

// sessionRun makes a run with session workers: OVERSIRE-1068 starts and has a prompt file, OVERSIRE-1091 is parked
// and OVERSIRE-1098 is open. The daemon knows the agent codex-general.
func sessionRun(t *testing.T) (wire.ConductRun, *recorder) {
	t.Helper()
	run := conductRunOf("r-4a44bd", wire.ConductRunning, "ses_1", 0)
	run.Files, run.Workers, run.Agent = t.TempDir(), wire.ConductSession, "codex-general"
	prompt := filepath.Join(run.Files, "prompts", "OVERSIRE-1068.md")
	if err := os.MkdirAll(filepath.Dir(prompt), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prompt, []byte("# OVERSIRE-1068 Map canvas\n\nDraw the map.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Tickets[0].State, run.Tickets[0].Group = wire.WorkerStarting, filepath.Join(run.Files, ".wt", "oversire-1068")
	rec := &recorder{reply: worker.Started{Record: worker.Record{Session: "s1"}}}
	rec.answer = func(w http.ResponseWriter, x call) bool {
		switch {
		case x.Method == http.MethodGet && x.Path == "/v1/runs/r-4a44bd",
			x.Method == http.MethodPatch && strings.HasPrefix(x.Path, "/v1/runs/r-4a44bd/workers/"):
			json.NewEncoder(w).Encode(run)
		case x.Method == http.MethodGet && strings.HasPrefix(x.Path, "/v1/agents/"):
			json.NewEncoder(w).Encode(wire.AgentView{Def: wire.AgentDef{Name: strings.TrimPrefix(x.Path, "/v1/agents/"), CLI: "codex", Model: "gpt-5", Effort: "high", Account: "codex:glm"}})
		default:
			return false
		}
		return true
	}
	return run, rec
}

// OVERSIRE-1156: a session worker of a run takes the group and the prompt of the run, and the run learns its session.
func TestWorkerStartWithRunUsesThePromptAndBinds(t *testing.T) {
	c, out, _ := testCLI(t, "")
	run, rec := sessionRun(t)
	fakeDaemon(t, c, rec)
	ctx := context.Background()
	if err := c.worker(ctx, []string{"start", "OVERSIRE-1068", "--harness", "codex", "--session", "ov1", "--run", "r-4a44bd"}); err != nil {
		t.Fatal(err)
	}
	// With --harness, the agent of the run stays unused: no account.
	got := rec.one(t, "/v1/workers")
	group := run.Tickets[0].Group
	if got.Body["dir"] != group || got.Body["plan"] != "# OVERSIRE-1068 Map canvas\n\nDraw the map.\n" || got.Body["run"] != "r-4a44bd" || got.Body["account"] != nil {
		t.Fatalf("%+v", got)
	}
	p := rec.one(t, "/v1/runs/r-4a44bd/workers/OVERSIRE-1068")
	if p.Method != "PATCH" || p.Body["kind"] != "session" || p.Body["session"] != "s1" || p.Body["harness"] != "codex" || p.Body["state"] != "working" || p.Body["account"] != nil {
		t.Fatalf("%+v", p)
	}
	if out.String() != "Started the worker s1 for OVERSIRE-1068 in "+group+".\n" {
		t.Fatalf("output %q", out)
	}
	// With neither flag, the agent of the run gives the CLI, the model and the account.
	out.Reset()
	if err := c.worker(ctx, []string{"start", "OVERSIRE-1068", "--session", "ov1", "--run", "r-4a44bd"}); err != nil {
		t.Fatal(err)
	}
	if calls := rec.calls; len(calls) != 7 || calls[4].Path != "/v1/agents/codex-general" || calls[5].Body["harness"] != "codex" || calls[5].Body["model"] != "gpt-5" ||
		calls[5].Body["account"] != "codex:glm" || calls[6].Body["account"] != "codex:glm" || calls[6].Body["model"] != "gpt-5" || out.String() != "Started the worker s1 for OVERSIRE-1068 in "+group+".\n" {
		t.Fatalf("%+v %q", calls, out)
	}
}

func TestWorkerStartWithRunRefusesATicketThatDidNotStart(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, rec := sessionRun(t)
	answer := rec.answer
	rec.answer = func(w http.ResponseWriter, x call) bool {
		if x.Path == "/v1/runs/r-nope" {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "There is no run r-nope."})
			return true
		}
		return answer(w, x)
	}
	fakeDaemon(t, c, rec)
	ctx := context.Background()
	// Only a ticket that starts takes a session worker: conduct next claims it first.
	for _, tc := range []struct{ key, text string }{
		{"OVERSIRE-1098", "OVERSIRE-1098 is open in the run r-4a44bd. Run conduct next first."},
		{"OVERSIRE-1091", "OVERSIRE-1091 is parked in the run r-4a44bd. Run conduct next first."},
		{"OVERSIRE-9", "The run r-4a44bd has no ticket OVERSIRE-9."},
	} {
		if err := c.worker(ctx, []string{"start", tc.key, "--harness", "codex", "--session", "ov1", "--run", "r-4a44bd"}); exitCode(err) != 1 || err.Error() != tc.text {
			t.Errorf("%s: exit %d: %v", tc.key, exitCode(err), err)
		}
	}
	// The refusal of the daemon keeps its text and exit 1.
	err := c.worker(ctx, []string{"start", "OVERSIRE-1068", "--harness", "codex", "--session", "ov1", "--run", "r-nope"})
	if exitCode(err) != 1 || err.Error() != "There is no run r-nope." {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	if rec.count("/v1/workers") != 0 || out.Len() != 0 {
		t.Fatalf("a refused start asked the daemon for a worker: %+v %q", rec.calls, out)
	}
}

// OVERSIRE-1156: --agent takes the CLI, the model and the account of an agent of the daemon.
func TestWorkerStartResolvesTheAgent(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.wd = t.TempDir()
	_, rec := sessionRun(t)
	fakeDaemon(t, c, rec)
	ctx := context.Background()
	if err := c.worker(ctx, []string{"start", "OVERSIRE-12", "--agent", "codex-general", "--session", "ov1"}); err != nil {
		t.Fatal(err)
	}
	// --model wins over the model of the agent.
	if err := c.worker(ctx, []string{"start", "OVERSIRE-12", "--agent", "codex-general", "--model", "o3", "--session", "ov1"}); err != nil {
		t.Fatal(err)
	}
	if calls := rec.calls; len(calls) != 4 || calls[0].Path != "/v1/agents/codex-general" || calls[1].Body["harness"] != "codex" || calls[1].Body["model"] != "gpt-5" ||
		calls[1].Body["account"] != "codex:glm" || calls[1].Body["run"] != nil || calls[1].Body["effort"] != "high" ||
		calls[3].Body["model"] != "o3" || calls[3].Body["effort"] != "high" {
		t.Fatalf("%+v", calls)
	}
	// An agent with no CLI cannot be a worker.
	rec.answer = func(w http.ResponseWriter, x call) bool {
		json.NewEncoder(w).Encode(wire.AgentView{Def: wire.AgentDef{Name: "terminal", Account: "codex:glm"}})
		return true
	}
	err := c.worker(ctx, []string{"start", "OVERSIRE-12", "--agent", "terminal", "--session", "ov1"})
	if exitCode(err) != 1 || err.Error() != "The agent terminal has no CLI. Give --harness." || len(rec.calls) != 5 {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
}

func TestWorkerStartRefusesHarnessAndAgent(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.wd = t.TempDir()
	_, rec := sessionRun(t)
	fakeDaemon(t, c, rec)
	for _, args := range [][]string{{"start", "K-1", "--harness", "codex", "--agent", "a", "--session", "s"}, {"start", "K-1", "--session", "s"}} {
		if err := c.worker(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d: %v", args, exitCode(err), err)
		}
	}
	// A run with no agent gives no default: one of the two flags is still required.
	run, _ := sessionRun(t)
	run.Agent = ""
	rec.answer = func(w http.ResponseWriter, x call) bool {
		json.NewEncoder(w).Encode(run)
		return true
	}
	if err := c.worker(context.Background(), []string{"start", "OVERSIRE-1068", "--session", "s", "--run", "r-4a44bd"}); exitCode(err) != 2 || len(rec.calls) != 1 {
		t.Fatalf("exit %d: %v %+v", exitCode(err), err, rec.calls)
	}
}

// remoteRoute answers POST /v1/conduct/remote-workers as the daemon of the conductor machine does, and keeps the
// body: the daemon sends it to the daemon of the other machine.
func remoteRoute(got *conduct.RemoteWorker) webserver.Route {
	return webserver.Route{Pattern: "POST /v1/conduct/remote-workers", Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(got)
		webserver.WriteJSON(w, http.StatusCreated, conduct.RemoteStarted{Session: "s-mini"})
	}}
}

// remoteRun makes the run of nextRun with session workers: OVERSIRE-1070 starts and has its group on this machine,
// and the run lets workers start on the other machine.
func remoteRun(t *testing.T, c *cli, machine string) (wire.ConductRun, []webserver.Route, *conduct.RemoteWorker) {
	t.Helper()
	r, _ := nextRun(t, c)
	r.Workers, r.Agent, r.WorkerMachines = wire.ConductSession, "codex-general", []string{machine}
	r.Tickets[0].State, r.Tickets[0].Branch = wire.WorkerStarting, "oversire-1070"
	r.Tickets[0].Group = filepath.Join(r.Root, ".wt", "oversire-1070")
	ctx := context.Background()
	kit := conduct.NewKit(proc.Local{}, verify.NewGit())
	if dir, err := kit.Group(ctx, r, r.Tickets[0]); err != nil || dir != r.Tickets[0].Group {
		t.Fatalf("the group of the ticket: %s %v", dir, err)
	}
	_, routes := conductRoutes(t, r)
	body := &conduct.RemoteWorker{}
	return r, append(routes, remoteRoute(body)), body
}

// OVERSIRE-1158: a session worker of a run starts on another machine of the group. The prompt has the paths of that
// machine, the group of the ticket on this machine goes, and the run learns the session, the machine and the root.
func TestWorkerStartOnAnotherMachine(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r, routes, body := remoteRun(t, c, "other-mac")
	app := appDaemon(t, c, routes...)
	scopeApp(app, 3, 3)
	ctx := context.Background()
	if err := c.worker(ctx, []string{"start", "OVERSIRE-1070", "--run", "r-4a44bd", "--machine", "other-mac", "--root", "/m", "--session", "ov1"}); err != nil {
		t.Fatal(err)
	}
	// The agent of the run gives the CLI and the account. The prompt has the group and the worktrees of the other
	// machine. The worker cannot read the run folder there: the spec and the parent spec are in its prompt.
	want := conduct.RemoteStart{Run: "r-4a44bd", Key: "OVERSIRE-1070", Root: "/m", Harness: "codex", Effort: "high", Account: "codex:glm", Overseer: "ov1"}
	remoteGroup := filepath.Join("/m", ".wt", "oversire-1070")
	prompt := body.Prompt
	body.Prompt = ""
	if body.Machine != "other-mac" || body.RemoteStart != want {
		t.Fatalf("%+v", body)
	}
	for _, text := range []string{"You are a worker of the conductor run r-4a44bd (epic-4a44bd). You do one ticket: OVERSIRE-1070.",
		"The spec and the parent spec are at the end of this text.",
		fmt.Sprintf("Your group: `%s`. Worktrees on branch `oversire-1070` from `epic-4a44bd`:\n- `cli` in `%s`\n", remoteGroup, filepath.Join(remoteGroup, "cli")),
		"Symlinks, read-only: `oversire` -> `" + filepath.FromSlash("../epic-4a44bd/oversire") + "`.",
		"## The spec\n\n# OVERSIRE-1070\n\n### Changes", "## The parent spec\n\n## Overview\n\nThe canvas."} {
		if !strings.Contains(prompt, text) {
			t.Errorf("the prompt has no %q:\n%s", text, prompt)
		}
	}
	if strings.Contains(prompt, "/specs/") || strings.Contains(prompt, r.Root+"/.wt/oversire-1070") {
		t.Errorf("the prompt names a path of this machine:\n%s", prompt)
	}
	// The group of the ticket on this machine is gone, with its branch: the copy back can write the branch.
	group := r.Tickets[0].Group
	if _, err := os.Stat(group); !os.IsNotExist(err) {
		t.Fatalf("the group on this machine stays: %v", err)
	}
	if _, err := exec.Command("git", "-C", filepath.Join(r.Root, "cli"), "rev-parse", "--verify", "--quiet", "refs/heads/oversire-1070").Output(); err == nil {
		t.Fatal("the branch of the ticket stays on this machine")
	}
	if w := storedRun(t, ctx, c, "r-4a44bd").Tickets[0]; w.State != wire.WorkerWorking || w.Session != "s-mini" || w.Machine != "other-mac" ||
		w.Root != "/m" || w.Harness != "codex" || w.Account != "codex:glm" {
		t.Fatalf("%+v", w)
	}
	if out.String() != "Started the worker s-mini for OVERSIRE-1070 on other-mac in "+remoteGroup+".\n" {
		t.Fatalf("output %q", out)
	}
}

// OVERSIRE-1158: the run grants the machine. A start on another machine needs a run.
func TestWorkerStartRefusesAMachineThatTheRunDoesNotList(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, routes, body := remoteRun(t, c, "mac-mini")
	app := appDaemon(t, c, routes...)
	scopeApp(app, 3, 3)
	ctx := context.Background()
	// The run does not list the machine: nothing goes to that machine, and the group stays.
	err := c.worker(ctx, []string{"start", "OVERSIRE-1070", "--run", "r-4a44bd", "--machine", "other-mac", "--session", "ov1"})
	if exitCode(err) != 1 || err.Error() != "The run r-4a44bd does not let workers run on other-mac. Start the run with --worker-machines other-mac." ||
		body.Run != "" || out.Len() != 0 {
		t.Fatalf("exit %d: %v %+v %q", exitCode(err), err, body, out)
	}
	if _, err := os.Stat(filepath.Join(c.wd, ".wt", "oversire-1070", "cli", ".git")); err != nil {
		t.Fatalf("a refused start removed the group: %v", err)
	}
	// Another machine without a run, --dir with another machine, and --root with this machine are usage errors.
	for _, args := range [][]string{
		{"start", "OVERSIRE-12", "--harness", "codex", "--session", "ov1", "--machine", "other-mac"},
		{"start", "OVERSIRE-1070", "--run", "r-4a44bd", "--machine", "other-mac", "--session", "ov1", "--dir", "/d"},
		{"start", "OVERSIRE-1070", "--run", "r-4a44bd", "--session", "ov1", "--root", "/m"},
	} {
		if err := c.worker(ctx, args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d: %v", args, exitCode(err), err)
		}
	}
	// The machine of this machine is the default: --machine names it with no effect.
	c2, _, _ := testCLI(t, "")
	rec := &recorder{reply: worker.Started{Record: worker.Record{Session: "s1"}}}
	fakeDaemon(t, c2, rec)
	if err := c2.worker(ctx, []string{"start", "OVERSIRE-12", "--harness", "codex", "--session", "ov1", "--machine", c2.machine()}); err != nil || rec.count("/v1/workers") != 1 {
		t.Fatalf("%v %+v", err, rec.calls)
	}
}

// OVERSIRE-1158: a worker of the run on another machine has no record here. The wait reads the run until its ticket
// leaves working, then prints the new state of the ticket.
func TestWorkerWaitRunWakesOnARemoteReport(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	run := conductRunOf("r-4a44bd", wire.ConductRunning, "ses_1", 0)
	run.Tickets[0].Kind, run.Tickets[0].Session, run.Tickets[0].Machine = wire.ConductSession, "s-mini", "other-mac"
	until := conductT0.Add(time.Hour)
	// serve answers the read of the run. reads says how many reads see the ticket working; then it is reported
	// with the verdict. A call to a worker route fails the test: the worker has no record here.
	serve := func(reads int, state wire.ConductWorkerState) *recorder {
		rec := &recorder{}
		n := 0
		rec.answer = func(w http.ResponseWriter, x call) bool {
			if x.Path != "/v1/runs/r-4a44bd" {
				t.Errorf("a call to a worker route: %+v", x)
				return false
			}
			n++
			run.Tickets[0].State = wire.WorkerWorking
			if n > reads {
				run.Tickets[0].State = state
				if state == wire.WorkerParked {
					run.Tickets[0].Until = &until
				}
			}
			json.NewEncoder(w).Encode(run)
			return true
		}
		fakeDaemon(t, c, rec)
		return rec
	}
	ctx := context.Background()
	// The worker reports done: the key and the new state come out.
	rec := serve(2, wire.WorkerReported)
	if err := c.worker(ctx, []string{"wait", "--run", "r-4a44bd", "--reader", "main"}); err != nil ||
		out.String() != "OVERSIRE-1068\nOVERSIRE-1068 reported done on other-mac.\n" || rec.count("/v1/runs/r-4a44bd") != 3 {
		t.Fatalf("%v output %q calls %+v", err, out, rec.calls)
	}
	// Blocked and parked say so.
	for _, tc := range []struct {
		state wire.ConductWorkerState
		text  string
	}{
		{wire.WorkerBlocked, "OVERSIRE-1068 reported blocked on other-mac.\n"},
		{wire.WorkerParked, fmt.Sprintf("OVERSIRE-1068 is parked on other-mac until %s.\n", until.Format("01-02 15:04"))},
	} {
		out.Reset()
		serve(1, tc.state)
		if err := c.worker(ctx, []string{"wait", "--run", "r-4a44bd"}); err != nil || out.String() != "OVERSIRE-1068\n"+tc.text {
			t.Fatalf("%v output %q", err, out)
		}
	}
	// The worker works on: the timeout prints the key and says so, and the exit is 3.
	out.Reset()
	serve(1000, wire.WorkerReported)
	var e *exitError
	err := c.worker(ctx, []string{"wait", "--run", "r-4a44bd", "--timeout", "60ms"})
	if !errors.As(err, &e) || e.code != exitWaitTimeout || out.String() != "OVERSIRE-1068\nThe worker works on other-mac.\n" {
		t.Fatalf("err %v, output %q", err, out)
	}
	// A parked worker on another machine is not waited on: it stays so until the conductor continues it there.
	out.Reset()
	run.Tickets[0].State = wire.WorkerParked
	rec = &recorder{}
	rec.answer = func(w http.ResponseWriter, _ call) bool {
		json.NewEncoder(w).Encode(run)
		return true
	}
	fakeDaemon(t, c, rec)
	if err := c.worker(ctx, []string{"wait", "--run", "r-4a44bd"}); err != nil || out.String() != "No session worker of the run r-4a44bd works or is parked.\n" || len(rec.calls) != 1 {
		t.Fatalf("%v output %q calls %+v", err, out, rec.calls)
	}
}

// OVERSIRE-1156: the start of a session worker of a run asks the pace for the run. A hold stops before the run
// learns a session.
func TestWorkerStartOfARunHeldExits4(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, rec := sessionRun(t)
	answer := rec.answer
	rec.answer = func(w http.ResponseWriter, x call) bool {
		if x.Path != "/v1/workers" {
			return answer(w, x)
		}
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(worker.HeldReply{Held: wire.PaceHold{Account: "codex:glm", State: wire.PaceAhead, Text: "Codex Plus …1111 is ahead of its pace."}})
		return true
	}
	fakeDaemon(t, c, rec)
	err := c.worker(context.Background(), []string{"start", "OVERSIRE-1068", "--harness", "codex", "--session", "ov1", "--run", "r-4a44bd"})
	var e *exitError
	if !errors.As(err, &e) || e.code != exitPaceHeld || !errors.Is(err, errSilent) || out.String() != "Held by the pace: Codex Plus …1111 is ahead of its pace. Start again later.\n" {
		t.Fatalf("err %v, output %q", err, out)
	}
	if rec.count("/v1/runs/r-4a44bd/workers/OVERSIRE-1068") != 0 {
		t.Fatalf("a held start bound a session: %+v", rec.calls)
	}
}

func TestWorkerVerbsCallTheirRoutes(t *testing.T) {
	for _, tc := range []struct {
		args []string
		path string
		body map[string]any
		out  string
	}{
		{[]string{"send", "OVERSIRE-12", "Fix the tests."}, "/v1/workers/OVERSIRE-12/send", map[string]any{"text": "Fix the tests."}, "Sent the text"},
		{[]string{"escalate", "OVERSIRE-12", "Which db?"}, "/v1/workers/OVERSIRE-12/escalate", map[string]any{"question": "Which db?"}, "Asked the user"},
		{[]string{"escalate", "s1"}, "/v1/workers/s1/escalate", map[string]any{"question": ""}, "Showed the open ask"},
		{[]string{"answer", "s1", "--permission", "p-1", "--deny"}, "/v1/workers/s1/answer", map[string]any{"permission": "p-1", "allow": false}, "Answered"},
		{[]string{"answer", "s1", "--permission", "p-1", "--allow"}, "/v1/workers/s1/answer", map[string]any{"permission": "p-1", "allow": true}, "Answered"},
		{[]string{"answer", "s1", "--question", "q-1", "Use sqlite."}, "/v1/workers/s1/answer", map[string]any{"question": "q-1", "text": "Use sqlite."}, "Answered"},
		{[]string{"answer", "s1", "Use sqlite.", "--question", "q-1"}, "/v1/workers/s1/answer", map[string]any{"question": "q-1", "text": "Use sqlite."}, "Answered"},
		{[]string{"interrupt", "s1"}, "/v1/workers/s1/interrupt", nil, "Interrupted"},
		{[]string{"stop", "OVERSIRE-12"}, "/v1/workers/OVERSIRE-12/stop", nil, "Stopped"},
	} {
		c, out, _ := testCLI(t, "")
		rec := &recorder{}
		fakeDaemon(t, c, rec)
		if err := c.worker(context.Background(), tc.args); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		got := rec.only(t)
		if got.Method != "POST" || got.Path != tc.path || !strings.Contains(out.String(), tc.out) {
			t.Fatalf("%v: %+v %q", tc.args, got, out)
		}
		for k, v := range tc.body {
			if got.Body[k] != v {
				t.Fatalf("%v: body %+v", tc.args, got.Body)
			}
		}
	}
}

func TestWorkerVerbsRefuseBadUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	rec := &recorder{}
	fakeDaemon(t, c, rec)
	for _, args := range [][]string{
		{"send"}, {"send", "K-1"}, {"send", "K-1", " "}, {"send", "K-1", "a", "b"},
		{"escalate"}, {"escalate", "K-1", "a", "b"},
		{"answer", "K-1"}, {"answer", "K-1", "--permission", "p"}, {"answer", "K-1", "--permission", "p", "--allow", "--deny"},
		{"answer", "K-1", "--question", "q"}, {"answer", "K-1", "--question", "q", "--allow", "text"}, {"answer", "K-1", "--permission", "p", "--question", "q", "--allow"},
		{"interrupt"}, {"interrupt", "a", "b"}, {"stop"},
	} {
		var e *exitError
		if err := c.worker(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if len(rec.calls) != 0 {
		t.Fatalf("calls %+v", rec.calls)
	}
}

func TestWorkerVerbGivesTheDaemonError(t *testing.T) {
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, &recorder{status: http.StatusConflict})
	var de *daemonError
	if err := c.worker(context.Background(), []string{"escalate", "K-1", "Q?"}); !errors.As(err, &de) || de.Status != 409 || out.Len() != 0 {
		t.Fatalf("%v %q", err, out)
	}
}
