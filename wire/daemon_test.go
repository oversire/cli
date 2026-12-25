package wire

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func roundTrip[T any](t *testing.T, kind string) {
	t.Helper()
	for name, data := range fixtures(t, kind) {
		var v T
		if err := Decode(data, &v); err != nil {
			t.Fatalf("%s/%s: %v", kind, name, err)
		}
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		sameJSON(t, kind+"/"+name, data, out)
	}
}

func TestDaemonFixtures(t *testing.T) {
	roundTrip[DaemonSession](t, "daemon-session")
	roundTrip[CleanupLine](t, "cleanup-line")
	roundTrip[NewSession](t, "new-session")
	roundTrip[SessionOptions](t, "session-options")
	roundTrip[GroupWorktrees](t, "group-worktrees")
	roundTrip[AppCall](t, "app-call")
	roundTrip[AppCallResult](t, "app-call-result")
	roundTrip[AppOpenState](t, "app-open-state")
	roundTrip[AppOpenSettings](t, "app-open-settings")
	roundTrip[AppOpenRequest](t, "app-open-request")
	roundTrip[DaemonSessionsPage](t, "daemon-sessions-page")
	roundTrip[AgentModels](t, "agent-models")
	roundTrip[DaemonQuestion](t, "daemon-question")
	roundTrip[DaemonQuestionsPage](t, "daemon-questions-page")
	roundTrip[QuestionView](t, "question-view")
	roundTrip[MachineSessions](t, "machine-sessions")
	roundTrip[QuestionRow](t, "question-row")
	roundTrip[SessionSummary](t, "session-summary")
	roundTrip[DaemonAnswerResult](t, "daemon-answer-result")
	roundTrip[DaemonInfo](t, "daemon-info")
	roundTrip[OpenRouteFrame](t, "open-route-frame")
	roundTrip[AppPresence](t, "app-presence")
	roundTrip[OpenRequest](t, "open-request")
	roundTrip[OpenResult](t, "open-result")
	roundTrip[Group](t, "group")
	roundTrip[WebSession](t, "web-session")
	roundTrip[WebPair](t, "web-pair")
	roundTrip[WebCode](t, "web-code")
	roundTrip[WebDevicesPage](t, "web-devices-page")
	roundTrip[WebHTTPS](t, "web-https")
	roundTrip[GroupInvite](t, "group-invite")
	roundTrip[JoinRequest](t, "join-request")
	roundTrip[JoinPending](t, "join-pending")
	roundTrip[JoinResult](t, "join-result")
	roundTrip[ProviderEvent](t, "provider-event")
	roundTrip[SessionAsk](t, "session-ask")
	roundTrip[SessionHandover](t, "session-handover")
	roundTrip[SessionAskReply](t, "session-ask-reply")
	roundTrip[DaemonRuntimesPage](t, "daemon-runtimes-page")
	roundTrip[RuntimeAgentsPage](t, "runtime-agents-page")
	roundTrip[DaemonReposPage](t, "daemon-repos-page")
	roundTrip[DaemonWorkspacesPage](t, "daemon-workspaces-page")
	roundTrip[WorkspaceRemove](t, "workspace-remove")
	roundTrip[RuntimePair](t, "runtime-pair")
	roundTrip[WorkspaceRemoval](t, "workspace-removal")
	roundTrip[WorkspaceFiles](t, "workspace-files")
	roundTrip[WorkspaceFilesResult](t, "workspace-files-result")
	roundTrip[LeaseRequest](t, "lease-request")
	roundTrip[Lease](t, "lease")
	roundTrip[AgentSecretSet](t, "agent-secret-set")
	roundTrip[AgentSecretList](t, "agent-secret-list")
	roundTrip[AgentSecretResolve](t, "agent-secret-resolve")
	roundTrip[AgentSecretValues](t, "agent-secret-values")
	roundTrip[HookSettings](t, "hook-settings")
	roundTrip[VendorRunArgs](t, "vendor-run-args")
	roundTrip[VendorRunOutput](t, "vendor-run-output")
	roundTrip[VendorCLIRow](t, "vendor-cli-row")
	roundTrip[VendorSkillArgs](t, "vendor-skill-args")
	roundTrip[VendorSkillOutput](t, "vendor-skill-output")
	roundTrip[VendorActionArgs](t, "vendor-action-args")
	roundTrip[VendorAccountAddArgs](t, "vendor-account-add-args")
	roundTrip[VendorAccountRow](t, "vendor-account-row")
	roundTrip[VendorChange](t, "vendor-change")
	roundTrip[VendorAccountsSync](t, "vendor-accounts-sync")
	roundTrip[VendorDataState](t, "vendor-data-state")
	roundTrip[VendorRefresh](t, "vendor-refresh")
	roundTrip[VendorRefreshAnswer](t, "vendor-refresh-answer")
	roundTrip[VendorAccountsSyncResult](t, "vendor-accounts-sync-result")
	roundTrip[ProjectReview](t, "project-review")
	roundTrip[ProjectLinks](t, "project-links")
	roundTrip[ProjectRunbooks](t, "project-runbooks")
	roundTrip[ActionRequest](t, "action-request")
	roundTrip[ActionsPage](t, "actions-page")
	roundTrip[StateOwner](t, "state-owner")
	roundTrip[ReadMark](t, "read-mark")
	roundTrip[IgnoredFailure](t, "ignored-failure")
	roundTrip[QueueLaneState](t, "queue-lane-state")
	roundTrip[QueueLane](t, "queue-lane")
	roundTrip[QueueAutopilot](t, "queue-autopilot")
	roundTrip[QueueAutopilotItem](t, "queue-autopilot-item")
	roundTrip[QueueAutopilotGlobal](t, "queue-autopilot-global")
	roundTrip[QueueTrigger](t, "queue-trigger")
	roundTrip[PlannerSettings](t, "planner-settings")
	roundTrip[Suggestion](t, "suggestion")
}

func TestGroupHomeEpochDecodes(t *testing.T) {
	var g Group
	if err := Decode(fixtures(t, "group")["home-epoch.json"], &g); err != nil {
		t.Fatal(err)
	}
	if g.HomeEpoch != 2 {
		t.Fatalf("homeEpoch %d, want 2", g.HomeEpoch)
	}
	// A roster without the field has epoch 0. The encoding leaves 0 out.
	var old Group
	if err := Decode(fixtures(t, "group")["two-members.json"], &old); err != nil {
		t.Fatal(err)
	}
	if out, _ := json.Marshal(old); old.HomeEpoch != 0 || strings.Contains(string(out), "homeEpoch") {
		t.Fatalf("two-members.json: homeEpoch %d, json %s", old.HomeEpoch, out)
	}
}

func TestLeaseRequestLeavesOutTakeWhenFalse(t *testing.T) {
	out, err := json.Marshal(LeaseRequest{Holder: "a", HolderName: "x", TTLSeconds: 90})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "take") {
		t.Fatalf("take must be left out when it is false: %s", out)
	}
	var r LeaseRequest
	if err := Decode(fixtures(t, "lease-request")["old-app-take.json"], &r); err != nil {
		t.Fatal(err)
	}
	if !r.Take {
		t.Fatal("an app before OVERSIRE-1019 sends take: true")
	}
}

func TestSessionSubject(t *testing.T) {
	s := SessionSubject(SessionRef{Workspace: WorkspaceRef{Account: AccountID{Provider: "orca", ID: "mbp"}, ID: "wt-cloud-88"}, ID: "tab-2:leaf-1"})
	out, _ := json.Marshal(s)
	want := `{"kind":"session","ref":{"workspace":{"account":{"provider":"orca","id":"mbp"},"id":"wt-cloud-88"},"id":"tab-2:leaf-1"}}`
	if string(out) != want {
		t.Fatalf("got %s", out)
	}
}

func TestEventsPageDecodes(t *testing.T) {
	ev := fixtures(t, "provider-event")["daemon-session.json"]
	data := []byte(`{"events":[` + string(ev) + `],"head":12,"next":12,"more":false,"truncated":false}`)
	var p EventsPage
	if err := Decode(data, &p); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(p)
	sameJSON(t, "events page", data, out)
}

func TestHookEnvIsStrict(t *testing.T) {
	var e HookEnv
	if err := Decode([]byte(`{"paneKey":"tab-1:leaf-1","terminalHandle":"term_7f3a9c21","ppid":4211}`), &e); err != nil {
		t.Fatal(err)
	}
	if e.PaneKey != "tab-1:leaf-1" || e.PPID != 4211 {
		t.Fatalf("got %+v", e)
	}
	if err := Decode([]byte(`{"pane":"x"}`), &e); err == nil {
		t.Fatal("an unknown field must fail")
	}
}

func TestSessionAsk(t *testing.T) {
	no := false
	cases := []struct {
		a       SessionAsk
		ok      bool
		timeout time.Duration
		prompt  string
	}{
		{SessionAsk{Text: "why?"}, true, 180 * time.Second, "why?\n" + AskReadOnlyLine},
		{SessionAsk{Text: "why?\n", TimeoutSec: 900, ReadOnly: &no}, true, 600 * time.Second, "why?\n"},
		{SessionAsk{Text: " \n"}, false, 0, ""},
		{SessionAsk{Text: strings.Repeat("é", MaxAskText+1)}, false, 0, ""},
		{SessionAsk{Text: "x", TimeoutSec: -1}, false, 0, ""},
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

func TestClip(t *testing.T) {
	if Clip("ok", 5) != "ok" {
		t.Fatal("short text changed")
	}
	if c := Clip(strings.Repeat("é", 6), 5); len([]rune(c)) != 5 || strings.Contains(c, "…") {
		t.Fatal(c)
	}
	if s := strings.Repeat("é", 5); Clip(s, 5) != s {
		t.Fatal("text of n runes changed")
	}
}

func TestClipWithEllipsis(t *testing.T) {
	c := ClipWithEllipsis(strings.Repeat("é", 600), 500)
	if len([]rune(c)) != 500 || !strings.HasSuffix(c, "…") {
		t.Fatal(len([]rune(c)))
	}
	if ClipWithEllipsis("ok", 500) != "ok" {
		t.Fatal("short text changed")
	}
	if s := strings.Repeat("é", 500); ClipWithEllipsis(s, 500) != s {
		t.Fatal("text of n runes changed")
	}
}

func TestDaemonSessionRef(t *testing.T) {
	r := DaemonSession{Runtime: "orca", Workspace: "w", ID: "t", Terminal: "h"}.Ref()
	if r.Workspace.Account != (AccountID{Provider: "orca", ID: "local"}) || r.Workspace.ID != "w" || r.ID != "t" {
		t.Fatalf("%+v", r)
	}
}

func TestDaemonSessionEvent(t *testing.T) {
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	s := DaemonSession{ID: "s1", Runtime: "orca", Harness: "claude", Cwd: "/x/app", State: PhaseWaiting}
	ev := s.Event("e1", "mini", "changed", at)
	acct := AccountID{Provider: "orca", ID: "mini"}
	if ev.ID != "e1" || ev.Schema != 1 || ev.Provider != "orca" || ev.Account != acct || ev.Kind != "session" || ev.Action != "changed" || !ev.At.Equal(at) {
		t.Fatalf("%+v", ev)
	}
	if *ev.Summary != (EventSummary{Title: "app", Status: "waiting", Actor: "claude"}) {
		t.Fatalf("%+v", ev.Summary)
	}
	want := SessionSubject(SessionRef{Workspace: WorkspaceRef{Account: acct, ID: "/x/app"}, ID: "s1"})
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
	f := fixtures(t, "daemon-session")
	var with, without DaemonSession
	if err := Decode(f["with-account.json"], &with); err != nil {
		t.Fatal(err)
	}
	if err := Decode(f["cli-done.json"], &without); err != nil {
		t.Fatal(err)
	}
	if with.Account != "claude-7c1e9a40b25d3f8e3f2a" || without.Account != "" {
		t.Fatalf("account %q and %q", with.Account, without.Account)
	}
}
