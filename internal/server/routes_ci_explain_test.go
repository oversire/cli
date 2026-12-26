package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/server"
)

const runURL9 = "https://github.com/o/r/actions/runs/9002"

type ciOutputs struct {
	mu   sync.Mutex
	recs map[string]json.RawMessage
}

func (f *ciOutputs) Record(collection, id string) (json.RawMessage, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if collection != "ai-outputs" {
		return nil, false, nil
	}
	b, ok := f.recs[id]
	return b, ok, nil
}

func (f *ciOutputs) put(id, cause string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recs == nil {
		f.recs = map[string]json.RawMessage{}
	}
	f.recs[id] = json.RawMessage(`{"body":{"cause":"` + cause + `","fix":"Pin the version.","confidence":"high","at":"2026-01-02T03:04:05.123Z"}}`)
}

// ciCause is the AI job of the daemon. Without owns, the app has the automatic work.
type ciCause struct {
	mu      sync.Mutex
	owns    bool
	err     error
	release chan struct{} // when set, a call waits for it
	autos   []bool        // one entry for each call
}

func (f *ciCause) Owns() bool { return f.owns }

func (f *ciCause) Explain(_ context.Context, run checks.CIRun, repo, _ string, auto bool) (checks.CIExplanation, error) {
	f.mu.Lock()
	f.autos = append(f.autos, auto)
	f.mu.Unlock()
	if f.release != nil {
		<-f.release
	}
	return checks.CIExplanation{Repo: repo, Run: run.ID, Attempt: run.Attempt, Cause: "Daemon cause.", Fix: "Fix it.", Confidence: "low", At: ciT0, Source: "ai"}, f.err
}

func (f *ciCause) called() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.autos)
}

type explainEnv struct {
	*ciAPI
	cause *ciCause
	outs  *ciOutputs
	e     *ci.Explainer
	hs    *httptest.Server
}

// explainAPI tracks o/r with a failed run 9002 and a running run 9001.
func explainAPI(t *testing.T) *explainEnv {
	t.Helper()
	a := newCIAPI(t)
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", checkstest.Run("9001", "test", "in_progress", "", checkstest.SHA1, "main"), checkstest.Run("9002", "test", "completed", "failure", checkstest.SHA1, "main"),
		checkstest.Run("9003", "test", "completed", "success", checkstest.SHA1, "main")))
	x := &explainEnv{ciAPI: a, cause: &ciCause{}, outs: &ciOutputs{}}
	x.e = ci.NewExplainer(a.x, x.outs, a.calls, x.cause, ci.NewLimiter(10*time.Minute, a.clk.now), ciSelf)
	mux := ciMux(server.NewCIExplain(x.e).Routes(server.NewForward(homeIs{machine: "mbp", home: "mbp"}, http.DefaultClient)))
	x.hs = httptest.NewServer(mux)
	t.Cleanup(x.hs.Close)
	return x
}

func (x *explainEnv) post(id string, req checks.CIExplainRequest) (int, []byte) {
	x.t.Helper()
	b, _ := json.Marshal(req)
	resp, err := http.Post(x.hs.URL+"/v1/ci/runs/"+id+"/explain", "application/json", bytes.NewReader(b))
	if err != nil {
		x.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func (x *explainEnv) errText(id string, req checks.CIExplainRequest, want int) string {
	x.t.Helper()
	code, b := x.post(id, req)
	if code != want {
		x.t.Fatalf("%d %s, want %d", code, b, want)
	}
	var e struct{ Error string }
	_ = json.Unmarshal(b, &e)
	return e.Error
}

func aiReply(cause string) func(ciRan) (ci.CallResult, error) {
	return okData(checks.CIExplanation{Repo: "o/r", Run: "9002", Attempt: 1, Cause: cause, Fix: "Fix it.", Confidence: "medium", At: ciT0, Source: "ai"})
}

func TestExplainCacheHit(t *testing.T) {
	x := explainAPI(t)
	x.outs.put("ci-explanation:"+runURL9+"#1", "Cached cause.")
	x.setOnline(false)
	var got checks.CIExplanation
	code, b := x.post("9002", checks.CIExplainRequest{Repo: "o/r"})
	if code != 200 || json.Unmarshal(b, &got) != nil {
		t.Fatalf("%d %s", code, b)
	}
	if got.Source != "cache" || got.Cause != "Cached cause." || got.Fix != "Pin the version." || got.Confidence != "high" || got.Run != "9002" || got.Attempt != 1 ||
		got.At.IsZero() || len(x.calls.actions()) != 0 {
		t.Fatalf("%+v %v", got, x.calls.actions())
	}
}

func TestExplainMissCallsApp(t *testing.T) {
	x := explainAPI(t)
	x.calls.reply = aiReply("Test timed out.")
	var got checks.CIExplanation
	code, b := x.post("9002", checks.CIExplainRequest{Repo: "o/r", Job: "build", Agent: "claude"})
	if code != 200 || json.Unmarshal(b, &got) != nil || got.Source != "ai" || got.Cause != "Test timed out." {
		t.Fatalf("%d %s", code, b)
	}
	if len(x.calls.calls) != 1 {
		t.Fatalf("%v", x.calls.actions())
	}
	c := x.calls.calls[0]
	var args map[string]any
	_ = json.Unmarshal(c.Args, &args)
	if c.Action != "ci.explain" || c.Agent != "claude" || args["repo"] != "o/r" || args["runId"] != "9002" || args["attempt"] != float64(1) ||
		args["job"] != "build" || args["force"] != nil {
		t.Fatalf("%+v %v", c, args)
	}
}

func TestExplainSingleFlight(t *testing.T) {
	x := explainAPI(t)
	started, release := make(chan struct{}, 4), make(chan struct{})
	x.calls.reply = func(c ciRan) (ci.CallResult, error) {
		started <- struct{}{}
		<-release
		return aiReply("Once.")(c)
	}
	var wg sync.WaitGroup
	codes := make([]int, 3)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = x.post("9002", checks.CIExplainRequest{Repo: "o/r"})
		}()
	}
	<-started
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	for _, c := range codes {
		if c != 200 {
			t.Fatalf("%v", codes)
		}
	}
	if n := len(x.calls.actions()); n != 1 {
		t.Fatalf("%d calls", n)
	}
}

func TestExplainForceLimit(t *testing.T) {
	x := explainAPI(t)
	x.outs.put("ci-explanation:"+runURL9+"#1", "Cached cause.")
	x.calls.reply = aiReply("New cause.")
	var got checks.CIExplanation
	code, b := x.post("9002", checks.CIExplainRequest{Repo: "o/r", Force: true})
	if code != 200 || json.Unmarshal(b, &got) != nil || got.Source != "ai" || got.Cause != "New cause." {
		t.Fatalf("%d %s", code, b)
	}
	if e := x.errText("9002", checks.CIExplainRequest{Repo: "o/r", Force: true}, 429); !strings.Contains(e, "explanation") {
		t.Fatal(e)
	}
	if n := len(x.calls.actions()); n != 1 {
		t.Fatalf("%d calls", n)
	}
	x.clk.add(11 * time.Minute)
	if code, b := x.post("9002", checks.CIExplainRequest{Repo: "o/r", Force: true}); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
}

func TestExplainForceFailureFreesWindow(t *testing.T) {
	x := explainAPI(t)
	x.calls.reply = func(c ciRan) (ci.CallResult, error) {
		return ci.CallResult{Summary: "The AI failed."}, nil
	}
	if e := x.errText("9002", checks.CIExplainRequest{Repo: "o/r", Force: true}, 502); e != "The AI failed." {
		t.Fatal(e)
	}
	x.calls.reply = aiReply("Now ok.")
	if code, b := x.post("9002", checks.CIExplainRequest{Repo: "o/r", Force: true}); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
}

func TestExplainNotFailed(t *testing.T) {
	x := explainAPI(t)
	for _, id := range []string{"9001", "9003"} {
		if e := x.errText(id, checks.CIExplainRequest{Repo: "o/r"}, 422); e != "Run "+id+" did not fail." {
			t.Fatal(e)
		}
	}
	if n := len(x.calls.actions()); n != 0 {
		t.Fatalf("%d calls", n)
	}
}

func TestExplainTimeout(t *testing.T) {
	x := explainAPI(t)
	x.calls.reply = func(ciRan) (ci.CallResult, error) {
		return ci.CallResult{}, context.DeadlineExceeded
	}
	if e := x.errText("9002", checks.CIExplainRequest{Repo: "o/r"}, 504); !strings.Contains(e, "Ask again in a minute") {
		t.Fatal(e)
	}
}

func TestExplainAppNotAllowed(t *testing.T) {
	x := explainAPI(t)
	x.calls.reply = func(c ciRan) (ci.CallResult, error) {
		return ci.CallResult{NotAllowed: true, Summary: "Set an AI engine in Settings › AI."}, nil
	}
	if e := x.errText("9002", checks.CIExplainRequest{Repo: "o/r"}, 422); e != "Set an AI engine in Settings › AI." {
		t.Fatal(e)
	}
}

func TestExplainEmptyCause(t *testing.T) {
	x := explainAPI(t)
	x.calls.reply = aiReply("")
	x.errText("9002", checks.CIExplainRequest{Repo: "o/r"}, 502)
}

func TestExplainRouteErrors(t *testing.T) {
	x := explainAPI(t)
	if e := x.errText("9002", checks.CIExplainRequest{Repo: "o/x"}, 404); !strings.Contains(e, "does not track o/x") {
		t.Fatal(e)
	}
	x.errText("9002", checks.CIExplainRequest{Repo: "bad"}, 400)
	if e := x.errText("77", checks.CIExplainRequest{Repo: "o/r"}, 404); !strings.Contains(e, "no run 77") {
		t.Fatal(e)
	}
}

// While the daemon owns the automatic work, its job answers and the app gets no call.
func TestExplainOfTheDaemon(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
		want string
	}{
		{"the job answers", nil, 200, "Daemon cause."},
		{"no engine", ci.NoEngine("Set an AI engine in Settings › AI."), 422, "Set an AI engine in Settings › AI."},
		{"the AI failed", ci.AIFailed("The AI reply had no cause."), 502, "The AI reply had no cause."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := explainAPI(t)
			x.cause.owns, x.cause.err = true, tc.err
			code, b := x.post("9002", checks.CIExplainRequest{Repo: "o/r"})
			if code != tc.code || !strings.Contains(string(b), tc.want) || len(x.calls.actions()) != 0 {
				t.Fatalf("%d %s %v", code, b, x.calls.actions())
			}
		})
	}
}

func TestExplainAuto(t *testing.T) {
	x := explainAPI(t)
	failed := checkstest.Run("9002", "test", "completed", "failure", checkstest.SHA1, "main")
	failed.URL = runURL9
	if err := x.e.Auto(context.Background(), "o/r", failed); err != nil || len(x.cause.called()) != 0 || len(x.calls.actions()) != 0 {
		t.Fatalf("the app owns: %v %v %v", err, x.cause.called(), x.calls.actions())
	}
	x.cause.owns, x.cause.release = true, make(chan struct{})
	auto := make(chan error, 1)
	go func() { auto <- x.e.Auto(context.Background(), "o/r", failed) }()
	for len(x.cause.called()) == 0 {
		time.Sleep(time.Millisecond)
	}
	code := make(chan int, 1)
	go func() {
		c, _ := x.post("9002", checks.CIExplainRequest{Repo: "o/r"})
		code <- c
	}()
	time.Sleep(100 * time.Millisecond)
	close(x.cause.release)
	if err, c := <-auto, <-code; err != nil || c != 200 || !slices.Equal(x.cause.called(), []bool{true}) {
		t.Fatalf("%v %d %v", err, c, x.cause.called())
	}
}

func TestExplainAction(t *testing.T) {
	x := explainAPI(t)
	x.cause.owns = true
	res, err := server.NewCIExplain(x.e).Actions()[0].Run(context.Background(), server.Call{Args: json.RawMessage(`{"repo":"o/r","runId":"9002"}`)})
	if err != nil || res.Summary != "Cause: Daemon cause.\nFix: Fix it.\nConfidence: low" {
		t.Fatal(res.Summary, err)
	}
}

// The GET gives only a saved answer. It never starts the AI job.
func TestExplainSaved(t *testing.T) {
	x := explainAPI(t)
	get := func(path string) (int, string) {
		resp, err := http.Get(x.hs.URL + "/v1/ci/runs/" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, path := range []string{"9002/explain?repo=o/r", "9003/explain?repo=o/r"} {
		if code, b := get(path); code != 404 || !strings.Contains(b, "no saved explanation") {
			t.Errorf("%s: %d %s", path, code, b)
		}
	}
	x.outs.put("ci-explanation:"+runURL9+"#1", "Cached cause.")
	if code, b := get("9002/explain?repo=o/r&attempt=1"); code != 200 || !strings.Contains(b, `"Cached cause."`) || !strings.Contains(b, `"cache"`) {
		t.Errorf("saved: %d %s", code, b)
	}
	if len(x.cause.called()) != 0 || len(x.calls.actions()) != 0 {
		t.Errorf("an AI job ran")
	}
}
