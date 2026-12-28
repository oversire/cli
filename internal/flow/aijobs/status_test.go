package aijobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/internal/vendors"
)

const (
	statusTask   = "status of one coding agent session"
	asks         = "I need you to set the secret."
	asksHash     = "753cd6b14bd78081"
	blockedReply = "```json\n" + `{"state":"Blocked","headline":"Shipped. Test it.","done":["a","b","c","d","e"],"next":[],` +
		`"needsYou":[{"text":"Test Tell the agent","kind":"manual-check"},"Set the secret",""],"blockedBy":["a-1","oversire-12","x"]}` + "\n```"
)

var claudeScreen = []string{"❯ tune the engine", "⏺ The tests run.", "✻ Cooking… (1m 2s)", "────────", "❯ ", "────────", "  ⏵⏵ auto mode on"}

type noHints struct{}

func (noHints) Append(vendors.ProviderEvent) {}

// statusHome is a jobsHome with the sessions, the events and the project A: A-1 is open and A-2 is done.
type statusHome struct {
	*jobsHome
	book    *session.Book
	rows    *usage.Events
	job     *aijobs.Status
	world   aijobs.World
	screen  func() []string
	history error
}

func newStatusHome(t *testing.T, used int) *statusHome {
	t.Helper()
	h := &statusHome{jobsHome: newJobsHome(t, time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), used),
		screen: func() []string { return claudeScreen }}
	h.reply = func(string) string { return blockedReply }
	dir, quiet := t.TempDir(), slog.New(slog.DiscardHandler)
	h.book = session.NewBook("mbp", noHints{}, h.Now)
	rows := usagetest.Open(t, h.Now)
	telemetry, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { telemetry.Close() })
	h.rows = rows
	feed := poll.NewBook(poll.BookConfig{DB: telemetry, Changed: func([]string) {}, Log: quiet})
	item := func(id, key, status string) source.Item {
		return source.Item{ID: id, Key: key, Title: "Tune the engine", Body: "Make it fast.", StatusOptionID: status}
	}
	ref := session.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "ws"}, ID: "p1"}
	if err := feed.PutProject(context.Background(), source.TrackerRead{
		Summary:       source.Project{Ref: ref, Identifier: "A", Title: "A"},
		StatusOptions: []source.StatusOption{{ID: "doing", Name: "In Progress", Group: "started"}, {ID: "done", Name: "Done", Group: "completed"}},
		Items:         []source.Item{item("i1", "A-1", "doing"), item("i2", "A-2", "done")},
		FetchedAt:     h.Now(),
	}, nil); err != nil {
		t.Fatal(err)
	}
	h.world = aijobs.World{Sessions: h.book, Rows: rows.Log().Query,
		Board: work.NewBoard(work.Options{Docs: feed, Settings: h.Settings, Now: h.Now, Log: quiet}),
		Links: func(string) (string, string) { return "#7 open", "Passed" },
		History: func(context.Context, session.DaemonSession, session.HistoryBudget) (session.SessionDigest, error) {
			return session.SessionDigest{Turns: 1, Last: []session.LastTurn{{Prompt: "Tune it", Text: "It is fast.", Tools: 3}}}, h.history
		},
		Screen: func(context.Context, session.DaemonSession) ([]string, error) { return h.screen(), nil },
	}
	h.job = aijobs.NewStatus(h.Options, h.world)
	return h
}

func (h *statusHome) session(key string, state session.SessionPhase, message string) {
	runtime, start := "orca", "work:"+key
	h.book.Apply(session.Patch{ID: "t:" + key, Source: session.FromHook, Runtime: &runtime, Key: &start, State: &state, LastMessage: &message})
}

// live runs one life of the job for d.
func (h *statusHome) live(d time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	job := aijobs.NewStatus(h.Options, h.world)
	go func() {
		defer close(done)
		if err := job.Run(ctx); err != nil {
			h.t.Error(err)
		}
	}()
	time.Sleep(d)
	cancel()
	<-done
}

func (h *statusHome) record() (r aijobs.Record) {
	h.Out.Body("session-status", "A-1", &r)
	return r
}

// write keeps a record as a decision of a person in an app does.
func (h *statusHome) write(r aijobs.Record) {
	h.t.Helper()
	if err := h.Out.Put("session-status", "A-1", r.Message, r, 200); err != nil {
		h.t.Fatal(err)
	}
}

func (h *statusHome) calls(want int) {
	h.t.Helper()
	if got := h.count(statusTask); got != want {
		h.t.Fatalf("calls: %d, want %d", got, want)
	}
}

func (h *statusHome) decide(actor event.ActorType) {
	h.t.Helper()
	time.Sleep(time.Second)
	now := h.Now()
	if _, err := h.rows.Append(context.Background(), []event.Draft{{ID: "test:" + string(actor), At: now, Kind: session.KindQuestionAnswered,
		Item: "A-1", ActorType: actor, Actor: "x", Via: "app", Machine: "mbp", Summary: "Answered the question"}}); err != nil {
		h.t.Fatal(err)
	}
}

func TestStatus(t *testing.T) {
	// quietDone is a done result of a quiet screen: with AI mode auto it frees the queue slot with no person.
	quietDone := func(mode, handled string, released ...string) func(t *testing.T, h *statusHome) {
		return func(t *testing.T, h *statusHome) {
			h.edit(settings.Agents, map[string]any{"aiMode": mode})
			h.reply = func(string) string { return "```json\n" + `{"state":"Done","headline":"Shipped."}` + "\n```" }
			var got []string
			h.job.WithHooks(aijobs.Hooks{Release: func(key string) { got = append(got, key) }})
			h.session("A-1", session.PhaseWorking, "")
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error)
			go func() { done <- h.job.Run(ctx) }()
			time.Sleep(40 * time.Minute)
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			if r := h.record(); r.Phase != "quiet" || r.Handled != handled || !slices.Equal(got, released) {
				t.Errorf("%+v, released %q", r, got)
			}
		}
	}
	for _, tc := range []struct {
		name string
		used int
		run  func(t *testing.T, h *statusHome)
	}{
		{name: "a turn end writes one record, the same message has no second call, also after a restart", run: func(t *testing.T, h *statusHome) {
			h.session("A-1", session.PhaseDone, asks)
			h.live(5 * time.Minute)
			h.calls(1)
			r := h.record()
			want := aijobs.Record{ID: r.ID, Key: "A-1", At: r.At, Since: r.Since, Ticks: []bool{false, false}, Trigger: "turnEnd", ByAI: true,
				Phase: "done", Message: asksHash, Read: "Read 1 turn and the description", Handled: "open",
				Reply: aijobs.Reply{State: "blocked", Headline: "Shipped. Test it.", Done: []string{"a", "b", "c", "d"}, Next: []string{},
					NeedsYou:  []aijobs.Step{{Text: "Test Tell the agent", Kind: "manual-check"}, {Text: "Set the secret", Kind: "other"}},
					BlockedBy: []string{"OVERSIRE-12"}}}
			if r.ID == "" || !reflect.DeepEqual(r, want) {
				t.Fatalf("%+v", r)
			}
			for _, part := range []string{"Item A-1: Tune the engine", "Plane status: In progress. Session state: Session done.",
				"CI: Passed. PR: #7 open.", "Make it fast.", "AGENT (3 tool calls)"} {
				if h.count(part) != 1 {
					t.Errorf("the input has no %q: %s", part, h.tasks)
				}
			}
			h.live(5 * time.Minute)
			h.calls(1)
			h.session("A-1", session.PhaseWaiting, "Another message.")
			h.live(time.Minute)
			h.calls(2)
		}},
		{name: "a decision of a person after the status gives one call", run: func(t *testing.T, h *statusHome) {
			h.session("A-1", session.PhaseWaiting, asks)
			h.live(time.Minute)
			h.decide(event.ActorAgent)
			h.live(time.Minute)
			h.calls(1)
			h.decide(event.ActorHuman)
			h.live(5 * time.Minute)
			h.calls(2)
			if r := h.record(); r.Trigger != "decision" || r.Phase != "needsInput" || h.count("Answered the question") != 1 {
				t.Fatalf("%+v", r)
			}
		}},
		{name: "a quiet screen gives one call", run: func(t *testing.T, h *statusHome) {
			h.session("A-1", session.PhaseWorking, "")
			h.live(10*time.Minute + 30*time.Second)
			h.calls(0)
			h.live(30 * time.Minute)
			h.calls(1)
			h.live(30 * time.Minute)
			h.calls(1)
			if r := h.record(); r.Trigger != "idle" || r.Phase != "quiet" || h.count("The tests run.") != 1 || h.count("Cooking") != 0 {
				t.Fatalf("%+v %s", r, h.tasks)
			}
		}},
		{name: "a done result frees the slot with AI mode auto", run: quietDone("auto", "approved", "A-1")},
		{name: "a done result stays open with AI mode ask", run: quietDone("ask", "open")},
		{name: "a screen that changes gives none", run: func(t *testing.T, h *statusHome) {
			n := 0
			h.screen = func() []string { n++; return []string{"line " + strconv.Itoa(n)} }
			h.session("A-1", session.PhaseWorking, "")
			h.live(30 * time.Minute)
			h.calls(0)
		}},
		{name: "a limited session has none", run: func(t *testing.T, h *statusHome) {
			h.session("A-1", session.PhaseLimited, asks)
			h.live(30 * time.Minute)
			h.calls(0)
		}},
		{name: "a done item has none", run: func(t *testing.T, h *statusHome) {
			h.session("A-2", session.PhaseDone, asks)
			h.live(30 * time.Minute)
			h.calls(0)
		}},
		{name: "no status with AI mode off", run: func(t *testing.T, h *statusHome) {
			h.edit(settings.Agents, map[string]any{"aiMode": "off"})
			h.session("A-1", session.PhaseDone, asks)
			h.live(30 * time.Minute)
			h.calls(0)
			if _, err := h.job.Read(context.Background(), "A-1"); err == nil || !strings.Contains(err.Error(), "needs AI") {
				t.Fatal(err)
			}
		}},
		{name: "a client daemon has none", run: func(t *testing.T, h *statusHome) {
			h.owns = false
			h.session("A-1", session.PhaseDone, asks)
			h.live(30 * time.Minute)
			h.calls(0)
		}},
		{name: "call 201 of the day does not start", used: 200, run: func(t *testing.T, h *statusHome) {
			h.session("A-1", session.PhaseDone, asks)
			h.live(30 * time.Minute)
			h.calls(0)
		}},
		{name: "a failed history read gives a partial status from the screen", run: func(t *testing.T, h *statusHome) {
			h.history = errors.New("no transcript")
			h.session("A-1", session.PhaseDone, asks)
			h.live(time.Minute)
			if r := h.record(); r.Partial != "The history read failed: no transcript" || r.Read != "Read the screen and the description" ||
				h.count("The tests run.") != 1 {
				t.Fatalf("%+v", r)
			}
		}},
		{name: "a refresh keeps the ticks of the same steps and the snooze of the same message", run: func(t *testing.T, h *statusHome) {
			h.session("A-1", session.PhaseDone, asks)
			h.session("A-2", session.PhaseDone, asks)
			h.live(time.Minute)
			until := h.Now().Add(time.Hour).UTC().Truncate(time.Second)
			r := h.record()
			r.Ticks, r.SnoozedUntil = []bool{false, true}, &until
			h.write(r)
			book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: h.Log})
			book.Add(h.job.Actions()...)
			refresh := func(args string) aijobs.Record {
				a, err := book.Run(context.Background(), "status.refresh", webserver.Call{Args: json.RawMessage(args)})
				records, _ := a.Data.([]aijobs.Record)
				if err != nil || len(records) != 1 || a.Summary != "Read the status of 1 sessions." {
					t.Fatal(a, err)
				}
				return records[0]
			}
			if got := refresh(`{"keys":["a-1"]}`); got.Trigger != "manual" || !reflect.DeepEqual(got.Ticks, r.Ticks) ||
				got.SnoozedUntil == nil || !got.SnoozedUntil.Equal(until) {
				t.Fatalf("%+v", got)
			}
			h.session("A-1", session.PhaseWorking, "Another message.")
			if got := refresh(`{"all":true}`); got.Phase != "working" || !reflect.DeepEqual(got.Ticks, r.Ticks) || got.SnoozedUntil != nil {
				t.Fatalf("%+v", got)
			}
			h.calls(3)
			if _, err := h.job.Read(context.Background(), "A-9"); err == nil || err.Error() != "A-9 has no session." {
				t.Fatal(err)
			}
		}},
		{name: "a decision of the user during the read stays", run: func(t *testing.T, h *statusHome) {
			h.session("A-1", session.PhaseDone, asks)
			h.live(time.Minute)
			h.hold = make(chan struct{})
			done := make(chan aijobs.Record)
			go func() {
				r, err := h.job.Read(context.Background(), "A-1")
				if err != nil {
					t.Error(err)
				}
				done <- r
			}()
			synctest.Wait()
			r := h.record()
			r.Handled = "held"
			h.write(r)
			close(h.hold)
			if got := <-done; got.Handled != "held" || h.record().Handled != "held" {
				t.Fatalf("%+v", got)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { tc.run(t, newStatusHome(t, tc.used)) })
		})
	}
}

func TestStatusReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newStatusHome(t, 0)
		h.session("A-1", session.PhaseDone, asks)
		for _, tc := range []struct{ reply, state string }{
			{reply: `Here it is: {"state":"STUCK","needsYou":[{"text":""},7]} Done.`, state: "stuck"},
			{reply: `{"state":"maybe"}`},
			{reply: "No status."},
		} {
			h.reply = func(string) string { return tc.reply }
			r, err := h.job.Read(context.Background(), "A-1")
			if tc.state == "" {
				if err == nil || err.Error() != "A-1: The AI reply had no status." {
					t.Errorf("%s: %v", tc.reply, err)
				}
				continue
			}
			if err != nil || r.Reply.State != tc.state || len(r.Reply.NeedsYou) != 0 {
				t.Errorf("%s: %+v %v", tc.reply, r.Reply, err)
			}
		}
	})
}

// The fixture holds the field names that the app reads.
func TestRecordFixture(t *testing.T) {
	b, err := os.ReadFile("../../../contract/fixtures/session-status/blocked.json")
	if err != nil {
		t.Fatal(err)
	}
	var r aijobs.Record
	var want, got map[string]any
	if err := errors.Join(json.Unmarshal(b, &r), json.Unmarshal(b, &want)); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(r)
	if err := errors.Join(err, json.Unmarshal(out, &got)); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v: %s", err, out)
	}
}

// The app compares the hash of the record with the hash that it makes of the message.
func TestMessageHash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newStatusHome(t, 0)
		for message, want := range map[string]string{"": "cbf29ce484222325", asks: asksHash,
			"Fertig: café déjà vu 🚀": "57c29d9c98784b0b"} {
			h.session("A-1", session.PhaseDone, message)
			if r, err := h.job.Read(context.Background(), "A-1"); err != nil || r.Message != want {
				t.Errorf("%q: %s %v", message, r.Message, err)
			}
		}
	})
}

func TestResultActions(t *testing.T) {
	for _, tc := range []struct {
		name, action, args string
		state, phase       string
		sendErr            error
		sent, released     []string
		want               func(r *aijobs.Record)
		fail               string
	}{
		{name: "approve sends the nudge to a stuck session", action: "status.approve", args: `{"key":"a-1"}`, state: "stuck",
			sent: []string{"A-1: Go on."}, want: func(r *aijobs.Record) { r.Handled = "approved" }},
		{name: "approve frees the slot of a finished session", action: "status.approve", args: `{"id":"r1"}`, state: "done", phase: "quiet",
			released: []string{"A-1"}, want: func(r *aijobs.Record) { r.Handled = "approved" }},
		{name: "approve of a session that works frees no slot", action: "status.approve", args: `{"key":"A-1"}`, state: "done", phase: "working",
			want: func(r *aijobs.Record) { r.Handled = "approved" }},
		{name: "ask names the open steps", action: "status.ask", args: `{"key":"A-1"}`, state: "unfinished",
			sent: []string{"A-1: The goal of A-1 is not met yet. Continue with:\n- Add the test"}, want: func(r *aijobs.Record) { r.Handled = "approved" }},
		{name: "a failed send keeps the result open", action: "status.ask", args: `{"key":"A-1"}`, state: "unfinished",
			sendErr: webserver.NotAllowed("A-1 has no session."), fail: "Could not send to the session of A-1: A-1 has no session."},
		{name: "hold", action: "status.hold", args: `{"key":"A-1"}`, state: "done", want: func(r *aijobs.Record) { r.Handled = "held" }},
		{name: "mark blocked takes the next steps", action: "status.markBlocked", args: `{"key":"A-1"}`, state: "unfinished",
			want: func(r *aijobs.Record) {
				r.Reply.State, r.Reply.NeedsYou, r.Ticks = "blocked", []aijobs.Step{{Text: "Add the test", Kind: "other"}}, []bool{false}
			}},
		{name: "snooze hides it for one day", action: "status.snooze", args: `{"id":"r1","key":"A-9"}`, state: "blocked",
			want: func(r *aijobs.Record) { until := r.At.Add(24 * time.Hour); r.SnoozedUntil = &until }},
		{name: "an unknown key", action: "status.hold", args: `{"key":"A-9"}`, state: "done", fail: "No session result for A-9."},
		{name: "a result of the app with no AI is kept", action: "status.hold",
			args:  `{"key":"A-1","result":{"id":"app","key":"A-1","at":"2027-01-01T00:00:00Z","handled":"open","reply":{"state":"blocked"}}}`,
			state: "done", want: func(r *aijobs.Record) {
				*r = aijobs.Record{ID: "app", Key: "A-1", At: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Handled: "held",
					Reply: aijobs.Reply{State: "blocked"}}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newStatusHome(t, 0)
				before := aijobs.Record{ID: "r1", Key: "A-1", At: h.Now().UTC().Truncate(time.Second), Phase: tc.phase, Handled: "open",
					Reply: aijobs.Reply{State: tc.state, Next: []string{"Add the test"}, Nudge: "Go on."}}
				h.write(before)
				var sent, released []string
				h.job.WithHooks(aijobs.Hooks{
					Send: func(_ context.Context, key, text string) error {
						if tc.sendErr == nil {
							sent = append(sent, key+": "+text)
						}
						return tc.sendErr
					},
					Release: func(key string) { released = append(released, key) },
				})
				book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: h.Log})
				book.Add(h.job.Actions()...)
				_, err := book.Run(context.Background(), tc.action, webserver.Call{Args: json.RawMessage(tc.args)})
				if tc.fail == "" && err != nil || tc.fail != "" && (err == nil || err.Error() != tc.fail) {
					t.Fatal(err)
				}
				want := before
				if tc.want != nil {
					tc.want(&want)
				}
				got, _ := json.Marshal(h.record())
				wanted, _ := json.Marshal(want)
				if string(got) != string(wanted) || !reflect.DeepEqual(sent, tc.sent) || !reflect.DeepEqual(released, tc.released) {
					t.Errorf("record %s\n  want %s\nsent %q released %q", got, wanted, sent, released)
				}
			})
		})
	}
}
