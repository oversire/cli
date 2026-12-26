package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/arbor", "arbor status")
	coverRoute("PUT /v1/arbor/settings", "arbor on")
	coverRoute("POST /v1/arbor/sync", "arbor sync")
	coverRoute("GET /v1/reviews/{key}/links", "arbor link")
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
	const ws = "http://127.0.0.1:7691/srv/ws"
	detail := wire.ReviewDetail{Summary: wire.ReviewSummary{Key: "APP-1", Kind: wire.ReviewCode, Machine: "mini"}, Files: []wire.ReviewFile{
		{Repo: "app", Path: "cmd/run.go", Status: wire.FileModified, Item: "APP-1"}, {Repo: "app", Path: "old.go", Status: wire.FileDeleted, Item: "APP-1"},
		{Repo: "app", Path: "cmd/run.go", Status: wire.FileModified, Item: "APP-2"}}}
	links := wire.ReviewLinks{Changes: []wire.ReviewChangesLink{{Title: "ws", URL: ws + "/-/changes"}, {Title: "ws", URL: ws + "/-/changes?part=2", Part: "APP-2"}},
		Files: []wire.ReviewFileLink{{Repo: "app", Path: "cmd/run.go", URL: ws + "/1/-/diff/cmd/run.go", Item: "APP-1"},
			{Repo: "app", Path: "old.go", URL: ws + "/1/-/diff/old.go", Item: "APP-1"},
			{Repo: "app", Path: "cmd/run.go", URL: ws + "/2/-/diff/cmd/run.go", Item: "APP-2"}}}
	var calls []string
	var refusal string
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		switch r.URL.Path {
		case "/v1/reviews/APP-1":
			webserver.WriteJSON(w, http.StatusOK, detail)
		case "/v1/reviews/APP-1/links":
			answer := links
			answer.Refusal = refusal
			webserver.WriteJSON(w, http.StatusOK, answer)
		default:
			http.NotFound(w, r)
		}
	}))

	for _, tc := range []struct {
		args, want, fail string
		code             int
	}{
		{args: "APP-1", want: ws + "/-/changes"},
		{args: "APP-1 --item app-2", want: ws + "/-/changes?part=2"},
		{args: "APP-1 --json", want: `[{"title":"ws","url":"` + ws + `/-/changes"}]`},
		{args: "APP-1 app/cmd/run.go:12 --item APP-2", want: ws + "/2/-/diff/cmd/run.go#L12"},
		{args: "APP-1 app/cmd/run.go:12 --item APP-1 --old", want: ws + "/1/-/diff/cmd/run.go#O12"},
		{args: "APP-1 app/old.go:3", want: ws + "/1/-/diff/old.go#O3"},
		{args: "APP-1 app/old.go --json", want: `{"title":"old.go on mini","url":"` + ws + `/1/-/diff/old.go"}`},
		{args: "APP-1 app/cmd/run.go", fail: "Give --item SUB.", code: 1},
		{args: "APP-1 app/nope.go", fail: "no Arbor link", code: 1},
		{args: "", fail: "Give a review key", code: 2},
		{args: "APP-1 nopath", fail: "REPO/PATH", code: 2},
		{args: "APP-1 app/x.go:0", fail: "positive", code: 2},
		{args: "APP-1 --old", fail: "needs a file", code: 2},
	} {
		out.Reset()
		err := c.dispatch(context.Background(), append([]string{"arbor", "link"}, strings.Fields(tc.args)...))
		if tc.fail != "" {
			if exitCode(err) != tc.code || !strings.Contains(err.Error(), tc.fail) {
				t.Errorf("%q: %v (code %d)", tc.args, err, exitCode(err))
			}
			continue
		}
		got := out.String()
		if strings.HasPrefix(tc.want, "[") || strings.HasPrefix(tc.want, "{") {
			var compact bytes.Buffer
			if err == nil {
				err = json.Compact(&compact, out.Bytes())
			}
			got = compact.String()
		}
		if err != nil || strings.TrimSpace(got) != tc.want {
			t.Errorf("%q: %q %v, want %q", tc.args, got, err, tc.want)
		}
	}

	// A review on a member: each call names the machine. A refusal of the daemon gives exit 1.
	calls, refusal = nil, "Arbor on mini does not serve the tailnet."
	err := c.dispatch(context.Background(), []string{"arbor", "link", "APP-1", "--machine", "mini"})
	if exitCode(err) != 1 || err.Error() != refusal || !slices.Equal(calls, []string{"GET /v1/reviews/APP-1/links?fold=1&kind=code&machine=mini"}) {
		t.Fatal(err, calls)
	}
}
