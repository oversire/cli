package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/server"
)

func (r *rig) serve(t *testing.T, caller server.Caller, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	for _, rt := range r.b.Routes() {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(server.WithCaller(req.Context(), caller))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

var (
	loopback = server.Caller{Loopback: true}
	member   = server.Caller{Kind: "app", Name: "phone"}
)

func TestRoutesPostAndGet(t *testing.T) {
	r := newRig(t, nil)
	body, _ := json.Marshal(r.req("go", "test"))
	w := r.serve(t, loopback, "POST", "/v1/verify/runs", string(body))
	if w.Code != 200 {
		t.Fatalf("post %d %s", w.Code, w.Body)
	}
	var a checks.VerifyRunAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || a.Run.ID == "" {
		t.Fatalf("answer %s %v", w.Body, err)
	}
	r.finish(t, a.Run.ID)
	w = r.serve(t, loopback, "GET", "/v1/verify/runs/"+a.Run.ID+"?wait=1s", "")
	var run checks.VerifyRun
	_ = json.Unmarshal(w.Body.Bytes(), &run)
	if w.Code != 200 || run.State != checks.VerifyPassed || run.Command == "" {
		t.Fatalf("get %d %s", w.Code, w.Body)
	}
	if w = r.serve(t, loopback, "GET", "/v1/verify/runs/none", ""); w.Code != 404 {
		t.Fatalf("missing run %d", w.Code)
	}
	if w = r.serve(t, loopback, "GET", "/v1/verify/runs/"+a.Run.ID+"?wait=x", ""); w.Code != 400 {
		t.Fatalf("bad wait %d", w.Code)
	}
}

func TestPostRefusesBadInput(t *testing.T) {
	r := newRig(t, nil)
	if w := r.serve(t, loopback, "POST", "/v1/verify/runs", `{"argv":[]}`); w.Code != 400 {
		t.Fatalf("empty argv %d %s", w.Code, w.Body)
	}
	if w := r.serve(t, loopback, "POST", "/v1/verify/runs", `{`); w.Code != 400 {
		t.Fatalf("bad json %d", w.Code)
	}
}

func TestRequestOSNotListed(t *testing.T) {
	r := newRig(t, nil)
	here, other := osPair()
	r.b.keyer.Settings = func(context.Context, string) checks.VerifyRepoSettings {
		return checks.VerifyRepoSettings{OS: []string{other}}
	}
	body, _ := json.Marshal(r.req("go", "test"))
	w := r.serve(t, loopback, "POST", "/v1/verify/runs", string(body))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "only on "+other+". This machine is "+here+".") {
		t.Fatalf("post %d %s", w.Code, w.Body)
	}
	if page, err := r.b.List(context.Background(), ListQuery{}); err != nil || len(page.Runs) != 0 || len(r.runner.specs) != 0 {
		t.Fatalf("runs %+v %v, commands %d", page.Runs, err, len(r.runner.specs))
	}
	a := r.request(t, r.req("go", "build"))
	if run := r.finish(t, a.Run.ID); run.State != checks.VerifyPassed {
		t.Fatalf("build %+v", run)
	}
}

func TestListNoCommandForMembers(t *testing.T) {
	r := newRig(t, nil)
	a := r.request(t, r.req("go", "test", "-run", "Secret"))
	r.finish(t, a.Run.ID)
	for caller, want := range map[string]bool{"loopback": true, "member": false} {
		c := loopback
		if caller == "member" {
			c = member
		}
		w := r.serve(t, c, "GET", "/v1/verify/runs?limit=5", "")
		var page checks.VerifyRunsPage
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Runs) != 1 {
			t.Fatalf("%s: %s %v", caller, w.Body, err)
		}
		if got := page.Runs[0].Command != ""; got != want {
			t.Fatalf("%s: command %q", caller, page.Runs[0].Command)
		}
		if strings.Contains(w.Body.String(), "Secret") != want {
			t.Fatalf("%s: body leaks the command: %s", caller, w.Body)
		}
	}
	if w := r.serve(t, loopback, "GET", "/v1/verify/runs?limit=x", ""); w.Code != 400 {
		t.Fatalf("bad limit %d", w.Code)
	}
}

func TestLogRoute(t *testing.T) {
	r := newRig(t, nil)
	r.runner.output = "hello\n"
	a := r.request(t, r.req("go", "test"))
	r.finish(t, a.Run.ID)
	w := r.serve(t, loopback, "GET", "/v1/verify/runs/"+a.Run.ID+"/log?after=0", "")
	var lg checks.VerifyLog
	_ = json.Unmarshal(w.Body.Bytes(), &lg)
	if w.Code != 200 || lg.Data != "hello\n" {
		t.Fatalf("log %d %s", w.Code, w.Body)
	}
	if w = r.serve(t, loopback, "GET", "/v1/verify/runs/"+a.Run.ID+"/log?after=-1", ""); w.Code != 400 {
		t.Fatalf("bad after %d", w.Code)
	}
}

func TestCancelAndLeaveRoutes(t *testing.T) {
	r := newRig(t, nil)
	r.runner.block = make(chan struct{})
	a := r.request(t, r.req("go", "test"))
	<-r.runner.started
	if w := r.serve(t, loopback, "DELETE", "/v1/verify/runs/"+a.Run.ID+"/waiters/"+a.Waiter, ""); w.Code != 204 {
		t.Fatalf("leave %d", w.Code)
	}
	w := r.serve(t, loopback, "POST", "/v1/verify/runs/"+a.Run.ID+"/cancel", `{}`)
	var run checks.VerifyRun
	_ = json.Unmarshal(w.Body.Bytes(), &run)
	if w.Code != 200 || run.State != checks.VerifyCancelled {
		t.Fatalf("cancel %d %s", w.Code, w.Body)
	}
	if w = r.serve(t, loopback, "POST", "/v1/verify/runs/none/cancel", `{}`); w.Code != 404 {
		t.Fatalf("cancel missing %d", w.Code)
	}
}

func TestLoadRoute(t *testing.T) {
	r := newRig(t, nil)
	w := r.serve(t, member, "GET", "/v1/verify/load", "")
	var l checks.VerifyLoad
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil || l.Machine != "mbp" || l.Slots != 2 {
		t.Fatalf("load %s %v", w.Body, err)
	}
}

func TestRoutesAccess(t *testing.T) {
	r := newRig(t, nil)
	// A cancel and an again also come from the page of the home, and a gate refuses each other daemon.
	home := []string{"POST /v1/verify/runs/{id}/cancel", "POST /v1/verify/runs/{id}/again"}
	for _, rt := range r.b.Routes() {
		write := strings.HasPrefix(rt.Pattern, "POST") || strings.HasPrefix(rt.Pattern, "DELETE")
		if write && !slices.Contains(home, rt.Pattern) && rt.Access != server.LoopbackOnly {
			t.Errorf("%s must be loopback only", rt.Pattern)
		}
	}
	for _, path := range []string{"/v1/verify/runs/none/cancel", "/v1/verify/runs/none/again"} {
		if w := r.serve(t, server.Caller{Kind: string(fleet.DeviceDaemon), DeviceID: "d1", Machine: "mba"}, "POST", path, `{}`); w.Code != 403 {
			t.Errorf("%s by a member that is not the home: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestLoadRouteListsInstalls(t *testing.T) {
	load := func(take bool) checks.VerifyLoad {
		r := newRig(t, func(o *Options) { o.TakeRemote = func() bool { return take } })
		tc := (&fakeTools{mise: &fakeMise{}}).toolchains()
		tc.run = func(context.Context, string, ...string) (string, error) { return "go1.26.5 darwin arm64", nil }
		r.b.keyer.tools = tc
		var l checks.VerifyLoad
		if err := json.Unmarshal(r.serve(t, member, "GET", "/v1/verify/load", "").Body.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	if l := load(true); !slices.Equal(l.Installs, []string{"mise", "go"}) {
		t.Fatalf("%+v", l)
	}
	if l := load(false); len(l.Installs) != 0 || len(l.Toolchains) != 0 {
		t.Fatalf("%+v", l)
	}
}

func TestRoutesLogTailAndSpans(t *testing.T) {
	r := newRig(t, nil)
	first, second, last := "ok  \ta\t1s\n", "ok  \tb\t2s\n", "ok  \tc\t3s\n"
	r.runner.early, r.runner.output, r.runner.block = first+second, last, make(chan struct{})
	id := r.request(t, r.req("go", "test")).Run.ID
	<-r.runner.started
	read := func(query, data string, spans int) {
		t.Helper()
		w := r.serve(t, member, "GET", "/v1/verify/runs/"+id+"/log"+query, "")
		var lg checks.VerifyLog
		if err := json.Unmarshal(w.Body.Bytes(), &lg); err != nil || lg.Data != data || len(lg.Spans) != spans {
			t.Errorf("%q: %d %s", query, w.Code, w.Body)
		}
	}
	after := "?after=" + fmt.Sprint(len(first))
	// A run that goes on gives the parts that changed after the offset.
	read(after, second, 1)
	read("?tail="+fmt.Sprint(len(second)+3), second, 2)
	close(r.runner.block)
	r.finish(t, id)
	// A run that is over has no offsets of its parts, so it gives all.
	read(after, second+last, 3)
	read(after+"&tail=1000", first+second+last, 3)
	if w := r.serve(t, member, "GET", "/v1/verify/runs/"+id+"/log?tail=x", ""); w.Code != 400 {
		t.Errorf("tail %d", w.Code)
	}
	// One run has the parts. The list has none.
	var run checks.VerifyRun
	_ = json.Unmarshal(r.serve(t, member, "GET", "/v1/verify/runs/"+id, "").Body.Bytes(), &run)
	var page checks.VerifyRunsPage
	_ = json.Unmarshal(r.serve(t, member, "GET", "/v1/verify/runs", "").Body.Bytes(), &page)
	if len(run.Spans) != 3 || len(page.Runs) != 1 || page.Runs[0].Spans != nil {
		t.Fatalf("run %+v page %+v", run.Spans, page.Runs)
	}
}

func TestUsualTime(t *testing.T) {
	r := newRig(t, nil)
	repoName := r.finish(t, r.request(t, r.req("true")).Run.ID).Repo
	pass := func(id string, ms int64) {
		end := r.clock.Now()
		if err := r.ledger.Add(t.Context(), checks.VerifyRun{ID: id, Key: id, Repo: repoName, Command: "go test", State: checks.VerifyPassed,
			QueuedAt: end, EndedAt: &end, DurationMs: ms}); err != nil {
			t.Fatal(err)
		}
	}
	usual := func() int64 {
		req := r.req("go", "test")
		req.Fresh = true
		return r.finish(t, r.request(t, req).Run.ID).UsualMs
	}
	pass("a", 1000)
	pass("b", 3000)
	if got := usual(); got != 0 {
		t.Fatalf("2 passes: %d", got)
	}
	// The run above is the third pass, with no time on the fixed clock.
	if got := usual(); got != 1000 {
		t.Fatalf("3 passes: %d", got)
	}
}

func TestRoutesAgain(t *testing.T) {
	r := newRig(t, nil)
	req := r.req("go", "test")
	req.Dir = filepath.Join(r.dir, "sub")
	if err := os.Mkdir(req.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := r.finish(t, r.request(t, req).Run.ID).ID
	again := func(id, body string) (checks.VerifyRunAnswer, *httptest.ResponseRecorder) {
		w := r.serve(t, member, "POST", "/v1/verify/runs/"+id+"/again", body)
		var a checks.VerifyRunAnswer
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		return a, w
	}
	if a, w := again(id, `{}`); a.Answer != checks.VerifyCached || a.Run.ID != id {
		t.Fatalf("same tree: %s", w.Body)
	}
	a, w := again(id, `{"fresh":true}`)
	if a.Answer != checks.VerifyRan || a.Run.Command != "go test" || a.Run.Dir != req.Dir {
		t.Fatalf("fresh: %s", w.Body)
	}
	r.finish(t, a.Run.ID)
	now := r.clock.Now()
	for _, run := range []checks.VerifyRun{
		{ID: "vr_nocmd", Key: "k1", State: checks.VerifyFailed, Dir: r.dir, QueuedAt: now, EndedAt: &now},
		{ID: "vr_open", Key: "k2", State: checks.VerifyQueued, Dir: r.dir, Command: "go test", QueuedAt: now},
	} {
		if err := r.ledger.Add(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(req.Dir); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ id, want string }{
		{id, "does not exist"},
		{"vr_nocmd", "no command"},
		{"vr_open", "not over"},
		{"vr_none", "not in the ledger"},
	} {
		if _, w := again(c.id, `{}`); w.Code < 400 || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", c.id, w.Code, w.Body)
		}
	}
}

// A run of a member goes to its requester for a cancel and for an again from the home. The home sends the frames
// of the records that the member puts.
func TestRoutesOfAnotherRequester(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	runner := newFakeRunner()
	runner.block = make(chan struct{})
	home, member := pair(t, runner)
	var mu sync.Mutex
	var states []checks.VerifyRunState
	home.ledger.OnChange = func(run checks.VerifyRun) {
		mu.Lock()
		defer mu.Unlock()
		states = append(states, run.State)
	}
	src := repo(t)
	id := member.request(t, src, true, "go", "test").Run.ID
	<-runner.started
	if h := homeRun(t, home, id, checks.VerifyRunning); h.Requester != "mba" || h.Machine != "mba" {
		t.Fatalf("home %+v", h)
	}
	var run checks.VerifyRun
	if code := call(t, "POST", home.srv.URL+"/v1/verify/runs/"+id+"/cancel", "app", struct{}{}, &run); code != 200 || run.State != checks.VerifyCancelled {
		t.Fatalf("cancel %d %+v", code, run)
	}
	homeRun(t, home, id, checks.VerifyCancelled)
	mu.Lock()
	got := slices.Compact(slices.Clone(states))
	mu.Unlock()
	if want := []checks.VerifyRunState{checks.VerifyQueued, checks.VerifyRunning, checks.VerifyCancelled}; !slices.Equal(got, want) {
		t.Errorf("frames %v", got)
	}
	close(runner.block)
	var a checks.VerifyRunAnswer
	if code := call(t, "POST", home.srv.URL+"/v1/verify/runs/"+id+"/again", "app", checks.VerifyAgain{}, &a); code != 200 ||
		a.Run.Requester != "mba" || a.Run.Dir != src || a.Run.ID == id {
		t.Fatalf("again %d %+v", code, a)
	}
	waitRun(t, member, a.Run.ID)
}

// A remote run keeps the folder of its request, so an again of it runs there.
func TestRemoteRunHasPartsAndItsFolder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	runner := newFakeRunner()
	runner.output = "ok  \tpkg\t1.5s\n"
	home, member := pair(t, runner)
	home.take.Store(true)
	src := repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	run := waitRun(t, member, member.request(t, src, true, "go", "test").Run.ID)
	if run.Machine != "mbp" || run.FromDir != src || run.Dir == src || len(run.Spans) != 1 || run.Spans[0].Name != "pkg" {
		t.Fatalf("%+v", run)
	}
	lg, err := member.b.ReadLog(t.Context(), run.ID, 0, 5, time.Second)
	if err != nil || len(lg.Spans) != 1 {
		t.Fatalf("log %+v %v", lg, err)
	}
	a, err := member.b.Again(t.Context(), run.ID, checks.VerifyAgain{Fresh: true, Full: true})
	if err != nil || a.Run.ID == run.ID || a.Run.Dir != src {
		t.Fatalf("again %+v %v", a, err)
	}
	waitRun(t, member, a.Run.ID)
}

func TestRoutesMachines(t *testing.T) {
	home, _ := pair(t, newFakeRunner())
	home.group.addMember("gone", "http://127.0.0.1:1")
	var out checks.VerifyMachines
	if code := call(t, "GET", home.srv.URL+"/v1/verify/machines", "app", nil, &out); code != 200 || len(out.Machines) != 3 {
		t.Fatalf("%d %+v", code, out)
	}
	for _, m := range out.Machines {
		if on := m.Machine != "gone"; m.Online != on || (m.Load != nil) != on {
			t.Errorf("%+v", m)
		}
	}
}
