package orders_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/vendors"
)

// slowRuntimes launches one new session for each call, after a pause, so that two orders overlap.
type slowRuntimes struct {
	mu    sync.Mutex
	calls int
	last  orders.WorkOrder
}

func (f *slowRuntimes) Has(id string) bool { return id == "oversire" || id == agent.RuntimeOrca }
func (f *slowRuntimes) Do(_ context.Context, o orders.WorkOrder) (*session.WorkOrderResult, error) {
	f.mu.Lock()
	f.last = o
	f.mu.Unlock()
	if _, ok := o.Payload.(session.StopPayload); ok {
		return &session.WorkOrderResult{}, nil
	}
	time.Sleep(20 * time.Millisecond)
	f.mu.Lock()
	f.calls++
	n := f.calls
	f.mu.Unlock()
	s := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "oversire", ID: "local"}, ID: "app/enhance"}, ID: fmt.Sprintf("s-%d", n)}
	return &session.WorkOrderResult{Session: &s, PaneKey: s.ID}, nil
}

func (f *slowRuntimes) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func keyed(id, key string) orders.WorkOrder {
	o := order(id, "claude", now.Add(time.Hour))
	p := o.Payload.(session.LaunchRequest)
	p.Key = key
	o.Payload = p
	return o
}

func keyRig() (*orders.Runner, *slowRuntimes, *session.Book) {
	rts := &slowRuntimes{}
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := orders.NewRunner(rts, fakeAllow{agent: "claude"}, &memJournal{res: map[string]orders.Result{}, sent: map[string]bool{}}, func() time.Time { return now })
	return r.WithKeys(book), rts, book
}

// trusted gives the hooks of an order of loopback.
func trusted() orders.Hooks { return orders.Hooks{Caller: orders.Caller{Trusted: true}} }

func TestKeyedOrdersStartOneSession(t *testing.T) {
	r, rts, book := keyRig()
	var wg sync.WaitGroup
	res := make([]orders.Result, 2)
	for i := range res {
		wg.Go(func() {
			res[i], _ = r.Run(context.Background(), keyed(fmt.Sprintf("wo-%d", i), "enhance:OVERSIRE-317"), trusted())
		})
	}
	wg.Wait()
	if rts.count() != 1 {
		t.Fatalf("launches = %d, want 1", rts.count())
	}
	for _, x := range res {
		if x.State != orders.ResultDone || x.Result.Session == nil || x.Result.Session.ID != "s-1" || x.Result.PaneKey != "s-1" {
			t.Fatalf("result = %+v", x)
		}
	}
	if s, ok := book.ByKey("oversire", "enhance:OVERSIRE-317"); !ok || s.ID != "s-1" || s.Workspace != "app/enhance" || s.Terminal != "" {
		t.Fatalf("book = %+v %v", s, ok)
	}
}

func TestKeyedOrderAfterTheEndLaunchesAgain(t *testing.T) {
	r, rts, book := keyRig()
	r.Run(context.Background(), keyed("wo-1", "enhance:K-1"), trusted())
	book.Apply(session.Patch{ID: "s-1", Source: session.FromWire, End: true})
	res, _ := r.Run(context.Background(), keyed("wo-2", "enhance:K-1"), trusted())
	if rts.count() != 2 || res.Result.Session.ID != "s-2" {
		t.Fatalf("launches = %d, result = %+v", rts.count(), res.Result)
	}
}

func TestUnkeyedOrdersAlwaysLaunch(t *testing.T) {
	r, rts, _ := keyRig()
	r.Run(context.Background(), order("wo-1", "claude", now.Add(time.Hour)), trusted())
	r.Run(context.Background(), order("wo-2", "claude", now.Add(time.Hour)), trusted())
	if rts.count() != 2 {
		t.Fatalf("launches = %d, want 2", rts.count())
	}
}

func TestKeyedOrderChecks(t *testing.T) {
	r, rts, _ := keyRig()
	r.Run(context.Background(), keyed("wo-1", "enhance:K-1"), trusted())

	// A hub order with an agent that the allow list does not have learns nothing of the session.
	o := keyed("wo-2", "enhance:K-1")
	p := o.Payload.(session.LaunchRequest)
	p.Agent = "codex"
	o.Payload = p
	res, _ := r.Run(context.Background(), o, orders.Hooks{})
	if res.State != orders.ResultFailed || res.Result.Session != nil {
		t.Fatalf("refused order = %+v", res.Result)
	}
	res, _ = r.Run(context.Background(), keyed("wo-3", "Enhance K-1"), trusted())
	if res.State != orders.ResultFailed || res.Result.Error != `The start key "Enhance K-1" is not valid.` {
		t.Fatalf("bad key = %+v", res.Result)
	}
	if rts.count() != 1 {
		t.Fatalf("launches = %d, want 1", rts.count())
	}
}

// OVERSIRE-1087: a plan: key holds many item keys with + between them.
func TestStartKeyAllowsManyPlanItems(t *testing.T) {
	r, rts, book := keyRig()
	res, _ := r.Run(context.Background(), keyed("wo-1", "plan:A-1+A-2"), trusted())
	if res.State != orders.ResultDone || rts.count() != 1 {
		t.Fatalf("many items: %+v, launches = %d", res.Result, rts.count())
	}
	if s, ok := book.ByKey("oversire", "plan:A-1+A-2"); !ok || s.ID != "s-1" {
		t.Fatalf("book = %+v %v", s, ok)
	}
	for i, key := range []string{"plan:A-1+", "plan:+A-1", "plan:A 1", "plan:A-1++A-2"} {
		res, _ = r.Run(context.Background(), keyed(fmt.Sprintf("wo-bad-%d", i), key), trusted())
		if res.State != orders.ResultFailed || res.Result.Error != fmt.Sprintf("The start key %q is not valid.", key) {
			t.Errorf("%s: %+v", key, res.Result)
		}
	}
	if rts.count() != 1 {
		t.Fatalf("launches = %d, want 1", rts.count())
	}
}

func TestKeyedOrderGivesTheTerminal(t *testing.T) {
	r, rts, book := keyRig()
	book.Apply(session.Patch{ID: "tab-1:leaf-1", Source: session.FromOrca, Runtime: ptr(agent.RuntimeOrca), Workspace: ptr("wt-1"),
		Terminal: ptr("term_1"), Key: ptr("enhance:K-1")})
	res, _ := r.Run(context.Background(), onOrca(keyed("wo-1", "enhance:K-1")), trusted())
	want := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "orca", ID: "local"}, ID: "wt-1"}, ID: "term_1"}
	if rts.count() != 0 || *res.Result.Session != want || res.Result.PaneKey != "tab-1:leaf-1" || !res.Result.Reused {
		t.Fatalf("launches = %d, result = %+v", rts.count(), res.Result)
	}
}

func TestStopFreesTheKey(t *testing.T) {
	r, rts, book := keyRig()
	book.Apply(session.Patch{ID: "tab-1:leaf-1", Source: session.FromOrca, Runtime: ptr(agent.RuntimeOrca), Workspace: ptr("wt-1"),
		Terminal: ptr("term_1"), Key: ptr("enhance:K-1")})
	stop := order("wo-1", "claude", now.Add(time.Hour))
	stop.Payload = session.StopPayload{Session: session.SessionRef{Workspace: session.WorkspaceRef{ID: "wt-1"}, ID: "term_1"}}
	if res, _ := r.Run(context.Background(), stop, trusted()); res.State != orders.ResultDone {
		t.Fatalf("stop = %+v", res.Result)
	}
	if _, ok := book.ByKey(agent.RuntimeOrca, "enhance:K-1"); ok {
		t.Fatal("the stopped session keeps its key")
	}
	r.Run(context.Background(), onOrca(keyed("wo-2", "enhance:K-1")), trusted())
	if rts.count() != 1 {
		t.Fatalf("launches = %d, want 1", rts.count())
	}
}

func TestKeyedOrderOnAnotherRuntimeLaunches(t *testing.T) {
	r, rts, book := keyRig()
	first, _ := r.Run(context.Background(), keyed("wo-1", "work:MCPQ-52"), trusted())
	if first.Result.Reused {
		t.Fatalf("a new session is reused: %+v", first.Result)
	}
	again, _ := r.Run(context.Background(), keyed("wo-2", "work:MCPQ-52"), trusted())
	if rts.count() != 1 || !again.Result.Reused || again.Result.Session.ID != "s-1" {
		t.Fatalf("same runtime: launches = %d, result = %+v", rts.count(), again.Result)
	}
	other, _ := r.Run(context.Background(), onOrca(keyed("wo-3", "work:MCPQ-52")), trusted())
	if rts.count() != 2 || other.Result.Reused || other.Result.Session.ID != "s-2" {
		t.Fatalf("other runtime: launches = %d, result = %+v", rts.count(), other.Result)
	}
	if s, ok := book.ByKey("oversire", "work:MCPQ-52"); !ok || s.ID != "s-1" {
		t.Fatalf("oversire key = %+v %v", s, ok)
	}
	if s, ok := book.ByKey(agent.RuntimeOrca, "work:MCPQ-52"); !ok || s.ID != "s-2" {
		t.Fatalf("orca key = %+v %v", s, ok)
	}
}

func onOrca(o orders.WorkOrder) orders.WorkOrder {
	o.Runtime = agent.RuntimeOrca
	return o
}

func ptr[T any](v T) *T { return &v }

func TestStartKeepsModelEffortAndProfile(t *testing.T) {
	r, _, book := keyRig()
	o := order("wo-1", "claude", now.Add(time.Hour))
	p := o.Payload.(session.LaunchRequest)
	p.Model, p.Effort, p.Profile = "claude-opus-5-5", "max", "claude-max"
	o.Payload = p
	if res, _ := r.Run(context.Background(), o, trusted()); res.State != orders.ResultDone {
		t.Fatalf("result = %+v", res.Result)
	}
	s, ok := book.Get("s-1")
	if !ok || s.Model != "claude-opus-5-5" || s.Effort != "max" || s.Profile != "claude-max" || s.Key != "" {
		t.Fatalf("book = %+v %v", s, ok)
	}
}

func TestLaunchAndStopOfTheDaemon(t *testing.T) {
	r, rts, book := keyRig()
	o := runtime.Order{ID: "runbook-rb_1.plan.1", ExpiresAt: now.Add(time.Hour)}
	req := session.LaunchRequest{Repo: "/r", Agent: "codex", Key: "runbook:rb_1.plan.1", Profile: "codex", Prompt: "go"}
	st, err := r.Launch(context.Background(), "oversire", o, req)
	if err != nil || st.Session.ID != "s-1" || st.PaneKey != "s-1" {
		t.Fatalf("launch = %+v %v", st, err)
	}
	if s, ok := book.ByKey("oversire", req.Key); !ok || s.Profile != "codex" {
		t.Fatalf("book = %+v %v", s, ok)
	}
	if !r.Journal().(*memJournal).sent[o.ID] {
		t.Fatal("the hub gets the result")
	}
	again, err := r.Launch(context.Background(), "oversire", o, req)
	if err != nil || again.Session.ID != "s-1" || rts.count() != 1 {
		t.Fatalf("the same order launched again: %+v %v", again, err)
	}
	if err := r.Stop(context.Background(), "oversire", runtime.Order{ID: "stop-1", ExpiresAt: now.Add(time.Hour)}, st.Session); err != nil {
		t.Fatal(err)
	}
	if _, ok := book.ByKey("oversire", req.Key); ok {
		t.Fatal("the stop keeps the key")
	}
	if _, err := r.Launch(context.Background(), "orca", runtime.Order{ID: "x", ExpiresAt: now.Add(-time.Hour)}, req); err == nil {
		t.Fatal("an expired order launched")
	}
	if _, err := r.Launch(context.Background(), "nope", runtime.Order{ID: "y", ExpiresAt: now.Add(time.Hour)}, req); err == nil {
		t.Fatal("an unknown runtime launched")
	}
}

func TestKeyedStartKeepsTheOverseer(t *testing.T) {
	r, _, book := keyRig()
	o := keyed("wo-1", "work:OVERSIRE-12")
	p := o.Payload.(session.LaunchRequest)
	p.Overseer = "claude-1"
	o.Payload = p
	if res, _ := r.Run(context.Background(), o, trusted()); res.State != orders.ResultDone {
		t.Fatalf("result = %+v", res.Result)
	}
	if s, ok := book.Get("s-1"); !ok || s.Overseer != "claude-1" {
		t.Fatalf("book = %+v %v", s, ok)
	}
}

func TestReusedStartSetsTheNewOverseer(t *testing.T) {
	r, rts, book := keyRig()
	req := session.LaunchRequest{Repo: "/r", Agent: "codex", Key: "work:OVERSIRE-12", Prompt: "go", Overseer: "claude-1"}
	if _, err := r.Launch(context.Background(), "oversire", runtime.Order{ID: "a", ExpiresAt: now.Add(time.Hour)}, req); err != nil {
		t.Fatal(err)
	}
	req.Overseer = "claude-2"
	st, err := r.Launch(context.Background(), "oversire", runtime.Order{ID: "b", ExpiresAt: now.Add(time.Hour)}, req)
	if err != nil || !st.Reused || rts.count() != 1 {
		t.Fatalf("second start = %+v %v, launches %d", st, err, rts.count())
	}
	if s, _ := book.Get("s-1"); s.Overseer != "claude-2" {
		t.Fatalf("overseer = %q", s.Overseer)
	}
}

func TestLaunchGivesReused(t *testing.T) {
	r, _, _ := keyRig()
	req := session.LaunchRequest{Repo: "/r", Agent: "codex", Key: "work:OVERSIRE-12", Prompt: "go"}
	first, err := r.Launch(context.Background(), "oversire", runtime.Order{ID: "a", ExpiresAt: now.Add(time.Hour)}, req)
	if err != nil || first.Reused {
		t.Fatalf("first = %+v %v", first, err)
	}
	second, err := r.Launch(context.Background(), "oversire", runtime.Order{ID: "b", ExpiresAt: now.Add(time.Hour)}, req)
	if err != nil || !second.Reused || second.Session.ID != first.Session.ID {
		t.Fatalf("second = %+v %v", second, err)
	}
}

func TestRunnerSendRunsASessionSendOrder(t *testing.T) {
	r, rts, _ := keyRig()
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "oversire", ID: "local"}, ID: "app/work"}, ID: "s-1"}
	p := session.SendPayload{Session: ref, Text: "go on", Origin: session.OriginOverseer}
	if err := r.Send(context.Background(), "oversire", runtime.Order{ID: "send-1", ExpiresAt: now.Add(time.Hour)}, p); err != nil {
		t.Fatal(err)
	}
	rts.mu.Lock()
	got, ok := rts.last.Payload.(session.SendPayload)
	rts.mu.Unlock()
	if !ok || got.Text != "go on" || got.Origin != session.OriginOverseer || rts.last.Runtime != "oversire" {
		t.Fatalf("last order = %+v", rts.last)
	}
	if !r.Journal().(*memJournal).sent["send-1"] {
		t.Fatal("the hub gets the result")
	}
	if err := r.Send(context.Background(), "oversire", runtime.Order{ID: "send-2", ExpiresAt: now.Add(-time.Hour)}, p); err == nil {
		t.Fatal("an expired order sent")
	}
}

// handStarted adds a live session that the daemon did not start.
func handStarted(book *session.Book, id, runtime string) {
	book.Apply(session.Patch{ID: id, Source: session.FromHook, Runtime: ptr(runtime), Harness: ptr("claude")})
}

func refusal(t *testing.T, err error, kind app.Kind) {
	t.Helper()
	var ref *app.Refusal
	if !errors.As(err, &ref) || ref.Kind != kind {
		t.Fatalf("error = %v, want %v", err, kind)
	}
}

func TestClaimFindsThePaneThenTheSession(t *testing.T) {
	r, _, book := keyRig()
	handStarted(book, "t1:l1", agent.RuntimeOrca)
	handStarted(book, "v-1", "oversire")
	c, err := r.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-1", PaneKey: "t9:l9", Session: "v-1"})
	if err != nil || c.Session.ID != "v-1" || !c.Changed {
		t.Fatalf("claim = %+v, %v", c, err)
	}
	c, err = r.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-2", PaneKey: "t1:l1", Session: "v-1"})
	if err != nil || c.Session.ID != "t1:l1" {
		t.Fatalf("claim = %+v, %v", c, err)
	}
}

func TestClaimChecks(t *testing.T) {
	r, _, book := keyRig()
	handStarted(book, "t1:l1", agent.RuntimeOrca)
	book.Apply(session.Patch{ID: "t1:l1", HarnessSession: ptr("h1")})
	handStarted(book, "cli:h2", agent.RuntimeCLI)

	_, err := r.Claim(context.Background(), orders.ClaimRequest{Key: "bad key", PaneKey: "t1:l1"})
	refusal(t, err, app.Invalid)
	_, err = r.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-1", PaneKey: "t1:l1", Role: "other"})
	refusal(t, err, app.Invalid)
	_, err = r.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-1"})
	refusal(t, err, app.Invalid)
	_, err = r.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-1", PaneKey: "nope"})
	refusal(t, err, app.NotFound)
	_, err = r.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-1", PaneKey: "t1:l1", HarnessSession: "h9"})
	refusal(t, err, app.Conflict)
	_, err = r.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-1", Session: "cli:h2"})
	refusal(t, err, app.Conflict)
	if _, err = r.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-1", PaneKey: "t1:l1", HarnessSession: "h1"}); err != nil {
		t.Fatal(err)
	}

	bare := orders.NewRunner(&slowRuntimes{}, fakeAllow{}, &memJournal{}, func() time.Time { return now })
	if _, err = bare.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-1", PaneKey: "t1:l1"}); err == nil {
		t.Fatal("a runner with no keys claims")
	}
}

func TestKeyedStartAfterClaimReuses(t *testing.T) {
	r, rts, book := keyRig()
	handStarted(book, "t1:l1", agent.RuntimeOrca)
	if _, err := r.Claim(context.Background(), orders.ClaimRequest{Key: "work:A-1", PaneKey: "t1:l1", Role: "new"}); err != nil {
		t.Fatal(err)
	}
	res, _ := r.Run(context.Background(), onOrca(keyed("wo-1", "work:A-1")), trusted())
	if res.State != orders.ResultDone || !res.Result.Reused || res.Result.PaneKey != "t1:l1" || rts.count() != 0 {
		t.Fatalf("result = %+v, launches = %d", res.Result, rts.count())
	}
}
