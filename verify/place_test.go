package verify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func TestHeavyByFullAndMedian(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	p := NewPlacer(&fakeGroup{self: "mbp"}, l, http.DefaultClient, nil)
	in := Input{Repo: "o/r", Argv: []string{"go", "test", "./..."}}
	if !p.Heavy(ctx, in, true) {
		t.Fatal("--full is heavy")
	}
	add := func(d int64) {
		for i := range 3 {
			r := run("x"+string(rune('a'+i))+time.Duration(d).String(), "k"+string(rune('a'+i))+time.Duration(d).String(), wire.VerifyPassed, t0.Add(time.Duration(d)*time.Millisecond+time.Duration(i)*time.Second))
			r.DurationMs = d
			l.Merge(ctx, r)
		}
	}
	add(59000)
	if p.Heavy(ctx, in, false) {
		t.Fatal("59 s is not heavy")
	}
	l2, _ := testLedger(t)
	p = NewPlacer(&fakeGroup{self: "mbp"}, l2, http.DefaultClient, nil)
	l = l2
	add(61000)
	if !p.Heavy(ctx, in, false) {
		t.Fatal("61 s is heavy")
	}
}

// loadServer answers GET /v1/verify/load with l. A nil l gives 404.
func loadServer(t *testing.T, l *wire.VerifyLoad, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		if l == nil {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(l)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func pick(t *testing.T, in Input, members map[string]*httptest.Server) (string, bool) {
	t.Helper()
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp"}
	for _, n := range []string{"mba", "mbc", "mbd"} {
		if s := members[n]; s != nil {
			g.addMember(n, s.URL)
		}
	}
	p := NewPlacer(g, l, http.DefaultClient, func() time.Time { return t0 })
	p.Timeout = 150 * time.Millisecond
	return p.Pick(context.Background(), in)
}

var goTool = []wire.VerifyToolchain{{Name: "go", Version: "1.24"}}

func TestPickPrefersWarmThenFree(t *testing.T) {
	in := Input{Repo: "o/r", Toolchains: goTool}
	a := loadServer(t, &wire.VerifyLoad{Slots: 4, Running: 0, TakeRemote: true, Toolchains: goTool}, 0)
	c := loadServer(t, &wire.VerifyLoad{Slots: 2, Running: 0, TakeRemote: true, Toolchains: goTool, Warm: []string{"o/r"}}, 0)
	if m, ok := pick(t, in, map[string]*httptest.Server{"mba": a, "mbc": c}); !ok || m != "mbc" {
		t.Fatalf("warm: %q %v", m, ok)
	}
	c2 := loadServer(t, &wire.VerifyLoad{Slots: 2, Running: 0, TakeRemote: true, Toolchains: goTool}, 0)
	if m, ok := pick(t, in, map[string]*httptest.Server{"mba": a, "mbc": c2}); !ok || m != "mba" {
		t.Fatalf("free: %q %v", m, ok)
	}
	d := loadServer(t, &wire.VerifyLoad{Slots: 4, Running: 0, TakeRemote: true, Toolchains: goTool}, 0)
	if m, _ := pick(t, in, map[string]*httptest.Server{"mbc": d, "mba": a}); m != "mba" {
		t.Fatalf("name: %q", m)
	}
}

func TestPickNeedsTakeRemote(t *testing.T) {
	off := loadServer(t, &wire.VerifyLoad{Slots: 4, TakeRemote: false, Toolchains: goTool}, 0)
	if m, ok := pick(t, Input{Repo: "o/r", Toolchains: goTool}, map[string]*httptest.Server{"mba": off}); ok {
		t.Fatalf("%q", m)
	}
	full := loadServer(t, &wire.VerifyLoad{Slots: 2, Running: 1, Queued: 1, TakeRemote: true, Toolchains: goTool}, 0)
	if m, ok := pick(t, Input{Repo: "o/r", Toolchains: goTool}, map[string]*httptest.Server{"mba": full}); ok {
		t.Fatalf("no free slot: %q", m)
	}
}

func TestPickNeedsSameToolchains(t *testing.T) {
	old := loadServer(t, &wire.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: []wire.VerifyToolchain{{Name: "go", Version: "1.22"}}}, 0)
	if m, ok := pick(t, Input{Repo: "o/r", Toolchains: goTool}, map[string]*httptest.Server{"mba": old}); ok {
		t.Fatalf("%q", m)
	}
	pm := Input{Repo: "o/r", Toolchains: append([]wire.VerifyToolchain{{Name: "packageManager", Version: "pnpm"}}, goTool...)}
	ok := loadServer(t, &wire.VerifyLoad{Slots: 4, TakeRemote: true, Toolchains: goTool}, 0)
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
	slow := loadServer(t, &wire.VerifyLoad{Slots: 4, TakeRemote: true}, 400*time.Millisecond)
	fast := loadServer(t, &wire.VerifyLoad{Slots: 1, TakeRemote: true}, 0)
	start := time.Now()
	m, ok := pick(t, Input{Repo: "o/r"}, map[string]*httptest.Server{"mba": slow, "mbc": fast})
	if !ok || m != "mbc" || time.Since(start) > time.Second {
		t.Fatalf("%q %v %v", m, ok, time.Since(start))
	}
}

func TestPickSkipsLinksAndStaleMembers(t *testing.T) {
	a := loadServer(t, &wire.VerifyLoad{Slots: 4, TakeRemote: true}, 0)
	if _, ok := pick(t, Input{Repo: "o/r", Links: map[string]string{"o/x": "t"}}, map[string]*httptest.Server{"mba": a}); ok {
		t.Fatal("a run with links stays here")
	}
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp"}
	g.addMember("mba", a.URL)
	g.members[0].LastSeen = &time.Time{}
	p := NewPlacer(g, l, http.DefaultClient, func() time.Time { return t0 })
	if _, ok := p.Pick(context.Background(), Input{Repo: "o/r"}); ok {
		t.Fatal("a member that was not seen is skipped")
	}
}
