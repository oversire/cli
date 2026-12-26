package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/pace", "pace")
	coverRoute("PUT /v1/pace/settings", "pace set")
	coverRoute("POST /v1/pace/gate", "pace gate")
	coverRoute("GET /v1/pace/wait", "pace wait")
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
	// gate answers POST /v1/pace/gate: the answer n, else the last one.
	gate  []wire.PaceGateAnswer
	gates []wire.PaceGateRequest
	// wait answers GET /v1/pace/wait; waits keeps the query of each call.
	wait  wire.PaceWakeAnswer
	waits []string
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
	case r.Method == http.MethodPost && r.URL.Path == "/v1/pace/gate":
		var req wire.PaceGateRequest
		json.NewDecoder(r.Body).Decode(&req)
		d.gates = append(d.gates, req)
		if len(d.gate) == 0 {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(d.gate[min(len(d.gates)-1, len(d.gate)-1)])
	case r.Method == http.MethodGet && r.URL.Path == "/v1/pace/wait":
		d.waits = append(d.waits, r.URL.RawQuery)
		json.NewEncoder(w).Encode(d.wait)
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

// gateCLI is a CLI in a Claude session of a worktree group, on the fake daemon d that answers the gate with answers.
func gateCLI(t *testing.T, answers ...wire.PaceGateAnswer) (*cli, *bytes.Buffer, *paceDaemon) {
	t.Helper()
	c, out, _ := testCLI(t, "")
	d := newPaceDaemon(t)
	d.gate = answers
	fakeDaemon(t, c, d)
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "abc123"
		}
		return ""
	}
	c.wd = filepath.Join(t.TempDir(), ".wt", "oversire-1068", "cli")
	c.clock = func() time.Time { return time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC) }
	c.zone = time.UTC
	return c, out, d
}

func TestPaceGatePrintsGoAndRegistered(t *testing.T) {
	onPace := wire.PaceGateAnswer{Verdict: wire.PaceGo, Account: "claude-x", Label: "claude:glm", UsedPercent: 52, LinePercent: 55, WakeBy: wire.WakeByDaemon,
		Registered: &wire.PaceRegistration{Key: "OVERSIRE-1068", Harness: "claude", Session: "abc123", Kind: "session"}}
	slow := wire.PaceGateAnswer{Verdict: wire.PaceGo, Slow: true, Account: "claude-x", Label: "claude:glm", UsedPercent: 76, ReservePercent: 20}
	unknown := wire.PaceGateAnswer{Verdict: wire.PaceGo, Note: "The account of this session is not known. It is not paced."}
	c, out, d := gateCLI(t, onPace, slow, unknown)
	for _, want := range []string{
		"● go · claude:glm 52% · line 55%\nregistered OVERSIRE-1068 → claude abc123\n",
		"◐ go, slow · claude:glm 76% · your reserve starts at 80% · start no tests and no subagents\n",
		"● go · The account of this session is not known. It is not paced.\n",
	} {
		out.Reset()
		if err := c.pace(context.Background(), []string{"gate"}); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Fatalf("got %q\nwant %q", out.String(), want)
		}
	}
	if len(d.gates) != 3 || d.gates[0] != (wire.PaceGateRequest{Harness: "claude", Session: "abc123", Cwd: c.wd, Key: "oversire-1068"}) ||
		d.calls[0] != "POST /v1/pace/gate" || d.calls[1] != "POST /v1/pace/gate" {
		t.Fatalf("calls %v requests %+v", d.calls, d.gates)
	}
}

func TestPaceGateParkExits4(t *testing.T) {
	until := time.Date(2026, 12, 22, 1, 23, 0, 0, time.UTC)
	park := wire.PaceGateAnswer{Verdict: wire.PacePark, Account: "claude-x", Label: "claude:glm", UsedPercent: 80, Until: &until, WakeBy: wire.WakeByDaemon}
	child := park
	child.WakeBy, child.Until = wire.WakeByConductor, nil
	c, out, _ := gateCLI(t, park, child)
	err := c.pace(context.Background(), []string{"gate"})
	if exitCode(err) != 4 || !errors.Is(err, errSilent) {
		t.Fatalf("park: %v", err)
	}
	if want := "‖ park · claude:glm 80% reached your reserve · wake at 01:23\n" +
		"End your turn now with the result PARKED. Your worktree stays.\nOverSire continues you when the pace allows.\n"; out.String() != want {
		t.Fatalf("got %q\nwant %q", out.String(), want)
	}
	out.Reset()
	if err := c.pace(context.Background(), []string{"gate"}); exitCode(err) != 4 {
		t.Fatalf("park of a subagent: %v", err)
	}
	if want := "‖ park · claude:glm 80% reached your reserve\n" +
		"End your turn now with the result PARKED. Your worktree stays.\nThe conductor continues you when the pace allows.\n"; out.String() != want {
		t.Fatalf("got %q\nwant %q", out.String(), want)
	}
}

func TestPaceGateJSON(t *testing.T) {
	a := wire.PaceGateAnswer{Verdict: wire.PacePark, Slow: false, Account: "claude-x", Label: "claude:glm", Window: "five_hour", State: wire.PaceAtReserve,
		UsedPercent: 80, LinePercent: 60, ReservePercent: 20, WakeBy: wire.WakeByDaemon, Registered: &wire.PaceRegistration{Key: "OVERSIRE-1068", Kind: "session"}}
	c, out, _ := gateCLI(t, a)
	if err := c.pace(context.Background(), []string{"gate", "--json"}); exitCode(err) != 4 {
		t.Fatalf("park: %v", err)
	}
	var got wire.PaceGateAnswer
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || !reflect.DeepEqual(got, a) {
		t.Fatalf("json %s %v", out.String(), err)
	}
}

func TestPaceGateGoesOnWhenTheDaemonIsDown(t *testing.T) {
	c, out, d := gateCLI(t)
	// An old daemon has no gate route.
	d.status = http.StatusNotFound
	if err := c.pace(context.Background(), []string{"gate"}); err != nil || out.String() != "? no pace answer · go on\n" {
		t.Fatalf("a 404: %v %q", err, out.String())
	}
	out.Reset()
	if err := c.pace(context.Background(), []string{"gate", "--json"}); err != nil || out.String() != "{\"verdict\":\"go\",\"note\":\"no pace answer\"}\n" {
		t.Fatalf("a 404 with --json: %v %q", err, out.String())
	}
	// No daemon answers.
	c, out, _ = testCLI(t, "")
	c.getenv = func(k string) string { return map[string]string{"CLAUDE_CODE_SESSION_ID": "abc123"}[k] }
	closedPort(t, c)
	if err := c.pace(context.Background(), []string{"gate"}); err != nil || out.String() != "? no pace answer · go on\n" {
		t.Fatalf("no daemon: %v %q", err, out.String())
	}
	// Another error of the daemon is an error.
	c, out, d = gateCLI(t)
	d.status = http.StatusForbidden
	if err := c.pace(context.Background(), []string{"gate"}); exitCode(err) != -1 {
		t.Fatalf("a 403: %v", err)
	}
}

func TestPaceGateRefusesBadUsage(t *testing.T) {
	c, _, d := gateCLI(t)
	for _, args := range [][]string{{"gate", "x"}, {"gate", "--bad"}, {"gate", "--account"}, {"gate", "x", "--json"}} {
		if err := c.pace(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(d.calls) != 0 {
		t.Fatalf("calls %v", d.calls)
	}
}

// waitAccount is the account of the answers of pace wait: on pace, its worst window resets at 01:23.
func waitAccount(state wire.PaceLevel, used float64) wire.PaceState {
	reset := time.Date(2026, 12, 22, 1, 23, 0, 0, time.UTC)
	return wire.PaceState{Account: "claude-x", Harness: "claude", Plan: "glm", State: state, Used: used, Worst: "five_hour",
		Windows: []wire.PaceWindow{{Ref: "five_hour", ResetsAt: &reset}}}
}

func TestPaceWaitPrintsGoAndTheContinueList(t *testing.T) {
	c, out, d := gateCLI(t)
	d.wait = wire.PaceWakeAnswer{Verdict: wire.PaceGo, Accounts: []wire.PaceState{waitAccount(wire.PaceOnPace, 20)},
		Continue: []wire.PaceContinue{{Key: "OVERSIRE-1068", Session: "ses_d69474e2", Prompt: "continue: the pace is back. Ticket OVERSIRE-1068. Go on from commit 7d1e0a2."}},
		NeedsYou: []wire.PaceContinue{{Key: "OVERSIRE-1091", Session: "ses_d6947a11", Continues: 3}}}
	if err := c.pace(context.Background(), []string{"wait"}); err != nil {
		t.Fatal(err)
	}
	want := "● go · claude:glm reset at 01:23 · continue: OVERSIRE-1068 (ses_d69474e2)\n" +
		"continue OVERSIRE-1068 ses_d69474e2: continue: the pace is back. Ticket OVERSIRE-1068. Go on from commit 7d1e0a2.\n" +
		"‖ needs you · OVERSIRE-1091 (ses_d6947a11) did no work after 3 continues. Do not continue it. Tell the user.\n"
	if out.String() != want {
		t.Fatalf("got %q\nwant %q", out.String(), want)
	}
	// The session of the env is the conductor, and one call waits at most 25 s.
	if want := []string{"max=25s&session=abc123"}; !reflect.DeepEqual(d.waits, want) {
		t.Fatalf("calls %v, want %v", d.waits, want)
	}
	// A go with nothing to continue is one line.
	out.Reset()
	d.wait = wire.PaceWakeAnswer{Verdict: wire.PaceGo}
	if err := c.pace(context.Background(), []string{"wait"}); err != nil || out.String() != "● go\n" {
		t.Fatalf("no account: %v %q", err, out.String())
	}
}

func TestPaceWaitExits3OnTimeout(t *testing.T) {
	c, out, d := gateCLI(t)
	until := time.Date(2026, 12, 22, 1, 23, 0, 0, time.UTC)
	d.wait = wire.PaceWakeAnswer{Verdict: wire.PaceWait, Accounts: []wire.PaceState{waitAccount(wire.PaceAtReserve, 80)}, Until: &until}
	err := c.pace(context.Background(), []string{"wait", "--timeout", "300ms"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 3 || !errors.Is(err, errSilent) {
		t.Fatalf("err %v", err)
	}
	if want := "‖ wait · claude:glm 80% · wake at 01:23\n"; out.String() != want {
		t.Fatalf("got %q\nwant %q", out.String(), want)
	}
	// The loop calls the daemon again, with the time that is left.
	if len(d.waits) < 2 || d.waits[0] != "max=300ms&session=abc123" {
		t.Fatalf("calls %v", d.waits)
	}
}

func TestPaceWaitJSON(t *testing.T) {
	c, out, d := gateCLI(t)
	d.wait = wire.PaceWakeAnswer{Verdict: wire.PaceGo, Accounts: []wire.PaceState{waitAccount(wire.PaceOnPace, 20)},
		Continue: []wire.PaceContinue{{Key: "OVERSIRE-1068", Session: "ses_d69474e2", Prompt: "continue: the pace is back."}}}
	if err := c.pace(context.Background(), []string{"wait", "--json"}); err != nil {
		t.Fatal(err)
	}
	var got wire.PaceWakeAnswer
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || !reflect.DeepEqual(got, d.wait) {
		t.Fatalf("json %s %v", out, err)
	}
	// At the timeout, --json prints the wait answer, then exits with 3.
	out.Reset()
	until := time.Date(2026, 12, 22, 1, 23, 0, 0, time.UTC)
	d.wait = wire.PaceWakeAnswer{Verdict: wire.PaceWait, Accounts: []wire.PaceState{waitAccount(wire.PaceAtReserve, 80)}, Until: &until}
	if err := c.pace(context.Background(), []string{"wait", "--json", "--timeout", "200ms"}); exitCode(err) != 3 {
		t.Fatalf("err %v", err)
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || !reflect.DeepEqual(got, d.wait) {
		t.Fatalf("json %s %v", out, err)
	}
}

func TestPaceWaitUsesTheSessionOfTheEnv(t *testing.T) {
	c, _, d := gateCLI(t)
	d.wait = wire.PaceWakeAnswer{Verdict: wire.PaceGo}
	c.getenv = func(k string) string { return map[string]string{"OPENCODE_SESSION_ID": "ses_1"}[k] }
	if err := c.pace(context.Background(), []string{"wait", "--session", "ov1"}); err != nil {
		t.Fatal(err)
	}
	if err := c.pace(context.Background(), []string{"wait"}); err != nil {
		t.Fatal(err)
	}
	// --session wins; else the session of the env; with no session, the daemon lists each subagent.
	c.getenv = func(string) string { return "" }
	if err := c.pace(context.Background(), []string{"wait"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"max=25s&session=ov1", "max=25s&session=ses_1", "max=25s"}; !reflect.DeepEqual(d.waits, want) {
		t.Fatalf("calls %v, want %v", d.waits, want)
	}
}

func TestPaceWaitRefusesBadUsage(t *testing.T) {
	c, _, d := gateCLI(t)
	for _, args := range [][]string{{"wait", "x"}, {"wait", "--timeout", "10m"}, {"wait", "--timeout", "0s"}, {"wait", "--bad"}, {"wait", "--session"}} {
		if err := c.pace(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(d.waits) != 0 {
		t.Fatalf("calls %v", d.waits)
	}
	// An old daemon has no wait route: the error names the fix.
	d.status = http.StatusNotFound
	if err := c.pace(context.Background(), []string{"wait"}); exitCode(err) != -1 || err.Error() != "The daemon has no pacing. Update it: oversire update" {
		t.Fatalf("a 404: %v", err)
	}
}

// TestHookCommandPutsPaceGateFirst: the pace gate runs before the CI and the Verify gates, so a parked session sees
// why it stops. A session that the gate file does not name gets the answer of the other gates.
func TestHookCommandPutsPaceGateFirst(t *testing.T) {
	payload := `{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"%s"},"cwd":"/tmp"}`
	// hook runs the hook command with the session cli:s1 at the stage in the gate file.
	hook := func(t *testing.T, command string, stage pace.Stage) string {
		t.Helper()
		c, out, _ := testCLI(t, fmt.Sprintf(payload, command))
		data := closedPort(t, c)
		f := pace.GateFile{At: time.Now(), Entries: []pace.GateEntry{{Kind: pace.KindSession, IDs: []string{"cli:s1"}, Stage: stage}}}
		if err := pace.WriteGateFile(pace.GatePath(data), f); err != nil {
			t.Fatal(err)
		}
		if err := c.hook(context.Background(), []string{"claude"}); err != nil {
			t.Fatal(err)
		}
		return hookDenyReason(t, out.String())
	}
	for _, command := range []string{"go test ./...", "gh run watch 9"} {
		if reason := hook(t, command, pace.StagePark); !strings.HasPrefix(reason, "Parked by pace") {
			t.Fatalf("%s at park: %q", command, reason)
		}
	}
	// A session at go gets the refusal of the next gate.
	if reason := hook(t, "go test ./...", pace.StageGo); !strings.Contains(reason, "oversire verify -- go test ./...") {
		t.Fatalf("at go: %q", reason)
	}
}

// hookDenyReason reads the reason of a deny reply.
func hookDenyReason(t *testing.T, out string) string {
	t.Helper()
	var reply struct {
		HookSpecificOutput struct {
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil || reply.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatalf("stdout %q: %v", out, err)
	}
	return reply.HookSpecificOutput.PermissionDecisionReason
}

// TestPaceStopRefusesOtherRuntimes: only a session of the oversire runtime stops through its chat source. The
// refusals end the turn of a session of each other runtime.
func TestPaceStopRefusesOtherRuntimes(t *testing.T) {
	err := (paceStop{}).Interrupt(context.Background(), wire.DaemonSession{ID: "pane1", Runtime: wire.RuntimeOrca})
	if !errors.Is(err, runtime.ErrUnsupported) {
		t.Fatalf("an Orca session: %v", err)
	}
}
