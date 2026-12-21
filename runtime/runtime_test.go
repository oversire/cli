package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

type fake struct {
	read   int
	order  Order
	sent   wire.SendPayload
	budget wire.HistoryBudget
}

func (f *fake) ID() string { return "fake" }
func (f *fake) Start(_ context.Context, o Order, _ wire.LaunchRequest) (wire.SessionRef, error) {
	f.order = o
	return wire.SessionRef{ID: "s1"}, nil
}
func (f *fake) Stop(context.Context, wire.SessionRef) error { return nil }
func (f *fake) Read(_ context.Context, _ wire.SessionRef, n int) ([]string, error) {
	f.read = n
	return nil, nil
}
func (f *fake) Send(_ context.Context, p wire.SendPayload) error {
	f.sent = p
	return nil
}
func (f *fake) History(_ context.Context, _ wire.SessionRef, b wire.HistoryBudget) (wire.SessionDigest, error) {
	f.budget = b
	return wire.SessionDigest{Harness: "claude"}, nil
}

func TestRegistry(t *testing.T) {
	f := &fake{}
	r := NewRegistry(f)
	if !slices.Equal(r.IDs(), []string{"fake"}) || !r.Has("fake") || r.Has("orca") {
		t.Fatal(r.IDs())
	}
	ctx := context.Background()
	exp := time.Date(2026, 10, 1, 21, 0, 0, 0, time.UTC)
	res, err := r.Do(ctx, wire.WorkOrder{ID: "o1", ExpiresAt: exp, Runtime: "fake", Payload: wire.LaunchRequest{}})
	if err != nil || res.Session.ID != "s1" || f.order != (Order{ID: "o1", ExpiresAt: exp}) {
		t.Fatal(res, err, f.order)
	}
	answer := &wire.PermissionAnswer{ID: "p-1", Allow: true}
	if _, err := r.Do(ctx, wire.WorkOrder{Runtime: "fake", Payload: wire.SendPayload{Permission: answer}}); err != nil || f.sent.Permission != answer {
		t.Fatal(f.sent, err)
	}
	res, err = r.Do(ctx, wire.WorkOrder{Runtime: "fake", Payload: wire.ReadPayload{Lines: 5000}})
	if err != nil || f.read != MaxReadLines || res.Lines == nil {
		t.Fatal(f.read, res, err)
	}
	res, err = r.Do(ctx, wire.WorkOrder{Runtime: "fake", Payload: wire.HistoryPayload{}})
	if e, fu, c := f.budget.Values(); err != nil || res.Digest == nil || e != wire.DefaultEarlier || fu != wire.DefaultFull || c != wire.DefaultMaxChars {
		t.Fatal(f.budget, res, err)
	}
	big := wire.NewHistoryBudget(1000, -1, 1<<30)
	if _, err := r.Do(ctx, wire.WorkOrder{Runtime: "fake", Payload: wire.HistoryPayload{Budget: &big}}); err != nil {
		t.Fatal(err)
	}
	if e, fu, c := f.budget.Values(); e != MaxHistoryEarlier || fu != 0 || c != MaxHistoryChars {
		t.Fatal(e, fu, c)
	}
	if _, err := r.Do(ctx, wire.WorkOrder{Runtime: "orca", Payload: wire.StopPayload{}}); err == nil {
		t.Fatal("an unknown runtime passed")
	}
}

// watcher is a fake runtime with Oversight.
type watcher struct {
	fake
	ref wire.SessionRef
	q   *wire.RunnerQuestion
}

func (w *watcher) ID() string { return "watcher" }
func (w *watcher) Inspect(_ context.Context, s wire.SessionRef) (Inspection, error) {
	if s.ID != "s1" {
		return Inspection{}, ErrNotFound
	}
	w.ref = s
	return Inspection{Tokens: 7}, nil
}
func (w *watcher) Escalate(_ context.Context, s wire.SessionRef, q *wire.RunnerQuestion) error {
	w.ref, w.q = s, q
	return nil
}

func TestRegistryInspectAndEscalate(t *testing.T) {
	w := &watcher{}
	r := NewRegistry(&fake{}, w)
	ctx := context.Background()
	ses := wire.DaemonSession{ID: "s1", Runtime: "watcher", Workspace: "app/work"}
	in, err := r.Inspect(ctx, ses)
	if err != nil || in.Tokens != 7 || w.ref.ID != "s1" || w.ref.Workspace.ID != "app/work" || w.ref.Workspace.Account.Provider != "watcher" {
		t.Fatalf("inspect = %+v %v, ref %+v", in, err, w.ref)
	}
	q := &wire.RunnerQuestion{ID: "esc-1"}
	if err := r.Escalate(ctx, ses, q); err != nil || w.q != q {
		t.Fatalf("escalate = %v, q %v", err, w.q)
	}
	if _, err := r.Inspect(ctx, wire.DaemonSession{ID: "s9", Runtime: "watcher"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
	if _, err := r.Inspect(ctx, wire.DaemonSession{ID: "s1", Runtime: "fake"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("a runtime with no Oversight: %v", err)
	}
	if err := r.Escalate(ctx, wire.DaemonSession{ID: "s1", Runtime: "fake"}, nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("a runtime with no Oversight: %v", err)
	}
	if _, err := r.Inspect(ctx, wire.DaemonSession{ID: "s1", Runtime: "none"}); !errors.Is(err, ErrNoRuntime) {
		t.Fatalf("unknown runtime: %v", err)
	}
}

// tabRig is a runtime that is also the group maker. It keeps the order of the calls.
type tabRig struct {
	fake
	events []string
	launch wire.LaunchRequest
	ensure []string
	err    error
	note   string // the note of each start
}

func (x *tabRig) ID() string { return "tab" }
func (x *tabRig) Launch(_ context.Context, _ Order, r wire.LaunchRequest) (Started, error) {
	x.events = append(x.events, "launch")
	x.launch = r
	return Started{Session: wire.SessionRef{ID: "s1"}, Note: x.note}, x.err
}
func (x *tabRig) Ensure(_ context.Context, root, dir, branch, base string) (bool, error) {
	x.events = append(x.events, "ensure")
	x.ensure = []string{root, dir, branch, base}
	return true, x.err
}

func TestRegistryDoMakesTheGroupFirst(t *testing.T) {
	x := &tabRig{}
	r := NewRegistry(x).WithGroups(x)
	req := wire.LaunchRequest{Repo: "/r", Agent: "claude", Prompt: "go", Branch: "car-146", BaseBranch: "main",
		Tab: &wire.LaunchTab{Key: "item:CAR-146", Title: "CAR-146"}, WorkDir: "/r/.wt/car-146"}
	if _, err := r.Do(context.Background(), wire.WorkOrder{ID: "o1", Runtime: "tab", Payload: req}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.events, []string{"ensure", "launch"}) || !slices.Equal(x.ensure, []string{"/r", "/r/.wt/car-146", "car-146", "main"}) {
		t.Fatalf("events %q, ensure %q", x.events, x.ensure)
	}
	if x.launch.Tab != req.Tab || x.launch.WorkDir != req.WorkDir {
		t.Fatalf("launch %+v", x.launch)
	}
	// An error of the group maker gives no launch.
	x.events, x.err = nil, errors.New("git worktree add: boom")
	if _, err := r.Do(context.Background(), wire.WorkOrder{ID: "o2", Runtime: "tab", Payload: req}); err == nil || err.Error() != "git worktree add: boom" {
		t.Fatalf("err %v", err)
	}
	if !slices.Equal(x.events, []string{"ensure"}) {
		t.Fatalf("events %q", x.events)
	}
}

func TestRegistryDoRefusesABadTab(t *testing.T) {
	tab := &wire.LaunchTab{Key: "epic:e1", Title: "DIS · Discovery v0"}
	cases := []struct {
		name string
		r    wire.LaunchRequest
		want string
	}{
		{"tab with inPlace", wire.LaunchRequest{Tab: tab, InPlace: true}, "tab and inPlace do not go together."},
		{"workDir with no tab", wire.LaunchRequest{WorkDir: "/r/.wt/k"}, "workDir needs a tab."},
		{"tab with no key", wire.LaunchRequest{Tab: &wire.LaunchTab{Title: "DIS"}}, "tab needs a key and a title."},
		{"tab with no title", wire.LaunchRequest{Tab: &wire.LaunchTab{Key: "epic:e1"}}, "tab needs a key and a title."},
		{"relative workDir", wire.LaunchRequest{Tab: tab, WorkDir: "r/.wt/k"}, `workDir "r/.wt/k" is not an absolute clean path.`},
		{"unclean workDir", wire.LaunchRequest{Tab: tab, WorkDir: "/r/.wt/k/../k"}, `workDir "/r/.wt/k/../k" is not an absolute clean path.`},
	}
	for _, c := range cases {
		x := &tabRig{}
		r := NewRegistry(x).WithGroups(x)
		_, err := r.Do(context.Background(), wire.WorkOrder{Runtime: "tab", Payload: c.r})
		if err == nil || err.Error() != c.want || len(x.events) != 0 {
			t.Errorf("%s: err %v, want %q, calls %q", c.name, err, c.want, x.events)
		}
	}
	// No group maker: a workDir cannot be made.
	x := &tabRig{}
	if _, err := NewRegistry(x).Do(context.Background(), wire.WorkOrder{Runtime: "tab", Payload: wire.LaunchRequest{Tab: tab, WorkDir: "/r/.wt/k"}}); !errors.Is(err, ErrUnsupported) || len(x.events) != 0 {
		t.Errorf("no group maker: %v, calls %q", err, x.events)
	}
	// A tab with no workDir needs no group maker.
	if _, err := NewRegistry(x).Do(context.Background(), wire.WorkOrder{Runtime: "tab", Payload: wire.LaunchRequest{Tab: tab}}); err != nil || !slices.Equal(x.events, []string{"launch"}) {
		t.Errorf("a tab with no workDir: %v, calls %q", err, x.events)
	}
}

// kindsRig is a runtime with the part AgentKinds.
type kindsRig struct{ tabRig }

func (*kindsRig) Agents(context.Context) ([]wire.RuntimeAgent, error) { return nil, nil }
func (*kindsRig) AgentModels(context.Context, string, string) (wire.AgentModels, error) {
	return wire.AgentModels{}, nil
}

func TestRegistryDoRefusesRuntimeAgentWithoutTheCapability(t *testing.T) {
	req := wire.LaunchRequest{Repo: "/r", Agent: "opencode", RuntimeAgent: "opencode", Prompt: "go"}
	x := &tabRig{}
	if _, err := NewRegistry(x).Do(context.Background(), wire.WorkOrder{Runtime: "tab", Payload: req}); !errors.Is(err, ErrUnsupported) || len(x.events) != 0 {
		t.Fatalf("err %v, calls %q", err, x.events)
	}
	if slices.Contains(Capabilities(x), CapAgentKinds) || !slices.Contains(Capabilities(&kindsRig{}), CapAgentKinds) {
		t.Fatal("the capability follows the part")
	}
	// With the part, the start goes on. A start with no agent kind needs no part.
	y := &kindsRig{}
	if _, err := NewRegistry(y).Do(context.Background(), wire.WorkOrder{Runtime: "tab", Payload: req}); err != nil || y.launch.RuntimeAgent != "opencode" {
		t.Fatalf("err %v, launch %+v", err, y.launch)
	}
	req.RuntimeAgent = ""
	if _, err := NewRegistry(x).Do(context.Background(), wire.WorkOrder{Runtime: "tab", Payload: req}); err != nil || !slices.Equal(x.events, []string{"launch"}) {
		t.Fatalf("err %v, calls %q", err, x.events)
	}
}

func TestRegistryDoCopiesTheNote(t *testing.T) {
	y := &kindsRig{tabRig{note: "opencode opens in its own tab: OverSire cannot give opencode the effort high."}}
	res, err := NewRegistry(y).Do(context.Background(), wire.WorkOrder{ID: "o1", Runtime: "tab",
		Payload: wire.LaunchRequest{Repo: "/r", Agent: "opencode", RuntimeAgent: "opencode", Prompt: "go"}})
	if err != nil || res.Note != y.note || res.Session == nil || res.Session.ID != "s1" {
		t.Fatalf("res %+v, %v", res, err)
	}
	// A start with no note has no note on the wire.
	res, err = NewRegistry(&fake{}).Do(context.Background(), wire.WorkOrder{Runtime: "fake", Payload: wire.LaunchRequest{}})
	if err != nil || res.Note != "" {
		t.Fatalf("res %+v, %v", res, err)
	}
	data, _ := json.Marshal(res)
	if strings.Contains(string(data), "note") {
		t.Fatalf("an empty note is on the wire: %s", data)
	}
}
