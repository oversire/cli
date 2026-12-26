package arbor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/arbor/hub"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

func TestAtLeast(t *testing.T) {
	for _, tc := range []struct {
		version, min string
		want         bool
	}{
		{"0.3.0", "0.3.0", true},
		{"0.10.1", "0.3.0", true},
		{"0.2.9", "0.3.0", false},
		{"dev", "0.3.0", true},
		{"v0.3.0", "0.3.0", true},
	} {
		if got := atLeast(tc.version, tc.min); got != tc.want {
			t.Errorf("atLeast(%q, %q) = %v, want %v", tc.version, tc.min, got, tc.want)
		}
	}
}

func TestCovered(t *testing.T) {
	if !covered("/a", []string{"/a"}) || !covered("/a/b", []string{"/a"}) {
		t.Fatal("/a must cover /a and /a/b")
	}
	if covered("/ab", []string{"/a"}) {
		t.Fatal("/a must not cover /ab")
	}
	if covered("/a", []string{"/a/b"}) {
		t.Fatal("/a/b must not cover /a")
	}
}

type fakeClient struct {
	mu              sync.Mutex
	info            hub.Info
	findErr         error
	healthErr       error
	workspaces      []hub.Workspace
	findCalls       int
	healthCalls     int
	workspacesCalls int
	addCalls        []string
	addFn           func(string) (hub.Added, error)
}

func (f *fakeClient) setInfo(i hub.Info) {
	f.mu.Lock()
	f.info, f.findErr = i, nil
	f.mu.Unlock()
}

func (f *fakeClient) setFindErr(err error) {
	f.mu.Lock()
	f.findErr = err
	f.mu.Unlock()
}

func (f *fakeClient) Find(context.Context) (hub.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.findCalls++
	if f.findErr != nil {
		return hub.Info{}, f.findErr
	}
	return f.info, nil
}

func (f *fakeClient) Health(context.Context, hub.Info) (hub.Health, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.healthCalls++
	if f.healthErr != nil {
		return hub.Health{}, f.healthErr
	}
	return hub.Health{Kind: "hub"}, nil
}

func (f *fakeClient) Workspaces(context.Context, hub.Info) ([]hub.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.workspacesCalls++
	return append([]hub.Workspace{}, f.workspaces...), nil
}

func (f *fakeClient) AddWorkspace(_ context.Context, _ hub.Info, path string) (hub.Added, error) {
	f.mu.Lock()
	f.addCalls = append(f.addCalls, path)
	fn := f.addFn
	f.mu.Unlock()
	if fn != nil {
		return fn(path)
	}
	return hub.Added{Root: path, Added: true, TakenIn: []string{}}, nil
}

func (f *fakeClient) addCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.addCalls)
}

func (f *fakeClient) finds() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.findCalls
}

type fakeRows struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (f *fakeRows) AddFor(_ context.Context, _ session.DaemonSession, d event.Draft) {
	f.mu.Lock()
	f.rows = append(f.rows, d)
	f.mu.Unlock()
}

func (f *fakeRows) of(kind string) []event.Draft {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []event.Draft
	for _, d := range f.rows {
		if d.Kind == kind {
			out = append(out, d)
		}
	}
	return out
}

func (f *fakeRows) all() []event.Draft {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]event.Draft{}, f.rows...)
}

type testClock struct {
	mu sync.Mutex
	at time.Time
}

func newClock() *testClock {
	return &testClock{at: time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)}
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

func otherHub() hub.Info {
	return hub.Info{PID: 7712, Owner: "arbor", Version: "0.3.0",
		URLs: []string{"http://127.0.0.1:7691", "http://mbp.tail1234.ts.net:7691"}}
}

func newTestKeeper(t *testing.T, cfg *config.Config, fc *fakeClient, rows *fakeRows, clk *testClock, edit func(*Options)) *Keeper {
	t.Helper()
	paths := config.Paths{Dir: t.TempDir()}
	if cfg != nil {
		if err := paths.SaveConfig(*cfg); err != nil {
			t.Fatal(err)
		}
	}
	o := Options{
		Paths:     paths,
		NewClient: func(string) (Client, error) { return fc, nil },
		Exe:       "/bin/oversire",
		Rows:      rows,
		Machine:   "mbp",
		Now:       clk.now,
		Log:       slog.New(slog.DiscardHandler),
	}
	if edit != nil {
		edit(&o)
	}
	if o.Run == nil {
		o.Run = func(ctx context.Context, opts hub.Options) error {
			fc.setInfo(hub.Info{PID: os.Getpid(), Owner: opts.Owner, Version: "0.3.0",
				URLs: []string{"http://127.0.0.1:7691", "http://mbp.tail1234.ts.net:7691"}})
			<-ctx.Done()
			return nil
		}
	}
	k := NewKeeper(o)
	t.Cleanup(k.stopOwn)
	return k
}

func parsePayload(t *testing.T, d event.Draft) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(d.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestKeeperRunsOwnHub(t *testing.T) {
	fc := &fakeClient{findErr: hub.ErrNoHub}
	rows := &fakeRows{}
	clk := newClock()
	var got hub.Options
	var calls int
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Run = func(ctx context.Context, opts hub.Options) error {
			calls++
			got = opts
			fc.setInfo(hub.Info{PID: os.Getpid(), Owner: opts.Owner, Version: "0.3.0",
				URLs: []string{"http://127.0.0.1:7691", "http://mbp.tail1234.ts.net:7691"}})
			<-ctx.Done()
			return nil
		}
	})
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("Run called %d times, want 1", calls)
	}
	if got.Owner != hubOwner || !slices.Equal(got.Worker, []string{"/bin/oversire", "arbor", "worker"}) || got.Home != "" {
		t.Fatalf("Options = %+v", got)
	}
	s := k.State()
	if s.State != ArborRunning || s.Owner != hubOwner || s.Pid != os.Getpid() || s.Loopback == "" || s.Tailnet == "" {
		t.Fatalf("state = %+v", s)
	}
	started := rows.of(KindArborStarted)
	if len(started) != 1 || started[0].Actor != "arbor-keeper" || started[0].ActorType != event.ActorSystem {
		t.Fatalf("rows = %+v", started)
	}
	p := parsePayload(t, started[0])
	if p["trigger"] != "boot" || p["version"] != "0.3.0" {
		t.Fatalf("payload = %v", p)
	}
}

func TestKeeperUsesOtherHub(t *testing.T) {
	fc := &fakeClient{info: otherHub()}
	rows := &fakeRows{}
	clk := newClock()
	runCalls := 0
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Run = func(context.Context, hub.Options) error {
			runCalls++
			return nil
		}
	})
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	s := k.State()
	if s.State != ArborRunning || s.Owner != "arbor" || s.Version != "0.3.0" ||
		s.Loopback != "http://127.0.0.1:7691" || s.Tailnet != "http://mbp.tail1234.ts.net:7691" {
		t.Fatalf("state = %+v", s)
	}
	if runCalls != 0 || len(rows.all()) != 0 {
		t.Fatalf("Run calls %d, rows %+v", runCalls, rows.all())
	}
}

func TestKeeperLostRace(t *testing.T) {
	fc := &fakeClient{findErr: hub.ErrNoHub}
	rows := &fakeRows{}
	clk := newClock()
	runCalls := 0
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Run = func(context.Context, hub.Options) error {
			runCalls++
			return hub.ErrHubRunning
		}
	})
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if runCalls != 1 || len(rows.all()) != 0 || k.State().State == ArborFailed {
		t.Fatalf("run %d, rows %+v, state %+v", runCalls, rows.all(), k.State())
	}
	fc.setInfo(otherHub())
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if s := k.State(); s.State != ArborRunning || s.Owner != "arbor" {
		t.Fatalf("state = %+v", s)
	}
}

func TestKeeperTakeover(t *testing.T) {
	fc := &fakeClient{info: otherHub()}
	rows := &fakeRows{}
	clk := newClock()
	k := newTestKeeper(t, nil, fc, rows, clk, nil)
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	fc.setFindErr(hub.ErrNoHub)
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if s := k.State(); s.State != ArborRunning || s.Owner != hubOwner {
		t.Fatalf("state = %+v", s)
	}
	started := rows.of(KindArborStarted)
	if len(started) != 1 || parsePayload(t, started[0])["trigger"] != "takeover" {
		t.Fatalf("rows = %+v", started)
	}
}

func TestKeeperStopsOwnHubOnly(t *testing.T) {
	t.Run("ctx ends", func(t *testing.T) {
		fc := &fakeClient{findErr: hub.ErrNoHub}
		rows := &fakeRows{}
		clk := newClock()
		stopped := make(chan struct{})
		k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
			o.Run = func(ctx context.Context, opts hub.Options) error {
				fc.setInfo(hub.Info{PID: os.Getpid(), Owner: opts.Owner, Version: "0.3.0", URLs: []string{"http://127.0.0.1:7691"}})
				<-ctx.Done()
				close(stopped)
				return nil
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- k.Run(ctx) }()
		waitState(t, k, func(s ArborState) bool { return s.State == ArborRunning })
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Run does not end")
		}
		select {
		case <-stopped:
		default:
			t.Fatal("the own hub did not stop")
		}
	})

	t.Run("disabled stops own hub", func(t *testing.T) {
		fc := &fakeClient{findErr: hub.ErrNoHub}
		rows := &fakeRows{}
		clk := newClock()
		stopped := make(chan struct{})
		k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
			o.Run = func(ctx context.Context, opts hub.Options) error {
				fc.setInfo(hub.Info{PID: os.Getpid(), Owner: opts.Owner, Version: "0.3.0", URLs: []string{"http://127.0.0.1:7691"}})
				<-ctx.Done()
				close(stopped)
				return nil
			}
		})
		if err := k.pass(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		off := false
		if err := k.o.Paths.SaveConfig(config.Config{Arbor: &config.ArborConfig{Enabled: &off}}); err != nil {
			t.Fatal(err)
		}
		if err := k.pass(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		select {
		case <-stopped:
		default:
			t.Fatal("the own hub did not stop")
		}
		if s := k.State(); s.State != ArborOff {
			t.Fatalf("state = %+v", s)
		}
	})

	t.Run("disabled leaves other hub", func(t *testing.T) {
		fc := &fakeClient{info: otherHub()}
		rows := &fakeRows{}
		clk := newClock()
		k := newTestKeeper(t, nil, fc, rows, clk, nil)
		if err := k.pass(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		before := fc.finds()
		addsBefore := fc.addCount()
		off := false
		if err := k.o.Paths.SaveConfig(config.Config{Arbor: &config.ArborConfig{Enabled: &off}}); err != nil {
			t.Fatal(err)
		}
		if err := k.pass(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if fc.finds() != before || fc.addCount() != addsBefore {
			t.Fatal("the off pass called the other hub")
		}
		if s := k.State(); s.State != ArborOff {
			t.Fatalf("state = %+v", s)
		}
	})
}

func TestKeeperOldVersion(t *testing.T) {
	info := otherHub()
	info.Version = "0.2.1"
	fc := &fakeClient{info: info}
	rows := &fakeRows{}
	clk := newClock()
	runCalls := 0
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Run = func(context.Context, hub.Options) error { runCalls++; return nil }
	})
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	s := k.State()
	if s.State != ArborOld || s.Version != "0.2.1" || s.MinVersion != minVersion || runCalls != 0 || len(rows.all()) != 0 {
		t.Fatalf("state = %+v, run %d, rows %d", s, runCalls, len(rows.all()))
	}
}

func TestKeeperNoAnswer(t *testing.T) {
	fc := &fakeClient{info: otherHub(), healthErr: hub.ErrNoAnswer}
	rows := &fakeRows{}
	clk := newClock()
	runCalls := 0
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Run = func(context.Context, hub.Options) error { runCalls++; return nil }
	})
	err := k.pass(context.Background(), "")
	if err == nil {
		t.Fatal("the pass must fail")
	}
	want := "The Arbor hub (pid 7712) does not answer."
	if s := k.State(); s.State != ArborFailed || s.Error != want {
		t.Fatalf("state = %+v", s)
	}
	if runCalls != 0 || len(rows.all()) != 0 {
		t.Fatalf("run %d, rows %+v", runCalls, rows.all())
	}
}

func TestKeeperUnsupported(t *testing.T) {
	fc := &fakeClient{}
	rows := &fakeRows{}
	clk := newClock()
	runCalls := 0
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.NewClient = func(string) (Client, error) { return nil, hub.ErrUnsupported }
		o.Run = func(context.Context, hub.Options) error { runCalls++; return nil }
	})
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if s := k.State(); s.State != ArborUnsupported || runCalls != 0 || len(rows.all()) != 0 {
		t.Fatalf("state = %+v, run %d, rows %d", s, runCalls, len(rows.all()))
	}
}

func TestKeeperBackoff(t *testing.T) {
	clk := newClock()
	fc := &fakeClient{findErr: hub.ErrNoHub}
	rows := &fakeRows{}
	runCalls := 0
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Run = func(context.Context, hub.Options) error {
			runCalls++
			return errors.New("boom")
		}
	})
	ctx := context.Background()
	if err := k.pass(ctx, ""); err == nil {
		t.Fatal("want an error")
	}
	if s := k.State(); s.State != ArborFailed || s.Error != "boom" {
		t.Fatalf("state = %+v", s)
	}
	if runCalls != 1 {
		t.Fatalf("run calls = %d, want 1", runCalls)
	}
	for _, tc := range []struct {
		wait time.Duration
		call int
		next time.Duration
	}{
		{time.Minute, 2, 5 * time.Minute},
		{5 * time.Minute, 3, 15 * time.Minute},
		{15 * time.Minute, 4, 15 * time.Minute},
	} {
		clk.add(tc.wait - time.Second)
		_ = k.pass(ctx, "")
		if runCalls != tc.call-1 {
			t.Fatalf("after %v before next: run calls %d, want %d", tc.wait-time.Second, runCalls, tc.call-1)
		}
		clk.add(time.Second)
		_ = k.pass(ctx, "")
		if runCalls != tc.call {
			t.Fatalf("after %v: run calls %d, want %d", tc.wait, runCalls, tc.call)
		}
		next := k.nextTry.Sub(clk.now())
		if next != tc.next {
			t.Fatalf("next try in %v, want %v", next, tc.next)
		}
	}
}

func TestKeeperPanic(t *testing.T) {
	clk := newClock()
	fc := &fakeClient{findErr: hub.ErrNoHub}
	rows := &fakeRows{}
	var calls int
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Run = func(ctx context.Context, opts hub.Options) error {
			calls++
			if calls == 1 {
				panic("boom")
			}
			fc.setInfo(hub.Info{PID: os.Getpid(), Owner: opts.Owner, Version: "0.3.0", URLs: []string{"http://127.0.0.1:7691"}})
			<-ctx.Done()
			return nil
		}
	})
	if err := k.pass(context.Background(), ""); err == nil {
		t.Fatal("want an error")
	}
	s := k.State()
	if s.State != ArborFailed || !strings.Contains(s.Error, "boom") {
		t.Fatalf("state = %+v", s)
	}
	clk.add(time.Minute)
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if k.State().State != ArborRunning {
		t.Fatalf("state = %+v", k.State())
	}
}

func TestKeeperAddsFolders(t *testing.T) {
	fc := &fakeClient{info: otherHub()}
	tmp := t.TempDir()
	w := filepath.Join(tmp, "w")
	inner := filepath.Join(w, ".wt", "x")
	out := filepath.Join(tmp, "o")
	for _, p := range []string{w, inner, out} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fc.workspaces = []hub.Workspace{{Root: w}}
	rows := &fakeRows{}
	clk := newClock()
	folders := []string{w, inner, out}
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Folders = func(context.Context) []string { return folders }
	})
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	adds := append([]string{}, fc.addCalls...)
	fc.mu.Unlock()
	if !slices.Equal(adds, []string{out}) {
		t.Fatalf("AddWorkspace calls = %v, want [%s]", adds, out)
	}
	added := rows.of(KindArborWorkspaceAdded)
	if len(added) != 1 {
		t.Fatalf("rows = %+v", added)
	}
	p := parsePayload(t, added[0])
	if p["root"] != out || p["took"] != float64(0) {
		t.Fatalf("payload = %v", p)
	}
	if strings.Contains(added[0].Summary, out) {
		t.Fatalf("summary holds the path: %q", added[0].Summary)
	}
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if fc.addCount() != 1 || len(rows.of(KindArborWorkspaceAdded)) != 1 {
		t.Fatalf("second pass added again: calls %d rows %d", fc.addCount(), len(rows.of(KindArborWorkspaceAdded)))
	}
}

func TestKeeperAddNoRowWhenAlreadyCovered(t *testing.T) {
	fc := &fakeClient{info: otherHub()}
	w := t.TempDir()
	out := t.TempDir()
	fc.workspaces = []hub.Workspace{{Root: w}}
	fc.addFn = func(path string) (hub.Added, error) {
		return hub.Added{Root: path, Added: false, Inside: w, TakenIn: []string{}}, nil
	}
	rows := &fakeRows{}
	clk := newClock()
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Folders = func(context.Context) []string { return []string{out} }
	})
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if len(rows.of(KindArborWorkspaceAdded)) != 0 {
		t.Fatalf("rows = %+v", rows.all())
	}
}

func TestKeeperRereadsAfterHubRestart(t *testing.T) {
	fc := &fakeClient{info: otherHub(), workspaces: []hub.Workspace{{Root: "/r1"}}}
	rows := &fakeRows{}
	clk := newClock()
	k := newTestKeeper(t, nil, fc, rows, clk, nil)
	ctx := context.Background()
	if err := k.pass(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := k.pass(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if fc.workspacesCalls != 1 {
		t.Fatalf("Workspaces calls = %d, want 1", fc.workspacesCalls)
	}
	info := otherHub()
	info.PID = 7713
	fc.mu.Lock()
	fc.info = info
	fc.workspaces = []hub.Workspace{{Root: "/r2"}}
	fc.mu.Unlock()
	if err := k.pass(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if fc.workspacesCalls != 2 {
		t.Fatalf("Workspaces calls = %d, want 2", fc.workspacesCalls)
	}
	if s := k.State(); !slices.Equal(s.Workspaces, []string{"/r2"}) {
		t.Fatalf("state = %+v", s)
	}
}

func TestKeeperOwnHome(t *testing.T) {
	home := t.TempDir()
	clk := newClock()
	fc := &fakeClient{findErr: hub.ErrNoHub}
	rows := &fakeRows{}
	gotClientHome := ""
	var gotRun hub.Options
	k := newTestKeeper(t, &config.Config{Arbor: &config.ArborConfig{Home: home}}, fc, rows, clk, func(o *Options) {
		o.NewClient = func(h string) (Client, error) { gotClientHome = h; return fc, nil }
		o.Run = func(ctx context.Context, opts hub.Options) error {
			gotRun = opts
			fc.setInfo(hub.Info{PID: os.Getpid(), Owner: opts.Owner, Version: "0.3.0", URLs: []string{"http://127.0.0.1:7691"}})
			<-ctx.Done()
			return nil
		}
	})
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if gotClientHome != home || gotRun.Home != home || k.State().Home != home {
		t.Fatalf("client home %q, run home %q, state home %q", gotClientHome, gotRun.Home, k.State().Home)
	}
}

func TestKeeperTestDaemonOff(t *testing.T) {
	fc := &fakeClient{findErr: hub.ErrNoHub}
	rows := &fakeRows{}
	clk := newClock()
	clientCalls := 0
	runCalls := 0
	home := t.TempDir()
	k := newTestKeeper(t, nil, fc, rows, clk, func(o *Options) {
		o.Override = true
		o.NewClient = func(h string) (Client, error) { clientCalls++; return fc, nil }
		o.Run = func(ctx context.Context, opts hub.Options) error {
			runCalls++
			fc.setInfo(hub.Info{PID: os.Getpid(), Owner: opts.Owner, Version: "0.3.0", URLs: []string{"http://127.0.0.1:7691"}})
			<-ctx.Done()
			return nil
		}
	})
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if s := k.State(); s.State != ArborOff {
		t.Fatalf("state = %+v", s)
	}
	if clientCalls != 0 || runCalls != 0 {
		t.Fatalf("client calls %d, Run calls %d", clientCalls, runCalls)
	}
	if err := k.o.Paths.SaveConfig(config.Config{Arbor: &config.ArborConfig{Home: home}}); err != nil {
		t.Fatal(err)
	}
	if err := k.pass(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if s := k.State(); s.State != ArborRunning || clientCalls != 1 || runCalls != 1 {
		t.Fatalf("state = %+v, client calls %d, Run calls %d", s, clientCalls, runCalls)
	}
}

func TestKeeperLiveConfig(t *testing.T) {
	fc := &fakeClient{info: otherHub()}
	rows := &fakeRows{}
	clk := newClock()
	on := true
	k := newTestKeeper(t, &config.Config{Arbor: &config.ArborConfig{Enabled: &on}}, fc, rows, clk, nil)
	ctx := context.Background()
	if err := k.pass(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if k.State().State != ArborRunning {
		t.Fatalf("state = %+v", k.State())
	}
	off := false
	if err := k.o.Paths.SaveConfig(config.Config{Arbor: &config.ArborConfig{Enabled: &off}}); err != nil {
		t.Fatal(err)
	}
	if err := k.pass(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if s := k.State(); s.State != ArborOff || s.Enabled {
		t.Fatalf("state = %+v", s)
	}
	if err := k.o.Paths.SaveConfig(config.Config{Arbor: &config.ArborConfig{Enabled: &on}}); err != nil {
		t.Fatal(err)
	}
	if err := k.pass(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if s := k.State(); s.State != ArborRunning || !s.Enabled {
		t.Fatalf("state = %+v", s)
	}
}

func waitState(t *testing.T, k *Keeper, ok func(ArborState) bool) ArborState {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		s := k.State()
		if ok(s) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for state; last %+v", s)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
