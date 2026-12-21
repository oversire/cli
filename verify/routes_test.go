package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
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
	var a wire.VerifyRunAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || a.Run.ID == "" {
		t.Fatalf("answer %s %v", w.Body, err)
	}
	r.finish(t, a.Run.ID)
	w = r.serve(t, loopback, "GET", "/v1/verify/runs/"+a.Run.ID+"?wait=1s", "")
	var run wire.VerifyRun
	_ = json.Unmarshal(w.Body.Bytes(), &run)
	if w.Code != 200 || run.State != wire.VerifyPassed || run.Command == "" {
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
	r.b.keyer.Settings = func(context.Context, string) wire.VerifyRepoSettings {
		return wire.VerifyRepoSettings{OS: []string{other}}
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
	if run := r.finish(t, a.Run.ID); run.State != wire.VerifyPassed {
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
		var page wire.VerifyRunsPage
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
	var lg wire.VerifyLog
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
	var run wire.VerifyRun
	_ = json.Unmarshal(w.Body.Bytes(), &run)
	if w.Code != 200 || run.State != wire.VerifyCancelled {
		t.Fatalf("cancel %d %s", w.Code, w.Body)
	}
	if w = r.serve(t, loopback, "POST", "/v1/verify/runs/none/cancel", `{}`); w.Code != 404 {
		t.Fatalf("cancel missing %d", w.Code)
	}
}

func TestLoadRoute(t *testing.T) {
	r := newRig(t, nil)
	w := r.serve(t, member, "GET", "/v1/verify/load", "")
	var l wire.VerifyLoad
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil || l.Machine != "mbp" || l.Slots != 2 {
		t.Fatalf("load %s %v", w.Body, err)
	}
}

func TestRoutesAccess(t *testing.T) {
	r := newRig(t, nil)
	for _, rt := range r.b.Routes() {
		write := strings.HasPrefix(rt.Pattern, "POST") || strings.HasPrefix(rt.Pattern, "DELETE")
		if write && rt.Access != server.LoopbackOnly {
			t.Errorf("%s must be loopback only", rt.Pattern)
		}
	}
}

func TestLoadRouteListsInstalls(t *testing.T) {
	load := func(take bool) wire.VerifyLoad {
		r := newRig(t, func(o *Options) { o.TakeRemote = func() bool { return take } })
		tc := (&fakeTools{mise: &fakeMise{}}).toolchains()
		tc.run = func(context.Context, string, ...string) (string, error) { return "go1.26.5 darwin arm64", nil }
		r.b.keyer.tools = tc
		var l wire.VerifyLoad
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
