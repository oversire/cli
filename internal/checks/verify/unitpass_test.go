package verify

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	webserver "github.com/oversire/cli/internal/server"
)

func unitPass(key, machine string, at time.Time) checks.UnitPass {
	return checks.UnitPass{Key: key, Repo: "o/m", Suite: "go:.", Unit: "a", Run: "vr_1", Machine: machine, At: at}
}

func TestUnitPassesQuery(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	if err := l.AddUnitPasses(ctx, []checks.UnitPass{unitPass("k1", "mba", t0.Add(time.Minute)), unitPass("k2", "mba", t0)}); err != nil {
		t.Fatal(err)
	}
	// An older pass does not replace a newer one.
	_ = l.AddUnitPasses(ctx, []checks.UnitPass{unitPass("k1", "mbc", t0)})
	srv := serve(t, NewUnitPassRoutes(l, webserver.NewForward(&fakeGroup{self: "mbp", home: "mbp"}, http.DefaultClient)).Routes())
	var page checks.UnitPassesPage
	if code := call(t, "POST", srv.URL+"/v1/verify/unit-passes/query", "tok-mba", checks.UnitPassQuery{Keys: []string{"k1", "k3"}}, &page); code != 200 {
		t.Fatalf("query %d", code)
	}
	if len(page.Passes) != 1 || page.Passes[0].Machine != "mba" {
		t.Fatalf("page %+v", page)
	}
	if code := call(t, "POST", srv.URL+"/v1/verify/unit-passes/query", "", checks.UnitPassQuery{Keys: make([]string, maxUnitKeys+1)}, nil); code != 400 {
		t.Fatalf("too many keys %d", code)
	}
	if code := call(t, "POST", srv.URL+"/v1/verify/unit-passes", "app", checks.UnitPassesPage{Passes: []checks.UnitPass{unitPass("k4", "mbp", t0)}}, nil); code != 403 {
		t.Fatalf("app write %d", code)
	}
	if n, _ := l.PruneUnitPasses(ctx, t0.Add(time.Second)); n != 1 {
		t.Fatalf("pruned %d", n)
	}
}

func TestUnitPassesForward(t *testing.T) {
	homeLedger, _ := testLedger(t)
	home := serve(t, NewUnitPassRoutes(homeLedger, webserver.NewForward(&fakeGroup{self: "mbp", home: "mbp"}, http.DefaultClient)).Routes())
	g := &fakeGroup{self: "mba", home: "mbp", homeBase: home.URL, homeToken: "tok-mba"}
	local, _ := testLedger(t)
	store := NewUnitStore(local, testHome(g, ""))
	ctx := context.Background()
	if err := store.AddUnitPasses(ctx, []checks.UnitPass{unitPass("k1", "mba", t0)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := homeLedger.UnitPasses(ctx, []string{"k1"}); len(got) != 1 {
		t.Fatalf("home has %v", got)
	}
	if got, err := store.UnitPasses(ctx, []string{"k1"}); err != nil || got["k1"].Machine != "mba" {
		t.Fatalf("%v %v", got, err)
	}
	// Home is offline: the local ledger takes the passes.
	home.Close()
	if err := store.AddUnitPasses(ctx, []checks.UnitPass{unitPass("k2", "mba", t0)}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.UnitPasses(ctx, []string{"k2"}); err != nil || len(got) != 1 {
		t.Fatalf("offline %v %v", got, err)
	}
}
