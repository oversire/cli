package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/pace", "pace")
	coverRoute("PUT /v1/pace/settings", "pace set")
}

// paceDaemon serves the pace routes from the fixture page and keeps the settings and the calls.
type paceDaemon struct {
	mu       sync.Mutex
	page     []byte
	accounts []wire.AgentAccount
	states   []wire.PaceState
	settings wire.PaceSettings
	stale    int // the next PUTs answer 409
	status   int // a forced status for each call
	calls    []string
	bodies   []string
}

func newPaceDaemon(t *testing.T) *paceDaemon {
	t.Helper()
	page, err := os.ReadFile("../../contract/fixtures/pace-page/mixed.json")
	if err != nil {
		t.Fatal(err)
	}
	var p wire.PacePage
	if err := json.Unmarshal(page, &p); err != nil {
		t.Fatal(err)
	}
	d := &paceDaemon{page: page, states: p.Accounts, settings: p.Settings}
	for _, st := range p.Accounts {
		d.accounts = append(d.accounts, wire.AgentAccount{ID: st.Account, Harness: st.Harness, Plan: st.Plan, Machines: st.Machines})
	}
	return d
}

func (d *paceDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, r.Method+" "+r.URL.RequestURI())
	if d.status == http.StatusNotFound {
		w.WriteHeader(d.status)
		io.WriteString(w, "404 page not found")
		return
	} else if d.status != 0 {
		w.WriteHeader(d.status)
		json.NewEncoder(w).Encode(map[string]string{"error": "mini is home", "home": "mini"})
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/agent-accounts":
		json.NewEncoder(w).Encode(wire.AgentAccountsPage{Accounts: d.accounts, Acks: []wire.AgentAccountAck{}, Levels: wire.DefaultAgentLimitLevels, Home: "mbp"})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/pace":
		json.NewEncoder(w).Encode(wire.PacePage{Settings: d.settings, Accounts: d.states, Home: "mbp", At: time.Date(2026, 12, 21, 9, 5, 30, 0, time.UTC)})
	case r.Method == http.MethodPut && r.URL.Path == "/v1/pace/settings":
		body, _ := io.ReadAll(r.Body)
		d.bodies = append(d.bodies, string(body))
		if d.stale > 0 {
			d.stale--
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]any{"error": "the settings changed since you read them", "current": d.settings})
			return
		}
		var s wire.PaceSettings
		json.Unmarshal(body, &s)
		s.Revision++
		d.settings = s
		json.NewEncoder(w).Encode(s)
	default:
		http.NotFound(w, r)
	}
}

// puts gives the bodies of the PUT calls.
func (d *paceDaemon) puts(t *testing.T) []wire.PaceSettings {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]wire.PaceSettings, len(d.bodies))
	for i, b := range d.bodies {
		if err := json.Unmarshal([]byte(b), &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestPaceStatusPrintsEachAccount(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock = func() time.Time { return time.Date(2026, 12, 21, 9, 5, 0, 0, time.UTC) }
	c.zone = time.UTC
	fakeDaemon(t, c, newPaceDaemon(t))
	if err := c.pace(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"Pacing on · keep 20% of 5 h, 10% of week and month for you · margin 5 points\n",
		"At the reserve: park the workers · wake: when on pace · pacing holds runs, autopilot and delegated\n",
		"‖ At reserve  Omp Max …5c62  on mini", "92%  line 18.6%  at the reserve  resets Fri 15 Jan 04:00 (in 24d 18h)",
		"▲ Ahead       Claude Max …3f2a  on mbp, mini", "49%  line 23%  resets Sat 26 Dec 14:10 (in 5d 5h)",
		"▲ Ahead       Opencode Glm-coding-max …2ad8  on mbp", "75%  line 38%  resets 11:43 (in 2h 38m)  on pace at ~11:25  reserve at ~09:41",
		"? Not read    Codex Plus …5b31  on mbp  no quota: not paced",
		"New automatic starts wait on 3 accounts. Home: mbp.\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
}

func TestPaceStatusJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newPaceDaemon(t)
	fakeDaemon(t, c, d)
	if err := c.pace(context.Background(), []string{"--json"}); err != nil {
		t.Fatal(err)
	}
	var page, want wire.PacePage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || json.Unmarshal(d.page, &want) != nil || !reflect.DeepEqual(page, want) {
		t.Fatalf("json %s %v", out, err)
	}
	// ACCOUNT filters the page: the CLI resolves it on the account list.
	out.Reset()
	if err := c.pace(context.Background(), []string{"…2ad8", "--json"}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || len(page.Accounts) != 1 || page.Accounts[0].Account != "opencode-9c4e7a1b3d5f2ad8" {
		t.Fatalf("page %s %v", out, err)
	}
	if !reflect.DeepEqual(d.calls, []string{"GET /v1/pace", "GET /v1/pace", "GET /v1/agent-accounts"}) {
		t.Fatalf("calls %v", d.calls)
	}
	for _, args := range [][]string{{"a", "b"}, {"a", "--json", "b"}, {"--bad"}} {
		if err := c.pace(context.Background(), args); exitCode(err) != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if err := c.pace(context.Background(), []string{"ffff"}); exitCode(err) != -1 || err.Error() != "No agent account ffff." {
		t.Fatalf("unknown account: %v", err)
	}
}

func TestPaceSetReserve(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newPaceDaemon(t)
	fakeDaemon(t, c, d)
	if err := c.pace(context.Background(), []string{"set", "--reserve", "5h=30", "week=15"}); err != nil {
		t.Fatal(err)
	}
	if err := c.pace(context.Background(), []string{"set", "--margin", "3", "--at-reserve", "hold", "--wake", "reset", "--for", "runs,delegated"}); err != nil {
		t.Fatal(err)
	}
	puts := d.puts(t)
	want := wire.DefaultPaceSettings()
	want.Reserve = wire.PaceReserve{FiveHour: 30, Week: 15, Month: 10}
	// The second PUT sends the revision that the first answer gave.
	want.Revision, want.Margin, want.AtReserve, want.Wake = 1, 3, wire.PaceAtReserveHold, wire.PaceWakeReset
	want.Applies = wire.PaceApplies{Runs: true, Delegated: true}
	if len(puts) != 2 || puts[0].Reserve != (wire.PaceReserve{FiveHour: 30, Week: 15, Month: 10}) || puts[0].Revision != 0 || !reflect.DeepEqual(puts[1], want) {
		t.Fatalf("puts %+v", puts)
	}
	if out.String() != "Reserve: 30% of 5 h, 15% of week, 10% of month.\nMargin: 3 points.\nAt the reserve: let the workers go on.\nWake: at the reset.\nPacing holds runs and delegated.\n" {
		t.Fatalf("output %q", out)
	}
}

func TestPaceSetRefusesABadKind(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := newPaceDaemon(t)
	fakeDaemon(t, c, d)
	for _, args := range [][]string{{"set"}, {"set", "daily=20"}, {"set", "5h=95"}, {"set", "x"}, {"set", "--at-reserve", "stop"},
		{"set", "--wake", "later"}, {"set", "--for", "runs,nope"}, {"set", "--margin", "21"}, {"set", "--account", "3f2a"}, {"set", "--account", "3f2a", "--margin", "3"}} {
		if err := c.pace(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(d.bodies) != 0 {
		t.Fatalf("bodies %v", d.bodies)
	}
}

func TestPaceOnOff(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newPaceDaemon(t)
	fakeDaemon(t, c, d)
	for _, word := range []string{"off", "on"} {
		if err := c.pace(context.Background(), []string{word}); err != nil {
			t.Fatal(err)
		}
	}
	puts := d.puts(t)
	if len(puts) != 2 || puts[0].On || !puts[1].On || puts[1].Revision != 1 {
		t.Fatalf("puts %+v", puts)
	}
	if out.String() != "Pacing is off.\nPacing is on.\n" {
		t.Fatalf("output %q", out)
	}
	for _, args := range [][]string{{"on", "x"}, {"off", "x", "--account", "3f2a"}} {
		if err := c.pace(context.Background(), args); exitCode(err) != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestPaceOffForOneAccount(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newPaceDaemon(t)
	fakeDaemon(t, c, d)
	claude := "claude-7c1e9a40b25d3f8e3f2a"
	for _, args := range [][]string{{"off", "--account", "3f2a"}, {"set", "--account", "3f2a", "--reserve", "5h=40"}, {"on", "--account", claude}} {
		if err := c.pace(context.Background(), args); err != nil {
			t.Fatal(err)
		}
	}
	puts := d.puts(t)
	// The own reserve of an account starts from the settings, and it turns the account on again.
	if len(puts) != 3 || len(puts[0].Accounts) != 1 || !puts[0].Accounts[0].Off || !puts[0].On ||
		len(puts[1].Accounts) != 1 || puts[1].Accounts[0].Off || *puts[1].Accounts[0].Reserve != (wire.PaceReserve{FiveHour: 40, Week: 10, Month: 10}) ||
		len(puts[2].Accounts) != 0 {
		t.Fatalf("puts %+v", puts)
	}
	if out.String() != "Pacing is off for …3f2a.\n…3f2a keeps 40% of 5 h, 10% of week and month for you.\n…3f2a follows the pace settings again.\n" {
		t.Fatalf("output %q", out)
	}
}

func TestPaceSetRetriesOnceOnStale(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newPaceDaemon(t)
	d.stale = 1
	fakeDaemon(t, c, d)
	if err := c.pace(context.Background(), []string{"set", "--margin", "7"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /v1/pace", "PUT /v1/pace/settings?by=cli", "GET /v1/pace", "PUT /v1/pace/settings?by=cli"}; !reflect.DeepEqual(d.calls, want) {
		t.Fatalf("calls %v", d.calls)
	}
	if out.String() != "Margin: 7 points.\n" {
		t.Fatalf("output %q", out)
	}
	// Two stale answers in a row are an error.
	d.stale = 2
	if err := c.pace(context.Background(), []string{"set", "--margin", "8"}); exitCode(err) != -1 || err.Error() != "the settings changed since you read them" {
		t.Fatalf("err %v", err)
	}
}

func TestPaceErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		text   string
	}{
		{"a member", http.StatusConflict, "mini is home"},
		{"an old daemon", http.StatusNotFound, "The daemon has no pacing. Update it: oversire update"},
	} {
		c, _, _ := testCLI(t, "")
		d := newPaceDaemon(t)
		d.status = tc.status
		fakeDaemon(t, c, d)
		for _, args := range [][]string{nil, {"set", "--margin", "3"}, {"on"}} {
			if err := c.pace(context.Background(), args); exitCode(err) != -1 || err.Error() != tc.text {
				t.Errorf("%s %v: %v", tc.name, args, err)
			}
		}
		if len(d.bodies) != 0 {
			t.Errorf("%s: bodies %v", tc.name, d.bodies)
		}
	}
	// No daemon: exit 3.
	c, _, _ := testCLI(t, "")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	off := false
	if err := c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: port, Tailscale: &off}}); err != nil {
		t.Fatal(err)
	}
	if err := c.pace(context.Background(), nil); exitCode(err) != 3 {
		t.Fatalf("err %v", err)
	}
}
