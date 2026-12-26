package verify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/fleet"
)

func TestHeavyByFullAndMedian(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	p := NewPlacer(&fakeGroup{self: "mbp"}, l, testPeer{}, nil)
	in := Input{Repo: "o/r", Argv: []string{"go", "test", "./a"}}
	if !p.Heavy(ctx, in, true) {
		t.Fatal("--full is heavy")
	}
	add := func(d int64) {
		for i := range 3 {
			r := run("x"+string(rune('a'+i))+time.Duration(d).String(), "k"+string(rune('a'+i))+time.Duration(d).String(), checks.VerifyPassed, t0.Add(time.Duration(d)*time.Millisecond+time.Duration(i)*time.Second))
			r.DurationMs = d
			_ = l.Merge(ctx, r)
		}
	}
	add(59000)
	if p.Heavy(ctx, in, false) {
		t.Fatal("59 s is not heavy")
	}
	l2, _ := testLedger(t)
	p = NewPlacer(&fakeGroup{self: "mbp"}, l2, testPeer{}, nil)
	l = l2
	add(61000)
	if !p.Heavy(ctx, in, false) {
		t.Fatal("61 s is heavy")
	}
}

// loadServer answers GET /v1/verify/load with l. A nil l gives 404.
func loadServer(t *testing.T, l *checks.VerifyLoad, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		if l == nil {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(l)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func pick(t *testing.T, in Input, members map[string]*httptest.Server) (string, bool) {
	t.Helper()
	c := pickChoice(t, in, members)
	return c.Machine, c.Machine != ""
}

func pickChoice(t *testing.T, in Input, members map[string]*httptest.Server) Choice {
	t.Helper()
	return pickOrdered(t, in, members, nil, checks.VerifyLoad{})
}

// pickOrdered is pickChoice with an order and the load of this machine (mbp).
func pickOrdered(t *testing.T, in Input, members map[string]*httptest.Server, order []string, self checks.VerifyLoad) Choice {
	t.Helper()
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp"}
	for _, n := range []string{"mini", "mba", "mbc", "mbd"} {
		if s := members[n]; s != nil {
			g.addMember(n, s.URL)
		}
	}
	p := NewPlacer(g, l, testPeer{}, func() time.Time { return t0 })
	p.Timeout = 150 * time.Millisecond
	return p.Pick(context.Background(), in, order, self, nil)
}

var goTool = []checks.VerifyToolchain{{Name: "go", Version: "1.24"}}

func TestPickPrefersWarmThenFree(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	a := loadServer(t, &checks.VerifyLoad{Slots: 4, Running: 0, TakeRemote: true, Toolchains: goTool}, 0)
	c := loadServer(t, &checks.VerifyLoad{Slots: 2, Running: 0, TakeRemote: true, Toolchains: goTool, Warm: []string{"o/r"}}, 0)
	if m, ok := pick(t, in, map[string]*httptest.Server{"mba": a, "mbc": c}); !ok || m != "mbc" {
		t.Fatalf("warm: %q %v", m, ok)
	}
	c2 := loadServer(t, &checks.VerifyLoad{Slots: 2, Running: 0, TakeRemote: true, Toolchains: goTool}, 0)
	if m, ok := pick(t, in, map[string]*httptest.Server{"mba": a, "mbc": c2}); !ok || m != "mba" {
		t.Fatalf("free: %q %v", m, ok)
	}
	d := loadServer(t, &checks.VerifyLoad{Slots: 4, Running: 0, TakeRemote: true, Toolchains: goTool}, 0)
	if m, _ := pick(t, in, map[string]*httptest.Server{"mbc": d, "mba": a}); m != "mba" {
		t.Fatalf("name: %q", m)
	}
}

func TestPickNeedsTakeRemote(t *testing.T) {
	off := loadServer(t, &checks.VerifyLoad{Slots: 4, TakeRemote: false, Toolchains: goTool}, 0)
	if m, ok := pick(t, Input{Repo: "o/r", Toolchains: goTool}, map[string]*httptest.Server{"mba": off}); ok {
		t.Fatalf("%q", m)
	}
	full := loadServer(t, &checks.VerifyLoad{Slots: 2, Running: 1, Queued: 1, TakeRemote: true, Toolchains: goTool}, 0)
	if m, ok := pick(t, Input{Repo: "o/r", Toolchains: goTool}, map[string]*httptest.Server{"mba": full}); ok {
		t.Fatalf("no free slot: %q", m)
	}
}

func TestPickNeedsSameToolchains(t *testing.T) {
	old := loadServer(t, &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: []checks.VerifyToolchain{{Name: "go", Version: "1.22"}}}, 0)
	if m, ok := pick(t, Input{Repo: "o/r", Toolchains: goTool}, map[string]*httptest.Server{"mba": old}); ok {
		t.Fatalf("%q", m)
	}
	pm := Input{Repo: "o/r", Toolchains: append([]checks.VerifyToolchain{{Name: "packageManager", Version: "pnpm"}}, goTool...)}
	ok := loadServer(t, &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: goTool}, 0)
	if m, found := pick(t, pm, map[string]*httptest.Server{"mba": ok}); !found || m != "mba" {
		t.Fatalf("%q %v", m, found)
	}
}

func TestPickDropsOldDaemon(t *testing.T) {
	gone := loadServer(t, nil, 0)
	if m, ok := pick(t, Input{Repo: "o/r"}, map[string]*httptest.Server{"mba": gone}); ok {
		t.Fatalf("%q", m)
	}
}

func TestPickTimeout(t *testing.T) {
	slow := loadServer(t, &checks.VerifyLoad{Slots: 4, TakeRemote: true}, 400*time.Millisecond)
	fast := loadServer(t, &checks.VerifyLoad{Slots: 1, TakeRemote: true}, 0)
	// With an answer of mba, mba wins: it has more free slots.
	if m, ok := pick(t, Input{Repo: "o/r"}, map[string]*httptest.Server{"mba": slow, "mbc": fast}); !ok || m != "mbc" {
		t.Fatalf("%q %v", m, ok)
	}
}

// missingLink is the input of a run in /w/app with one missing link ../x.
func missingLink() Input {
	return Input{Repo: "o/r", Root: filepath.FromSlash("/w/app"), Links: map[string]string{filepath.FromSlash("/w/x"): "missing"},
		Linked: []LinkedRepo{{Path: filepath.FromSlash("/w/x"), State: LinkMissing}}}
}

func TestPickSendsLinkedRun(t *testing.T) {
	dirty := goodLink("/w/lib")
	dirty.Clean = false
	in := Input{Repo: "o/r", Root: filepath.FromSlash("/w/app"), Toolchains: goTool, Linked: []LinkedRepo{goodLink("/w/g"), dirty}}
	if m, ok := pick(t, in, map[string]*httptest.Server{"mba": loadServer(t, okLoad(), 0)}); !ok || m != "mba" {
		t.Fatalf("%q %v", m, ok)
	}
}

func TestPickKeepsABadLink(t *testing.T) {
	srv, calls := counting(t, okLoad())
	c := pickChoice(t, missingLink(), map[string]*httptest.Server{"mba": srv})
	if c.Machine != "" || c.Why != "The link ../x does not exist." || calls.Load() != 0 {
		t.Fatalf("%+v, %d load calls", c, calls.Load())
	}
}

func TestPickSkipsStaleMembers(t *testing.T) {
	a := loadServer(t, &checks.VerifyLoad{Slots: 4, TakeRemote: true}, 0)
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp"}
	g.addMember("mba", a.URL)
	g.members[0].LastSeen = &time.Time{}
	p := NewPlacer(g, l, testPeer{}, func() time.Time { return t0 })
	if c := p.Pick(context.Background(), Input{Repo: "o/r"}, nil, checks.VerifyLoad{}, nil); c.Machine != "" {
		t.Fatal("a member that was not seen is skipped")
	}
}

func daemonIn(version string) Input {
	return Input{Repo: "o/r", Toolchains: []checks.VerifyToolchain{{Name: "daemon", Version: version}}}
}

func daemonLoad(version string) map[string]*checks.VerifyLoad {
	return map[string]*checks.VerifyLoad{"mba": {Slots: 4, TakeRemote: true, Toolchains: daemonIn(version).Toolchains}}
}

func TestPickWhyNoMachine(t *testing.T) {
	node22 := []checks.VerifyToolchain{{Name: "node", Version: "v22.19.0"}}
	node25 := []checks.VerifyToolchain{{Name: "node", Version: "v25.4.0"}}
	in := Input{Repo: "o/r", Toolchains: node22}
	ok := &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: node22}
	cases := []struct {
		name    string
		in      Input
		members map[string]*checks.VerifyLoad
		want    string
		fits    bool // mba gets the run
	}{
		{"no other member", in, nil, "", false},
		{"takeRemote off", in, map[string]*checks.VerifyLoad{"mba": {Slots: 4, Toolchains: node22}}, "mba: does not take runs", false},
		{"no free slot", in, map[string]*checks.VerifyLoad{"mba": {Slots: 2, Running: 1, Queued: 1, TakeRemote: true, Toolchains: node22}}, "mba: no free slot", false},
		{"a full disk", in, map[string]*checks.VerifyLoad{"mba": {Slots: 4, TakeRemote: true, Toolchains: node22, Refuses: "The disk of mba is almost full."}}, "mba: The disk of mba is almost full.", false},
		{"other toolchain", in, map[string]*checks.VerifyLoad{"mba": {Slots: 4, TakeRemote: true, Toolchains: node25}}, "mba: the toolchain differs: node v22.19.0", false},
		{"no answer", in, map[string]*checks.VerifyLoad{"mba": nil}, "mba: no answer to the load call", false},
		{"linked repos", missingLink(), map[string]*checks.VerifyLoad{"mba": ok}, "The link ../x does not exist.", false},
		{"two notes", in, map[string]*checks.VerifyLoad{"mba": {Slots: 4, Toolchains: node22}, "mbc": {Slots: 4, TakeRemote: true, Toolchains: node25}}, "mba: does not take runs; mbc: the toolchain differs: node v22.19.0", false},
		{"a member fits", in, map[string]*checks.VerifyLoad{"mba": ok}, "", true},
		{"a listed system", daemonIn("linux,mac"), daemonLoad("linux/amd64"), "", true},
		{"a system that is not listed", daemonIn("linux,mac"), daemonLoad("windows/amd64"), "mba: the toolchain differs: daemon linux,mac", false},
		{"other platform, no list", daemonIn("darwin/arm64"), daemonLoad("linux/amd64"), "mba: the toolchain differs: daemon darwin/arm64", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			servers := map[string]*httptest.Server{}
			for n, l := range c.members {
				servers[n] = loadServer(t, l, 0)
			}
			got := pickChoice(t, c.in, servers)
			if got.Why != c.want || c.fits != (got.Machine == "mba") {
				t.Fatalf("%+v", got)
			}
		})
	}

	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp", members: []fleet.GroupMember{{Machine: "mba", Version: defaultVersion}, {Machine: "mbc", LastSeen: &t0, Version: defaultVersion}}}
	p := NewPlacer(g, l, testPeer{}, func() time.Time { return t0 })
	if got := p.Pick(context.Background(), in, nil, checks.VerifyLoad{}, nil); got.Machine != "" || got.Why != "mba: not seen for 5 min; mbc: no address" {
		t.Fatalf("%+v", got)
	}
}

func TestPickPinnedToolchains(t *testing.T) {
	pin := []checks.VerifyToolchain{{Name: "node", Version: "22.19.0", Source: "mise"}}
	in := Input{Repo: "o/r", Toolchains: pin}
	srv := func(tc ...checks.VerifyToolchain) *httptest.Server {
		return loadServer(t, &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: tc}, 0)
	}
	has := srv(checks.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}, checks.VerifyToolchain{Name: "node", Version: "v25.4.0"})
	if m, ok := pick(t, in, map[string]*httptest.Server{"mba": has}); !ok || m != "mba" {
		t.Fatalf("installed pin: %q %v", m, ok)
	}
	pathOnly := srv(checks.VerifyToolchain{Name: "node", Version: "v22.19.0"})
	c := pickChoice(t, in, map[string]*httptest.Server{"mba": pathOnly})
	if c.Machine != "" || c.Why != "mba: the toolchain differs: node 22.19.0 (mise)" {
		t.Fatalf("PATH node: %+v", c)
	}
	goPin := Input{Repo: "o/r", Toolchains: []checks.VerifyToolchain{{Name: "go", Version: "go1.26.5 darwin arm64", Source: "go.mod"}}}
	if m, ok := pick(t, goPin, map[string]*httptest.Server{"mba": srv(checks.VerifyToolchain{Name: "go", Version: "go1.26.0 darwin arm64"})}); !ok || m != "mba" {
		t.Fatalf("any go covers a Go pin: %q %v", m, ok)
	}
	if _, ok := pick(t, goPin, map[string]*httptest.Server{"mba": srv(checks.VerifyToolchain{Name: "go", Version: "missing"})}); ok {
		t.Fatal("a missing go does not cover a Go pin")
	}
	xcode := Input{Repo: "o/r", Toolchains: []checks.VerifyToolchain{{Name: "xcodebuild", Version: "Xcode 26.0.1 Build version 17A400", Source: ".xcode-version"}}}
	if m, ok := pick(t, xcode, map[string]*httptest.Server{"mba": srv(checks.VerifyToolchain{Name: "xcodebuild", Version: "Xcode 26.0.1 Build version 17A400"})}); !ok || m != "mba" {
		t.Fatalf("Xcode: %q %v", m, ok)
	}
}

func TestPickInstallablePin(t *testing.T) {
	node := checks.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}
	goPin := checks.VerifyToolchain{Name: "go", Version: "go1.26.5 darwin arm64", Source: "go.mod"}
	srv := func(installs []string, tc ...checks.VerifyToolchain) *httptest.Server {
		return loadServer(t, &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: tc, Installs: installs}, 0)
	}
	pathNode := checks.VerifyToolchain{Name: "node", Version: "v25.4.0"}
	in := Input{Repo: "o/r", Toolchains: []checks.VerifyToolchain{node}}
	c := pickChoice(t, in, map[string]*httptest.Server{"mba": srv([]string{"mise"}, pathNode)})
	if c.Machine != "mba" || len(c.Install) != 1 || c.Install[0] != node {
		t.Fatalf("a mise machine installs the pin: %+v", c)
	}
	c = pickChoice(t, in, map[string]*httptest.Server{"mba": srv(nil, pathNode)})
	if c.Machine != "" || c.Why != "mba: the toolchain differs: node 22.19.0 (mise)" {
		t.Fatalf("no installs: %+v", c)
	}
	c = pickChoice(t, in, map[string]*httptest.Server{"mba": srv([]string{"go"}, pathNode)})
	if c.Machine != "" {
		t.Fatalf("go does not install a mise pin: %+v", c)
	}
	c = pickChoice(t, Input{Repo: "o/r", Toolchains: []checks.VerifyToolchain{goPin}}, map[string]*httptest.Server{"mba": srv([]string{"go"}, checks.VerifyToolchain{Name: "go", Version: "missing"})})
	if c.Machine != "mba" || len(c.Install) != 1 || c.Install[0] != goPin {
		t.Fatalf("a Go pin is installable: %+v", c)
	}
	// A machine that has the pin installs nothing.
	c = pickChoice(t, in, map[string]*httptest.Server{"mba": srv([]string{"mise"}, node)})
	if c.Machine != "mba" || len(c.Install) != 0 {
		t.Fatalf("installed pin: %+v", c)
	}
}

func TestPickXcodePinIsNotInstallable(t *testing.T) {
	xcode := checks.VerifyToolchain{Name: "xcodebuild", Version: "Xcode 26.0.1 Build version 17A400", Source: ".xcode-version"}
	srv := loadServer(t, &checks.VerifyLoad{Slots: 4, TakeRemote: true, Installs: []string{"mise", "go"},
		Toolchains: []checks.VerifyToolchain{{Name: "xcodebuild", Version: "Xcode 25.4 Build version 16E1"}}}, 0)
	c := pickChoice(t, Input{Repo: "o/r", Toolchains: []checks.VerifyToolchain{xcode}}, map[string]*httptest.Server{"mba": srv})
	if c.Machine != "" || c.Why != "mba: the toolchain differs: xcodebuild Xcode 26.0.1 Build version 17A400 (.xcode-version)" {
		t.Fatalf("%+v", c)
	}
}

var (
	freeSelf = checks.VerifyLoad{Slots: 2}
	fullSelf = checks.VerifyLoad{Slots: 2, Running: 1, Queued: 1}
)

// counting wraps a load server and counts its requests.
func counting(t *testing.T, l *checks.VerifyLoad) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		_ = json.NewEncoder(w).Encode(l)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func okLoad() *checks.VerifyLoad {
	return &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: goTool}
}

func TestPickFollowsTheOrder(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	mini := loadServer(t, okLoad(), 0)
	c := pickOrdered(t, in, map[string]*httptest.Server{"mini": mini}, []string{"mini", "mbp"}, freeSelf)
	if c.Machine != "mini" || c.Here {
		t.Fatalf("%+v", c)
	}
}

func TestPickSelfFirstMakesNoLoadCall(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	mini, calls := counting(t, okLoad())
	c := pickOrdered(t, in, map[string]*httptest.Server{"mini": mini}, []string{"mbp", "mini"}, freeSelf)
	if !c.Here || c.Machine != "" || c.Why != "" || calls.Load() != 0 {
		t.Fatalf("%+v calls %d", c, calls.Load())
	}
}

func TestPickSkipsAFullMachine(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	full := loadServer(t, &checks.VerifyLoad{Slots: 2, Running: 2, TakeRemote: true, Toolchains: goTool}, 0)
	c := pickOrdered(t, in, map[string]*httptest.Server{"mini": full}, []string{"mini", "mbp"}, freeSelf)
	if !c.Here || c.Why != "mini: no free slot" {
		t.Fatalf("%+v", c)
	}
}

func TestPickTakeRemoteOffGetsOnlyItsOwnRuns(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	off := loadServer(t, &checks.VerifyLoad{Slots: 4, Toolchains: goTool}, 0)
	c := pickOrdered(t, in, map[string]*httptest.Server{"mba": off}, []string{"mba", "mbp"}, freeSelf)
	if !c.Here || c.Why != "mba: does not take runs" {
		t.Fatalf("%+v", c)
	}
}

func TestPickUnlistedAfterListed(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	full := loadServer(t, &checks.VerifyLoad{Slots: 1, Running: 1, TakeRemote: true, Toolchains: goTool}, 0)
	warm := loadServer(t, &checks.VerifyLoad{Slots: 2, TakeRemote: true, Toolchains: goTool, Warm: []string{"o/r"}}, 0)
	free := loadServer(t, okLoad(), 0)
	c := pickOrdered(t, in, map[string]*httptest.Server{"mini": full, "mba": warm, "mbc": free}, []string{"mini"}, freeSelf)
	if c.Machine != "mba" || c.Here {
		t.Fatalf("%+v", c)
	}
}

func TestPickAllFullWaitsHere(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	full := loadServer(t, &checks.VerifyLoad{Slots: 1, Running: 1, TakeRemote: true, Toolchains: goTool}, 0)
	c := pickOrdered(t, in, map[string]*httptest.Server{"mini": full}, []string{"mini", "mbp"}, fullSelf)
	if c.Machine != "" || c.Here || c.Why != "mini: no free slot; mbp: no free slot" {
		t.Fatalf("%+v", c)
	}
	// A machine that is not in the order has no note.
	c = pickOrdered(t, in, map[string]*httptest.Server{"mini": full}, []string{"mini"}, fullSelf)
	if c.Machine != "" || c.Here || c.Why != "mini: no free slot" {
		t.Fatalf("%+v", c)
	}
}

func TestPickIgnoresNamesNotInTheGroup(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	mini := loadServer(t, okLoad(), 0)
	c := pickOrdered(t, in, map[string]*httptest.Server{"mini": mini}, []string{"gone", "mini"}, freeSelf)
	if c.Machine != "mini" || strings.Contains(c.Why, "gone") {
		t.Fatalf("%+v", c)
	}
	full := loadServer(t, &checks.VerifyLoad{Slots: 1, Running: 1, TakeRemote: true, Toolchains: goTool}, 0)
	c = pickOrdered(t, in, map[string]*httptest.Server{"mini": full}, []string{"gone", "mini", "mbp"}, freeSelf)
	if !c.Here || c.Why != "mini: no free slot" {
		t.Fatalf("%+v", c)
	}
}

func TestPickEmptyOrderKeepsTheOldRule(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	full := loadServer(t, &checks.VerifyLoad{Slots: 1, Running: 1, TakeRemote: true, Toolchains: goTool}, 0)
	c := pickOrdered(t, in, map[string]*httptest.Server{"mba": full}, nil, freeSelf)
	if c.Here || c.Machine != "" || c.Why != "mba: no free slot" {
		t.Fatalf("%+v", c)
	}
	mba := loadServer(t, okLoad(), 0)
	c = pickOrdered(t, in, map[string]*httptest.Server{"mba": mba}, []string{}, freeSelf)
	if c.Here || c.Machine != "mba" {
		t.Fatalf("%+v", c)
	}
}

func TestPickAsksOnlyTheMachinesBeforeThisOne(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	mini, miniCalls := counting(t, okLoad())
	mba, mbaCalls := counting(t, okLoad())
	c := pickOrdered(t, in, map[string]*httptest.Server{"mini": mini, "mba": mba}, []string{"mba", "mbp", "mini"}, freeSelf)
	if c.Machine != "mba" || miniCalls.Load() != 0 || mbaCalls.Load() != 1 {
		t.Fatalf("%+v mini %d mba %d", c, miniCalls.Load(), mbaCalls.Load())
	}
	// A full machine asks all.
	mini, miniCalls = counting(t, okLoad())
	full := loadServer(t, &checks.VerifyLoad{Slots: 1, Running: 1, TakeRemote: true, Toolchains: goTool}, 0)
	c = pickOrdered(t, in, map[string]*httptest.Server{"mini": mini, "mba": full}, []string{"mba", "mbp", "mini"}, fullSelf)
	if c.Machine != "mini" || miniCalls.Load() != 1 {
		t.Fatalf("%+v mini %d", c, miniCalls.Load())
	}
}

func TestShouldPlace(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	p := NewPlacer(&fakeGroup{self: "mbp"}, l, testPeer{}, nil)
	in := Input{Repo: "o/r", Argv: []string{"go", "test", "./..."}}
	for _, c := range []struct {
		place checks.VerifyPlace
		full  bool
		want  bool
	}{
		{checks.VerifyPlaceNone, true, false},
		{checks.VerifyPlaceNone, false, false},
		{checks.VerifyPlaceAll, false, true},
		{checks.VerifyPlaceHeavy, true, true},
		{checks.VerifyPlaceHeavy, false, false},
		{"", true, true},
		{"", false, false},
	} {
		if got := p.ShouldPlace(ctx, c.place, in, c.full); got != c.want {
			t.Errorf("place %q full %v: %v", c.place, c.full, got)
		}
	}
}

// versionPick picks with mbp (0.3.53), mini at miniVer, and the other members at 0.3.53.
func versionPick(t *testing.T, miniVer string, order []string, servers map[string]*httptest.Server) Choice {
	t.Helper()
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp"}
	for _, n := range []string{"mini", "mba"} {
		if s := servers[n]; s != nil {
			g.addMember(n, s.URL)
		}
	}
	g.setVersion("mini", miniVer)
	p := NewPlacer(g, l, testPeer{}, func() time.Time { return t0 })
	return p.Pick(context.Background(), Input{Repo: "o/r", Toolchains: goTool}, order, checks.VerifyLoad{}, nil)
}

func TestPickSkipsADifferentVersion(t *testing.T) {
	var calls atomic.Int32
	load := &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: goTool}
	mini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(load)
	}))
	t.Cleanup(mini.Close)
	servers := map[string]*httptest.Server{"mini": mini, "mba": loadServer(t, load, 0)}
	got := versionPick(t, "0.3.52", []string{"mini", "mba"}, servers)
	if got.Machine != "mba" {
		t.Fatalf("%+v", got)
	}
	if calls.Load() != 0 {
		t.Fatalf("load calls to mini: %d", calls.Load())
	}
}

func TestPickVersionMatchesAgain(t *testing.T) {
	load := &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: goTool}
	servers := map[string]*httptest.Server{"mini": loadServer(t, load, 0), "mba": loadServer(t, load, 0)}
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp"}
	g.addMember("mini", servers["mini"].URL)
	g.addMember("mba", servers["mba"].URL)
	g.setVersion("mini", "0.3.52")
	p := NewPlacer(g, l, testPeer{}, func() time.Time { return t0 })
	in := Input{Repo: "o/r", Toolchains: goTool}
	order := []string{"mini", "mba"}
	if c := p.Pick(context.Background(), in, order, checks.VerifyLoad{}, nil); c.Machine != "mba" {
		t.Fatalf("old version: %+v", c)
	}
	g.setVersion("mini", "0.3.53")
	if c := p.Pick(context.Background(), in, order, checks.VerifyLoad{}, nil); c.Machine != "mini" {
		t.Fatalf("same version: %+v", c)
	}
}

func TestPickVersionWording(t *testing.T) {
	load := &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: goTool}
	cases := []struct{ name, ver, want string }{
		{"newer", "0.3.54", "mini: runs a newer oversire (0.3.54, this machine 0.3.53)"},
		{"none", "", "mini: runs an oversire before 0.2.2"},
		{"dev", "dev", "mini: runs oversire dev, this machine 0.3.53"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := versionPick(t, c.ver, nil, map[string]*httptest.Server{"mini": loadServer(t, load, 0)})
			if got.Machine != "" || got.Why != c.want {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestPickVersionKeepsTheRunHere(t *testing.T) {
	load := &checks.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: goTool}
	got := versionPick(t, "0.3.52", []string{"mini"}, map[string]*httptest.Server{"mini": loadServer(t, load, 0)})
	if got.Machine != "" || got.Here || got.Why != "mini: is updating (runs 0.3.52, needs 0.3.53)" {
		t.Fatalf("%+v", got)
	}
}

func TestPickWaitsAfterAHandBack(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	mini, calls := counting(t, okLoad())
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp"}
	g.addMember("mini", mini.URL)
	now, advance := fixedClock(t0)
	p := NewPlacer(g, l, testPeer{}, now)
	pick := func(repo string) Choice {
		in := in
		in.Repo = repo
		return p.Pick(context.Background(), in, nil, checks.VerifyLoad{}, nil)
	}
	if c := pick("o/r"); c.Machine != "mini" {
		t.Fatalf("%+v", c)
	}
	p.NoteHandBack("mini", "o/r", checks.EnvFaultDeps)
	advance(3 * time.Minute)
	before := calls.Load()
	if c := pick("o/r"); c.Machine != "" || c.Why != "mini: gave back a run of o/r 3 min ago (deps)" || calls.Load() != before {
		t.Fatalf("%+v, load calls %d", c, calls.Load()-before)
	}
	if c := pick("o/other"); c.Machine != "mini" {
		t.Fatalf("another repo: %+v", c)
	}
	advance(8 * time.Minute)
	seen := t0.Add(11 * time.Minute)
	g.mu.Lock()
	g.members[0].LastSeen = &seen
	g.mu.Unlock()
	if c := pick("o/r"); c.Machine != "mini" {
		t.Fatalf("after 10 min: %+v", c)
	}
}
