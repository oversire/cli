package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/events/eventstest"
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/cli/ticket"
	"github.com/oversire/cli/internal/code/review"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/notify"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/wire"
)

// TestSkillCommandsExist fails when the skill body names an oversire command that the CLI does not have.
func TestSkillCommandsExist(t *testing.T) {
	files := oversireCommands(ticket.NewSkill().Files())
	if len(files) < 5 {
		t.Fatalf("only %d commands found", len(files))
	}
	for p, names := range files {
		for _, name := range names {
			cmd, sub, _ := strings.Cut(name, " ")
			if !usageHas(cmd, sub) {
				t.Errorf("%s names %q, which is not in the usage", p, name)
			}
		}
	}
}

// oversireCommands gives each `oversire <cmd> <sub>` of the files of fsys, by file, as "<cmd> <sub>".
func oversireCommands(fsys fs.FS) map[string][]string {
	cmd := regexp.MustCompile("`oversire ([a-z]+)(?: ([a-z][a-z-]*))?")
	files := map[string][]string{}
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := fs.ReadFile(fsys, p)
		for _, m := range cmd.FindAllStringSubmatch(string(b), -1) {
			files[p] = append(files[p], strings.TrimSuffix(m[1]+" "+m[2], " "))
		}
		return nil
	})
	return files
}

func usageHas(cmd, sub string) bool {
	for _, line := range strings.Split(usageText(), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "oversire "+cmd+" ")
		if !ok {
			continue
		}
		if sub == "" {
			return true
		}
		words := strings.FieldsFunc(strings.Fields(rest)[0], func(r rune) bool { return r == '|' })
		for _, w := range words {
			if w == sub {
				return true
			}
		}
	}
	return false
}

func ticketTest(t *testing.T) (*cli, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	return &cli{out: out, home: t.TempDir(), wd: "/w", paths: config.Paths{Dir: t.TempDir()}, getenv: func(string) string { return "" }}, out
}

// putTranscript puts a Claude transcript of session id under the fake home.
func putTranscript(t *testing.T, home, id string) {
	t.Helper()
	b, err := os.ReadFile("../../contract/fixtures/session-digest/claude/long.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, ".claude", "projects", "-w", id+".jsonl")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	_ = os.WriteFile(p, b, 0o600)
}

const ticketCodexID = "01a12345-6789-7abc-8def-0123456789ab"

// putCodexTranscript puts a Codex rollout of session id under the fake home.
func putCodexTranscript(t *testing.T, home, id string) string {
	t.Helper()
	b, err := os.ReadFile("../../internal/session/digest/testdata/codex/basic.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, ".codex", "sessions", "2026", "12", "17", "rollout-2026-12-17T10-00-00-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTicketWorkPrintsEarlierDigest(t *testing.T) {
	c, out := ticketTest(t)
	putTranscript(t, c.home, "s1")
	if err := c.ticket([]string{"new", "oversire-7", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := c.ticket([]string{"work", "OVERSIRE-7", "--session", "s2"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"OVERSIRE-7: this session (claude s2) is bound (work)", "Earlier sessions:", "new   claude s1",
		"Digest of session s1", "### Prompt"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	got, _ := c.ledger().Sessions("OVERSIRE-7")
	if len(got) != 2 {
		t.Fatal(got)
	}
}

func TestPrintDigestCodex(t *testing.T) {
	c, out := ticketTest(t)
	putCodexTranscript(t, c.home, ticketCodexID)
	if err := c.ledger().Add(session.TicketSession{Key: "OVERSIRE-7", Harness: "codex", Session: ticketCodexID,
		Machine: c.machine(), Cwd: c.wd, Role: "new", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := c.ticket([]string{"work", "OVERSIRE-7", "--session", "s2"}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"Earlier sessions:", "codex " + ticketCodexID, "Digest of session " + ticketCodexID + " (3 turns):",
		"### Prompt", "work on OVERSIRE-200: add a retry to the sync client",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
}

func TestTicketDoneCodex(t *testing.T) {
	c, out := ticketTest(t)
	closedPort(t, c)
	putCodexTranscript(t, c.home, ticketCodexID)
	agentEnv(c, map[string]string{"CODEX_THREAD_ID": ticketCodexID})
	if err := c.ticket([]string{"new", "A-1"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	dir := t.TempDir()
	if err := c.ticket([]string{"done", "A-1", "--out", dir}); err != nil {
		t.Fatal(err)
	}
	name := "codex-session-" + ticketCodexID + ".jsonl.gz"
	want := filepath.Join(dir, name) + "\t" + name + "\n"
	if !strings.HasPrefix(out.String(), want) {
		t.Fatalf("%q", out)
	}
	if items, _ := c.ledger().Items(ticketCodexID); len(items) != 0 {
		t.Fatal(items)
	}
}

func TestTicketWorkTranscriptElsewhere(t *testing.T) {
	c, out := ticketTest(t)
	_ = c.ledger().Add(session.TicketSession{Key: "A-1", Harness: "claude", Session: "s1", Machine: "far", Role: "new"})
	if err := c.ticket([]string{"work", "A-1", "--session", "s2"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ssh far oversire digest --harness claude --session s1") {
		t.Fatal(out)
	}
}

func TestTicketDoneUsesBoundKey(t *testing.T) {
	c, out := ticketTest(t)
	closedPort(t, c)
	putTranscript(t, c.home, "s1")
	_ = c.ticket([]string{"new", "A-1", "--session", "s1"})
	out.Reset()
	dir := t.TempDir()
	if err := c.ticket([]string{"done", "--session", "s1", "--out", dir}); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "claude-session-s1.jsonl.gz") + "\tclaude-session-s1.jsonl.gz\n"
	if !strings.HasPrefix(out.String(), want) {
		t.Fatalf("%q", out)
	}
	if items, _ := c.ledger().Items("s1"); len(items) != 0 {
		t.Fatal(items)
	}
}

func TestTicketDoneNoKeyTwoItems(t *testing.T) {
	c, _ := ticketTest(t)
	_ = c.ticket([]string{"new", "A-1", "--session", "s1"})
	_ = c.ticket([]string{"new", "B-2", "--session", "s1"})
	err := c.ticket([]string{"done", "--session", "s1"})
	var e *exitError
	if !errors.As(err, &e) || !strings.Contains(err.Error(), "A-1, B-2") {
		t.Fatal(err)
	}
}

func TestTicketSkillBody(t *testing.T) {
	c, out := ticketTest(t)
	_ = c.ticket([]string{"new", "A-1", "--session", "s1"})
	out.Reset()
	if err := c.ticket([]string{"skill", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Tickets of this session: A-1") {
		t.Fatal(out)
	}
	out.Reset()
	if err := c.ticket([]string{"skill", "spec"}); err != nil || !strings.Contains(out.String(), "## Changes") {
		t.Fatal(err, out)
	}
	if err := c.ticket([]string{"skill", "enrich"}); err == nil {
		t.Fatal("no error for enrich")
	}
	if err := c.ticket([]string{"work"}); err == nil {
		t.Fatal("no error without a key")
	}
}

func TestTicketPlanManyKeys(t *testing.T) {
	c, out := ticketTest(t)
	if err := c.ticket([]string{"plan", "a-1", "B-2", "a-1", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if items, _ := c.ledger().Items("s1"); !slices.Equal(items, []string{"A-1", "B-2"}) {
		t.Fatal(items)
	}
	if n := strings.Count(out.String(), "is bound (plan)"); n != 2 || strings.Contains(out.String(), "Digest of session") {
		t.Fatal(out)
	}
	if !strings.Contains(out.String(), "B-2: no earlier sessions on this machine") {
		t.Fatal(out)
	}
}

func TestTicketPlanBadKeyBindsNone(t *testing.T) {
	c, _ := ticketTest(t)
	var e *exitError
	if err := c.ticket([]string{"plan", "A-1", "nokey", "--session", "s1"}); !errors.As(err, &e) || e.code != 2 {
		t.Fatal(err)
	}
	if items, _ := c.ledger().Items("s1"); len(items) != 0 {
		t.Fatal(items)
	}
}

func TestTicketPlanTooManyKeys(t *testing.T) {
	c, _ := ticketTest(t)
	args := []string{"plan", "--session", "s1"}
	for i := 1; i <= 21; i++ {
		args = append(args, fmt.Sprintf("A-%d", i))
	}
	var e *exitError
	if err := c.ticket(args); !errors.As(err, &e) || e.code != 2 || !strings.Contains(err.Error(), "at most 20") {
		t.Fatal(err)
	}
}

func TestTicketWorkOneKey(t *testing.T) {
	c, _ := ticketTest(t)
	for _, verb := range []string{"work", "new"} {
		var e *exitError
		if err := c.ticket([]string{verb, "A-1", "B-2", "--session", "s1"}); !errors.As(err, &e) || e.code != 2 {
			t.Fatalf("%s: %v", verb, err)
		}
	}
}

func TestTicketGroom(t *testing.T) {
	c, out, _ := testCLI(t, "")
	book, _ := reviewDaemon(t, c)
	if err := c.ticket([]string{"groom", "trebi", "--session", "s9"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"key groom:TREBI is free", "Items with a live session: none."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	rt, key, working := "oversire", "groom:TREBI", session.PhaseWorking
	book.Apply(session.Patch{ID: "g1", Source: session.FromWire, Runtime: &rt, Key: &key, State: &working})
	err := c.ticket([]string{"groom", "trebi", "--session", "s9"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 1 || !strings.Contains(err.Error(), "A Groom session of TREBI runs") {
		t.Fatal(err)
	}
}

func TestTicketGroomNoDaemon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	closedPort(t, c)
	if err := c.ticket([]string{"groom", "TREBI"}); err != nil || !strings.Contains(out.String(), "No daemon answers") {
		t.Fatal(err, out)
	}
}

// closedPort points the config of c at a loopback port with no listener.
// It returns the data folder of the config.
func closedPort(t *testing.T, c *cli) string {
	t.Helper()
	dataDir := t.TempDir()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if err := c.paths.SaveConfig(config.Config{DataDir: dataDir, Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

// fakeDaemon serves h on a loopback port and points the config of c at it.
func fakeDaemon(t *testing.T, c *cli, h http.Handler) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	off := false
	if err := c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: port, Tailscale: &off}}); err != nil {
		t.Fatal(err)
	}
}

func TestTicketAppliedPosts(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got []event.Draft
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/events" {
			http.NotFound(w, r)
			return
		}
		var body wire.EventAppend
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body.Events...)
		_ = json.NewEncoder(w).Encode(wire.EventAppendResult{Accepted: len(body.Events), Head: 9})
	}))
	f := filepath.Join(t.TempDir(), "applied.json")
	_ = os.WriteFile(f, []byte(`[{"item":"TREBI-12","summary":"Merged into TREBI-10","payload":{"kind":"merge"}},
		{"item":"TREBI-14","summary":"Done: shipped","payload":{"kind":"done"}}]`), 0o600)
	if err := c.ticket([]string{"applied", "groom", "--file", f, "--project", "TREBI", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Kind != groom.KindGroomApplied || got[0].Session != "s1" || !strings.Contains(out.String(), "2 event rows written") {
		t.Fatal(got, out)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(bad, []byte(`[{"item":"nokey","summary":"x"}]`), 0o600)
	var e *exitError
	if err := c.ticket([]string{"applied", "groom", "--file", bad}); !errors.As(err, &e) || e.code != 2 || len(got) != 2 {
		t.Fatal(err, len(got))
	}
	closedPort(t, c)
	out.Reset()
	if err := c.ticket([]string{"applied", "groom", "--file", f, "--session", "s1"}); err != nil || !strings.Contains(out.String(), "No daemon answers") {
		t.Fatal(err, out)
	}
}

const appliedTwo = `[{"item":"TREBI-12","summary":"Merged into TREBI-10","payload":{"kind":"merge"}},
	{"item":"TREBI-14","summary":"Done: shipped","payload":{"kind":"done"}}]`

func TestTicketAppliedSpoolsWhenNoDaemon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	dataDir := closedPort(t, c)
	f := filepath.Join(t.TempDir(), "applied.json")
	_ = os.WriteFile(f, []byte(appliedTwo), 0o600)
	if err := c.ticket([]string{"applied", "groom", "--file", f, "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "2 event rows wait in the spool") {
		t.Fatal(out)
	}
	raw, err := os.ReadFile(events.SpoolPath(dataDir))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatal(string(raw))
	}
	for i, item := range []string{"TREBI-12", "TREBI-14"} {
		var d event.Draft
		if err := json.Unmarshal([]byte(lines[i]), &d); err != nil {
			t.Fatal(err)
		}
		if d.Item != item || d.Kind != groom.KindGroomApplied || !strings.HasPrefix(d.ID, "cli:groom:s1:"+item+":") {
			t.Fatalf("%+v", d)
		}
	}
	store := eventstest.Open(t, nil)
	if n, err := events.NewSpool(events.SpoolPath(dataDir)).Drain(context.Background(), store); n != 2 || err != nil {
		t.Fatal(n, err)
	}
}

func TestTicketAppliedDoesNotSpoolARefusal(t *testing.T) {
	c, _, _ := testCLI(t, "")
	dataDir := t.TempDir()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"bad"}`, http.StatusBadRequest)
	}))
	cfg, _, _ := c.paths.LoadConfig()
	cfg.DataDir = dataDir
	if err := c.paths.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "applied.json")
	_ = os.WriteFile(f, []byte(appliedTwo), 0o600)
	if err := c.ticket([]string{"applied", "groom", "--file", f, "--session", "s1"}); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(events.SpoolPath(dataDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refusal was spooled", err)
	}
}

func TestTicketSweepJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	reviewDaemon(t, c)
	root, wt := gitGroup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready", "--note", "Adds N."}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := c.ticket([]string{"sweep", "APP-1", "--json", "--root", root}); err != nil {
		t.Fatal(err)
	}
	var rep ticket.SweepReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err, out)
	}
	if !rep.Daemon || len(rep.Rows) != 1 {
		t.Fatalf("%+v", rep)
	}
	r := rep.Rows[0]
	if r.Key != "APP-1" || r.Group == "" || r.Review != review.ReviewReadyState || r.Signal != ticket.SignalReady {
		t.Fatalf("%+v", r)
	}
}

func TestTicketStop(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var posted []orders.WorkOrder
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(session.DaemonSessionsPage{Sessions: []session.DaemonSession{
				{ID: "s1", Machine: "mbp", Runtime: "orca", Workspace: "ws1", Terminal: "term-1", HarnessSession: "h1", State: session.PhaseWaiting},
				{ID: "cli:c1", Runtime: agent.RuntimeCLI, HarnessSession: "c1", State: session.PhaseWorking},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/orders":
			var o orders.WorkOrder
			if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			posted = append(posted, o)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"order": o})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/orders/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"state": orders.StateDone})
		default:
			http.NotFound(w, r)
		}
	}))
	if err := c.ticket([]string{"stop", "s1", "--session", "me"}); err != nil {
		t.Fatal(err)
	}
	if len(posted) != 1 || !strings.Contains(out.String(), "s1: stopped") {
		t.Fatal(posted, out)
	}
	o := posted[0]
	stop, ok := o.Payload.(session.StopPayload)
	if !ok || stop.Session.ID != "term-1" || stop.Session.Workspace.ID != "ws1" || o.Runtime != "orca" || o.Runner != "mbp" || !o.ExpiresAt.After(time.Now()) {
		t.Fatalf("%+v", o)
	}
	var e *exitError
	for _, args := range [][]string{{"stop", "c1"}, {"stop", "s1", "--session", "s1"}, {"stop", "h1", "--session", "h1"}, {"stop", "nope"}} {
		if err := c.ticket(args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(posted) != 1 {
		t.Fatal(len(posted))
	}
}

// stopDaemon serves the session list and the stop order of ticket stop.
func stopDaemon(t *testing.T, c *cli, list []session.DaemonSession) *[]orders.WorkOrder {
	t.Helper()
	posted := &[]orders.WorkOrder{}
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(session.DaemonSessionsPage{Sessions: list})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/orders":
			var o orders.WorkOrder
			if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			*posted = append(*posted, o)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"order": o})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/orders/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"state": orders.StateDone})
		default:
			http.NotFound(w, r)
		}
	}))
	return posted
}

func TestTicketStopRefusesSelf(t *testing.T) {
	list := []session.DaemonSession{
		{ID: "s1", Machine: "mbp", Runtime: "orca", Workspace: "ws1", Terminal: "term-1", HarnessSession: "h1", State: session.PhaseWaiting},
		{ID: "s2", Machine: "mbp", Runtime: "orca", Workspace: "ws2", Terminal: "term-2", HarnessSession: "h2", State: session.PhaseWaiting},
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
	}{
		{"pane", map[string]string{"ORCA_PANE_KEY": "s1"}, []string{"stop", "s1"}},
		{"terminal", map[string]string{"ORCA_TERMINAL_HANDLE": "term-1"}, []string{"stop", "s1"}},
		{"oversire session", map[string]string{"OVERSIRE_SESSION": "s1"}, []string{"stop", "s1"}},
		{"harness session", map[string]string{"CLAUDE_CODE_SESSION_ID": "h1"}, []string{"stop", "s1"}},
		{"session flag", map[string]string{"CLAUDE_CODE_SESSION_ID": "h1"}, []string{"stop", "h1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := testCLI(t, "")
			posted := stopDaemon(t, c, list)
			agentEnv(c, tc.env)
			err := c.ticket(tc.args)
			var e *exitError
			if !errors.As(err, &e) || e.code != 2 || !strings.Contains(err.Error(), "session of the caller") {
				t.Fatalf("%v", err)
			}
			if len(*posted) != 0 {
				t.Fatalf("posted %d stop orders", len(*posted))
			}
			out.Reset()
			if err := c.ticket([]string{"stop", "s2"}); err != nil {
				t.Fatal(err)
			}
			if len(*posted) != 1 || !strings.Contains(out.String(), "s2: stopped") {
				t.Fatal(*posted, out)
			}
		})
	}
}

func TestTicketStopForce(t *testing.T) {
	list := []session.DaemonSession{
		{ID: "s1", Machine: "mbp", Runtime: "orca", Workspace: "ws1", Terminal: "term-1", HarnessSession: "h1", State: session.PhaseWaiting},
		{ID: "cli:c1", Runtime: agent.RuntimeCLI, HarnessSession: "c1", State: session.PhaseWorking},
	}
	c, out, _ := testCLI(t, "")
	posted := stopDaemon(t, c, list)
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "s1"})
	if err := c.ticket([]string{"stop", "s1", "--force"}); err != nil {
		t.Fatal(err)
	}
	if len(*posted) != 1 || !strings.Contains(out.String(), "s1: stopped") {
		t.Fatal(*posted, out)
	}
	out.Reset()
	err := c.ticket([]string{"stop", "c1", "--force"})
	var e *exitError
	if !errors.As(err, &e) || e.code != 2 || !strings.Contains(err.Error(), "does not own this terminal") {
		t.Fatalf("%v", err)
	}
	if len(*posted) != 1 {
		t.Fatal(len(*posted))
	}
}

func TestTicketSweepShowsSelf(t *testing.T) {
	c, out, _ := testCLI(t, "")
	book, _ := reviewDaemon(t, c)
	root, _ := gitGroup(t)
	working, rt := session.PhaseWorking, "orca"
	k1, k2 := "work:APP-1", "work:APP-2"
	book.Apply(session.Patch{ID: "p1", Source: session.FromOrca, Runtime: &rt, Key: &k1, State: &working})
	book.Apply(session.Patch{ID: "p2", Source: session.FromOrca, Runtime: &rt, Key: &k2, State: &working})
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "p1"})
	if err := c.ticket([]string{"sweep", "APP-1", "APP-2", "--json", "--root", root}); err != nil {
		t.Fatal(err)
	}
	var rep ticket.SweepReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err, out)
	}
	if len(rep.Rows) != 2 || len(rep.Rows[0].Sessions) != 1 || !rep.Rows[0].Sessions[0].Self ||
		len(rep.Rows[1].Sessions) != 1 || rep.Rows[1].Sessions[0].Self {
		t.Fatalf("%+v", rep.Rows)
	}
	if !strings.Contains(out.String(), `"self": true`) || strings.Contains(out.String(), `"self": false`) {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := c.ticket([]string{"sweep", "APP-1", "APP-2", "--root", root}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	self := -1
	for _, line := range lines {
		f := strings.Fields(line)
		if slices.Contains(f, "SELF") {
			self = slices.Index(f, "SELF")
			break
		}
	}
	if self < 0 {
		t.Fatal(out.String())
	}
	saw := map[string]string{}
	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) > self && (f[0] == "APP-1" || f[0] == "APP-2") {
			saw[f[0]] = f[self]
		}
	}
	if saw["APP-1"] != "yes" || saw["APP-2"] != "-" {
		t.Fatalf("%v\n%s", saw, out.String())
	}
}

// turnsDaemon serves the worker A-1 and n turns for its session ws1, in pages of the requested limit.
func turnsDaemon(t *testing.T, c *cli, n int) {
	t.Helper()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/workers/A-1":
			_ = json.NewEncoder(w).Encode(worker.Record{Session: "ws1", Key: "work:A-1"})
		case "/v1/sessions/ws1/turns":
			after, _ := strconv.Atoi(r.URL.Query().Get("after"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			p := session.SessionTurnsPage{Turns: []session.SessionTurn{}}
			for seq := after + 1; seq <= n && len(p.Turns) < limit; seq++ {
				p.Turns = append(p.Turns, session.SessionTurn{Seq: seq, Role: session.RoleAssistant, Text: "turn"})
			}
			p.More = len(p.Turns) > 0 && p.Turns[len(p.Turns)-1].Seq < n
			_ = json.NewEncoder(w).Encode(p)
		default:
			http.NotFound(w, r)
		}
	}))
}

func doneWithWorker(t *testing.T, n int) (string, string) {
	t.Helper()
	c, out := ticketTest(t)
	turnsDaemon(t, c, n)
	putTranscript(t, c.home, "s1")
	_ = c.ticket([]string{"new", "A-1", "--session", "s1"})
	out.Reset()
	dir := t.TempDir()
	if err := c.ticket([]string{"done", "--session", "s1", "--out", dir}); err != nil {
		t.Fatal(err)
	}
	return dir, out.String()
}

func gzipLines(t *testing.T, p string) int {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(z)
	return bytes.Count(b, []byte("\n"))
}

func TestTicketDonePacksTheWorkerTurns(t *testing.T) {
	dir, out := doneWithWorker(t, 3)
	p := filepath.Join(dir, "A-1-worker-turns.jsonl.gz")
	if !strings.Contains(out, p+"\tA-1-worker-turns.jsonl.gz\n") || gzipLines(t, p) != 3 {
		t.Fatal(out)
	}
}

func TestTicketDoneReadsAllPages(t *testing.T) {
	dir, _ := doneWithWorker(t, 250)
	if n := gzipLines(t, filepath.Join(dir, "A-1-worker-turns.jsonl.gz")); n != 250 {
		t.Fatal(n)
	}
}

func TestTicketDoneWithoutAWorkerPacksOnlyTheTranscript(t *testing.T) {
	c, out := ticketTest(t)
	fakeDaemon(t, c, http.NotFoundHandler())
	putTranscript(t, c.home, "s1")
	_ = c.ticket([]string{"new", "A-1", "--session", "s1"})
	out.Reset()
	dir := t.TempDir()
	if err := c.ticket([]string{"done", "--session", "s1", "--out", dir}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "No worker turns for A-1") {
		t.Fatal(out)
	}
	if _, err := os.Stat(filepath.Join(dir, "A-1-worker-turns.jsonl.gz")); err == nil {
		t.Fatal("a worker file")
	}
}

func TestTicketDoneWithoutADaemonContinues(t *testing.T) {
	c, out := ticketTest(t)
	closedPort(t, c)
	putTranscript(t, c.home, "s1")
	_ = c.ticket([]string{"new", "A-1", "--session", "s1"})
	out.Reset()
	dir := t.TempDir()
	if err := c.ticket([]string{"done", "--session", "s1", "--out", dir}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "No worker turns for A-1") {
		t.Fatal(out)
	}
	if items, _ := c.ledger().Items("s1"); len(items) != 0 {
		t.Fatal("the ticket stays open", items)
	}
}

// agentEnv sets the env of c, for example an agent session or a terminal that Orca runs.
func agentEnv(c *cli, env map[string]string) {
	c.getenv = func(k string) string { return env[k] }
}

// claimDaemon runs a real server with the claim route on a loopback port and points the config of c at it.
func claimDaemon(t *testing.T, c *cli) *session.Book {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	off := false
	cfg := config.ServeConfig{Port: port, Tailscale: &off}
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &cfg}); err != nil {
		t.Fatal(err)
	}
	book := session.NewBook("mbp", "", nil, nil)
	info := func() notify.DaemonInfo {
		return notify.DaemonInfo{Machine: "mbp", Version: "test", Contract: fleet.DaemonContract}
	}
	srv := webserver.NewServer(cfg, info, nil, vendors.NewHints(10), book, nil)
	srv.Log = slog.New(slog.DiscardHandler)
	runner := orders.NewRunner(nil, nil, nil, time.Now).WithKeys(book)
	srv.Handle(webserver.NewClaimRoutes(runner, nil).Routes()...)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; ; i++ {
		resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/v1/whoami")
		if err == nil {
			resp.Body.Close()
			break
		}
		if i == 50 {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return book
}

func orcaPane(book *session.Book, id string) {
	book.Apply(session.Patch{ID: id, Source: session.FromHook, Runtime: ptr(agent.RuntimeOrca), Harness: ptr("claude")})
}

func ptr[T any](v T) *T { return &v }

func TestTicketNewClaimsThePane(t *testing.T) {
	c, out := ticketTest(t)
	book := claimDaemon(t, c)
	orcaPane(book, "t1:l1")
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1", "CLAUDE_CODE_SESSION_ID": "s1"})
	if err := c.ticket([]string{"new", "A-1"}); err != nil {
		t.Fatal(err)
	}
	if s, ok := book.ByKey(agent.RuntimeOrca, "work:A-1"); !ok || s.ID != "t1:l1" {
		t.Fatalf("book key: %+v %v", s, ok)
	}
	if !strings.Contains(out.String(), "A-1: Work in OverSire uses this session (key work:A-1).\n") {
		t.Fatal(out)
	}
}

func TestTicketNewClaimsTheCodexPane(t *testing.T) {
	c, out := ticketTest(t)
	book := claimDaemon(t, c)
	orcaPane(book, "t1:l1")
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1", "CODEX_THREAD_ID": "x1"})
	if err := c.ticket([]string{"new", "A-1"}); err != nil {
		t.Fatal(err)
	}
	if s, ok := book.ByKey(agent.RuntimeOrca, "work:A-1"); !ok || s.ID != "t1:l1" {
		t.Fatalf("book key: %+v %v", s, ok)
	}
	if !strings.Contains(out.String(), "this session (codex x1) is bound") {
		t.Fatal(out)
	}
	out.Reset()
	if err := c.ticket([]string{"skill"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Harness: codex. Session: x1.") || !strings.Contains(out.String(), "Tickets of this session: A-1") {
		t.Fatal(out)
	}
}

func TestTicketClaimRefusesAnotherCodexSession(t *testing.T) {
	c, out := ticketTest(t)
	book := claimDaemon(t, c)
	orcaPane(book, "t1:l1")
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1", "CODEX_THREAD_ID": "x1"})
	if err := c.ticket([]string{"work", "A-1", "--session", "s9"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "the session id is not the id of this terminal") {
		t.Fatal(out)
	}
	if _, ok := book.ByKey(agent.RuntimeOrca, "work:A-1"); ok {
		t.Fatal("claimed")
	}
}

func TestTicketWorkOpenCodeDoesNotClaim(t *testing.T) {
	c, out := ticketTest(t)
	book := claimDaemon(t, c)
	orcaPane(book, "t1:l1")
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1", "OPENCODE_SESSION_ID": "ses_1"})
	if err := c.ticket([]string{"work", "A-1"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"this session (opencode ses_1) is bound", "OpenCode does not give its Orca pane"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("no %q in %q", want, out.String())
		}
	}
	if s, ok := book.ByKey(agent.RuntimeOrca, "work:A-1"); ok {
		t.Fatalf("claimed %+v", s)
	}
}

func TestTicketClaimTellsWhereTheKeyMoved(t *testing.T) {
	c, out := ticketTest(t)
	book := claimDaemon(t, c)
	orcaPane(book, "t0:l0")
	orcaPane(book, "t1:l1")
	if _, err := book.Claim("t0:l0", "work:A-1"); err != nil {
		t.Fatal(err)
	}
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1"})
	if err := c.ticket([]string{"work", "A-1", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "(key work:A-1). The key moved from t0:l0.\n") {
		t.Fatal(out)
	}
}

func TestTicketPlanOneKeyClaimsWork(t *testing.T) {
	c, _ := ticketTest(t)
	book := claimDaemon(t, c)
	orcaPane(book, "t1:l1")
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1"})
	if err := c.ticket([]string{"plan", "A-1", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if s, ok := book.ByKey(agent.RuntimeOrca, "work:A-1"); !ok || s.ID != "t1:l1" {
		t.Fatalf("book key: %+v %v", s, ok)
	}
}

func TestTicketPlanManyKeysClaimsNone(t *testing.T) {
	c, _ := ticketTest(t)
	calls := 0
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1"})
	if err := c.ticket([]string{"plan", "A-1", "B-2", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("%d daemon calls", calls)
	}
}

func TestTicketBindClaimFailsSoft(t *testing.T) {
	jsonNotFound := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no session"}`))
	})
	for _, tc := range []struct {
		name  string
		serve func(t *testing.T, c *cli)
		want  string
	}{
		{"no daemon", func(t *testing.T, c *cli) { closedPort(t, c) }, "A-1: no daemon answers, so OverSire does not link this session.\n"},
		{"unknown session", func(t *testing.T, c *cli) { fakeDaemon(t, c, jsonNotFound) },
			"A-1: the daemon does not know this session yet, so OverSire does not link it.\n"},
		{"old daemon", func(t *testing.T, c *cli) { fakeDaemon(t, c, http.NotFoundHandler()) },
			"A-1: the daemon is too old to link this session. Run: oversire update\n"},
		{"old daemon with the sessions route", func(t *testing.T, c *cli) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /v1/sessions/{id}", func(http.ResponseWriter, *http.Request) {})
			fakeDaemon(t, c, mux)
		}, "A-1: the daemon is too old to link this session. Run: oversire update\n"},
		{"conflict", func(t *testing.T, c *cli) {
			fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				webserver.WriteError(w, http.StatusConflict, "OverSire cannot type into this terminal.")
			}))
		}, "A-1: OverSire does not link this session: OverSire cannot type into this terminal.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out := ticketTest(t)
			tc.serve(t, c)
			agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1"})
			if err := c.ticket([]string{"new", "A-1", "--session", "s1"}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("no %q in\n%s", tc.want, out)
			}
			if got, _ := c.ledger().Sessions("A-1"); len(got) != 1 {
				t.Fatalf("ledger %v", got)
			}
		})
	}
}

func TestTicketBindSkipsWithoutAgentEnv(t *testing.T) {
	c, out := ticketTest(t)
	calls := 0
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	if err := c.ticket([]string{"new", "A-1", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 || !strings.Contains(out.String(), "A-1: this terminal is not an Orca or OverSire session") {
		t.Fatalf("%d calls\n%s", calls, out)
	}
}

func TestTicketBindSkipsAnotherSession(t *testing.T) {
	c, out := ticketTest(t)
	calls := 0
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1", "CLAUDE_CODE_SESSION_ID": "s1"})
	if err := c.ticket([]string{"new", "A-1", "--session", "s2"}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 || !strings.Contains(out.String(), "does not link it") {
		t.Fatalf("%d calls\n%s", calls, out)
	}
}

// With no app, the skill still loads. It tells that the review mode is unknown, and the text is the local text.
func TestTicketSkillNoApp(t *testing.T) {
	c, out := ticketTest(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if err := c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
	if err := c.ticket([]string{"skill", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Folder: /w.\n"+ticket.UnknownReviewLine+"\n") {
		t.Fatal(out)
	}
	if strings.Contains(out.String(), "pull request mode") {
		t.Fatal(out)
	}
	out.Reset()
	if err := c.ticket([]string{"skill", "ship"}); err != nil || !strings.Contains(out.String(), "a local merge and Done") {
		t.Fatal(err, out)
	}
}

// OVERSIRE-789: an app before the rename sends only landMerges. The ship body still merges.
func TestTicketSkillOldAppAnswer(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.home, c.wd = t.TempDir(), "/w"
	app := appDaemon(t, c)
	app.answer = func(call appCall) coreapp.AppCallResult {
		b := []byte(`{"project":"BIG","mode":"pr","effective":"pr","detected":"","repos":[],"merge":"squash","landMerges":true,"cleanup":true,"line":"x"}`)
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "x", Data: b}
	}
	if err := c.ticket([]string{"skill", "ship"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "review merge <KEY> --remove-group") || strings.Contains(out.String(), "--ci-only") {
		t.Fatal(out)
	}
}

// The app tells the mode. The skill prints its line and follows the mode.
func TestTicketSkillReviewLine(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.home, c.wd = t.TempDir(), "/w"
	app := appDaemon(t, c)
	line := "- Review: pull request. Base: dev. Merge: squash. Ship merges: yes."
	app.answer = func(call appCall) coreapp.AppCallResult {
		b, _ := json.Marshal(settings.ProjectReview{Project: "BIG", Mode: "pr", Effective: "pr", Merge: "squash", ShipMerges: true, Cleanup: true,
			Repos: []settings.ProjectReviewRepo{{Folder: "big-timer", Base: "dev"}}, Line: line})
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: line, Data: b}
	}
	if err := c.ticket([]string{"new", "BIG-3", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := c.ticket([]string{"skill", "work", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "opens a ready PR into dev.") {
		t.Fatal(out)
	}
	if a := app.args(t); a["key"] != "BIG-3" || a["dirs"].([]any)[0] != "/w" {
		t.Fatal(a)
	}
	out.Reset()
	if err := c.ticket([]string{"skill", "--session", "s1"}); err != nil || !strings.Contains(out.String(), "Folder: /w.\n"+line+"\n- Tickets of this session: BIG-3.") {
		t.Fatal(err, out)
	}
}
