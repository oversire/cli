package poll_test

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/code"
	codereview "github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

type rosterSecrets struct{ m sync.Map }

func (s *rosterSecrets) Set(_ context.Context, account, value string) error {
	s.m.Store(account, value)
	return nil
}

func (s *rosterSecrets) Get(_ context.Context, account string) (string, error) {
	v, _ := s.m.Load(account)
	out, _ := v.(string)
	return out, nil
}

func (s *rosterSecrets) Delete(_ context.Context, account string) { s.m.Delete(account) }

// landRig is a group of two: home mbp with no review, and mini with the review of key.
type landRig struct {
	t      *testing.T
	p      *pulls
	key    string
	rv     prRig
	g      *fleet.Roster
	l      *codereview.Landing
	looked chan struct{}
	tick   chan time.Time
	// The faults of mini. failPut fails the next PUT.
	offline, broken, unlisted, failPut atomic.Bool
}

// serveReviews serves the review routes of e to the caller, with no fault or with those of wrap. mbp is the home of
// a group of one.
func serveReviews(t *testing.T, e *codereview.Engine, d webserver.ReviewDeps, caller webserver.Caller, wrap func(http.Handler) http.Handler) (host string) {
	t.Helper()
	mux := http.NewServeMux()
	views := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), &rosterSecrets{}, peer.New(http.DefaultClient), time.Now)
	views.Log = slog.New(slog.DiscardHandler)
	if err := views.EnsureCreated(fleet.GroupMember{Machine: "mbp"}); err != nil {
		t.Fatal(err)
	}
	d.Machines = views
	for _, route := range webserver.NewReviewRoutes(e, d).Routes() {
		mux.HandleFunc(route.Pattern, func(w http.ResponseWriter, req *http.Request) {
			route.Handle(w, req.WithContext(webserver.WithCaller(req.Context(), caller)))
		})
	}
	var h http.Handler = mux
	if wrap != nil {
		h = wrap(mux)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// newLandRig opens the pull requests of folders for key. cfg are the review settings of the project FAKE.
func newLandRig(t *testing.T, key, cfg string, folders ...string) *landRig {
	t.Helper()
	r := &landRig{t: t, p: newPulls(t, pullSettings{fake: cfg}), key: key, rv: newPRRig(t, key, folders...),
		looked: make(chan struct{}, 100), tick: make(chan time.Time)}
	mbp := serveReviews(t, newPRRig(t, key).Engine, webserver.ReviewDeps{}, webserver.Caller{Loopback: true}, nil)
	mini := serveReviews(t, r.rv.Engine, webserver.ReviewDeps{}, webserver.Caller{Kind: string(fleet.DeviceDaemon), Machine: "mbp"}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch {
			case r.offline.Load():
				panic(http.ErrAbortHandler)
			case r.broken.Load() || req.Method == http.MethodPut && r.failPut.CompareAndSwap(true, false):
				webserver.WriteError(w, http.StatusInternalServerError, "No.")
			case r.unlisted.Load() && req.URL.Path == "/v1/reviews":
				webserver.WriteJSON(w, http.StatusOK, codereview.ReviewsPage{Reviews: []codereview.ReviewSummary{}, NotPushed: []work.NotPushed{}})
			default:
				next.ServeHTTP(w, req)
			}
		})
	})
	_, port, err := net.SplitHostPort(mbp)
	if err != nil {
		t.Fatal(err)
	}
	self := fleet.GroupMember{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}
	self.Port, _ = strconv.Atoi(port)
	r.g = fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), &rosterSecrets{}, peer.New(http.DefaultClient), nil)
	if err := r.g.EnsureCreated(self); err != nil {
		t.Fatal(err)
	}
	if err := r.g.Adopt(fleet.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: fleet.Group{ID: "g1", Home: "mbp",
		Members: []fleet.GroupMember{self, {Machine: "mini", Host: mini, Roles: []string{"serve"}}},
		Devices: []fleet.GroupDevice{{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: fleet.DeviceDaemon, Machine: "mbp"}}}}); err != nil {
		t.Fatal(err)
	}
	for range folders {
		if _, err := r.p.host.OpenChange(t.Context(), r.p.host.RepoRef("fake/app"), code.ChangeDraft{Head: strings.ToLower(key)}); err != nil {
			t.Fatal(err)
		}
	}
	r.p.load()
	return r
}

// start starts the daemon: a new landing with its first look.
func (r *landRig) start() {
	ctx, cancel := context.WithCancel(r.t.Context())
	done := make(chan struct{})
	looked, tick := make(chan struct{}, 100), make(chan time.Time)
	r.looked, r.tick = looked, tick
	l := codereview.NewLanding(codereview.LandingOptions{Board: r.p.board, Docs: r.p.docs, Settings: r.p.settings, Group: r.g,
		ItemOf: func(_ string, c code.ChangeRequest) string { return c.HeadRefName },
		After: func(time.Duration) <-chan time.Time {
			looked <- struct{}{}
			return tick
		}})
	r.l = l
	r.t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		_ = l.Run(ctx) // it ends with the error of the stop
	}()
	<-looked
}

// look lets 5 minutes pass.
func (r *landRig) look() {
	r.tick <- time.Time{}
	<-r.looked
}

// merge merges pull request i on GitHub, and the daemon reads the repo.
func (r *landRig) merge(i int) code.ChangeRequest {
	r.t.Helper()
	n := r.rv.PRs[i].Number
	if err := r.p.host.FakeCodeHost.Perform(r.t.Context(), code.ChangeRef{Number: n}, code.ChangeAction{Type: code.ChangeMerge}); err != nil {
		r.t.Fatal(err)
	}
	r.p.load()
	list, _ := r.p.host.ChangesOfBranch(r.t.Context(), vendors.RepoRef{}, r.rv.PRs[i].Branch)
	return list[slices.IndexFunc(list, func(c code.ChangeRequest) bool { return c.Number == n })]
}

// ended merges pull request i on GitHub, and the read of the changes gives it to the landing.
func (r *landRig) ended(i int) {
	c := r.merge(i)
	r.l.Ended(r.rv.PRs[i].Repo, []code.ChangeRequest{c})
	<-r.looked
}

// command merges pull request i with review.mergePR.
func (r *landRig) command(i int, agent string) codereview.LandResult {
	r.merge(i)
	var caller *session.MergeCaller
	if agent != "" {
		caller = &session.MergeCaller{Session: agent}
	}
	res, _ := r.l.Landed(r.t.Context(), r.key, r.rv.PRs[i], caller)
	return res
}

const (
	itemOpen    = "open"     // no write
	itemDone    = "done"     // one comment, the status Done and one row
	itemWasDone = "was done" // Done before, no write
)

// want checks the writes on the item, the row and the group folder.
func (r *landRig) want(item string, groupStays bool) {
	r.t.Helper()
	it, err := r.p.board.Item(r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	comments, err := r.p.tracker.Comments(r.t.Context(), it.Ref())
	if err != nil {
		r.t.Fatal(err)
	}
	r.p.writer.Flush(r.t.Context())
	r.p.rows.mu.Lock()
	var rows []string
	for _, d := range r.p.rows.got {
		if d.Kind == "item.state_changed" && strings.Contains(d.ID, ":pr-merged:") && d.ActorType == event.ActorSystem {
			rows = append(rows, d.Summary)
		}
	}
	r.p.rows.mu.Unlock()
	status, n := map[string]string{itemOpen: "todo", itemDone: "done", itemWasDone: "done"}[item], map[string]int{itemDone: 1}[item]
	if it.Item.StatusOptionID != status || len(comments) != n || len(rows) != n {
		r.t.Errorf("item %s with %d comments and the rows %q, want %s", it.Item.StatusOptionID, len(comments), rows, item)
	}
	if n == 1 && len(rows) == 1 && !strings.HasPrefix(rows[0], "Todo → Done: fake/") {
		r.t.Errorf("row %q", rows[0])
	}
	if r.rv.Group == "" {
		return
	}
	if _, err := os.Stat(r.rv.Group); (err == nil) != groupStays {
		r.t.Errorf("group stays: %v, want %v", err == nil, groupStays)
	}
}

func TestLanding(t *testing.T) {
	t.Parallel()
	two := []string{"app", "docs"}
	// held merges both while mini has a fault, then takes the fault away.
	held := func(fault func(*landRig) *atomic.Bool) func(*landRig) {
		return func(r *landRig) {
			r.start()
			f := fault(r)
			f.Store(true)
			for i := range 2 {
				if res := r.command(i, ""); res.Merged {
					r.t.Errorf("merged %+v", res)
				}
			}
			r.want(itemOpen, true)
			f.Store(false)
			r.look()
			r.want(itemDone, false)
		}
	}
	for _, tt := range []struct {
		name, key, cfg string
		folders        []string
		run            func(*landRig)
	}{
		{name: "one of two merged", folders: two, run: func(r *landRig) {
			r.start()
			if res := r.command(0, ""); res != (codereview.LandResult{Key: "FAKE-2"}) {
				r.t.Errorf("got %+v", res)
			}
			r.look()
			r.want(itemOpen, true)
		}},
		{name: "both merged by command", folders: two, run: func(r *landRig) {
			r.start()
			r.command(0, "")
			if res := r.command(1, ""); res != (codereview.LandResult{Key: "FAKE-2", Merged: true, Done: true, Removed: true}) {
				r.t.Errorf("got %+v", res)
			}
			r.want(itemDone, false)
		}},
		{name: "both merged on GitHub", folders: two, run: func(r *landRig) {
			r.start()
			r.ended(0)
			r.want(itemOpen, true)
			r.ended(1)
			r.want(itemDone, false)
		}},
		{name: "a restart between the two", folders: two, run: func(r *landRig) {
			r.start()
			r.command(0, "")
			r.merge(1)
			r.start()
			r.want(itemDone, false)
		}},
		{name: "done already", key: "FAKE-1", folders: two, run: func(r *landRig) {
			r.start()
			r.command(0, "")
			r.command(1, "")
			r.want(itemWasDone, false)
		}},
		{name: "cleanup off", cfg: `{"mode":"pr","cleanup":false}`, folders: two, run: func(r *landRig) {
			r.start()
			r.command(0, "")
			if res := r.command(1, ""); res.Removed || res.Kept != "" {
				r.t.Errorf("got %+v", res)
			}
			r.want(itemDone, true)
		}},
		{name: "a dirty group", folders: two, run: func(r *landRig) {
			if err := os.WriteFile(filepath.Join(r.rv.Group, "docs", "new.txt"), []byte("x"), 0o600); err != nil {
				r.t.Fatal(err)
			}
			r.start()
			r.command(0, "")
			if res := r.command(1, ""); res.Removed || res.Kept != "dirty" {
				r.t.Errorf("got %+v", res)
			}
			r.want(itemDone, true)
		}},
		{name: "a merge on GitHub and then the command of the agent", folders: two, run: func(r *landRig) {
			r.rv.Work("s1")
			r.start()
			r.ended(0)
			r.ended(1)
			r.want(itemDone, true)
			if res := r.command(1, "s1"); !res.Removed {
				r.t.Errorf("got %+v", res)
			}
			r.want(itemDone, false)
		}},
		{name: "no review in a local project", cfg: `{"mode":"local"}`, run: func(r *landRig) {
			r.rv.PRs = []codereview.ReviewPR{{Repo: "fake/app", Number: 2, Branch: "fake-2"}}
			if _, err := r.p.host.OpenChange(r.t.Context(), vendors.RepoRef{}, code.ChangeDraft{Head: "fake-2"}); err != nil {
				r.t.Fatal(err)
			}
			r.start()
			r.ended(0)
			r.want(itemOpen, false)
		}},
		{name: "no review in a project with pull requests", run: func(r *landRig) {
			r.rv.PRs = []codereview.ReviewPR{{Repo: "fake/app", Number: 2, Branch: "fake-2"}}
			if _, err := r.p.host.OpenChange(r.t.Context(), vendors.RepoRef{}, code.ChangeDraft{Head: "fake-2"}); err != nil {
				r.t.Fatal(err)
			}
			r.start()
			r.ended(0)
			r.want(itemDone, false)
		}},
		{name: "not known while a member is offline", folders: two, run: held(func(r *landRig) *atomic.Bool { return &r.offline })},
		{name: "not known while a member fails", folders: two, run: held(func(r *landRig) *atomic.Bool { return &r.broken })},
		{name: "not known while the group is not listed", folders: two, run: func(r *landRig) {
			r.merge(0)
			r.merge(1)
			r.unlisted.Store(true)
			r.start()
			r.want(itemOpen, true)
			r.unlisted.Store(false)
			r.look()
			r.want(itemDone, false)
		}},
		{name: "the status fails one time", folders: two, run: func(r *landRig) {
			r.start()
			r.command(0, "")
			r.p.flaky.fail.Store(true)
			if res := r.command(1, ""); !res.Merged || res.Done {
				r.t.Errorf("got %+v", res)
			}
			r.look()
			r.want(itemDone, false)
		}},
		{name: "the update of the review fails one time", folders: two, run: func(r *landRig) {
			r.start()
			r.command(0, "")
			r.failPut.Store(true)
			r.command(1, "")
			r.want(itemDone, true)
			r.look()
			r.want(itemDone, false)
		}},
		{name: "the machine of the review is offline for one look", folders: two, run: func(r *landRig) {
			r.start()
			r.command(0, "")
			r.merge(1)
			r.offline.Store(true)
			r.look()
			r.want(itemOpen, true)
			r.offline.Store(false)
			r.look()
			r.want(itemDone, false)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			key, cfg := tt.key, tt.cfg
			if key == "" {
				key = "FAKE-2"
			}
			if cfg == "" {
				cfg = `{"mode":"pr"}`
			}
			tt.run(newLandRig(t, key, cfg, tt.folders...))
		})
	}
}
