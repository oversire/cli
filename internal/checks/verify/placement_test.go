package verify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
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
	l.Merge(ctx, run("p", "kp", checks.VerifyPassed, t0))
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
		json.NewEncoder(w).Encode(checks.VerifyRunsPage{Runs: []checks.VerifyRun{run("a", "k", checks.VerifyPassed, t0)}})
	})
	mux.HandleFunc("GET /v1/verify/placement", func(w http.ResponseWriter, r *http.Request) {
		if p == nil {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(p)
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
	l3.TakeHome(ctx, oldHome(t, nil).URL, "tok")
	if got, _ = l3.Placement(ctx); got.UpdatedAt != nil || got.Place != checks.VerifyPlaceHeavy {
		t.Fatalf("%+v", got)
	}
}

type placementRows struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (p *placementRows) AddFor(_ context.Context, _ session.DaemonSession, d event.Draft) {
	p.mu.Lock()
	p.rows = append(p.rows, d)
	p.mu.Unlock()
}

type placementRig struct {
	base   string
	l      *Ledger
	rows   *placementRows
	mu     sync.Mutex
	frames int // the changes that the routes told
}

// placementHome is a home daemon (mbp) with the member mini.
func placementHome(t *testing.T) *placementRig {
	t.Helper()
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp", home: "mbp"}
	g.addMember("mini", "http://127.0.0.1:1")
	rig := &placementRig{l: l, rows: &placementRows{}}
	pr := NewPlacementRoutes(l, webserver.NewForward(g, http.DefaultClient), g, rig.rows, func() {
		rig.mu.Lock()
		rig.frames++
		rig.mu.Unlock()
	}, func() time.Time { return t0 })
	rig.base = serve(t, pr.Routes()).URL
	return rig
}

func TestPlacementPutWritesTheRowAndFrame(t *testing.T) {
	rig := placementHome(t)
	var out checks.VerifyPlacement
	in := checks.VerifyPlacement{Order: []string{"mini", "mbp"}, Place: checks.VerifyPlaceHeavy}
	if code := call(t, "PUT", rig.base+"/v1/verify/placement", "", in, &out); code != 200 || !slices.Equal(out.Order, in.Order) || out.UpdatedBy != "mbp" {
		t.Fatalf("%d %+v", code, out)
	}
	if len(rig.rows.rows) != 1 {
		t.Fatalf("rows %+v", rig.rows.rows)
	}
	row := rig.rows.rows[0]
	var payload struct {
		Section string   `json:"section"`
		Keys    []string `json:"keys"`
		From    string   `json:"from"`
	}
	json.Unmarshal(row.Payload, &payload)
	if row.Kind != "settings.changed" || row.ActorType != event.ActorHuman || row.Via != "app@mbp" || row.Summary != "Verify order changed from mbp" ||
		!strings.HasPrefix(row.ID, "verifyplacement:") || payload.Section != "verify" || !slices.Equal(payload.Keys, []string{"order"}) || payload.From != "mbp" {
		t.Fatalf("%+v %+v", row, payload)
	}
	if rig.frames != 1 {
		t.Fatalf("frames %d", rig.frames)
	}
	// The same PUT again changes nothing.
	call(t, "PUT", rig.base+"/v1/verify/placement", "", in, &out)
	if len(rig.rows.rows) != 1 || rig.frames != 1 {
		t.Fatalf("rows %d frames %d", len(rig.rows.rows), rig.frames)
	}
	// A new place from a daemon gives a place row.
	in.Place = checks.VerifyPlaceAll
	if code := call(t, "PUT", rig.base+"/v1/verify/placement", "tok-mini", in, &out); code != 200 || len(rig.rows.rows) != 2 {
		t.Fatalf("%d %+v", code, rig.rows.rows)
	}
	if r := rig.rows.rows[1]; r.Summary != "Send runs to other machines changed from mini" || r.Via != "app@mini" {
		t.Fatalf("%+v", r)
	}
	var got checks.VerifyPlacement
	if code := call(t, "GET", rig.base+"/v1/verify/placement", "tok-mini", nil, &got); code != 200 || got.Place != checks.VerifyPlaceAll || got.UpdatedBy != "mini" {
		t.Fatalf("%d %+v", code, got)
	}
}

func TestPlacementPutRefusesUnknownMachine(t *testing.T) {
	rig := placementHome(t)
	var body map[string]string
	in := checks.VerifyPlacement{Order: []string{"mini", "devbox"}, Place: checks.VerifyPlaceHeavy}
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(http.MethodPut, rig.base+"/v1/verify/placement", strings.NewReader(string(b)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != 400 || body["error"] != "devbox is not a machine of the group." {
		t.Fatalf("%d %v", resp.StatusCode, body)
	}
	if p, _ := rig.l.Placement(context.Background()); p.UpdatedAt != nil || len(rig.rows.rows) != 0 || rig.frames != 0 {
		t.Fatalf("a refused PUT changed state: %+v", p)
	}
}

func TestPlacementPutRefusesBadBody(t *testing.T) {
	rig := placementHome(t)
	for name, body := range map[string]any{
		"place":   checks.VerifyPlacement{Place: "fast"},
		"twice":   checks.VerifyPlacement{Order: []string{"mini", "mini"}},
		"unknown": map[string]any{"order": []string{}, "place": "heavy", "extra": 1},
	} {
		if code := call(t, "PUT", rig.base+"/v1/verify/placement", "", body, nil); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
}

func TestPlacementForwardedOnMemberGives409(t *testing.T) {
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mba", home: "mbp", homeBase: "http://127.0.0.1:1", homeToken: "t"}
	srv := serve(t, NewPlacementRoutes(l, webserver.NewForward(g, http.DefaultClient), g, nil, nil, nil).Routes())
	for _, m := range []string{"GET", "PUT"} {
		if code := call(t, m, srv.URL+"/v1/verify/placement", "tok-mbc", checks.VerifyPlacement{}, nil, app.ForwardedHeader, "1"); code != 409 {
			t.Fatalf("%s %d", m, code)
		}
	}
}
