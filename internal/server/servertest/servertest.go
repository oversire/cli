// Package servertest has the servers and the fakes that the tests of internal/cli and cmd/oversire share.
package servertest

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/notify"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/internal/vendors"
)

// FreePort gives a port that is free now.
func FreePort(t testing.TB) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// ClosedPort saves a config whose daemon port has no listener. It gives the data folder of that config.
func ClosedPort(t testing.TB, paths config.Paths) string {
	t.Helper()
	dataDir := t.TempDir()
	if err := paths.SaveConfig(config.Config{DataDir: dataDir, Serve: &config.ServeConfig{Port: FreePort(t)}}); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

// Serve runs a real server on a free loopback port and saves a config in paths that points at it. app answers the
// actions, unless routes has the routes of a table of actions. With a nil app, an action call fails the test.
func Serve(t testing.TB, paths config.Paths, log *slog.Logger, app http.HandlerFunc, routes ...webserver.Route) *session.Book {
	t.Helper()
	port := FreePort(t)
	off := false
	cfg := config.ServeConfig{Port: port, Tailscale: &off}
	if err := paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &cfg}); err != nil {
		t.Fatal(err)
	}
	events := vendors.NewHints(10)
	info := func() notify.DaemonInfo {
		return notify.DaemonInfo{Machine: "mbp", Version: "test", Contract: fleet.DaemonContract}
	}
	book := session.NewBook("mbp", events, nil)
	srv := webserver.NewServer(cfg, info, nil, events, book, nil)
	srv.Log = log
	if app == nil {
		app = func(w http.ResponseWriter, r *http.Request) {
			t.Error("the app got a call")
			http.NotFound(w, r)
		}
	}
	const run = "POST /v1/actions/{id}"
	if !slices.ContainsFunc(routes, func(r webserver.Route) bool { return r.Pattern == run }) {
		routes = append(routes, webserver.Route{Pattern: run, Access: webserver.LoopbackOnly, Handle: app})
	}
	srv.Handle(routes...)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; ; i++ {
		conn, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
		if err == nil {
			conn.Close()
			return book
		}
		if i == 100 {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Target is a daemon of the group on the tailnet, as a paired CLI sees it.
type Target struct {
	Server   *httptest.Server
	Roster   *fleet.Roster
	Joins    *fleet.Joins
	Requests chan string // the id of each pair request
}

// TargetOptions are the parts of a Target that a test sets.
type TargetOptions struct {
	Peers    fleet.Remote
	Routes   []webserver.Route
	Features func() []string     // the features of whoami; nil is the CLI clients
	Seen     func(*http.Request) // gets each call; nil does nothing
}

// NewTarget runs a Target until the test ends.
func NewTarget(t testing.TB, o TargetOptions) *Target {
	t.Helper()
	tg := &Target{Requests: make(chan string, 4)}
	mux := http.NewServeMux()
	tg.Server = httptest.NewServer(mux)
	t.Cleanup(tg.Server.Close)
	port := tg.Server.Listener.Addr().(*net.TCPAddr).Port
	tg.Roster = fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), fleettest.NewSecrets(), o.Peers, nil)
	if err := tg.Roster.EnsureCreated(fleet.GroupMember{Machine: "mbp", Host: "127.0.0.1", Port: port}); err != nil {
		t.Fatal(err)
	}
	tg.Joins = fleet.NewJoins(tg.Roster, o.Peers, nil, func() {
		if p := tg.Joins.Pending(); len(p) > 0 {
			tg.Requests <- p[len(p)-1].Request
		}
	}, nil)
	routes := append(webserver.JoinRoutes(tg.Joins, tg.Roster.Self),
		webserver.GroupRoutes(tg.Roster, fleet.NewSyncer(tg.Roster, o.Peers, nil, nil), nil)...)
	routes = append(routes,
		webserver.Route{Pattern: "GET /v1/whoami", Access: webserver.Public, Handle: func(w http.ResponseWriter, r *http.Request) {
			id, _ := tg.Roster.Info()
			c, _ := webserver.CallerFrom(r.Context())
			features := []string{fleet.FeatureCLIClients}
			if o.Features != nil {
				features = o.Features()
			}
			webserver.WriteJSON(w, http.StatusOK, notify.DaemonInfo{Machine: "mbp", Version: "9.9.9", Group: id, Device: c.DeviceID, Features: features})
		}},
		webserver.Route{Pattern: "GET /v1/health", Access: webserver.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			webserver.WriteJSON(w, http.StatusOK, webserver.Health{OK: true})
		}})
	for _, r := range append(routes, o.Routes...) {
		mux.HandleFunc(r.Pattern, tg.gate(r, o.Seen))
	}
	return tg
}

// gate applies the access rules of the tailnet listener.
func (tg *Target) gate(r webserver.Route, seen func(*http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if seen != nil {
			seen(req)
		}
		var caller webserver.Caller
		has := false
		if tok, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer "); ok {
			if caller, has = (webserver.Devices{DeviceRoster: tg.Roster}).Verify(tok); !has && r.Access != webserver.Public {
				webserver.WriteError(w, http.StatusUnauthorized, "the credential is not valid")
				return
			}
		}
		switch r.Access {
		case webserver.HostOnly:
			http.NotFound(w, req)
			return
		case webserver.LoopbackOnly:
			if !caller.IsCLI() {
				http.NotFound(w, req)
				return
			}
		case webserver.Member:
			if !has {
				webserver.WriteError(w, http.StatusUnauthorized, "no credential")
				return
			}
		}
		ctx := req.Context()
		if has {
			ctx = webserver.WithCaller(ctx, caller)
		}
		r.Handle(w, req.WithContext(ctx))
	}
}

// Account is a sign-in that the app gave: the hub, the device A and its token.
func Account(t testing.TB, caller vendors.Hub, hubURL string) *vendors.Cloud {
	t.Helper()
	dir := t.TempDir()
	rows, db := usagetest.OpenCore(t, time.Now)
	account, err := vendors.NewCloud(context.Background(), vendors.CloudOptions{
		DB:    db,
		Vault: secret.NewKeychain(nil, "", "oversire.cloud", filepath.Join(dir, "v"), func(string) (string, error) { return "", fs.ErrNotExist }),
		Hub:   caller, Name: "mbp", Human: "me@example.com", Home: func() (bool, string) { return true, "mbp" },
		Tracks: func() ([]string, []string) { return nil, nil }, Status: func() vendors.CloudLive { return vendors.CloudLive{State: "live"} },
		Rows: rows, Now: time.Now, Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ans, err := account.Take(context.Background(), vendors.CloudHandover{Hub: hubURL, Device: "A", Token: "account-token", On: true}); err != nil || !ans.Taken {
		t.Fatal(ans, err)
	}
	return account
}

// NoRun runs no program and keeps the calls.
type NoRun struct{ Calls [][]string }

// Run keeps the call.
func (n *NoRun) Run(_ context.Context, exe string, args []string, _ []byte) ([]byte, []byte, error) {
	n.Calls = append(n.Calls, append([]string{exe}, args...))
	return nil, nil, nil
}

// NoRows drops each event row.
type NoRows struct{}

// Add drops the row.
func (NoRows) Add(context.Context, event.Draft) {}

// AddFor drops the row.
func (NoRows) AddFor(context.Context, session.DaemonSession, event.Draft) {}

// OneTracker gives one tracker for each account.
type OneTracker struct{ P vendors.Adapter }

// Provider gives P.
func (v OneTracker) Provider(context.Context, vendors.AccountID) (vendors.Adapter, error) {
	return v.P, nil
}

// Name is the name of each account.
func (OneTracker) Name(string) string { return "Fake" }

// Emitted tells that OverSire wrote no change.
func (OneTracker) Emitted(string, string) bool { return false }

// JSONEqual tells if a and b give the same JSON.
func JSONEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// UsageCovers tells if a line of the usage text shows the command.
func UsageCovers(usage, cmd string) bool {
	words := strings.Fields(cmd)
	if len(words) == 0 {
		return false
	}
	for _, line := range strings.Split(usage, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "oversire "+words[0])
		if !ok || (rest != "" && rest[0] != ' ') {
			continue
		}
		if i := strings.Index(rest, "  "); i >= 0 {
			rest = rest[:i]
		}
		toks := strings.FieldsFunc(rest, func(r rune) bool { return r == ' ' || r == '|' })
		found := true
		for _, w := range words[1:] {
			if !slices.Contains(toks, w) {
				found = false
			}
		}
		if found {
			return true
		}
	}
	return false
}
