package session_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

func TestApprovalFixturesDecode(t *testing.T) {
	contracttest.RoundTrip[session.ApprovalSettings](t, "approval-settings")
	contracttest.RoundTrip[session.ApprovalActivity](t, "approval-activity")
	contracttest.RoundTrip[session.KeepGoingSwitch](t, "keep-going-switch")
	for _, name := range []string{"turn-keep-going.json", "turn-keep-going-stopped.json"} {
		data := contracttest.Fixtures(t, "daemon-question")[name]
		var q session.DaemonQuestion
		if err := app.Decode(data, &q); err != nil || q.KeepGoing == nil {
			t.Fatalf("%s: %v %+v", name, err, q.KeepGoing)
		}
		out, _ := json.Marshal(q)
		contracttest.SameJSON(t, name, data, out)
	}
	data := contracttest.Fixtures(t, "daemon-session")["keep-going.json"]
	var s session.DaemonSession
	if err := app.Decode(data, &s); err != nil || s.Auto == nil || !s.Auto.KeepGoing || s.Auto.Allowed != 41 {
		t.Fatalf("session: %v %+v", err, s.Auto)
	}
	out, _ := json.Marshal(s)
	contracttest.SameJSON(t, "keep-going.json", data, out)
}

func TestApprovalEventFixtures(t *testing.T) {
	cat, err := event.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{session.KindApprovalAllowed, session.KindApprovalHeld, session.KindKeepGoingAnswered, session.KindKeepGoingSkipped} {
		if _, ok := cat[kind]; !ok {
			t.Errorf("%s is not in the catalog", kind)
		}
	}
}

func TestDefaultsMatchFixture(t *testing.T) {
	want := contracttest.Fixtures(t, "approval-settings")["defaults.json"]
	got, _ := json.Marshal(session.DefaultApprovalSettings())
	contracttest.SameJSON(t, "defaults", want, got)
	if err := session.DefaultApprovalSettings().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidate(t *testing.T) {
	cases := map[string]func(*session.ApprovalSettings){
		"afterSec": func(s *session.ApprovalSettings) { s.KeepGoing.AfterSec = 60 },
		"limit":    func(s *session.ApprovalSettings) { s.KeepGoing.Limit = 2 },
		"empty":    func(s *session.ApprovalSettings) { s.KeepGoing.Reply = "" },
		"long":     func(s *session.ApprovalSettings) { s.KeepGoing.Reply = strings.Repeat("é", 501) },
		"newline":  func(s *session.ApprovalSettings) { s.KeepGoing.Reply = "a\nb" },
		"return":   func(s *session.ApprovalSettings) { s.KeepGoing.Reply = "a\rb" },
	}
	for name, f := range cases {
		s := session.DefaultApprovalSettings()
		f(&s)
		if s.Validate() == nil {
			t.Errorf("%s: no error", name)
		}
	}
	ok := session.DefaultApprovalSettings()
	ok.KeepGoing.AfterSec, ok.KeepGoing.Limit, ok.KeepGoing.Reply = 0, 0, strings.Repeat("é", 500)
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateAfterLimit(t *testing.T) {
	base := func() session.ApprovalSettings {
		s := session.DefaultApprovalSettings()
		s.AfterLimit = &session.AfterLimitSettings{On: true, WaitSec: 60, Text: "continue", Cap: 3}
		return s
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*session.ApprovalSettings){
		"wait": func(s *session.ApprovalSettings) { s.AfterLimit.WaitSec = 45 },
		"cap":  func(s *session.ApprovalSettings) { s.AfterLimit.Cap = 2 },
		"text": func(s *session.ApprovalSettings) { s.AfterLimit.Text = "a\nb" },
		"long": func(s *session.ApprovalSettings) { s.AfterLimit.Text = strings.Repeat("é", 501) },
		"none": func(s *session.ApprovalSettings) { s.AfterLimit.Text = "" },
	}
	for name, f := range bad {
		s := base()
		f(&s)
		if s.Validate() == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if got := session.DefaultApprovalSettings().LimitResume(); !got.On || got.WaitSec != 60 || got.Text != "continue" || got.Cap != 3 {
		t.Fatalf("defaults %+v", got)
	}
}

func TestRuleAndGroupSwitches(t *testing.T) {
	s := session.DefaultApprovalSettings()
	if !s.Rules.On(session.RuleWorktreeBash) || s.Rules.On(session.RuleAllBash) || s.Rules.On("other") {
		t.Fatal("rules")
	}
	if !s.AlwaysAsk.On(session.GroupPush) || !s.AlwaysAsk.On("other") {
		t.Fatal("groups: an unknown group asks")
	}
	s.AlwaysAsk.System = false
	if s.AlwaysAsk.On(session.GroupSystem) {
		t.Fatal("system is off")
	}
	for _, r := range session.ApprovalRuleList {
		if r.Title() == string(r) {
			t.Errorf("no title for %s", r)
		}
	}
	for _, g := range session.AskGroupList {
		if g.Title() == string(g) {
			t.Errorf("no title for %s", g)
		}
	}
}

func TestArtifactFixtures(t *testing.T) {
	contracttest.RoundTrip[session.SessionAccount](t, "session-account")
}

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[session.DaemonSession](t, "daemon-session")
	contracttest.RoundTrip[session.DaemonSessionsPage](t, "daemon-sessions-page")
	contracttest.RoundTrip[session.DaemonQuestion](t, "daemon-question")
	contracttest.RoundTrip[session.DaemonQuestionsPage](t, "daemon-questions-page")
	contracttest.RoundTrip[session.QuestionView](t, "question-view")
	contracttest.RoundTrip[session.MachineSessions](t, "machine-sessions")
	contracttest.RoundTrip[session.QuestionRow](t, "question-row")
	contracttest.RoundTrip[session.SessionSummary](t, "session-summary")
	contracttest.RoundTrip[session.DaemonAnswerResult](t, "daemon-answer-result")
	contracttest.RoundTrip[session.SessionAsk](t, "session-ask")
	contracttest.RoundTrip[session.SessionHandover](t, "session-handover")
	contracttest.RoundTrip[session.SessionAskReply](t, "session-ask-reply")
	contracttest.RoundTrip[session.DaemonRuntimesPage](t, "daemon-runtimes-page")
	contracttest.RoundTrip[session.RuntimeAgentsPage](t, "runtime-agents-page")
	contracttest.RoundTrip[session.DaemonReposPage](t, "daemon-repos-page")
	contracttest.RoundTrip[session.DaemonWorkspacesPage](t, "daemon-workspaces-page")
	contracttest.RoundTrip[session.WorkspaceRemove](t, "workspace-remove")
	contracttest.RoundTrip[session.RuntimePair](t, "runtime-pair")
	contracttest.RoundTrip[session.WorkspaceRemoval](t, "workspace-removal")
	contracttest.RoundTrip[session.WorkspaceFiles](t, "workspace-files")
	contracttest.RoundTrip[session.WorkspaceFilesResult](t, "workspace-files-result")
	contracttest.RoundTrip[session.HookSettings](t, "hook-settings")
}

func TestSessionSubject(t *testing.T) {
	s := session.SessionSubject(session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "orca", ID: "mbp"}, ID: "wt-cloud-88"}, ID: "tab-2:leaf-1"})
	out, _ := json.Marshal(s)
	want := `{"kind":"session","ref":{"workspace":{"account":{"provider":"orca","id":"mbp"},"id":"wt-cloud-88"},"id":"tab-2:leaf-1"}}`
	if string(out) != want {
		t.Fatalf("got %s", out)
	}
}

func TestHookEnvIsStrict(t *testing.T) {
	var e session.HookEnv
	if err := app.Decode([]byte(`{"paneKey":"tab-1:leaf-1","terminalHandle":"term_7f3a9c21","ppid":4211}`), &e); err != nil {
		t.Fatal(err)
	}
	if e.PaneKey != "tab-1:leaf-1" || e.PPID != 4211 {
		t.Fatalf("got %+v", e)
	}
	if err := app.Decode([]byte(`{"pane":"x"}`), &e); err == nil {
		t.Fatal("an unknown field must fail")
	}
}

func TestSessionAsk(t *testing.T) {
	no := false
	cases := []struct {
		a       session.SessionAsk
		ok      bool
		timeout time.Duration
		prompt  string
	}{
		{session.SessionAsk{Text: "why?"}, true, 180 * time.Second, "why?\n" + session.AskReadOnlyLine},
		{session.SessionAsk{Text: "why?\n", TimeoutSec: 900, ReadOnly: &no}, true, 600 * time.Second, "why?\n"},
		{session.SessionAsk{Text: " \n"}, false, 0, ""},
		{session.SessionAsk{Text: strings.Repeat("é", session.MaxAskText+1)}, false, 0, ""},
		{session.SessionAsk{Text: "x", TimeoutSec: -1}, false, 0, ""},
	}
	for i, c := range cases {
		if err := c.a.Check(); (err == nil) != c.ok {
			t.Errorf("%d: check %v", i, err)
		}
		if c.ok && (c.a.Timeout() != c.timeout || c.a.Prompt() != c.prompt) {
			t.Errorf("%d: %v %q", i, c.a.Timeout(), c.a.Prompt())
		}
	}
}

func TestDaemonSessionRef(t *testing.T) {
	r := session.DaemonSession{Runtime: "orca", Workspace: "w", ID: "t", Terminal: "h"}.Ref()
	if r.Workspace.Account != (vendors.AccountID{Provider: "orca", ID: "local"}) || r.Workspace.ID != "w" || r.ID != "t" {
		t.Fatalf("%+v", r)
	}
}

func TestDaemonSessionEvent(t *testing.T) {
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	s := session.DaemonSession{ID: "s1", Runtime: "orca", Harness: "claude", Cwd: "/x/app", State: session.PhaseWaiting}
	ev := s.Event("e1", "mini", "changed", at)
	acct := vendors.AccountID{Provider: "orca", ID: "mini"}
	if ev.ID != "e1" || ev.Schema != 1 || ev.Provider != "orca" || ev.Account != acct || ev.Kind != "session" || ev.Action != "changed" || !ev.At.Equal(at) {
		t.Fatalf("%+v", ev)
	}
	if *ev.Summary != (vendors.EventSummary{Title: "app", Status: "waiting", Actor: "claude"}) {
		t.Fatalf("%+v", ev.Summary)
	}
	want := session.SessionSubject(session.SessionRef{Workspace: session.WorkspaceRef{Account: acct, ID: "/x/app"}, ID: "s1"})
	if string(ev.Subject.Ref) != string(want.Ref) || ev.Subject.Kind != "session" {
		t.Fatalf("%s", ev.Subject.Ref)
	}
	s.Workspace, s.Repo = "wt", "cloud"
	ev = s.Event("e2", "mini", "changed", at)
	if ev.Summary.Title != "cloud" || !strings.Contains(string(ev.Subject.Ref), `"id":"wt"`) {
		t.Fatalf("%+v %s", ev.Summary, ev.Subject.Ref)
	}
}

func TestDaemonSessionAccount(t *testing.T) {
	f := contracttest.Fixtures(t, "daemon-session")
	var with, without session.DaemonSession
	if err := app.Decode(f["with-account.json"], &with); err != nil {
		t.Fatal(err)
	}
	if err := app.Decode(f["cli-done.json"], &without); err != nil {
		t.Fatal(err)
	}
	if with.Account != "claude-7c1e9a40b25d3f8e3f2a" || without.Account != "" {
		t.Fatalf("account %q and %q", with.Account, without.Account)
	}
}

func TestCheckEnv(t *testing.T) {
	ok := session.LaunchRequest{Env: map[string]string{"A": "x"}, EnvSecrets: map[string]agent.AgentSecretRef{"B": {Agent: "claude", Scope: agent.AgentSecretShared}}}
	if err := ok.CheckEnv(); err != nil {
		t.Fatal(err)
	}
	if got := ok.EnvKeys(); strings.Join(got, ",") != "A,B" {
		t.Fatal(got)
	}
	bad := []session.LaunchRequest{
		{Env: map[string]string{"OVERSIRE_X": "1"}},
		{Env: map[string]string{"A": strings.Repeat("x", agent.MaxEnvValue+1)}},
		{Env: map[string]string{"A": "1"}, EnvSecrets: map[string]agent.AgentSecretRef{"A": {Agent: "c", Scope: "shared"}}},
		{EnvSecrets: map[string]agent.AgentSecretRef{"A": {Agent: "c"}}},
	}
	for i, r := range bad {
		err := r.CheckEnv()
		if err == nil {
			t.Errorf("%d: no error", i)
		} else if strings.Contains(err.Error(), "xxx") {
			t.Errorf("%d: the error holds the value", i)
		}
	}
}

func TestLaunchRequestLogsNoValue(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	r := session.LaunchRequest{Repo: "/r", Agent: "claude", Prompt: "do it", Tab: &session.LaunchTab{Key: "epic:e1", Title: "DIS · Discovery v0"}, WorkDir: "/r/.wt/k-1",
		Env: map[string]string{"TOKEN": "s3cr3t-value"}, EnvSecrets: map[string]agent.AgentSecretRef{"KEY": {Agent: "claude", Scope: "shared"}}}
	log.Info("launch", "req", r, "set", agent.AgentSecretSet{Value: "s3cr3t-value"}, "values", agent.AgentSecretValues{Env: map[string]string{"K": "s3cr3t-value"}})
	out := buf.String()
	if strings.Contains(out, "s3cr3t-value") || strings.Contains(out, "do it") || !strings.Contains(out, `"envKeys":["KEY","TOKEN"]`) ||
		!strings.Contains(out, `"tab":"epic:e1"`) || !strings.Contains(out, `"workDir":"/r/.wt/k-1"`) {
		t.Fatal(out)
	}
	buf.Reset()
	log.Info("launch", "req", session.LaunchRequest{Repo: "/r", Agent: "claude"})
	if out = buf.String(); strings.Contains(out, `"tab"`) || strings.Contains(out, `"workDir"`) {
		t.Fatalf("a request with no tab logs tab fields: %s", out)
	}
}

func frameRoundTrip(t *testing.T, kind string, decode func([]byte) (session.Message, error)) {
	t.Helper()
	for name, data := range contracttest.Fixtures(t, kind) {
		m, err := decode(data)
		if err != nil {
			t.Fatalf("%s/%s: %v", kind, name, err)
		}
		if _, ok := m.(session.Unknown); ok {
			t.Fatalf("%s/%s: unknown type", kind, name)
		}
		out, err := session.Encode(m)
		if err != nil {
			t.Fatal(err)
		}
		contracttest.SameJSON(t, kind+"/"+name, data, out)
	}
}

func TestStreamFixtures(t *testing.T) {
	frameRoundTrip(t, "stream-client-frame", session.DecodeClientFrame)
	frameRoundTrip(t, "stream-daemon-frame", session.DecodeDaemonFrame)
	contracttest.RoundTrip[session.SessionTurn](t, "session-turn")
	contracttest.RoundTrip[session.SessionTurnsPage](t, "session-turns-page")
}

func TestClientFrameIsStrict(t *testing.T) {
	for _, in := range []string{`{"type":"shell"}`, `{"type":"ack","seq":1,"x":2}`, `{"seq":1}`} {
		if _, err := session.DecodeClientFrame([]byte(in)); err == nil {
			t.Fatalf("%s: no error", in)
		}
	}
}

func TestBinaryFrame(t *testing.T) {
	b := session.EncodeBinary(session.OpOutput, 0x0102030405060708, []byte("hi"))
	if !bytes.Equal(b[:9], []byte{2, 1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Fatalf("header %v", b[:9])
	}
	op, seq, data, err := session.DecodeBinary(b)
	if err != nil || op != session.OpOutput || seq != 0x0102030405060708 || string(data) != "hi" {
		t.Fatalf("got %v %x %q %v", op, seq, data, err)
	}
	if _, _, _, err := session.DecodeBinary([]byte{1, 0}); err == nil {
		t.Fatal("short frame decoded")
	}
	if _, _, _, err := session.DecodeBinary(make([]byte, 9)); err == nil {
		t.Fatal("op 0 decoded")
	}
}

func TestHookSettingsWithoutVerifyRedirect(t *testing.T) {
	files := contracttest.Fixtures(t, "hook-settings")
	var old, set session.HookSettings
	if err := app.Decode(files["on.json"], &old); err != nil {
		t.Fatal(err)
	}
	if old.VerifyRedirect != nil {
		t.Fatal("on.json has no verifyRedirect")
	}
	if err := app.Decode(files["verify.json"], &set); err != nil || set.VerifyRedirect == nil || *set.VerifyRedirect {
		t.Fatalf("verify.json: %v %+v", err, set)
	}
}

func TestLaunchRequestFixtures(t *testing.T) {
	for name, data := range contracttest.Fixtures(t, "launch-request") {
		var r session.LaunchRequest
		if err := app.Decode(data, &r); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, _ := json.Marshal(r)
		contracttest.SameJSON(t, name, data, out)
	}
}

// OVERSIRE-1087: the key of a plan session of many items decodes and matches the key pattern of the contract.
func TestLaunchRequestPlanManyKey(t *testing.T) {
	var r session.LaunchRequest
	if err := app.Decode(contracttest.Fixtures(t, "launch-request")["plan-many.json"], &r); err != nil {
		t.Fatal(err)
	}
	if r.Key != "plan:CAR-165+CAR-166+CAR-167+CAR-168" || !r.InPlace {
		t.Fatalf("%+v", r)
	}
	for name, typ := range map[string]string{"actions.json": "LaunchRequest", "daemon.json": "DaemonSession"} {
		schema, err := os.ReadFile(filepath.Join("..", "..", "contract", "schema", name))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Defs map[string]struct {
				Properties map[string]struct{ Pattern string } `json:"properties"`
			} `json:"$defs"`
		}
		if err := json.Unmarshal(schema, &doc); err != nil {
			t.Fatal(err)
		}
		if pattern := doc.Defs[typ].Properties["key"].Pattern; !regexp.MustCompile("^(?:" + pattern + ")$").MatchString(r.Key) {
			t.Errorf("%s: %q does not match %s", name, r.Key, pattern)
		}
	}
}

func TestWorkspaceNameDefaults(t *testing.T) {
	r := session.LaunchRequest{Item: &session.ItemRef{Key: "ENG-4", URL: "https://x/ENG-4"}}
	if r.WorkspaceName() != "ENG-4" || r.WorkspaceNote() != "https://x/ENG-4" {
		t.Fatal(r.WorkspaceName(), r.WorkspaceNote())
	}
	r.Name, r.Note = "n", "m"
	if r.WorkspaceName() != "n" || r.WorkspaceNote() != "m" {
		t.Fatal("explicit values lost")
	}
}

func TestChangedPathsFixtures(t *testing.T) {
	for name, data := range contracttest.Fixtures(t, "changed-paths") {
		var p session.ChangedPaths
		if err := app.Decode(data, &p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, _ := json.Marshal(p)
		contracttest.SameJSON(t, name, data, out)
	}
}

func TestNewItemPaths(t *testing.T) {
	var item session.ItemRef
	if err := json.Unmarshal(contracttest.Fixtures(t, "changed-paths")["item.json"], &struct {
		Subject *struct {
			Ref *session.ItemRef `json:"ref"`
		} `json:"subject"`
	}{Subject: &struct {
		Ref *session.ItemRef `json:"ref"`
	}{Ref: &item}}); err != nil {
		t.Fatal(err)
	}
	many := make([]string, 0, 600)
	for i := range 600 {
		many = append(many, fmt.Sprintf("f%03d", i))
	}
	p := session.NewItemPaths(item, append([]string{"b", "a", "b"}, many...), time.Unix(0, 0))
	if p.ID != "ocral/b1f0c2d4/7c21" {
		t.Errorf("id %q", p.ID)
	}
	if len(p.Paths) != session.MaxChangedPaths || p.Paths[0] != "a" || p.Paths[1] != "b" {
		t.Errorf("paths %v", p.Paths[:3])
	}
}
