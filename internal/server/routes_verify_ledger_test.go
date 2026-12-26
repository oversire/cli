package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/testmap"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
)

var verifyT0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

// verifyGroup is the group of one machine for the Verify routes and the home client.
type verifyGroup struct {
	self, home, homeBase, homeToken string
	members                         []string
}

func (g verifyGroup) MirrorHome() (string, string, bool) {
	return g.homeBase, g.homeToken, g.home == g.self
}
func (g verifyGroup) Info() (string, string)                       { return "g1", g.home }
func (g verifyGroup) Self() fleet.GroupMember                      { return fleet.GroupMember{Machine: g.self} }
func (g verifyGroup) MemberEndpoint(string) (string, string, bool) { return "", "", false }
func (g verifyGroup) Members() (out []fleet.GroupMember) {
	for _, m := range g.members {
		out = append(out, fleet.GroupMember{Machine: m})
	}
	return out
}

var verifyHomeGroup = verifyGroup{self: "mbp", home: "mbp"}

// verifyServer serves routes with a fake auth: "Bearer tok-<machine>" is a daemon, "Bearer app" is an app, no header
// is loopback.
func verifyServer(t *testing.T, routes []server.Route) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range routes {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := loopback
		if a := r.Header.Get("Authorization"); a == "Bearer app" {
			c = server.Caller{Kind: string(fleet.DeviceApp), DeviceID: "app1"}
		} else if m, ok := strings.CutPrefix(a, "Bearer tok-"); ok {
			c = daemonOf(m)
		}
		mux.ServeHTTP(w, r.WithContext(server.WithCaller(r.Context(), c)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// verifyCall sends one call, and reads a 2xx answer into out.
func verifyCall(t *testing.T, method, url, token string, in, out any, header ...string) int {
	t.Helper()
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	if token != "" {
		header = append(header, "Authorization", "Bearer "+token)
	}
	code, data := doReq(t, method, url, string(body), header...)
	if out != nil && code/100 == 2 {
		if err := json.Unmarshal([]byte(data), out); err != nil {
			t.Fatalf("%s: %v", data, err)
		}
	}
	return code
}

func verifyLedger(t *testing.T) *verify.Ledger {
	t.Helper()
	l, err := verify.OpenLedger(filepath.Join(t.TempDir(), "verify.db"), func() time.Time { return verifyT0 })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func ledgerRun(id, key string, state checks.VerifyRunState) checks.VerifyRun {
	r := checks.VerifyRun{ID: id, Key: key, Repo: "o/r", Tool: "go test", State: state, QueuedAt: verifyT0, Machine: "mbp", Requester: "mbp"}
	if state.Done() {
		end := verifyT0.Add(time.Minute)
		r.EndedAt = &end
	}
	return r
}

func ledgerClaim(key, machine string) checks.VerifyClaim {
	return checks.VerifyClaim{Key: key, Repo: "o/r", Machine: machine}
}

func ledgerRoutes(l *verify.Ledger, g verifyGroup) []server.Route {
	fwd := server.NewForward(g, http.DefaultClient)
	return server.NewVerifyLedgerRoutes(l, fwd, func() string { return g.self }, func() time.Time { return verifyT0 }).Routes()
}

// homeRig is a home ledger behind the ledger routes.
func homeRig(t *testing.T) (*verify.Ledger, string) {
	t.Helper()
	l := verifyLedger(t)
	return l, verifyServer(t, ledgerRoutes(l, verifyHomeGroup)).URL
}

func TestPutOnlyByTheRunner(t *testing.T) {
	l, base := homeRig(t)
	ctx := context.Background()
	a, _ := l.Claim(ctx, ledgerClaim("k", "mba"), verifyT0)
	r := *a.Run
	r.Machine, r.State = "mba", checks.VerifyRunning
	url := base + "/v1/verify/ledger/runs/" + r.ID
	if code := verifyCall(t, "PUT", url, "tok-mbc", r, nil); code != 403 {
		t.Fatalf("third machine: %d", code)
	}
	if code := verifyCall(t, "PUT", url, "tok-mba", r, nil); code != 204 {
		t.Fatalf("runner: %d", code)
	}
	// The claimer can write a run that was placed on another machine.
	r.Machine = "mbc"
	if code := verifyCall(t, "PUT", url, "tok-mba", r, nil); code != 204 {
		t.Fatalf("claimer: %d", code)
	}
	if code := verifyCall(t, "PUT", url, "tok-mbc", r, nil); code != 204 {
		t.Fatalf("target: %d", code)
	}
	if code := verifyCall(t, "PUT", url, "app", r, nil); code != 403 {
		t.Fatalf("app: %d", code)
	}
}

func TestListHidesTheCommandFromDaemons(t *testing.T) {
	l, base := homeRig(t)
	r := ledgerRun("a", "k", checks.VerifyPassed)
	r.Command = "go test ./..."
	if err := l.Merge(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	var page checks.VerifyRunsPage
	if code := verifyCall(t, "GET", base+"/v1/verify/ledger/runs", "tok-mba", nil, &page); code != 200 || len(page.Runs) != 1 || page.Runs[0].Command != "" {
		t.Fatalf("%d %+v", code, page)
	}
	page = checks.VerifyRunsPage{}
	if code := verifyCall(t, "GET", base+"/v1/verify/ledger/runs", "", nil, &page); code != 200 || page.Runs[0].Command != "go test ./..." {
		t.Fatalf("%d %+v", code, page)
	}
	// The daemon of the run itself sees its command.
	page = checks.VerifyRunsPage{}
	verifyCall(t, "GET", base+"/v1/verify/ledger/runs", "tok-mbp", nil, &page)
	if page.Runs[0].Command == "" {
		t.Fatal("the runner lost its command")
	}
}

func TestClaimRouteChecksTheMachine(t *testing.T) {
	_, base := homeRig(t)
	var a checks.VerifyClaimAnswer
	if code := verifyCall(t, "POST", base+"/v1/verify/ledger/claim", "tok-mba", ledgerClaim("k", "mbc"), &a); code != 403 {
		t.Fatalf("%d", code)
	}
	if code := verifyCall(t, "POST", base+"/v1/verify/ledger/claim", "tok-mba", ledgerClaim("k", "mba"), &a); code != 200 || a.State != checks.VerifyClaimClaimed {
		t.Fatalf("%d %+v", code, a)
	}
}

func TestForwardedOnMemberGives409(t *testing.T) {
	g := verifyGroup{self: "mba", home: "mbp", homeBase: "http://127.0.0.1:1", homeToken: "t"}
	srv := verifyServer(t, ledgerRoutes(verifyLedger(t), g))
	if code := verifyCall(t, "GET", srv.URL+"/v1/verify/ledger/runs", "tok-mbc", nil, nil, app.ForwardedHeader, "1"); code != 409 {
		t.Fatalf("%d", code)
	}
}

func TestGetWaitsForTheEnd(t *testing.T) {
	l, base := homeRig(t)
	ctx := context.Background()
	if err := l.Merge(ctx, ledgerRun("a", "k", checks.VerifyRunning)); err != nil {
		t.Fatal(err)
	}
	done := make(chan checks.VerifyRun)
	go func() {
		var r checks.VerifyRun
		verifyCall(t, "GET", base+"/v1/verify/ledger/runs/a?wait=20s", "tok-mba", nil, &r)
		done <- r
	}()
	for {
		select {
		case r := <-done:
			if r.State != checks.VerifyPassed {
				t.Fatalf("%s", r.State)
			}
			return
		default:
			_ = l.Merge(ctx, ledgerRun("a", "k", checks.VerifyPassed))
		}
	}
}

type repoJobs struct{}

func (repoJobs) Settings(repo string) (checks.VerifyRepoSettings, error) {
	return testmap.DefaultSettings(repo), nil
}

func TestPostStatusConflict(t *testing.T) {
	fwd := server.NewForward(verifyHomeGroup, http.DefaultClient)
	srv := verifyServer(t, server.NewVerifyRepoRoutes(verifyLedger(t), repoJobs{}, fwd, func() string { return "mbp" }).Routes())
	s := checks.VerifyStatus{Repo: "o/r", SHA: "abc", Job: "test", State: "success", Run: "vr_1", At: verifyT0}
	if code := verifyCall(t, "POST", srv.URL+"/v1/verify/statuses", "tok-mba", s, nil); code != http.StatusCreated {
		t.Fatalf("first %d", code)
	}
	if code := verifyCall(t, "POST", srv.URL+"/v1/verify/statuses", "tok-mba", s, nil); code != http.StatusConflict {
		t.Fatalf("second %d", code)
	}
	if code := verifyCall(t, "POST", srv.URL+"/v1/verify/statuses", "app", s, nil); code != http.StatusForbidden {
		t.Fatalf("app %d", code)
	}
	var page checks.VerifyStatusesPage
	if code := verifyCall(t, "GET", srv.URL+"/v1/verify/statuses?repo=o/r&sha=abc", "app", nil, &page); code != 200 || len(page.Statuses) != 1 || page.Statuses[0].Machine != "mba" {
		t.Fatalf("%d %+v", code, page)
	}
	if code := verifyCall(t, "GET", srv.URL+"/v1/verify/covered?repo=o/r", "app", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("no tree %d", code)
	}
}

func unitPass(key, machine string, at time.Time) checks.UnitPass {
	return checks.UnitPass{Key: key, Repo: "o/m", Suite: "go:.", Unit: "a", Run: "vr_1", Machine: machine, At: at}
}

func unitRoutes(l *verify.Ledger) []server.Route {
	return server.NewVerifyUnitPassRoutes(l, server.NewForward(verifyHomeGroup, http.DefaultClient)).Routes()
}

func TestUnitPassesQuery(t *testing.T) {
	l := verifyLedger(t)
	ctx := context.Background()
	if err := l.AddUnitPasses(ctx, []checks.UnitPass{unitPass("k1", "mba", verifyT0.Add(time.Minute)), unitPass("k2", "mba", verifyT0)}); err != nil {
		t.Fatal(err)
	}
	// An older pass does not replace a newer one.
	_ = l.AddUnitPasses(ctx, []checks.UnitPass{unitPass("k1", "mbc", verifyT0)})
	srv := verifyServer(t, unitRoutes(l))
	var page checks.UnitPassesPage
	if code := verifyCall(t, "POST", srv.URL+"/v1/verify/unit-passes/query", "tok-mba", checks.UnitPassQuery{Keys: []string{"k1", "k3"}}, &page); code != 200 {
		t.Fatalf("query %d", code)
	}
	if len(page.Passes) != 1 || page.Passes[0].Machine != "mba" {
		t.Fatalf("page %+v", page)
	}
	if code := verifyCall(t, "POST", srv.URL+"/v1/verify/unit-passes/query", "", checks.UnitPassQuery{Keys: make([]string, 2001)}, nil); code != 400 {
		t.Fatalf("too many keys %d", code)
	}
	if code := verifyCall(t, "POST", srv.URL+"/v1/verify/unit-passes", "app", checks.UnitPassesPage{Passes: []checks.UnitPass{unitPass("k4", "mbp", verifyT0)}}, nil); code != 403 {
		t.Fatalf("app write %d", code)
	}
	if n, _ := l.PruneUnitPasses(ctx, verifyT0.Add(time.Second)); n != 1 {
		t.Fatalf("pruned %d", n)
	}
}

func TestUnitPassesForward(t *testing.T) {
	homeLedger := verifyLedger(t)
	home := verifyServer(t, unitRoutes(homeLedger))
	g := verifyGroup{self: "mba", home: "mbp", homeBase: home.URL, homeToken: "tok-mba"}
	client := verify.NewHomeClient(g, "", peer.New(http.DefaultClient), peer.NewForwarded(http.DefaultClient))
	store := verify.NewUnitStore(verifyLedger(t), client)
	ctx := context.Background()
	if err := store.AddUnitPasses(ctx, []checks.UnitPass{unitPass("k1", "mba", verifyT0)}); err != nil {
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
	if err := store.AddUnitPasses(ctx, []checks.UnitPass{unitPass("k2", "mba", verifyT0)}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.UnitPasses(ctx, []string{"k2"}); err != nil || len(got) != 1 {
		t.Fatalf("offline %v %v", got, err)
	}
}

func TestVerifyRoutesAccess(t *testing.T) {
	// A cancel and an again also come from the page of the home, and a gate refuses each other daemon.
	home := []string{"POST /v1/verify/runs/{id}/cancel", "POST /v1/verify/runs/{id}/again"}
	for _, rt := range server.NewVerifyRoutes(nil).Routes() {
		write := strings.HasPrefix(rt.Pattern, "POST") || strings.HasPrefix(rt.Pattern, "DELETE")
		if write && !slices.Contains(home, rt.Pattern) && rt.Access != server.LoopbackOnly {
			t.Errorf("%s must be loopback only", rt.Pattern)
		}
	}
}
