package pace

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// waitFor fails when ok does not come true in 3 s.
func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the condition did not come in 3 s")
}

func TestKeeperWritesGateFile(t *testing.T) {
	r := newGateRig(t, nil, nil)
	r.session("cli:s1", "s1", "claude", wire.RuntimeCLI, "", glm)
	r.model.set(52)
	if _, err := r.keep.Gate(wire.PaceGateRequest{Harness: "claude", Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { _ = r.keep.Run(ctx); close(done) }()
	stages := func() (Stage, []GateEntry) {
		f, ok := LoadGateFile(r.path, t0)
		if !ok {
			return StageGo, nil
		}
		return f.Entries[0].Stage, f.Entries
	}
	waitFor(t, func() bool { s, _ := stages(); return s == StageGo })
	if _, es := stages(); len(es) != 1 || es[0].Kind != KindSession || !slices.Contains(es[0].IDs, "cli:s1") || es[0].Account != glm || es[0].Label == "" || es[0].UsedPercent != 52 {
		t.Fatalf("entries %+v", es)
	}
	// A change of the model writes the new stage and the wake time.
	st := r.model.set(80)
	waitFor(t, func() bool { s, _ := stages(); return s == StagePark })
	if _, es := stages(); es[0].Until == nil || !es[0].Until.Equal(*st.WakeAt) || es[0].ReservePercent != 20 {
		t.Fatalf("entries %+v", es)
	}
	cancel()
	<-done
}

func TestKeeperInterruptsAfterThreeParkRefusals(t *testing.T) {
	r := newGateRig(t, nil, fakeRuns{"rb_1": {ID: "rb_1", Origin: wire.RunOriginAutopilot}})
	r.model.set(80)
	r.session("os1", "hs1", "claude", wire.RuntimeOversire, "work:OVERSIRE-1", glm)
	a, err := r.keep.Gate(wire.PaceGateRequest{Harness: "claude", Session: "hs1", OversireSession: "os1"})
	if err != nil || a.Verdict != wire.PacePark || a.Until == nil || a.WakeBy != wire.WakeByDaemon || a.Registered == nil || a.Registered.Session != "hs1" {
		t.Fatalf("answer %+v %v", a, err)
	}
	refuse := func(book string) {
		r.now = r.now.Add(time.Second)
		r.keep.PreTool(paceCall("claude", "hs1", "", book, "pace", r.now))
	}
	for range 2 {
		refuse("os1")
	}
	if r.stop.count() != 0 {
		t.Fatalf("two refusals interrupted %d times", r.stop.count())
	}
	refuse("os1")
	refuse("os1")
	if got := r.stop.count(); got != 1 {
		t.Fatalf("the third refusal interrupts one time, the fourth none: %d", got)
	}
	if e, ses, ok := r.reg.Lookup(paceCall("claude", "hs1", "", "os1", "", r.now)); !ok || e.ParkRefusals != 4 || e.LastRefused == nil || e.LastRefused.Tool != "Bash" || ses.ID != "os1" {
		t.Fatalf("entry %+v session %s %v", e.Entry, ses.ID, ok)
	}
	// An OpenCode session outside the oversire runtime is not interrupted: its plugin aborts it.
	r.session("pane9", "oc9", "opencode", wire.RuntimeOrca, "runbook:rb_1.plan.1", glm)
	if _, err := r.keep.Gate(wire.PaceGateRequest{Harness: "opencode", Session: "oc9", PaneKey: "pane9"}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		refuse("pane9")
	}
	if got := r.stop.count(); got != 1 {
		t.Fatalf("an OpenCode session on Orca: %d", got)
	}
	// A new park interrupts again.
	r.model.set(20)
	r.keep.write(r.now)
	r.model.set(80)
	r.keep.write(r.now)
	for range 3 {
		refuse("os1")
	}
	if got := r.stop.count(); got != 2 {
		t.Fatalf("the second park: %d", got)
	}
}

func TestKeeperGateRoute(t *testing.T) {
	r := newGateRig(t, nil, nil)
	r.session("cli:s1", "s1", "claude", wire.RuntimeCLI, "", glm)
	routes := r.keep.Routes()
	if len(routes) != 1 || routes[0].Pattern != "POST /v1/pace/gate" || routes[0].Access != server.LoopbackOnly {
		t.Fatalf("routes %+v", routes)
	}
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	post := func(body string) (int, wire.PaceGateAnswer) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/pace/gate", strings.NewReader(body)).WithContext(server.WithCaller(context.Background(), loopback))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var a wire.PaceGateAnswer
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		return w.Code, a
	}
	st := r.model.set(52)
	code, a := post(`{"harness":"claude","session":"s1","key":"oversire-1068","cwd":"/x/.wt/oversire-1068/cli"}`)
	if code != http.StatusOK || a.Verdict != wire.PaceGo || a.Slow || a.Account != glm || a.UsedPercent != 52 || a.LinePercent != st.Line || a.ReservePercent != 20 ||
		a.WakeBy != wire.WakeByDaemon || a.Registered == nil || *a.Registered != (wire.PaceRegistration{Key: "OVERSIRE-1068", Harness: "claude", Session: "s1", Kind: "session"}) {
		t.Fatalf("%d %+v", code, a)
	}
	if _, a := post(`{"harness":"claude","session":"s1"}`); a.Registered != nil {
		t.Fatalf("a second call is not a registration: %+v", a)
	}
	r.model.set(76)
	if code, a := post(`{"harness":"claude","session":"s1"}`); code != http.StatusOK || a.Verdict != wire.PaceGo || !a.Slow || a.Until != nil {
		t.Fatalf("slow: %d %+v", code, a)
	}
	st = r.model.set(80)
	if code, a := post(`{"harness":"claude","session":"s1"}`); code != http.StatusOK || a.Verdict != wire.PacePark || a.Until == nil || !a.Until.Equal(*st.WakeAt) {
		t.Fatalf("park: %d %+v", code, a)
	}
	// An account that the model does not know gives go with a note, also with --account.
	for _, body := range []string{`{"harness":"claude","session":"s9"}`, `{"harness":"claude","session":"s1","account":"codex-4b8d0e6f1a2c9e7d5b31"}`} {
		if code, a := post(body); code != http.StatusOK || a.Verdict != wire.PaceGo || a.Note != "The account of this session is not known. It is not paced." {
			t.Fatalf("%s: %d %+v", body, code, a)
		}
	}
	if code, a := post(`{"cwd":"/x"}`); code != http.StatusBadRequest || a.Verdict != "" {
		t.Fatalf("no session id: %d %+v", code, a)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/pace/gate", bytes.NewReader([]byte("{bad"))))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad json") {
		t.Fatalf("bad body: %d %s", w.Code, w.Body)
	}
}

// OVERSIRE-1156: the gate gives the hook of the binds its verdict with the wake time of a park.
func TestGateGivesTheVerdictToTheHook(t *testing.T) {
	r := newGateRig(t, nil, nil)
	r.session("cli:s1", "s1", "claude", wire.RuntimeCLI, "", glm)
	var got []Bound
	r.reg.OnBind(func(b Bound) { got = append(got, b) })
	req := wire.PaceGateRequest{Harness: "claude", Session: "s1", Key: "oversire-1068"}
	r.model.set(52)
	if a, err := r.keep.Gate(req); err != nil || a.Verdict != wire.PaceGo {
		t.Fatalf("%+v %v", a, err)
	}
	// The bind comes first, then the verdict.
	if len(got) != 2 || got[0].Verdict != "" || got[1].Verdict != wire.PaceGo || got[1].Until != nil || got[1].ID != "cli:s1" || got[1].Key != "OVERSIRE-1068" {
		t.Fatalf("binds %+v", got)
	}
	// A park gives the verdict and the wake time.
	st := r.model.set(80)
	got = nil
	if a, err := r.keep.Gate(req); err != nil || a.Verdict != wire.PacePark {
		t.Fatalf("%+v %v", a, err)
	}
	if len(got) != 1 || got[0].Verdict != wire.PacePark || got[0].Until == nil || !got[0].Until.Equal(*st.WakeAt) {
		t.Fatalf("binds %+v", got)
	}
	// An entry with no key tells the hook nothing.
	got = nil
	if _, err := r.keep.Gate(wire.PaceGateRequest{Harness: "claude", Session: "s9"}); err != nil || len(got) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}
