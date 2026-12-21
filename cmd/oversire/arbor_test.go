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
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s1")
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
