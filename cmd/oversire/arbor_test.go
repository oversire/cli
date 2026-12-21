package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/arbor", "arbor status")
	coverRoute("PUT /v1/arbor/settings", "arbor on")
	coverRoute("POST /v1/arbor/sync", "arbor sync")
	internalCommand("arbor worker", "the Arbor hub of the daemon starts it as a child process for each workspace; no human or agent runs it")
}

type arborFake struct {
	mu       sync.Mutex
	state    wire.ArborState
	puts     []wire.ArborSettings
	syncs    int
	syncCode int
	syncErr  string
}

func (f *arborFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/arbor":
		reply(http.StatusOK, f.state)
	case "PUT /v1/arbor/settings":
		var b wire.ArborSettings
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			reply(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		f.puts = append(f.puts, b)
		f.state.Enabled = b.Enabled
		reply(http.StatusOK, f.state)
	case "POST /v1/arbor/sync":
		f.syncs++
		if f.syncCode != 0 && f.syncCode != http.StatusOK {
			reply(f.syncCode, map[string]string{"error": f.syncErr})
			return
		}
		reply(http.StatusOK, f.state)
	default:
		http.NotFound(w, r)
	}
}

func newArborFake(t *testing.T, st wire.ArborState) (*cli, *arborFake, *bytes.Buffer) {
	t.Helper()
	c, out, _ := testCLI(t, "")
	f := &arborFake{state: st}
	fakeDaemon(t, c, f)
	return c, f, out
}

func TestArborStatus(t *testing.T) {
	base := wire.ArborState{State: wire.ArborRunning, Version: "0.3.0", Loopback: "http://127.0.0.1:7691",
		Tailnet: "http://mbp.tail1234.ts.net:7691", Enabled: true, Owner: "oversire", MinVersion: "0.3.0",
		Workspaces: []string{"/Users/ada/w"}, Folders: []string{"/Users/ada/w", "/Users/ada/other"}}
	tests := []struct {
		name string
		st   wire.ArborState
		want []string
	}{
		{"running own", base, []string{"state:     running", "owner:     oversire", "version:   0.3.0",
			"loopback:  http://127.0.0.1:7691", "tailnet:   http://mbp.tail1234.ts.net:7691", "/Users/ada/other"}},
		{"running other", func() wire.ArborState {
			s := base
			s.Owner = "arbor"
			return s
		}(), []string{"state:     running", "owner:     arbor"}},
		{"old", wire.ArborState{State: wire.ArborOld, Version: "0.2.1", Enabled: true, Owner: "arbor", MinVersion: "0.3.0",
			Workspaces: []string{}, Folders: []string{}}, []string{"state:     old", "Run arbor server restart to use Arbor 0.3.0 or newer."}},
		{"unsupported", wire.ArborState{State: wire.ArborUnsupported, Enabled: true, MinVersion: "0.3.0",
			Workspaces: []string{}, Folders: []string{}}, []string{"state:     unsupported", "Arbor does not run on Windows."}},
		{"failed", wire.ArborState{State: wire.ArborFailed, Enabled: true, MinVersion: "0.3.0",
			Workspaces: []string{}, Folders: []string{}, Error: "Port 7691 is in use."}, []string{"state:     failed", "error:     Port 7691 is in use."}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, f, out := newArborFake(t, tc.st)
			if err := c.dispatch(context.Background(), []string{"arbor", "status"}); err != nil {
				t.Fatal(err)
			}
			for _, w := range tc.want {
				if !strings.Contains(out.String(), w) {
					t.Fatalf("output misses %q:\n%s", w, out.String())
				}
			}
			out.Reset()
			// Bare oversire arbor gives the status.
			if err := c.dispatch(context.Background(), []string{"arbor"}); err != nil {
				t.Fatal(err)
			}
			if out.String() == "" || !strings.Contains(out.String(), "state:     ") {
				t.Fatalf("bare arbor output: %q", out.String())
			}
			out.Reset()
			if err := c.dispatch(context.Background(), []string{"arbor", "--json"}); err != nil {
				t.Fatal(err)
			}
			var got wire.ArborState
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err, out.String())
			}
			if got.State != f.state.State || got.Owner != f.state.Owner || got.Version != f.state.Version ||
				len(got.Folders) != len(f.state.Folders) {
				t.Fatalf("json = %+v, state = %+v", got, f.state)
			}
		})
	}
}

func TestArborOnOff(t *testing.T) {
	c, f, out := newArborFake(t, wire.ArborState{State: wire.ArborRunning, Enabled: true, MinVersion: "0.3.0",
		Workspaces: []string{}, Folders: []string{}})
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"arbor", "off"}); err != nil {
		t.Fatal(err)
	}
	if len(f.puts) != 1 || f.puts[0] != (wire.ArborSettings{Enabled: false, Via: "cli"}) {
		t.Fatalf("puts = %+v", f.puts)
	}
	if !strings.Contains(out.String(), "Arbor: off.") {
		t.Fatalf("output = %q", out.String())
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"arbor", "on", "--json"}); err != nil {
		t.Fatal(err)
	}
	if len(f.puts) != 2 || f.puts[1] != (wire.ArborSettings{Enabled: true, Via: "cli"}) {
		t.Fatalf("puts = %+v", f.puts)
	}
	var st wire.ArborState
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || !st.Enabled {
		t.Fatalf("json %s err %v", out.String(), err)
	}
}

func TestArborOnOffRefusesAgent(t *testing.T) {
	c, f, _ := newArborFake(t, wire.ArborState{State: wire.ArborOff, Enabled: false, MinVersion: "0.3.0",
		Workspaces: []string{}, Folders: []string{}})
	agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	err := c.dispatch(context.Background(), []string{"arbor", "on"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "An agent cannot change this setting.") {
		t.Fatal(err)
	}
	if len(f.puts) != 0 {
		t.Fatalf("puts = %+v", f.puts)
	}
	// An agent can read the status.
	if err := c.dispatch(context.Background(), []string{"arbor", "status"}); err != nil {
		t.Fatal(err)
	}
}

func TestArborSync(t *testing.T) {
	c, f, out := newArborFake(t, wire.ArborState{State: wire.ArborRunning, Enabled: true, MinVersion: "0.3.0",
		Version: "0.3.0", Owner: "oversire", Loopback: "http://127.0.0.1:7691",
		Workspaces: []string{"/w"}, Folders: []string{"/w"}})
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"arbor", "sync"}); err != nil {
		t.Fatal(err)
	}
	if f.syncs != 1 || !strings.Contains(out.String(), "state:     running") {
		t.Fatalf("syncs %d, output %q", f.syncs, out.String())
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"arbor", "sync", "--json"}); err != nil {
		t.Fatal(err)
	}
	var st wire.ArborState
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || st.State != wire.ArborRunning {
		t.Fatalf("json %s err %v", out.String(), err)
	}
	f.mu.Lock()
	f.syncCode = http.StatusBadGateway
	f.syncErr = "The Arbor hub (pid 1) does not answer."
	f.mu.Unlock()
	err := c.dispatch(ctx, []string{"arbor", "sync"})
	if err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Fatal(err)
	}
}

func TestArborWorkerArgs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	if err := arborWorker(nil); err == nil {
		t.Fatal("arbor worker with no args must fail")
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("arbor worker made files in HOME: %v", entries)
	}
}

func TestArborNoDaemonExit3(t *testing.T) {
	c, _, _ := testCLI(t, "")
	closedPort(t, c)
	// No listener on the port: the command exits 3.
	err := c.dispatch(context.Background(), []string{"arbor", "status"})
	if exitCode(err) != 3 {
		t.Fatalf("err = %v, code %d", err, exitCode(err))
	}
}

func TestArborLink(t *testing.T) {
	detail := wire.ReviewDetail{Summary: wire.ReviewSummary{
		Key: "APP-1", Kind: wire.ReviewCode, Machine: "mbp", State: wire.ReviewReadyState, Root: "/srv/ws", Group: ".wt/app-1",
		Repos: []wire.ReviewRepo{{Name: "app", Path: "/srv/ws/.wt/app-1/app"}},
		Parts: []wire.ReviewPart{
			{Key: "APP-2", Root: "/srv/ws", Group: ".wt/app-2"},
			{Key: "APP-3", Root: "/srv/ws", Group: ".wt/app-3"},
			{Key: "APP-1", Root: "/srv/ws", Group: ".wt/app-1"},
		},
	}, Files: []wire.ReviewFile{{Repo: "app", Path: "cmd/run.go", Status: wire.FileModified}}}
	plain := wire.ReviewDetail{Summary: wire.ReviewSummary{
		Key: "APP-1", Kind: wire.ReviewCode, Machine: "mbp", State: wire.ReviewReadyState, Root: "/srv/ws", Group: ".wt/app-1",
		Repos: []wire.ReviewRepo{{Name: "app", Path: "/srv/ws/.wt/app-1/app"}},
	}, Files: []wire.ReviewFile{{Repo: "app", Path: "cmd/run.go", Status: wire.FileModified}}}
	var calls []string
	var current wire.ReviewDetail
	arbor := wire.ArborState{State: wire.ArborRunning, Version: "0.3.0", Loopback: "http://127.0.0.1:7691/", Enabled: true, MinVersion: "0.3.0",
		Workspaces: []string{}, Folders: []string{}}
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/reviews/APP-1":
			_ = json.NewEncoder(w).Encode(current)
		case "/v1/arbor":
			_ = json.NewEncoder(w).Encode(arbor)
		default:
			http.NotFound(w, r)
		}
	}))
	// The local machine is mbp, as the daemon says.
	cfg, _, err := c.paths.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Name = "mbp"
	if err := c.paths.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	run := func(args ...string) error {
		out.Reset()
		return c.dispatch(ctx, append([]string{"arbor", "link"}, args...))
	}

	// A folded review prints one URL with three part= values.
	current = detail
	if err := run("APP-1"); err != nil {
		t.Fatal(err)
	}
	want := arborLinkURL("http://127.0.0.1:7691/srv/ws/-/changes?base=checkout&part=.wt%2Fapp-2&part=.wt%2Fapp-3&part=.wt%2Fapp-1")
	if strings.TrimSpace(out.String()) != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "GET /v1/reviews/APP-1?kind=code&fold=1") {
		t.Fatalf("calls = %v", calls)
	}
	out.Reset()
	if err := run("APP-1", "--json"); err != nil {
		t.Fatal(err)
	}
	var links []arborLink
	if err := json.Unmarshal(out.Bytes(), &links); err != nil || len(links) != 1 || links[0].URL != want {
		t.Fatalf("json = %s err %v", out.String(), err)
	}

	// REPO/PATH:12 prints the diff URL with #L12.
	current = plain
	if err := run("APP-1", "app/cmd/run.go:12"); err != nil {
		t.Fatal(err)
	}
	want = arborLinkURL("http://127.0.0.1:7691/srv/ws/.wt/app-1/app/-/diff/cmd/run.go?base=checkout#L12")
	if strings.TrimSpace(out.String()) != want {
		t.Fatalf("file output = %q, want %q", out.String(), want)
	}
	if err := run("APP-1", "app/cmd/run.go:12", "--old"); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != arborLinkURL("http://127.0.0.1:7691/srv/ws/.wt/app-1/app/-/diff/cmd/run.go?base=checkout#O12") {
		t.Fatalf("old output = %q", got)
	}

	// An unknown file gives exit 1.
	err = run("APP-1", "app/nope.go")
	if exitCode(err) != 1 {
		t.Fatalf("unknown file: %v (code %d)", err, exitCode(err))
	}

	// A review of another machine gives exit 1 with the machine name.
	current = detail
	current.Summary.Machine = "mini"
	err = run("APP-1")
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "APP-1 is on mini. Run oversire arbor link there.") {
		t.Fatalf("other machine: %v (code %d)", err, exitCode(err))
	}

	// Arbor failed gives exit 1.
	current = plain
	arbor.State = wire.ArborFailed
	err = run("APP-1")
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "Arbor does not run on mbp.") {
		t.Fatalf("failed: %v (code %d)", err, exitCode(err))
	}
	arbor.State = wire.ArborRunning

	// Usage errors give exit 2.
	for _, args := range [][]string{{}, {"APP-1", "nopath"}, {"APP-1", "app/x.go:0"}, {"APP-1", "--old"}} {
		err = run(args...)
		if exitCode(err) != 2 {
			t.Errorf("%v: %v (code %d)", args, err, exitCode(err))
		}
	}
}

func arborLinkURL(s string) string { return s }

type arborLink struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}
