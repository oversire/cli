package worker_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

func serve(t *testing.T, e *worker.Engine) string {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range server.NewWorkerRoutes(e).Routes() {
		if r.Access != server.LoopbackOnly {
			t.Fatalf("%s is not for loopback", r.Pattern)
		}
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func send(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

func TestRoutesReadAndCommit(t *testing.T) {
	r := worker.NewRig(t, worker.TurnsTo(5), worker.Live("s1", "work:OVERSIRE-12"), session.DaemonSession{ID: "o1", Runtime: "orca"})
	base := serve(t, r.Engine())

	code, body := send(t, "GET", base+"/v1/workers/OVERSIRE-12/read?reader=overseer&limit=3", "")
	var got worker.Read
	if code != 200 || json.Unmarshal([]byte(body), &got) != nil || !worker.EqualInts(worker.Seqs(got.Turns), []int{1, 2, 3}) || got.Next != 3 {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ = send(t, "PUT", base+"/v1/workers/s1/cursors/overseer", `{"seq":3}`); code != http.StatusNoContent {
		t.Fatalf("commit %d", code)
	}
	code, body = send(t, "GET", base+"/v1/workers/s1/read?reader=overseer", "")
	if _ = json.Unmarshal([]byte(body), &got); code != 200 || !worker.EqualInts(worker.Seqs(got.Turns), []int{4, 5}) {
		t.Fatalf("%d %s", code, body)
	}

	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/v1/workers/nope/read?reader=x", "", 404},
		{"GET", "/v1/workers/s1/read", "", 400},
		{"GET", "/v1/workers/s1/read?reader=x&limit=a", "", 400},
		{"GET", "/v1/workers/s1/read?reader=x&limit=5000", "", 400},
		{"GET", "/v1/workers/o1/read?reader=x", "", 409},
		{"PUT", "/v1/workers/s1/cursors/x", `{"seq":-1}`, 400},
		{"PUT", "/v1/workers/s1/cursors/x", `{"seq":1,"extra":2}`, 400},
		{"PUT", "/v1/workers/nope/cursors/x", `{"seq":1}`, 404},
	} {
		if code, body := send(t, c.method, base+c.path, c.body); code != c.want {
			t.Fatalf("%s %s: %d %s", c.method, c.path, code, body)
		}
	}
}

func TestRoutesWaitAndBrief(t *testing.T) {
	r := worker.NewRig(t, worker.TurnsTo(3), worker.Live("s1", "work:OVERSIRE-12"))
	r.Engine().Poll = 5 * time.Millisecond
	r.SetPhase("s1", session.PhaseWaiting, session.ReasonTurnEnd)
	base := serve(t, r.Engine())

	code, body := send(t, "GET", base+"/v1/workers/OVERSIRE-12/wait?max=1s", "")
	var w worker.Wake
	if code != 200 || json.Unmarshal([]byte(body), &w) != nil || w.Reason != worker.WakeInput {
		t.Fatalf("%d %s", code, body)
	}
	code, body = send(t, "GET", base+"/v1/workers/s1/brief", "")
	var b worker.Brief
	if code != 200 || json.Unmarshal([]byte(body), &b) != nil || b.Last != "text" {
		t.Fatalf("%d %s", code, body)
	}
	for _, c := range []struct {
		path string
		want int
	}{
		{"/v1/workers/s1/wait?max=60s", 400},
		{"/v1/workers/s1/wait?max=abc", 400},
		{"/v1/workers/nope/wait", 404},
		{"/v1/workers/nope/brief", 404},
	} {
		if code, body := send(t, "GET", base+c.path, ""); code != c.want {
			t.Fatalf("%s: %d %s", c.path, code, body)
		}
	}
}

func TestStartRouteAnswers409WithTheHold(t *testing.T) {
	r := worker.NewRig(t, nil)
	r.Engine().WithPace(worker.HoldingPacer(pace.PaceHold{Account: "codex-11111111111111111111", Harness: "codex", State: pace.PaceAhead, Window: "five_hour",
		Text: "Codex Plus …1111 is ahead of its pace."}))
	base := serve(t, r.Engine())
	dir, _ := json.Marshal(worker.GroupDir)
	code, body := send(t, "POST", base+"/v1/workers", `{"key":"oversire-12","harness":"codex","dir":`+string(dir)+`,"overseer":"ov1"}`)
	var got worker.HeldReply
	if code != http.StatusConflict || json.Unmarshal([]byte(body), &got) != nil || got.Error != got.Held.Text || got.Held.State != pace.PaceAhead ||
		got.Held.Account != "codex-11111111111111111111" || got.Held.Window != "five_hour" {
		t.Fatalf("%d %s", code, body)
	}
	if len(r.Launches()) != 0 {
		t.Fatal("a held start launched")
	}
}

func TestRoutesLifecycle(t *testing.T) {
	r := worker.NewRig(t, nil, worker.Overseen("s1", "work:OVERSIRE-12"))
	base := serve(t, r.Engine())
	r.Inspect("s1", runtime.Inspection{Session: session.RunnerSession{State: session.SessionWaitingInput,
		Question: &session.RunnerQuestion{ID: "q-1", Items: []session.RunnerQuestionItem{{ID: "i1", Text: "Which?"}}}}})

	dir, _ := json.Marshal(worker.GroupDir)
	code, body := send(t, "POST", base+"/v1/workers", `{"key":"oversire-12","harness":"codex","dir":`+string(dir)+`,"overseer":"ov1","budget":7200000000000}`)
	var st worker.Started
	if code != 200 || json.Unmarshal([]byte(body), &st) != nil || st.Reused || st.Record.Session != "s1" || st.Record.Budget != 2*time.Hour {
		t.Fatalf("start %d %s", code, body)
	}
	code, body = send(t, "GET", base+"/v1/workers/OVERSIRE-12", "")
	var rec worker.Record
	if code != 200 || json.Unmarshal([]byte(body), &rec) != nil || rec.Harness != "codex" || rec.State != worker.StateWorking {
		t.Fatalf("get %d %s", code, body)
	}
	for _, c := range []struct {
		path, body string
		want       int
	}{
		{"/send", `{"text":"Go on."}`, 204},
		{"/answer", `{"question":"q-1","text":"Use sqlite."}`, 204},
		{"/answer", `{"permission":"p-1","allow":false}`, 204},
		{"/interrupt", ``, 204},
		{"/escalate", `{"question":"Which db?"}`, 204},
		{"/escalate", `{"question":"Again?"}`, 409},
		{"/send", `{"text":""}`, 400},
		{"/send", `{"text":"x","extra":1}`, 400},
		{"/answer", `{"permission":"p-1"}`, 400},
		{"/done", `{"verdict":"pass"}`, 400},
		{"/done", `{"verdict":"done","note":"ok"}`, 200},
		{"/stop", ``, 204},
	} {
		if code, body := send(t, "POST", base+"/v1/workers/s1"+c.path, c.body); code != c.want {
			t.Fatalf("%s %s: %d %s", c.path, c.body, code, body)
		}
	}
	if rec, _ := r.Record("s1"); rec.State != worker.StateStopped || rec.Verdict != "done" {
		t.Fatalf("record %+v", rec)
	}
	if code, _ := send(t, "POST", base+"/v1/workers/nope/stop", ""); code != 404 {
		t.Fatalf("unknown %d", code)
	}
	if code, _ := send(t, "POST", base+"/v1/workers", `{"key":""}`); code != 400 {
		t.Fatalf("bad start %d", code)
	}
}
