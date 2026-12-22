package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// feeder is a harness that asks and feeds. Claude and OpenCode implement it.
type feeder interface {
	Asks(event string) bool
	Feeds(event string) (feeds, confirms bool)
	Feed(event string, it FeedItem, harnessSession string) wire.HookAnswer
}

func TestFeed(t *testing.T) {
	it := FeedItem{Batch: "b7", Text: "Feedback b7"}
	for _, tc := range []struct {
		name, event           string
		h                     feeder
		asks, feeds, confirms bool
		want                  wire.HookAnswer
	}{
		{"claude stop", "Stop", Claude{}, true, true, false, wire.HookAnswer{Decision: "block", Reason: "Feedback b7"}},
		{"claude prompt", "UserPromptSubmit", Claude{}, true, true, false,
			wire.HookAnswer{HookSpecificOutput: &wire.HookOutput{HookEventName: "UserPromptSubmit", AdditionalContext: "Feedback b7"}}},
		{"claude other", "Notification", Claude{}, false, false, false, wire.HookAnswer{}},
		{"opencode pending", FeedbackPending, OpenCode{}, true, true, true,
			wire.HookAnswer{Feedback: &wire.FeedbackOrder{Batch: "b7", SessionID: "ses_1", Text: "Feedback b7"}}},
		{"opencode stop", "Stop", OpenCode{}, false, false, false, wire.HookAnswer{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.h.Asks(tc.event); got != tc.asks {
				t.Errorf("Asks: %v", got)
			}
			feeds, confirms := tc.h.Feeds(tc.event)
			if feeds != tc.feeds || confirms != tc.confirms {
				t.Errorf("Feeds: %v %v", feeds, confirms)
			}
			if tc.feeds {
				if got := tc.h.Feed(tc.event, it, "ses_1"); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("Feed: %+v", got)
				}
			}
		})
	}
}

// feedbackDriver holds the tick of the plugin and starts each pass by hand, so that each pull has one cause.
const feedbackDriver = driverHead + waitForScript + `
const timers = [];
globalThis.setInterval = (fn, ms) => { const t = { fn, ms }; timers.push(t); return t; };
globalThis.clearInterval = (t) => { t.cleared = true; };
const chan = channel();
const ctx = fake(chan, []);
const prompts = [];
ctx.session.prompt = async (args) => {
  if (process.env.FAIL_PROMPT) throw new Error("boom");
  prompts.push(args);
};
const dispose = await plugin.setup(ctx);
chan.push({ type: "session.created", data: { sessionID: "R" } });
chan.push({ type: "session.idle", data: { sessionID: "R" } });
await waitFor("FeedbackSettled");
const named = (name) => allLines().filter((l) => l.hook_event_name === name);
const afterIdle = named("FeedbackPending").length;
const tick = timers.find((t) => t.ms < 1000);
tick.fn();
tick.fn();
await waitFor("FeedbackPending", 2);
await sleep(200);
const afterPass = named("FeedbackPending").length;
chan.push({ type: "session.deleted", data: { sessionID: "R" } });
await sleep(50);
await dispose();
console.log(JSON.stringify({ prompts, settled: named("FeedbackSettled"), afterIdle, afterPass, tickMs: tick.ms, cleared: tick.cleared }));
`

func TestOpenCodePluginFeedback(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			var out struct {
				Prompts              []map[string]any
				Settled              []map[string]any
				AfterIdle, AfterPass int
				TickMs               int
				Cleared              bool
			}
			env := []string{"FAKE_FEEDBACK=1"}
			if fail {
				env = append(env, "FAIL_PROMPT=1")
			}
			runPluginEnv(t, openCodePlugin, "", feedbackDriver, &out, env...)
			// The idle pull came before any tick, two passes gave one pass, and the timer stops with the last session.
			if out.AfterIdle != 1 || out.AfterPass != 2 || out.TickMs != 20 || !out.Cleared {
				t.Fatalf("pulls: %+v", out)
			}
			want := map[string]any{"hook_event_name": "FeedbackSettled", "session_id": "R", "batch": "b7", "ok": !fail}
			if fail {
				want["error"] = "boom"
			}
			if len(out.Settled) != 1 || !reflect.DeepEqual(out.Settled[0], want) {
				t.Fatalf("settled %v, want %v", out.Settled, want)
			}
			if fail {
				if len(out.Prompts) != 0 {
					t.Fatalf("a failed prompt was recorded: %v", out.Prompts)
				}
				return
			}
			if want := map[string]any{"sessionID": "R", "text": "Feedback b7", "delivery": "queue"}; len(out.Prompts) != 1 || !reflect.DeepEqual(out.Prompts[0], want) {
				t.Fatalf("prompts %v, want %v", out.Prompts, want)
			}
		})
	}
}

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
func spooled(t *testing.T, g *Ingest, harness string, call server.HookCall) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hooks.jsonl")
	NewHook("", path).spool(harness, call)
	if err := g.DrainSpool(path); err != nil {
		t.Fatal(err)
	}
}

func TestIngestFeeds(t *testing.T) {
	for _, tc := range []struct {
		name, harness, raw, session string
		confirm                     bool
		phase                       wire.SessionPhase // "" : the call makes no session
		want                        wire.HookAnswer
	}{
		{"claude stop", "claude", string(read(t, "payloads/claude/Stop.json")), cliClaude, false, wire.PhaseDone,
			wire.HookAnswer{Decision: "block", Reason: "Feedback b7"}},
		{"claude prompt", "claude", string(read(t, "payloads/claude/UserPromptSubmit.json")), cliClaude, false, wire.PhaseWorking,
			wire.HookAnswer{HookSpecificOutput: &wire.HookOutput{HookEventName: "UserPromptSubmit", AdditionalContext: "Feedback b7"}}},
		{"opencode pending", "opencode", feedbackPending, "cli:ses_1", true, "",
			wire.HookAnswer{Feedback: &wire.FeedbackOrder{Batch: "b7", SessionID: "ses_1", Text: "Feedback b7"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, book, _, _ := newIngest(t)
			in := &fakeInbox{item: FeedItem{Batch: "b7", Text: "Feedback b7"}}
			// A field of the answerer stays in the answer with the feed.
			g.WithInbox(in).WithAnswerer(&fakeAnswerer{answ: wire.HookAnswer{Sessions: []string{"s1"}}})
			ans, err := g.Ingest(context.Background(), tc.harness, server.HookCall{Payload: []byte(tc.raw)})
			if err != nil {
				t.Fatal(err)
			}
			tc.want.Sessions = []string{"s1"}
			if !reflect.DeepEqual(ans, tc.want) {
				t.Fatalf("answer %+v", ans)
			}
			p := readPayload([]byte(tc.raw))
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
	addOrca(t, book, "P1", "opencode", "ses_1", "/work", wire.PhaseDone, time.Unix(900, 0))
	if _, err := g.Ingest(context.Background(), "opencode", server.HookCall{Env: paneEnv("P2"), Payload: []byte(feedbackPending)}); err != nil {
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
		env                wire.HookEnv
		spooled            bool
	}{
		{"codex", "codex", string(read(t, "payloads/codex/Stop.json")), wire.HookEnv{}, false},
		{"visor session", "claude", string(read(t, "payloads/claude/Stop.json")), wire.HookEnv{OversireSession: "s1"}, false},
		{"spooled", "claude", string(read(t, "payloads/claude/Stop.json")), wire.HookEnv{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, _, _, _ := newIngest(t)
			in := &fakeInbox{item: FeedItem{Batch: "b7", Text: "Feedback b7"}}
			g.WithInbox(in)
			call := server.HookCall{Env: tc.env, Payload: []byte(tc.raw)}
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
			call := server.HookCall{Payload: []byte(tc.raw)}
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

func TestHookAsk(t *testing.T) {
	for _, tc := range []struct {
		name, file, answer string
		status             int
		spooled            bool
	}{
		{"block", "Stop", `{"decision":"block","reason":"Feedback b7 on onboarding-flow."}`, http.StatusOK, false},
		{"context", "UserPromptSubmit", `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"Feedback b7."}}`, http.StatusOK, false},
		{"4xx", "Stop", `{"error":"bad hook call"}`, http.StatusBadRequest, false},
		{"5xx", "Stop", `{"error":"down"}`, http.StatusInternalServerError, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got server.HookCall
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&got)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer srv.Close()
			spool := filepath.Join(t.TempDir(), "hooks.jsonl")
			h := NewHook(srv.URL, spool)
			h.Getenv = func(string) string { return "" }
			var out bytes.Buffer
			h.Run(context.Background(), "claude", bytes.NewReader(read(t, "payloads/claude/"+tc.file+".json")), &out)
			want := "{}\n"
			if tc.status == http.StatusOK {
				want = tc.answer + "\n"
			}
			if out.String() != want {
				t.Fatalf("stdout %q, want %q", out.String(), want)
			}
			if _, err := os.Stat(spool); (err == nil) != tc.spooled {
				t.Fatalf("spool: %v", err)
			}
			if readPayload(got.Payload).HookEventName != tc.file {
				t.Fatalf("posted %+v", got)
			}
		})
	}
}
