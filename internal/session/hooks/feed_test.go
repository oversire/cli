package hooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
)

const (
	feedbackPending = `{"hook_event_name":"FeedbackPending","session_id":"ses_1","instance":"inst-1"}`
	feedbackSettled = `{"hook_event_name":"FeedbackSettled","session_id":"ses_1","batch":"b7","ok":true}`
	feedbackFailed  = `{"hook_event_name":"FeedbackSettled","session_id":"ses_1","batch":"b7","ok":false,"error":"boom"}`
)

// fakeInbox is the inbox of the tests: it gives its one text to each call and keeps the calls.
type fakeInbox struct {
	item    FeedItem
	takes   []FeedCall
	settles []settle
}

type settle struct {
	session, batch, reason string
	ok                     bool
}

func (f *fakeInbox) Take(_ context.Context, c FeedCall) (FeedItem, bool) {
	f.takes = append(f.takes, c)
	return f.item, f.item != (FeedItem{})
}

func (f *fakeInbox) Settle(_ context.Context, session, batch string, ok bool, reason string) {
	f.settles = append(f.settles, settle{session, batch, reason, ok})
}

// spooled drains one spooled call, as the daemon does each 10 s.
func spooled(t *testing.T, g *Ingest, harness string, call session.HookCall) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hooks.jsonl")
	writeSpool(t, path, harness, time.Now(), call)
	if err := g.DrainSpool(path); err != nil {
		t.Fatal(err)
	}
}

func TestIngestFeeds(t *testing.T) {
	for _, tc := range []struct {
		name, harness, raw, session string
		confirm                     bool
		phase                       session.SessionPhase // "" : the call makes no session
		want                        session.HookAnswer
	}{
		{"claude stop", "claude", string(read(t, "payloads/claude/Stop.json")), cliClaude, false, session.PhaseDone,
			session.HookAnswer{Decision: "block", Reason: "Feedback b7"}},
		{"claude prompt", "claude", string(read(t, "payloads/claude/UserPromptSubmit.json")), cliClaude, false, session.PhaseWorking,
			session.HookAnswer{HookSpecificOutput: &session.HookOutput{HookEventName: "UserPromptSubmit", AdditionalContext: "Feedback b7"}}},
		{"opencode pending", "opencode", feedbackPending, "cli:ses_1", true, "",
			session.HookAnswer{Feedback: &session.FeedbackOrder{Batch: "b7", SessionID: "ses_1", Text: "Feedback b7"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, book, _, _ := newIngest(t)
			in := &fakeInbox{item: FeedItem{Batch: "b7", Text: "Feedback b7"}}
			// A field of the answerer stays in the answer with the feed.
			g.WithInbox(in).WithAnswerer(&fakeAnswerer{answ: session.HookAnswer{Sessions: []string{"s1"}}})
			ans, err := g.Ingest(context.Background(), tc.harness, session.HookCall{Payload: []byte(tc.raw)})
			if err != nil {
				t.Fatal(err)
			}
			tc.want.Sessions = []string{"s1"}
			if !reflect.DeepEqual(ans, tc.want) {
				t.Fatalf("answer %+v", ans)
			}
			p := ReadPayload([]byte(tc.raw))
			if len(in.takes) != 1 || in.takes[0] != (FeedCall{Harness: tc.harness, Event: p.HookEventName, Session: tc.session, HarnessSession: p.SessionID, Confirm: tc.confirm}) {
				t.Fatalf("takes %+v", in.takes)
			}
			if tc.phase == "" {
				if len(book.All()) != 0 {
					t.Fatalf("the poll made a session: %+v", book.All())
				}
				return
			}
			if s, _ := book.Get(cliClaude); s.State != tc.phase {
				t.Fatalf("the book lost the call: %+v", s)
			}
		})
	}
}

func TestIngestFeedsTheBookedSession(t *testing.T) {
	g, book, _, _ := newIngest(t)
	in := &fakeInbox{item: FeedItem{Batch: "b7", Text: "Feedback b7"}}
	g.WithInbox(in)
	addOrca(t, book, "P1", "opencode", "ses_1", "/work", session.PhaseDone, time.Unix(900, 0))
	if _, err := g.Ingest(context.Background(), "opencode", session.HookCall{Env: paneEnv("P2"), Payload: []byte(feedbackPending)}); err != nil {
		t.Fatal(err)
	}
	// The pane that holds the session is the session, not the pane of the shared OpenCode service.
	if len(in.takes) != 1 || in.takes[0].Session != "P1" || in.takes[0].HarnessSession != "ses_1" {
		t.Fatalf("takes %+v", in.takes)
	}
}

func TestIngestNoFeed(t *testing.T) {
	for _, tc := range []struct {
		name, harness, raw string
		env                session.HookEnv
		spooled            bool
	}{
		{"codex", "codex", string(read(t, "payloads/codex/Stop.json")), session.HookEnv{}, false},
		{"visor session", "claude", string(read(t, "payloads/claude/Stop.json")), session.HookEnv{OversireSession: "s1"}, false},
		{"spooled", "claude", string(read(t, "payloads/claude/Stop.json")), session.HookEnv{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, _, _, _ := newIngest(t)
			in := &fakeInbox{item: FeedItem{Batch: "b7", Text: "Feedback b7"}}
			g.WithInbox(in)
			call := session.HookCall{Env: tc.env, Payload: []byte(tc.raw)}
			if tc.spooled {
				spooled(t, g, tc.harness, call)
			} else if _, err := g.Ingest(context.Background(), tc.harness, call); err != nil {
				t.Fatal(err)
			}
			if len(in.takes) != 0 {
				t.Fatalf("takes %+v", in.takes)
			}
		})
	}
}

func TestIngestSettles(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		spooled   bool
		want      settle
	}{
		{"live", feedbackSettled, false, settle{"ses_1", "b7", "", true}},
		{"spooled", feedbackFailed, true, settle{"ses_1", "b7", "boom", false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, book, _, _ := newIngest(t)
			r := &rows{}
			in := &fakeInbox{}
			g.WithInbox(in).WithEvents(r)
			call := session.HookCall{Payload: []byte(tc.raw)}
			if tc.spooled {
				spooled(t, g, "opencode", call)
			} else if _, err := g.Ingest(context.Background(), "opencode", call); err != nil {
				t.Fatal(err)
			}
			// A confirm makes no row and no session.
			if len(in.settles) != 1 || in.settles[0] != tc.want || len(r.got) != 0 || len(book.All()) != 0 {
				t.Fatalf("settles %+v rows %+v sessions %+v", in.settles, r.got, book.All())
			}
		})
	}
}

// writeSpool appends one spool line, as the hook command does.
func writeSpool(t *testing.T, path, harness string, at time.Time, call session.HookCall) {
	t.Helper()
	line, err := json.Marshal(SpoolLine{Harness: harness, At: at, HookCall: call})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}
