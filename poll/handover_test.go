package poll_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/vendors"
	"github.com/oversire/cli/wire"
)

// login is the adapter of one account. It answers only Probe.
type login struct {
	provider.Provider
	h    *hand
	name string
}

func (l *login) ID() string { id, _, _ := strings.Cut(l.name, ":"); return id }

func (l *login) Probe(ctx context.Context) (provider.Identity, error) {
	l.h.mu.Lock()
	err := l.h.bad[l.name]
	l.h.mu.Unlock()
	if errors.Is(err, errHangs) {
		<-ctx.Done()
	}
	return provider.Identity{}, err
}

var errHangs = errors.New("hangs")

// hand is the fake of all that a Handover reads, with a real lease book.
type hand struct {
	t    *testing.T
	book *fleet.LeaseBook
	h    *poll.Handover

	mu      sync.Mutex
	away    bool // this machine is not home
	noDocs  bool
	noList  bool             // the app did not send its accounts
	current func() bool      // replaces noList when it is set
	bad     map[string]error // by <provider>:<id>
	logins  map[string]*login
	running bool
	starts  int
}

func newHand(t *testing.T) *hand {
	return &hand{t: t, book: fleet.NewLeaseBook(filepath.Join(t.TempDir(), "leases.json"), time.Now),
		bad: map[string]error{}, logins: map[string]*login{}}
}

func (h *hand) Provider(_ context.Context, id wire.AccountID) (provider.Provider, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	name := id.Provider + ":" + id.ID
	if errors.Is(h.bad[name], vendors.ErrNoToken) {
		return nil, vendors.ErrNoToken
	}
	if h.logins[name] == nil {
		h.logins[name] = &login{h: h, name: name}
	}
	return h.logins[name], nil
}

func (h *hand) set(f func()) {
	h.mu.Lock()
	f()
	h.mu.Unlock()
}

// start runs the handover. The test ends it.
func (h *hand) start() {
	read := func(b *bool, not bool) func() bool {
		return func() bool { h.mu.Lock(); defer h.mu.Unlock(); return *b != not }
	}
	current := read(&h.noList, true)
	if h.current != nil {
		current = h.current
	}
	h.h = poll.NewHandover(poll.HandoverConfig{
		Lease:  func() (wire.Lease, bool) { return h.book.Last("automations") },
		IsHome: read(&h.away, true), HasDocs: read(&h.noDocs, true), Current: current,
		Accounts: func() []vendors.Record { return nil },
		Plan: func() poll.Plan {
			return poll.Plan{Projects: []poll.Project{{Project: provider.Project{Ref: wire.ProjectRef{Account: wire.AccountID{Provider: "plane", ID: "acme"}}}}},
				Repos: []poll.Repo{{Path: "o/r"}}}
		},
		Desk: h,
		Run: func(ctx context.Context) error {
			h.set(func() { h.running = true; h.starts++ })
			<-ctx.Done()
			h.set(func() { h.running = false })
			return ctx.Err()
		},
		Now:   time.Now,
		Sleep: sleep,
	})
	run(h.t, h.h.Run)
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run runs f in the bubble. The test ends it.
func run(t *testing.T, f func(context.Context) error) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = f(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	synctest.Wait()
}

// changed wakes the handover and checks that the app and the daemon do not read at one time.
func (h *hand) changed() {
	h.h.Wake()
	synctest.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running && h.h.AppReads() {
		h.t.Fatal("the app and the daemon both read")
	}
}

// renew is a lease of the app. reads is "" for an app that reads for itself.
func (h *hand) renew(reads string) {
	if _, err := h.book.Acquire("automations", wire.LeaseRequest{Holder: "app", HolderName: "mbp", TTLSeconds: 90, Reads: reads}); err != nil {
		h.t.Fatal(err)
	}
	if h.h != nil {
		h.changed()
	}
}

func (h *hand) release() {
	if err := h.book.Release("automations", "app"); err != nil {
		h.t.Fatal(err)
	}
	h.changed()
}

func (h *hand) want(reader string, missing ...string) {
	h.t.Helper()
	d := h.h.State()
	h.mu.Lock()
	defer h.mu.Unlock()
	if d.Reader != reader || h.running != (reader == "daemon") || d.Poll != h.running || !slices.Equal(d.Missing, missing) {
		h.t.Fatalf("%+v, running %v; want %s %q", d, h.running, reader, missing)
	}
}

func handRow(t *testing.T, name string, f func(t *testing.T, h *hand)) {
	t.Helper()
	t.Run(name, func(t *testing.T) { synctest.Test(t, func(t *testing.T) { f(t, newHand(t)) }) })
}

const daemonReads = wire.ReadsDaemon

func TestHandover(t *testing.T) {
	const noList = "The app did not send its accounts."
	polls := func(h *hand) { h.renew(daemonReads); h.start(); h.want("daemon") }
	for name, f := range map[string]func(t *testing.T, h *hand){
		"old app": func(_ *testing.T, h *hand) {
			h.renew("")
			h.start()
			wait(2 * time.Minute / 2)
			h.renew("")
			h.want("app")
		},
		"new app, daemon not ready": func(t *testing.T, h *hand) {
			h.noList = true
			h.renew("")
			h.start()
			h.want("app", noList)
			if h.h.State().Ready {
				t.Fatal("ready")
			}
		},
		"new app, daemon ready": func(t *testing.T, h *hand) {
			h.renew("")
			h.start()
			if !h.h.State().Ready {
				t.Fatal("not ready")
			}
			h.renew(daemonReads)
			h.want("daemon")
		},
		"home with no app list": func(t *testing.T, h *hand) {
			accounts, err := vendors.NewAccounts(vendors.Options{Path: filepath.Join(t.TempDir(), "accounts.json"),
				Home: func() bool { return true }})
			if err != nil {
				t.Fatal(err)
			}
			h.current = accounts.Current
			h.start()
			h.want("daemon")
		},
		"app closed":       func(_ *testing.T, h *hand) { polls(h); h.release(); h.want("daemon") },
		"old app connects": func(_ *testing.T, h *hand) { polls(h); h.renew(""); h.want("app") },
		"new app restarts": func(t *testing.T, h *hand) {
			polls(h)
			h.release()
			h.renew(daemonReads)
			h.want("daemon")
			if h.starts != 1 {
				t.Fatal("starts", h.starts)
			}
		},
		"old app quits": func(_ *testing.T, h *hand) {
			h.renew("")
			h.start()
			h.release()
			wait(time.Minute)
			h.want("daemon")
		},
		"old app crashes": func(_ *testing.T, h *hand) {
			h.start()
			wait(time.Minute)
			h.renew("")
			wait(89 * time.Second)
			h.want("app")
			wait(2 * time.Second)
			h.want("daemon")
		},
		"home moves": func(_ *testing.T, h *hand) {
			polls(h)
			h.set(func() { h.away = true })
			h.changed()
			h.want("none", "This machine is not home.")
		},
	} {
		handRow(t, name, f)
	}
	for _, c := range []struct {
		name    string
		setup   func(h *hand)
		missing string
	}{
		{"no docs", func(h *hand) { h.noDocs = true }, "The settings and catalog docs are not there."},
		{"no list", func(h *hand) { h.noList = true }, noList},
		{"no token", func(h *hand) { h.bad["plane:acme"] = vendors.ErrNoToken }, "No token for plane:acme."},
		{"refused token", func(h *hand) { h.bad["plane:acme"] = provider.ErrUnauthorized }, "plane:acme refused the token."},
		{"gh login", func(h *hand) { h.bad["github:o"] = provider.ErrUnauthorized }, "GitHub refused the login of gh."},
		{"no network", func(h *hand) { h.bad["plane:acme"] = errors.New("no network") }, "The check of plane:acme failed: no network."},
		{"a slow check", func(h *hand) { h.bad["plane:acme"] = errHangs }, "The check of plane:acme did not end."},
	} {
		handRow(t, c.name, func(_ *testing.T, h *hand) {
			c.setup(h)
			h.start()
			h.want("none", c.missing)
		})
	}
}

func TestHandoverCurrent(t *testing.T) {
	for _, c := range []struct {
		name string
		wake bool
		wait time.Duration
	}{{"with a wake", true, 0}, {"with no wake", false, 10 * time.Second}} {
		handRow(t, c.name, func(t *testing.T, h *hand) {
			h.noList = true
			h.start()
			h.want("none", "The app did not send its accounts.")
			h.set(func() { h.noList = false })
			if c.wake {
				h.changed()
			}
			wait(c.wait)
			h.want("daemon")
			h.set(func() { h.noList = true })
			h.changed()
			wait(time.Minute)
			h.want("daemon")
		})
	}
	handRow(t, "a restart with the app closed", func(t *testing.T, h *hand) {
		h.noList = true
		h.renew(daemonReads)
		h.start()
		h.want("daemon") // Current is not read during a poll
	})
}

func TestHandoverLastLease(t *testing.T) {
	for _, c := range []struct {
		name  string
		reads []string // of the last lease; none: no lease
		held  bool
	}{{"the daemon read", []string{daemonReads}, false}, {"the app read", []string{""}, true}, {"no lease", nil, false}} {
		handRow(t, c.name, func(t *testing.T, h *hand) {
			for _, r := range c.reads {
				h.renew(r)
			}
			wait(2 * time.Minute) // the lease ended
			h.start()
			if c.held {
				wait(59 * time.Second)
				h.want("none")
				wait(2 * time.Second)
			}
			h.want("daemon")
		})
	}
}

func TestHandoverRestartBadAccount(t *testing.T) {
	for _, c := range []struct {
		name, account string
		err           error
		missing       string
	}{
		{"a revoked token", "plane:acme", provider.ErrUnauthorized, "plane:acme refused the token."},
		{"gh with no login", "github:o", provider.ErrUnauthorized, "GitHub refused the login of gh."},
		{"no network", "plane:acme", errors.New("no network"), "The check of plane:acme failed: no network."},
	} {
		for _, reads := range []string{daemonReads, ""} {
			handRow(t, c.name+" "+reads, func(t *testing.T, h *hand) {
				h.bad[c.account] = c.err
				h.renew(reads)
				wait(2 * time.Minute)
				h.start()
				wait(2 * time.Minute)
				reader := "none"
				if reads == daemonReads {
					reader = "daemon"
				}
				h.want(reader, c.missing)
			})
		}
	}
}

// A lease of an app that reads for itself ends the open read. It writes nothing.
func TestHandoverStopWaits(t *testing.T) {
	bubble(t, "a read is open", func(t *testing.T, w *world) {
		w.repo("o/r")
		w.block = true
		w.build()
		h := newHand(t)
		h.renew(daemonReads)
		h.h = poll.NewHandover(poll.HandoverConfig{
			Lease:  func() (wire.Lease, bool) { return h.book.Last("automations") },
			IsHome: func() bool { return true }, HasDocs: func() bool { return true }, Current: func() bool { return true },
			Accounts: func() []vendors.Record { return nil }, Plan: func() poll.Plan { return poll.Plan{} },
			Desk: h, Run: w.poller.Run, Now: time.Now, Sleep: sleep,
		})
		run(t, h.h.Run)
		wait(time.Second)
		if !h.h.State().Poll {
			t.Fatal("no poll")
		}
		h.renew("")
		if d := h.h.State(); d.Poll || d.Reader != "app" || len(w.puts) != 0 || len(w.ids()) != 0 {
			t.Fatal(d, w.puts, w.ids())
		}
	})
}
