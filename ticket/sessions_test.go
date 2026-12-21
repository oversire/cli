package ticket

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/oversire/cli/wire"
)

func TestGroupOf(t *testing.T) {
	for dir, want := range map[string][2]string{
		"/w/.wt/app-1":           {"/w", "app-1"},
		"/w/.wt/app-1/cli/cmd/x": {"/w", "app-1"},
		"/w/cli":                 {"", ""},
		"/":                      {"", ""},
	} {
		root, name, ok := GroupOf(filepath.FromSlash(dir))
		if want[0] != "" {
			want[0] = filepath.FromSlash(want[0])
		}
		if root != want[0] || name != want[1] || ok != (want[1] != "") {
			t.Errorf("%s: %s %s %v", dir, root, name, ok)
		}
	}
}

func TestItemOf(t *testing.T) {
	for _, c := range []struct {
		s    wire.DaemonSession
		want string
		ok   bool
	}{
		{wire.DaemonSession{Key: "work:a-1"}, "A-1", true},
		{wire.DaemonSession{Key: "plan:A-2"}, "A-2", true},
		{wire.DaemonSession{Key: "refine:a-3"}, "A-3", true},
		{wire.DaemonSession{Key: "enhance:3f2c"}, "3f2c", true},
		{wire.DaemonSession{Key: "runbook:r1.s.1"}, "", false},
		{wire.DaemonSession{Cwd: filepath.FromSlash("/r/.wt/app-1/app")}, "APP-1", true},
		{wire.DaemonSession{Repo: filepath.FromSlash("/r/.wt/app-2/cli")}, "APP-2", true},
		{wire.DaemonSession{Cwd: "/r/app"}, "", false},
	} {
		got, ok := ItemOf(c.s)
		if got != c.want || ok != c.ok {
			t.Errorf("%+v: %q %v", c.s, got, ok)
		}
	}
}

// OVERSIRE-1087: a plan: key of many items names one Plan session of many items.
func TestItemOfPlanManyGivesFirst(t *testing.T) {
	for key, want := range map[string]string{"plan:car-1+CAR-2": "CAR-1", "plan:A-1": "A-1", "plan:bad+A-2": "A-2", "plan:bad+": "", "plan:": ""} {
		got, ok := ItemOf(wire.DaemonSession{Key: key})
		if got != want || ok != (want != "") {
			t.Errorf("%s: %q %v, want %q %v", key, got, ok, want, want != "")
		}
	}
}

func TestPlanItems(t *testing.T) {
	for key, want := range map[string][]string{
		"plan:car-1+CAR-2": {"CAR-1", "CAR-2"},
		"plan:A-1":         {"A-1"},
		"plan:A-1++A-2":    {"A-1", "A-2"},
		"plan:A-1+":        {"A-1"},
		"plan:bad+A-2":     {"A-2"},
		"plan:":            nil,
		"refine:A-1+A-2":   nil,
		"":                 nil,
	} {
		if got := PlanItems(wire.DaemonSession{Key: key}); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", key, got, want)
		}
	}
}

func TestHasItem(t *testing.T) {
	for _, c := range []struct {
		s    wire.DaemonSession
		key  string
		want bool
	}{
		{wire.DaemonSession{Key: "plan:car-1+CAR-2"}, "CAR-2", true},
		{wire.DaemonSession{Key: "plan:CAR-1+CAR-2"}, "CAR-1", true},
		{wire.DaemonSession{Key: "plan:CAR-1"}, "CAR-1", true},
		{wire.DaemonSession{Key: "plan:CAR-1+CAR-2"}, "CAR-3", false},
		{wire.DaemonSession{Key: "refine:CAR-1"}, "CAR-1", true},
		{wire.DaemonSession{Key: "work:CAR-1"}, "CAR-1", true},
		{wire.DaemonSession{Key: "work:CAR-1"}, "CAR-2", false},
		{wire.DaemonSession{Cwd: filepath.FromSlash("/r/.wt/car-1/app")}, "CAR-1", true},
		{wire.DaemonSession{}, "CAR-1", false},
	} {
		if got := HasItem(c.s, c.key); got != c.want {
			t.Errorf("%+v holds %s = %v, want %v", c.s, c.key, got, c.want)
		}
	}
}

func TestLive(t *testing.T) {
	for _, c := range []struct {
		runtime string
		state   wire.SessionPhase
		want    bool
	}{
		{"orca", wire.PhaseWorking, true},
		{"orca", wire.PhaseFailed, false},
		{"oversire", wire.PhaseDone, false},
		{"orca", wire.PhaseDone, false},
		{wire.RuntimeCLI, wire.PhaseDone, true},
	} {
		if got := Live(wire.DaemonSession{Runtime: c.runtime, State: c.state}); got != c.want {
			t.Errorf("%s %s: %v", c.runtime, c.state, got)
		}
	}
}

func TestLimitedIsLive(t *testing.T) {
	for _, rt := range []string{wire.RuntimeCLI, wire.RuntimeOrca, wire.RuntimeOversire} {
		if !Live(wire.DaemonSession{Runtime: rt, State: wire.PhaseLimited}) {
			t.Errorf("%s: limited not live", rt)
		}
	}
}

func TestCaller(t *testing.T) {
	c := Caller{PaneKey: "p1", Terminal: "t1", Session: "v1", HarnessSession: "h1"}
	for _, ref := range []string{"p1", "t1", "v1", "h1"} {
		if !c.Is(ref) {
			t.Errorf("Is(%q) = false", ref)
		}
	}
	for _, ref := range []string{"", "other", "p2"} {
		if c.Is(ref) {
			t.Errorf("Is(%q) = true", ref)
		}
	}
	if (Caller{PaneKey: "p1"}).Is("") || (Caller{}).Is("x") {
		t.Error("empty ref or caller matches")
	}
	ds := wire.DaemonSession{ID: "p1", Terminal: "t1", HarnessSession: "h1"}
	if !c.Self(ds) {
		t.Error("Self(p1) = false")
	}
	for _, o := range []Caller{{PaneKey: "p2"}, {Session: "v2"}, {Terminal: "t2"}, {HarnessSession: "h2"}, {}} {
		if o.Self(ds) {
			t.Errorf("%+v.Self(p1) = true", o)
		}
	}
	if !(Caller{Session: "v9"}).Self(wire.DaemonSession{ID: "v9"}) {
		t.Error("Session does not match ID")
	}
	if !(Caller{Terminal: "t9"}).Self(wire.DaemonSession{ID: "p9", Terminal: "t9"}) {
		t.Error("Terminal does not match")
	}
	if !(Caller{HarnessSession: "h9"}).Self(wire.DaemonSession{ID: "p9", HarnessSession: "h9"}) {
		t.Error("HarnessSession does not match")
	}
	if !(Caller{HarnessSession: "h9"}).Self(wire.DaemonSession{ID: "cli:h9"}) {
		t.Error("cli:<harness> does not match")
	}
}

func TestStartKeyFor(t *testing.T) {
	for _, c := range []struct {
		role string
		keys []string
		want string
		ok   bool
	}{
		{"new", []string{"A-1"}, "work:A-1", true},
		{"work", []string{"A-1"}, "work:A-1", true},
		{"plan", []string{"A-1"}, "work:A-1", true},
		{"plan", []string{"A-1", "B-2"}, "", false},
		{"plan", nil, "", false},
	} {
		if got, ok := StartKeyFor(c.role, c.keys); got != c.want || ok != c.ok {
			t.Errorf("%s %v: %q %v", c.role, c.keys, got, ok)
		}
	}
}
