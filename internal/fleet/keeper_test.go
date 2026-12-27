package fleet_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"

	webserver "github.com/oversire/cli/internal/server"
)

// keeperRig is a machine mbp with its lease book. A restart keeps the state of db.
type keeperRig struct {
	db             *store.DB
	book           *fleet.LeaseBook
	k              *fleet.Keeper
	away           bool // not home
	noHome         string
	started, ended atomic.Int32
}

func newKeeperRig(t *testing.T) *keeperRig { return &keeperRig{db: fleettest.DB(t, t.TempDir())} }

// boot makes the book and the keeper, as a start of the daemon.
func (r *keeperRig) boot() *fleet.Keeper {
	r.book = fleet.NewLeaseBook(r.db, time.Now)
	r.k = fleet.NewKeeper(fleet.KeeperOptions{Book: r.book, Self: "mbp", Remote: peer.New(http.DefaultClient), DB: r.db, NoHome: r.noHome,
		IsHome: func() bool { return !r.away }, Home: func() string { return "mbp" },
		Log: slog.New(slog.DiscardHandler),
	}).WithStart(func(context.Context) { r.started.Add(1) }).WithRun(func(ctx context.Context) error {
		<-ctx.Done()
		r.ended.Add(1)
		return nil
	})
	r.book.OnChange = r.k.Changed
	return r.k
}

// appRanBefore leaves the last lease of an old app in the home.
func (r *keeperRig) appRanBefore(t *testing.T) {
	r.book = fleet.NewLeaseBook(r.db, time.Now)
	r.appTakes(t)
	r.appQuits(t)
}

// run runs the keeper until the end of the test.
func (r *keeperRig) run(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func(k *fleet.Keeper) {
		defer close(done)
		_ = k.Run(ctx)
	}(r.k)
	t.Cleanup(func() { cancel(); <-done })
	synctest.Wait()
}

func (r *keeperRig) appTakes(t *testing.T) {
	t.Helper()
	l := req("app-mbp", true)
	if _, err := r.book.Acquire("automations", l); err != nil {
		t.Fatal(err)
	}
}

func (r *keeperRig) appQuits(t *testing.T) {
	t.Helper()
	if err := r.book.Release("automations", "app-mbp"); err != nil {
		t.Fatal(err)
	}
}

// post sends POST /v1/state-owner as c.
func (r *keeperRig) post(c webserver.Caller, agent string) (int, string) {
	mux := http.NewServeMux()
	for _, rt := range webserver.StateOwnerRoutes(r.k, "mbp", &leaseGroup{g: fleet.Group{ID: "g", Home: "mbp"}, ok: true, self: "mbp"}) {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/state-owner", nil)
	if agent != "" {
		req.Header.Set(app.AgentHeader, agent)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(webserver.WithCaller(req.Context(), c)))
	return rec.Code, rec.Body.String()
}

func TestKeeper(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(t *testing.T, r *keeperRig)
	}{
		{"a fresh home owns at once", func(t *testing.T, r *keeperRig) {
			r.boot()
			if !r.k.Owns() {
				t.Fatal("not the owner")
			}
			r.run(t)
			l, ok := r.book.Get("automations")
			if !ok || l.Holder != fleet.HolderDaemon || l.HolderName != "mbp" || l.Reads != fleet.ReadsDaemon || r.started.Load() != 1 {
				t.Fatal(l, ok, r.started.Load())
			}
			time.Sleep(10 * time.Minute)
			synctest.Wait()
			if _, ok := r.book.Get("automations"); !ok || r.started.Load() != 1 {
				t.Fatal("the lease ended, or the jobs started again")
			}
			// The home moves away.
			r.away = true
			r.k.Wake()
			synctest.Wait()
			if _, ok := r.book.Get("automations"); ok || r.ended.Load() != 1 || r.k.Owns() {
				t.Fatal("the daemon keeps the lease")
			}
		}},
		{"an old app releases the lease at quit, and the daemon does not own", func(t *testing.T, r *keeperRig) {
			r.appRanBefore(t)
			r.boot()
			r.run(t)
			r.appTakes(t)
			r.appQuits(t)
			synctest.Wait()
			if r.k.Owns() || r.started.Load() != 0 || r.k.State() != (fleet.StateOwner{Owner: fleet.OwnerNone, Text: "Automations: run oversire group take-state on mbp."}) ||
				!strings.Contains(r.k.Hint(), "oversire group take-state") {
				t.Fatal(r.k.State(), r.started.Load())
			}
		}},
		{"the hand-over, then it owns, also after a restart", func(t *testing.T, r *keeperRig) {
			r.appRanBefore(t)
			r.boot()
			r.run(t)
			if code, body := r.post(loopback, ""); code != 200 || !strings.Contains(body, `"owner":"daemon"`) {
				t.Fatal(code, body)
			}
			synctest.Wait()
			first, _ := r.book.Get("automations")
			// A second hand-over changes nothing.
			if code, _ := r.post(appMBP, ""); code != 200 {
				t.Fatal(code)
			}
			if l, _ := r.book.Get("automations"); l.Epoch != first.Epoch || !r.k.Owns() || r.started.Load() != 1 || r.k.Hint() != "" {
				t.Fatal(l, r.started.Load())
			}
			if !r.boot().Owns() {
				t.Fatal("not the owner after a restart")
			}
		}},
		{"an app takes: the mark is gone, and the start step and the job ended", func(t *testing.T, r *keeperRig) {
			r.boot()
			r.run(t)
			r.appTakes(t)
			// No synctest.Wait: the end is before the answer to the app.
			if r.ended.Load() != 1 || r.k.Owns() || !r.k.AppHolds() || r.k.State().Owner != fleet.OwnerApp {
				t.Fatal(r.ended.Load(), r.k.State())
			}
			r.appQuits(t)
			synctest.Wait()
			if r.k.Owns() || r.boot().Owns() {
				t.Fatal("the mark stays")
			}
		}},
		{"a Windows machine never owns, and keeps the mark for a move", func(t *testing.T, r *keeperRig) {
			r.noHome = fleet.NoWindowsHome
			r.boot()
			r.run(t)
			if code, body := r.post(loopback, ""); code != 409 || !strings.Contains(body, fleet.NoWindowsHome) {
				t.Fatal(code, body)
			}
			synctest.Wait()
			if _, ok := r.book.Get("automations"); ok || r.k.Owns() || r.started.Load() != 0 ||
				r.k.State() != (fleet.StateOwner{Owner: fleet.OwnerDaemon, Text: "Automations: " + fleet.NoWindowsHome}) {
				t.Fatal(ok, r.started.Load(), r.k.State())
			}
		}},
		{"refusals", func(t *testing.T, r *keeperRig) {
			r.appRanBefore(t)
			r.boot()
			for _, tc := range []struct {
				caller webserver.Caller
				agent  string
				code   int
				text   string
			}{
				{loopback, "claude s1", 403, "An agent cannot run group take-state."},
				{appMini, "", 403, "Only the CLI on mbp"},
				{daemonMBP, "", 403, "Only the CLI on mbp"},
			} {
				if code, body := r.post(tc.caller, tc.agent); code != tc.code || !strings.Contains(body, tc.text) {
					t.Fatal(tc.caller.Name, code, body)
				}
			}
			r.appTakes(t)
			if code, body := r.post(loopback, ""); code != 409 || !strings.Contains(body, "OverSire on mbp is open and has the state. Update it or quit it first.") {
				t.Fatal(code, body)
			}
			r.appQuits(t)
			if r.k.Owns() {
				t.Fatal("a refused call set the mark")
			}
		}},
		{"a last lease of an app at the start clears the mark", func(t *testing.T, r *keeperRig) {
			r.boot()
			// A daemon of release 1 ran: the lease changes with no keeper.
			r.book.OnChange = nil
			r.appTakes(t)
			r.appQuits(t)
			if r.boot().Owns() {
				t.Fatal("the mark stays")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newKeeperRig(t)
			synctest.Test(t, func(t *testing.T) { tc.do(t, r) })
		})
	}
}

func TestKeeperTakeHome(t *testing.T) {
	old := func(t *testing.T, used bool) string {
		r := newKeeperRig(t)
		if used {
			r.appRanBefore(t)
		}
		r.boot()
		mux := http.NewServeMux()
		for _, rt := range webserver.StateOwnerRoutes(r.k, "mbp", &leaseGroup{g: fleet.Group{ID: "g", Home: "mbp"}, ok: true, self: "mbp"}) {
			mux.HandleFunc(rt.Pattern, rt.Handle)
		}
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	noRoute := httptest.NewServer(http.NotFoundHandler())
	defer noRoute.Close()
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	for _, tc := range []struct {
		name    string
		base    string
		offline bool
		err     string
	}{
		{name: "with the mark", base: old(t, false)},
		{name: "without the mark", base: old(t, true),
			err: "mbp does not have the state yet. Run oversire group take-state there, then move the home."},
		{name: "an old home with no route", base: noRoute.URL, err: "Update OverSire on mbp first."},
		{name: "a recovery: the old home does not answer", base: down.URL, offline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The new home is a member that had an app.
			r := newKeeperRig(t)
			r.appRanBefore(t)
			r.away = true
			r.boot()
			_, offline, err := r.k.TakeHome(context.Background(), tc.base, "tok")
			got := ""
			if err != nil {
				got = err.Error()
			}
			r.away = false
			if got != tc.err || offline != tc.offline || r.k.Owns() != (tc.err == "") {
				t.Fatal(err, offline, r.k.Owns())
			}
		})
	}
}
