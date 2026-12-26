package verify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
)

func TestPlacementDefault(t *testing.T) {
	l, _ := testLedger(t)
	p, err := l.Placement(context.Background())
	if err != nil || p.Order == nil || len(p.Order) != 0 || p.Place != checks.VerifyPlaceHeavy || p.UpdatedAt != nil {
		t.Fatalf("%v %+v", err, p)
	}
}

func TestSetPlacementStores(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	out, err := l.SetPlacement(ctx, checks.VerifyPlacement{}, "mbp", t0)
	if err != nil || out.Place != checks.VerifyPlaceHeavy || out.Order == nil || out.UpdatedBy != "mbp" || out.UpdatedAt == nil || !out.UpdatedAt.Equal(t0) {
		t.Fatalf("%v %+v", err, out)
	}
	if _, err := l.SetPlacement(ctx, checks.VerifyPlacement{Order: []string{"mini", "mbp"}, Place: checks.VerifyPlaceAll}, "mba", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := l.Placement(ctx)
	if err != nil || !slices.Equal(got.Order, []string{"mini", "mbp"}) || got.Place != checks.VerifyPlaceAll || got.UpdatedBy != "mba" {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestSetPlacementValidates(t *testing.T) {
	l, _ := testLedger(t)
	many := make([]string, 65)
	for i := range many {
		many[i] = "m" + string(rune('A'+i/26)) + string(rune('a'+i%26))
	}
	cases := map[string]checks.VerifyPlacement{
		"place":     {Place: "fast"},
		"empty":     {Order: []string{"mbp", " "}},
		"duplicate": {Order: []string{"mbp", "mba", "mbp"}},
		"too many":  {Order: many},
	}
	for name, p := range cases {
		_, err := l.SetPlacement(context.Background(), p, "mbp", t0)
		var r *app.Refusal
		if !asRefusal(err, &r) || r.Kind != app.Invalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	if p, _ := l.Placement(context.Background()); p.UpdatedAt != nil {
		t.Fatal("a refused placement was stored")
	}
}

func asRefusal(err error, r **app.Refusal) bool {
	e, ok := err.(*app.Refusal)
	*r = e
	return ok
}

func TestClaimCarriesThePlacement(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	want, err := l.SetPlacement(ctx, checks.VerifyPlacement{Order: []string{"mini", "mbp"}, Place: checks.VerifyPlaceAll}, "mbp", t0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := l.Claim(ctx, claim("k", "mba"), t0)
	if err != nil || a.State != checks.VerifyClaimClaimed || a.Placement == nil || a.Placement.Place != checks.VerifyPlaceAll || !slices.Equal(a.Placement.Order, want.Order) {
		t.Fatalf("%v %+v", err, a)
	}
	// The same key again joins the run.
	if a, err = l.Claim(ctx, claim("k", "mbc"), t0); err != nil || a.State != checks.VerifyClaimRunning || a.Placement != nil {
		t.Fatalf("%v %+v", err, a)
	}
	// A passed key gives a cached answer.
	_ = l.Merge(ctx, run("p", "kp", checks.VerifyPassed, t0))
	if a, err = l.Claim(ctx, claim("kp", "mba"), t0); err != nil || a.State != checks.VerifyClaimCached || a.Placement != nil {
		t.Fatalf("%v %+v", err, a)
	}
	// With no stored placement, the answer has the default.
	l2, _ := testLedger(t)
	if a, err = l2.Claim(ctx, claim("k", "mba"), t0); err != nil || a.Placement == nil || a.Placement.Place != checks.VerifyPlaceHeavy || len(a.Placement.Order) != 0 {
		t.Fatalf("%v %+v", err, a)
	}
}

// oldHome serves one empty run page. A non-nil p is also served at /v1/verify/placement; nil gives 404.
func oldHome(t *testing.T, p *checks.VerifyPlacement) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/verify/ledger/runs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(checks.VerifyRunsPage{Runs: []checks.VerifyRun{run("a", "k", checks.VerifyPassed, t0)}})
	})
	mux.HandleFunc("GET /v1/verify/placement", func(w http.ResponseWriter, r *http.Request) {
		if p == nil {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(p)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestTakeHomeCopiesThePlacement(t *testing.T) {
	ctx := context.Background()
	at := t0.Add(-time.Hour)
	old := checks.VerifyPlacement{Order: []string{"mini", "mbp"}, Place: checks.VerifyPlaceAll, UpdatedAt: &at, UpdatedBy: "mba"}
	l, _ := testLedger(t)
	n, offline, err := l.TakeHome(ctx, oldHome(t, &old).URL, "tok")
	if err != nil || offline || n != 2 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	got, _ := l.Placement(ctx)
	if !slices.Equal(got.Order, old.Order) || got.Place != checks.VerifyPlaceAll || got.UpdatedBy != "mba" || got.UpdatedAt == nil || !got.UpdatedAt.Equal(at) {
		t.Fatalf("%+v", got)
	}

	// An old home with no route keeps the local value.
	l2, _ := testLedger(t)
	local, _ := l2.SetPlacement(ctx, checks.VerifyPlacement{Order: []string{"mbp"}}, "mbp", t0)
	n, offline, err = l2.TakeHome(ctx, oldHome(t, nil).URL, "tok")
	if err != nil || offline || n != 1 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	if got, _ = l2.Placement(ctx); !slices.Equal(got.Order, local.Order) {
		t.Fatalf("%+v", got)
	}
	l3, _ := testLedger(t)
	_, _, _ = l3.TakeHome(ctx, oldHome(t, nil).URL, "tok")
	if got, _ = l3.Placement(ctx); got.UpdatedAt != nil || got.Place != checks.VerifyPlaceHeavy {
		t.Fatalf("%+v", got)
	}
}
