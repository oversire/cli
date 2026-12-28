package artifact_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

var linkT0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// bookSession puts a session in the book of e, with a terminal and a work folder. hs is its
// harness session id. at is the time of its last change, in seconds from linkT0.
func (e *env) bookSession(id, runtime, harness, hs string, st session.SessionPhase, reason session.SessionReason, at time.Duration) {
	e.t.Helper()
	source := session.FromOrca
	switch runtime {
	case agentdef.RuntimeCLI:
		source = session.FromHook
	case agentdef.RuntimeOversire:
		source = session.FromWire
	}
	p := session.Patch{ID: id, Source: source, At: linkT0.Add(at * time.Second), Runtime: &runtime, Harness: &harness,
		State: &st, Reason: &reason, Cwd: ptr("/src/" + id), Terminal: ptr("tty-" + id)}
	if hs != "" {
		p.HarnessSession = &hs
	}
	e.book.Apply(p)
}

// endSession says to the book of e that the session with the id ended.
func (e *env) endSession(id string) {
	e.book.Apply(session.Patch{ID: id, Source: session.FromHook, At: linkT0.Add(time.Hour), End: true})
}

// claudeCaller is the caller of the Claude session with the harness session id hs.
func claudeCaller(hs string) *session.MergeCaller {
	return &session.MergeCaller{HarnessSession: hs, Harness: "claude"}
}

// you is a person that calls the daemon through the CLI.
var you = artifact.Actor{Type: event.ActorHuman, Name: "you", Via: "cli"}

// TestLinkStateRules: a table of book entries gives the state of a link and its reason. The
// state comes from the book, and a link to a session that the book does not see keeps its name.
func TestLinkStateRules(t *testing.T) {
	done, working, waiting := session.PhaseDone, session.PhaseWorking, session.PhaseWaiting
	const (
		cannotType = "OverSire cannot type into a terminal session. The batch goes in at the next prompt."
		waits      = "The session waits for an answer or a permission."
	)
	noTerminal := func(e *env, id string) { e.book.Apply(session.Patch{ID: id, At: linkT0, Terminal: ptr("")}) }
	for i, tc := range []struct {
		name     string
		runtime  string // "": the book does not have the session
		state    session.SessionPhase
		reason   session.SessionReason
		edit     func(e *env, id string)
		want     artifact.ArtifactSessionState
		wantText string
	}{
		{"no link", "", "", "", nil, artifact.ArtifactSessionNone, ""},
		{"not in the book", "", "", "", nil, artifact.ArtifactSessionBroken, "OverSire does not see the session."},
		{"cli session after its end", agentdef.RuntimeCLI, done, session.ReasonTurnEnd, func(e *env, id string) { e.endSession(id) }, artifact.ArtifactSessionBroken, "The session ended."},
		{"failed", agentdef.RuntimeOrca, session.PhaseFailed, session.ReasonError, nil, artifact.ArtifactSessionBroken, "The session failed."},
		{"oversire done", agentdef.RuntimeOversire, done, "", nil, artifact.ArtifactSessionBroken, "The session ended."},
		{"orca pane at rest", agentdef.RuntimeOrca, done, session.ReasonTurnEnd, nil, artifact.ArtifactSessionLive, ""},
		{"orca pane interrupted", agentdef.RuntimeOrca, done, session.ReasonInterrupted, nil, artifact.ArtifactSessionLive, ""},
		{"terminal session at rest", agentdef.RuntimeCLI, done, session.ReasonTurnEnd, nil, artifact.ArtifactSessionQueued, cannotType},
		{"orca pane with no terminal", agentdef.RuntimeOrca, done, session.ReasonTurnEnd, noTerminal, artifact.ArtifactSessionQueued, cannotType},
		{"working", agentdef.RuntimeOrca, working, "", nil, artifact.ArtifactSessionQueued, "The agent works."},
		{"waiting for an answer", agentdef.RuntimeOrca, waiting, session.ReasonQuestion, nil, artifact.ArtifactSessionQueued, waits},
		{"waiting for a permission", agentdef.RuntimeOrca, waiting, session.ReasonPermission, nil, artifact.ArtifactSessionQueued, waits},
		{"limited", agentdef.RuntimeOrca, session.PhaseLimited, "", nil, artifact.ArtifactSessionQueued, "The session is limited."},
		{"oversire at rest", agentdef.RuntimeOversire, waiting, session.ReasonTurnEnd, nil, artifact.ArtifactSessionLive, ""},
		{"oversire with a question", agentdef.RuntimeOversire, waiting, session.ReasonQuestion, nil, artifact.ArtifactSessionQueued, waits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			hs := fmt.Sprintf("h%d", i)
			var link *artifact.SessionLink
			switch {
			case tc.runtime != "":
				id := "s:" + hs
				e.bookSession(id, tc.runtime, "claude", hs, tc.state, tc.reason, 10)
				if tc.edit != nil {
					tc.edit(e, id)
				}
				link = &artifact.SessionLink{Session: id, HarnessSession: hs, By: "claude", Cause: "put"}
			case tc.want == artifact.ArtifactSessionBroken:
				link = &artifact.SessionLink{HarnessSession: hs, Harness: "claude", Title: "Gone", By: "claude", Cause: "put"}
			}
			got := e.svc.Links().View("a", link)
			if got.State != tc.want || got.Reason != tc.wantText {
				t.Fatalf("got %s %q, want %s %q", got.State, got.Reason, tc.want, tc.wantText)
			}
			if link == nil {
				return
			}
			if got.Session == nil || got.LinkedAt == nil || got.By != "claude" || got.Cause != "put" {
				t.Fatalf("link %+v", got)
			}
			if tc.runtime == "" && (got.Session.ID != hs || got.Session.Title != "Gone") {
				t.Fatalf("a broken link keeps the name of the record: %+v", got.Session)
			}
		})
	}
}

// TestSessionTitle: the title of a session is its start key with a space, else the first line of
// its prompt (60 characters at most), else its profile. The session names its machine, its
// harness, its folder and its last change.
func TestSessionTitle(t *testing.T) {
	e := newEnv(t, 0)
	at := linkT0.Add(time.Minute)
	long := strings.Repeat("é", 90)
	for _, tc := range []struct {
		name string
		s    session.DaemonSession
		want string
	}{
		{"start key", session.DaemonSession{Key: "plan:OVERSIRE-1012", Prompt: "ignored"}, "plan OVERSIRE-1012"},
		{"first line of a long prompt", session.DaemonSession{Prompt: "  " + long + "\r\nsecond line\n"}, strings.Repeat("é", 60)},
		{"profile", session.DaemonSession{Profile: "worker"}, "worker"},
		{"nothing", session.DaemonSession{}, ""},
	} {
		got := e.svc.Links().Info(tc.s)
		if got.Title != tc.want || got.ID != tc.s.ID || got.Machine != "mbp" || got.Harness != tc.s.Harness ||
			got.Folder != tc.s.Cwd || got.LastTurn == nil || !got.LastTurn.Equal(tc.s.UpdatedAt) {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
	if got := e.svc.Links().Info(session.DaemonSession{ID: "s1", Harness: "claude", Cwd: "/src", UpdatedAt: at}); !got.LastTurn.Equal(at) || got.Folder != "/src" {
		t.Errorf("info %+v", got)
	}
}

// TestCandidatesAreRunning: the list has the live and queued sessions of Claude and OpenCode, the
// newest first. An ended, a failed and a Codex session are not in it.
func TestCandidatesAreRunning(t *testing.T) {
	e := newEnv(t, 0)
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 10)
	e.bookSession("cli:h2", agentdef.RuntimeCLI, "opencode2", "h2", session.PhaseWorking, "", 20)
	e.bookSession("pane-3", agentdef.RuntimeOrca, "claude", "h3", session.PhaseDone, session.ReasonTurnEnd, 30)
	e.endSession("pane-3")
	e.bookSession("pane-4", agentdef.RuntimeOrca, "claude", "h4", session.PhaseFailed, session.ReasonError, 40)
	e.bookSession("cli:cx", agentdef.RuntimeCLI, "codex", "cx", session.PhaseDone, session.ReasonTurnEnd, 50)
	got := e.svc.SessionCandidates()
	if len(got) != 2 || got[0].ID != "cli:h2" || got[0].Harness != "opencode2" || got[1].ID != "pane-1" || got[1].Harness != "claude" {
		t.Fatalf("candidates %+v", got)
	}
}

// TestAutoLink: the first session that saves an artifact gets its link. A later save from the
// same session changes nothing, from another running session keeps the link, and from a new
// session takes a broken link. A call with no caller, or from Codex, makes no link.
func TestAutoLink(t *testing.T) {
	opencode := &session.MergeCaller{PaneKey: "pane-oc", HarnessSession: "oc", Harness: "opencode2"}
	for _, tc := range []struct {
		name    string
		first   *session.MergeCaller // the caller of the first put; nil makes no first put
		ends    string               // the session that ends between the two puts
		next    *session.MergeCaller // the caller of the second put
		want    string               // the result of the second put
		session string               // the book id of the link after it
		events  int
		history int
		check   func(t *testing.T, e *env, note *artifact.ArtifactLinkNote, rec artifact.Record)
	}{
		{"first put links", nil, "", claudeCaller("h1"), artifact.ArtifactLinkLinked, "pane-1", 1, 0,
			func(t *testing.T, e *env, note *artifact.ArtifactLinkNote, rec artifact.Record) {
				if note.Link.State != artifact.ArtifactSessionLive || rec.Session.Cause != "put" || rec.Session.Version != 1 || rec.Session.By != "claude" ||
					e.svc.List(artifact.Filter{}).Artifacts[0].Session.State != artifact.ArtifactSessionLive {
					t.Fatalf("note %+v link %+v", note, rec.Session)
				}
			}},
		{"same session", claudeCaller("h1"), "", claudeCaller("h1"), artifact.ArtifactLinkSame, "pane-1", 1, 0, nil},
		{"another running session", claudeCaller("h1"), "", claudeCaller("h3"), artifact.ArtifactLinkOther, "pane-1", 1, 0, nil},
		{"broken link", claudeCaller("h1"), "pane-1", claudeCaller("h3"), artifact.ArtifactLinkLinked, "pane-3", 2, 1,
			func(t *testing.T, e *env, note *artifact.ArtifactLinkNote, rec artifact.Record) {
				if rec.Links[0].Session != "pane-1" || rec.Links[0].Until == nil || rec.Session.Version != 2 {
					t.Fatalf("history %+v link %+v", rec.Links, rec.Session)
				}
			}},
		{"no caller", nil, "", nil, "", "", 0, 0, nil},
		{"codex caller", nil, "", &session.MergeCaller{HarnessSession: "cx", Harness: "codex"}, artifact.ArtifactLinkNone, "", 0, 0, nil},
		{"session unknown to the book", nil, "", claudeCaller("h9"), artifact.ArtifactLinkLinked, "", 1, 0,
			func(t *testing.T, e *env, note *artifact.ArtifactLinkNote, rec artifact.Record) {
				if rec.Session.HarnessSession != "h9" || rec.Session.Harness != "claude" || note.Link.State != artifact.ArtifactSessionBroken ||
					note.Link.Session.ID != "h9" {
					t.Fatalf("note %+v link %+v", note, rec.Session)
				}
			}},
		{"opencode in two entries", nil, "", opencode, artifact.ArtifactLinkLinked, "pane-oc", 1, 0,
			func(t *testing.T, e *env, note *artifact.ArtifactLinkNote, rec artifact.Record) {
				if rec.Session.Harness != "opencode2" {
					t.Fatalf("link %+v", rec.Session)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 10)
			e.bookSession("pane-3", agentdef.RuntimeOrca, "claude", "h3", session.PhaseWorking, "", 10)
			e.bookSession("cli:cx", agentdef.RuntimeCLI, "codex", "cx", session.PhaseDone, session.ReasonTurnEnd, 10)
			e.bookSession("pane-oc", agentdef.RuntimeOrca, "opencode2", "oc", session.PhaseWorking, "", 10)
			e.bookSession("cli:oc", agentdef.RuntimeCLI, "opencode2", "oc", session.PhaseWorking, "", 20)
			put := func(step string, caller *session.MergeCaller) *artifact.ArtifactLinkNote {
				ans := e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>" + step + "</p>"}),
					Name: "ui-preview", Tickets: []string{"ACME-142"}, Agent: "claude", Caller: caller})
				return ans.SessionLink
			}
			if tc.first != nil {
				if n := put("one", tc.first); !n.Linked() {
					t.Fatalf("the first put: %+v", n)
				}
			}
			if tc.ends != "" {
				e.endSession(tc.ends)
			}
			note := put("two", tc.next)
			rec, _ := e.svc.Book().ByName("ui-preview")
			result, session := "", ""
			if note != nil {
				result = note.Result
			}
			if rec.Session != nil {
				session = rec.Session.Session
			}
			if result != tc.want || session != tc.session || len(e.events.of("artifact.session.linked")) != tc.events || len(rec.Links) != tc.history {
				t.Fatalf("result %q link %q, want %q %q; events %d history %d", result, session, tc.want, tc.session,
					len(e.events.of("artifact.session.linked")), len(rec.Links))
			}
			if tc.check != nil {
				tc.check(t, e, note, rec)
			}
		})
	}
}

// TestNewLinksTheSession: new with a caller links the artifact to that session with the cause new.
// Without a caller the answer has no note and the row says none.
func TestNewLinksTheSession(t *testing.T) {
	e := newEnv(t, 0)
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseWorking, "", 0)
	out, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "flow", Kind: "canvas", Agent: "claude", Caller: claudeCaller("h1")})
	if err != nil || !out.SessionLink.Linked() || out.SessionLink.Link.State != artifact.ArtifactSessionQueued || out.Artifact.Session.State != artifact.ArtifactSessionQueued {
		t.Fatalf("%v %+v", err, out.SessionLink)
	}
	rec, _ := e.svc.Book().ByName("flow")
	if rec.Session == nil || rec.Session.Cause != "new" || rec.Session.Version != 0 || rec.Session.By != "claude" {
		t.Fatalf("link %+v", rec.Session)
	}
	rows := e.events.of("artifact.session.linked")
	if len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude" || rows[0].Session != "h1" ||
		rows[0].Summary != "Linked flow to the claude session h1" || !strings.Contains(string(rows[0].Payload), `"cause":"new"`) {
		t.Fatalf("rows %+v", rows)
	}
	if out, err = e.svc.New(context.Background(), artifact.ArtifactNew{Name: "plain"}); err != nil || out.SessionLink != nil || out.Artifact.Session.State != artifact.ArtifactSessionNone {
		t.Fatalf("%v %+v %+v", err, out.SessionLink, out.Artifact.Session)
	}
}

// TestSetSession: here links the session of the caller by its pane key, and session links the
// session of a book id or of a harness session id. The same session again changes nothing.
func TestSetSession(t *testing.T) {
	byID := artifact.ArtifactSessionSet{Session: "pane-1"}
	for _, tc := range []struct {
		name   string
		first  *artifact.ArtifactSessionSet // a link that the artifact has before the call; nil: none
		in     artifact.ArtifactSessionSet
		cause  string
		want   string // the book id of the link after the call
		events int
	}{
		{"here with a pane key", nil, artifact.ArtifactSessionSet{Here: &session.MergeCaller{PaneKey: "pane-1"}}, "here", "pane-1", 1},
		{"session by harness id", nil, artifact.ArtifactSessionSet{Session: "h2"}, "set", "cli:h2", 1},
		{"session by book id", nil, byID, "app", "pane-1", 1},
		{"the same session again", &byID, artifact.ArtifactSessionSet{Session: "h1"}, "set", "pane-1", 1},
		{"clear with no link", nil, artifact.ArtifactSessionSet{Clear: true}, "clear", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, 0)
			e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}})
			e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 10)
			e.bookSession("cli:h2", agentdef.RuntimeCLI, "opencode", "h2", session.PhaseWorking, "", 10)
			if tc.first != nil {
				if _, err := e.svc.SetLink(context.Background(), "ui-preview", *tc.first, you, "set"); err != nil {
					t.Fatal(err)
				}
			}
			before := e.changes.count()
			page, err := e.svc.SetLink(context.Background(), "ui-preview", tc.in, you, tc.cause)
			// A new link sends one frame. The same session again, and a clear with no link, send none.
			frames := 0
			if tc.first == nil && tc.want != "" {
				frames = 1
			}
			if err != nil || page.Artifact == "" || page.Link.Session == nil && tc.want != "" || page.Link.Session != nil && page.Link.Session.ID != tc.want ||
				len(e.events.of("artifact.session.linked")) != tc.events || e.changes.count() != before+frames {
				t.Fatalf("%v page %+v events %d frames %d", err, page, len(e.events.of("artifact.session.linked")), e.changes.count()-before)
			}
			rec, _ := e.svc.Book().ByName("ui-preview")
			if tc.want == "" && rec.Session != nil || tc.want != "" && (rec.Session == nil || rec.Session.Session != tc.want || rec.Session.By != "you" || rec.Session.Cause != tc.cause) {
				t.Fatalf("link %+v, want %q", rec.Session, tc.want)
			}
		})
	}
}

// TestSetSessionRefusals: two targets or none, and a harness that does not link are Invalid. A
// session that the book does not have is NotFound, and a broken session is Conflict. The same
// refusals answer for an artifact that does not exist.
func TestSetSessionRefusals(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview"})
	e.bookSession("cli:cx", agentdef.RuntimeCLI, "codex", "cx", session.PhaseDone, session.ReasonTurnEnd, 0)
	e.bookSession("cli:old", agentdef.RuntimeCLI, "claude", "old", session.PhaseDone, session.ReasonTurnEnd, 0)
	e.endSession("cli:old")
	before := len(e.events.rows)
	for _, tc := range []struct {
		name string
		in   artifact.ArtifactSessionSet
		kind app.Kind
		text string
	}{
		{"two targets", artifact.ArtifactSessionSet{Session: "cli:old", Clear: true}, app.Invalid, "Give one of"},
		{"no target", artifact.ArtifactSessionSet{}, app.Invalid, "Give one of"},
		{"codex session", artifact.ArtifactSessionSet{Session: "cli:cx"}, app.Invalid, "links only Claude Code"},
		{"codex caller", artifact.ArtifactSessionSet{Here: &session.MergeCaller{HarnessSession: "cx", Harness: "codex"}}, app.Invalid, "links only Claude Code"},
		{"unknown session", artifact.ArtifactSessionSet{Session: "nope"}, app.NotFound, "does not see the session nope"},
		{"ended session", artifact.ArtifactSessionSet{Session: "cli:old"}, app.Conflict, "The session cli:old ended"},
	} {
		if _, err := e.svc.SetLink(context.Background(), "ui-preview", tc.in, you, "set"); !tc.kind.Of(err) || !strings.Contains(err.Error(), tc.text) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if rec, _ := e.svc.Book().ByName("ui-preview"); rec.Session != nil || len(e.events.rows) != before {
		t.Fatalf("a refusal changed the record: %+v", rec.Session)
	}
	if _, err := e.svc.SetLink(context.Background(), "nope", artifact.ArtifactSessionSet{Session: "cli:cx"}, you, "set"); !app.NotFound.Of(err) || err.Error() != "No artifact nope." {
		t.Errorf("unknown artifact: %v", err)
	}
}

// TestSetSessionClear: a clear removes the link, closes its entry and writes a row with no
// session and the cause clear. A second clear changes nothing.
func TestSetSessionClear(t *testing.T) {
	e := newEnv(t, 0)
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseWorking, "", 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}, Caller: claudeCaller("h1")})
	e.bookSession("cli:h2", agentdef.RuntimeCLI, "claude", "h2", session.PhaseWorking, "", 10)
	page, err := e.svc.SetLink(context.Background(), "ui-preview", artifact.ArtifactSessionSet{Clear: true}, artifact.Actor{Type: event.ActorHuman, Name: "browser", Via: "web"}, "web")
	if err != nil || page.Link.State != artifact.ArtifactSessionNone || len(page.History) != 1 || page.History[0].Until == nil ||
		page.History[0].Cause != "put" || page.History[0].Session.HarnessSession != "h1" || len(page.Sessions) != 2 {
		t.Fatalf("%v page %+v", err, page)
	}
	rec, _ := e.svc.Book().ByName("ui-preview")
	if rec.Session != nil || len(rec.Links) != 1 || rec.Links[0].Until == nil {
		t.Fatalf("record %+v", rec)
	}
	rows := e.events.of("artifact.session.linked")
	if len(rows) != 2 || rows[1].Summary != "Unlinked ui-preview from its session" || rows[1].ActorType != event.ActorHuman || rows[1].Actor != "browser" ||
		rows[1].Via != "web" || rows[1].Session != "" || string(rows[1].Payload) != `{"cause":"clear","id":"`+rec.ID+`","name":"ui-preview","previous":"cli:h1"}` {
		t.Fatalf("rows %+v", rows)
	}
	before := len(e.events.rows)
	if _, err = e.svc.SetLink(context.Background(), "ui-preview", artifact.ArtifactSessionSet{Clear: true}, you, "clear"); err != nil || len(e.events.rows) != before {
		t.Fatalf("a second clear wrote a row: %v %d", err, len(e.events.rows)-before)
	}
}

// TestHistoryKeepsTwenty: 25 links keep the last 20 closed links, the oldest first.
func TestHistoryKeepsTwenty(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview"})
	for i := range 25 {
		e.bookSession(fmt.Sprintf("cli:s%d", i), agentdef.RuntimeCLI, "claude", fmt.Sprintf("s%d", i), session.PhaseDone, session.ReasonTurnEnd, time.Duration(i))
		if _, err := e.svc.SetLink(context.Background(), "ui-preview", artifact.ArtifactSessionSet{Session: fmt.Sprintf("cli:s%d", i)}, you, "set"); err != nil {
			t.Fatal(err)
		}
	}
	page, err := e.svc.SessionPage("ui-preview")
	if err != nil || len(page.History) != 20 || page.History[0].Session.HarnessSession != "s4" || page.History[19].Session.HarnessSession != "s23" ||
		page.History[0].Version != 1 || page.Link.Session.HarnessSession != "s24" {
		t.Fatalf("%v %d %+v", err, len(page.History), page.Link)
	}
}

// TestLinkEventRow: the row of a link has the kind artifact.session.linked, the harness session
// id of the link as its session, and a payload of the catalog. Its summary has no prompt text.
func TestLinkEventRow(t *testing.T) {
	e := newEnv(t, 0)
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "5b1e2c4d-8f7a-4c3b-9e2d-1a0b9c8d7e6f", session.PhaseDone, session.ReasonTurnEnd, 0)
	e.book.Apply(session.Patch{ID: "pane-1", At: linkT0, Prompt: ptr("SECRET PROMPT TEXT")})
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Tickets: []string{"ACME-142"}, Harness: "claude", Caller: claudeCaller("5b1e2c4d-8f7a-4c3b-9e2d-1a0b9c8d7e6f")})
	rows := e.events.of("artifact.session.linked")
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	if r.Kind != "artifact.session.linked" || r.Session != "5b1e2c4d-8f7a-4c3b-9e2d-1a0b9c8d7e6f" || r.ActorType != event.ActorAgent || r.Actor != "claude" || r.Via != "cli" ||
		r.Item != "ACME-142" || r.Project != "ACME" || r.Summary != "Linked ui-preview to the claude session 5b1e2c4d" {
		t.Fatalf("row %+v", r)
	}
	rec, _ := e.svc.Book().ByName("ui-preview")
	if want := `{"cause":"put","harness":"claude","id":"` + rec.ID + `","name":"ui-preview","session":"pane-1","version":1}`; string(r.Payload) != want {
		t.Fatalf("payload %s, want %s", r.Payload, want)
	}
	if strings.Contains(r.Summary+string(r.Payload), "SECRET") {
		t.Fatal("the row has the prompt text")
	}
	if p := catalogProblems(t, r); len(p) > 0 {
		t.Fatal(p)
	}
}

// TestRowCarriesTheLink: each row of the list and the detail has the link with its state. A
// record file of an old book, with no link, reads and says none.
func TestRowCarriesTheLink(t *testing.T) {
	e := newEnv(t, 0)
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Caller: claudeCaller("h1")})
	rows := e.svc.List(artifact.Filter{}).Artifacts
	det, err := e.svc.Detail("ui-preview")
	if err != nil || len(rows) != 1 || rows[0].Session == nil || rows[0].Session.State != artifact.ArtifactSessionLive ||
		rows[0].Session.Session.ID != "pane-1" || det.Artifact.Session == nil || det.Artifact.Session.State != artifact.ArtifactSessionLive {
		t.Fatalf("%v rows %+v detail %+v", err, rows[0].Session, det.Artifact.Session)
	}
	// A daemon older than the link wrote this file: no session key.
	data := t.TempDir()
	path := filepath.Join(data, "artifacts", "records.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"v":2,"records":{"old-7k2q":{"id":"old-7k2q","name":"old","kind":"html","versions":[],"target":"mac","copies":{},"tracker":{},"comments":0,"updatedAt":"2026-12-18T12:00:00Z","linkToken":"abc"}}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := artifact.OpenBook(openState(t, data))
	if err != nil {
		t.Fatal(err)
	}
	e.svc.SetBook(b)
	det, err = e.svc.Detail("old")
	if err != nil || det.Artifact.Session == nil || det.Artifact.Session.State != artifact.ArtifactSessionNone {
		t.Fatalf("%v %+v", err, det.Artifact.Session)
	}
}

// TestSessionRoutes: GET gives the page. POST with a session gives 200 and the new link: its
// cause is set for the CLI and app for the app. A bad body is 400.
func TestSessionRoutes(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview"})
	e.bookSession("cli:h1", agentdef.RuntimeCLI, "claude", "h1", session.PhaseWorking, "", 10)
	e.bookSession("cli:h2", agentdef.RuntimeCLI, "claude", "h2", session.PhaseWorking, "", 10)
	rec, _ := e.svc.Book().ByName("ui-preview")
	mux := v1Mux(e)
	call := func(method, path, body string, loopback bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if loopback {
			r = r.WithContext(webserver.WithCaller(r.Context(), webserver.Caller{Loopback: true}))
		}
		mux.ServeHTTP(w, r)
		return w
	}
	var page artifact.ArtifactSessionPage
	w := call(http.MethodGet, "/v1/artifacts/"+rec.ID+"/session", "", false)
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK || page.Artifact != rec.ID || page.Link.State != artifact.ArtifactSessionNone || len(page.Sessions) != 2 {
		t.Fatalf("%d %v %+v", w.Code, err, page)
	}
	if w = call(http.MethodGet, "/v1/artifacts/nope/session", "", false); w.Code != http.StatusNotFound {
		t.Fatalf("unknown artifact: %d %s", w.Code, w.Body)
	}
	for _, tc := range []struct {
		name, body, id, cause string
		loopback              bool
	}{
		{"the CLI", `{"session":"h1"}`, "cli:h1", "set", true},
		{"the app", `{"session":"h2"}`, "cli:h2", "app", false},
	} {
		w = call(http.MethodPost, "/v1/artifacts/"+rec.ID+"/session", tc.body, tc.loopback)
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK || page.Link.Session == nil || page.Link.Session.ID != tc.id || page.Link.Cause != tc.cause {
			t.Fatalf("%s: %d %v %+v", tc.name, w.Code, err, page.Link)
		}
	}
	for body, code := range map[string]int{`{"session":"cli:h1","clear":true}`: http.StatusBadRequest, `{`: http.StatusBadRequest, `{"session":"nope"}`: http.StatusNotFound} {
		if w = call(http.MethodPost, "/v1/artifacts/"+rec.ID+"/session", body, true); w.Code != code {
			t.Errorf("%s: %d %s, want %d", body, w.Code, w.Body, code)
		}
	}
}

// TestWebSessionRoutes: with the owner token, GET /session gives the link, GET /session/sessions
// the running sessions, and POST /session links a session or clears the link with an empty id.
// An unknown token is 404.
func TestWebSessionRoutes(t *testing.T) {
	e := newEnv(t, 0)
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseDone, session.ReasonTurnEnd, 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Caller: claudeCaller("h1")})
	e.bookSession("cli:h2", agentdef.RuntimeCLI, "opencode", "h2", session.PhaseWorking, "", 10)
	rec, _ := e.svc.Book().ByName("ui-preview")
	base := "/artifacts/" + rec.LinkToken + "/session"
	if w := get(t, e, base); w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), `{"state":"live","session":{"id":"pane-1","agent":"claude"`) {
		t.Fatalf("link %d %s", w.Code, w.Body)
	}
	if w := get(t, e, base+"/sessions"); w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), `{"sessions":[{"id":"cli:h2","agent":"opencode","folder":"/src/cli:h2"`) {
		t.Fatalf("sessions %d %s", w.Code, w.Body)
	}
	if w := post(t, e, base, `{"session":"cli:h2"}`); w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), `{"state":"queued","session":{"id":"cli:h2"`) {
		t.Fatalf("set %d %s", w.Code, w.Body)
	}
	if rec, _ = e.svc.Book().ByName("ui-preview"); rec.Session.Cause != "web" || rec.Session.By != "browser" {
		t.Fatalf("link %+v", rec.Session)
	}
	if w := post(t, e, base, `{"session":""}`); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"state":"none"}` {
		t.Fatalf("clear %d %s", w.Code, w.Body)
	}
	if rows := e.events.of("artifact.session.linked"); len(rows) != 3 || !strings.Contains(string(rows[1].Payload), `"previous":"pane-1"`) ||
		!strings.Contains(string(rows[2].Payload), `"cause":"clear"`) || rows[2].Via != "web" {
		t.Fatalf("rows %+v", rows)
	}
	for _, w := range []*httptest.ResponseRecorder{get(t, e, "/artifacts/nope/session"), get(t, e, "/artifacts/nope/session/sessions"), post(t, e, "/artifacts/nope/session", `{"session":"cli:h2"}`)} {
		if w.Code != http.StatusNotFound {
			t.Errorf("an unknown token: %d %s", w.Code, w.Body)
		}
	}
}

// TestWatchLinksSendsAFrame: a linked session that goes from working to at rest sends one frame
// for the artifact. A second change that keeps the state sends none. Feedback.Run watches the book.
func TestWatchLinksSendsAFrame(t *testing.T) {
	e := newEnv(t, 0)
	e.bookSession("pane-1", agentdef.RuntimeOrca, "claude", "h1", session.PhaseWorking, "", 0)
	e.put(artifact.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", Caller: claudeCaller("h1")})
	sent := make(chan struct{}, 4)
	e.svc.SetOnChange(func() { sent <- struct{}{} })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = e.svc.Feedback().Run(ctx) }()
	e.book.Apply(session.Patch{ID: "pane-1", Source: session.FromOrca, At: linkT0.Add(time.Second), State: ptr(session.PhaseDone), Reason: ptr(session.ReasonTurnEnd)})
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("no change for the artifact")
	}
	if det, err := e.svc.Detail("ui-preview"); err != nil || det.Artifact.Session.State != artifact.ArtifactSessionLive {
		t.Fatalf("%v %+v", err, det.Artifact.Session)
	}
	e.book.Apply(session.Patch{ID: "pane-1", Source: session.FromOrca, At: linkT0.Add(2 * time.Second), State: ptr(session.PhaseDone), Reason: ptr(session.ReasonInterrupted)})
	select {
	case <-sent:
		t.Fatal("a second change for the same state")
	case <-time.After(200 * time.Millisecond):
	}
}
