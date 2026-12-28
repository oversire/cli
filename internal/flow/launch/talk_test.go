package launch_test

import (
	"cmp"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/flowtest"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

// talk are the routes of a daemon that a talk to a session calls.
func (d *daemon) talk(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		i := slices.IndexFunc(d.live, func(s wire.DaemonSession) bool { return s.ID == r.PathValue("id") })
		if i < 0 {
			webserver.WriteError(w, http.StatusNotFound, "There is no session.")
			return
		}
		webserver.WriteJSON(w, http.StatusOK, d.live[i])
	})
	mux.HandleFunc("POST /v1/sessions/{id}/ask", func(w http.ResponseWriter, r *http.Request) {
		var a wire.SessionAsk
		json.NewDecoder(r.Body).Decode(&a)
		d.did("ask %s %s %d %v", r.PathValue("id"), a.Text, a.TimeoutSec, a.ReadOnly == nil || *a.ReadOnly)
		if a.Text == "slow" {
			webserver.WriteJSON(w, http.StatusGatewayTimeout, wire.SessionAskReply{Error: "timeout", Message: "No reply in time.", ScreenTail: "busy"})
			return
		}
		webserver.WriteJSON(w, http.StatusOK, wire.SessionAskReply{Reply: "yes"})
	})
	mux.HandleFunc("GET /v1/runbook-runs", func(w http.ResponseWriter, r *http.Request) {
		out := []wire.RunbookRun{}
		for _, run := range d.runs {
			if run.Item.Key == r.URL.Query().Get("item") {
				out = append(out, run)
			}
		}
		webserver.WriteJSON(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /v1/questions/{id}/answer", func(w http.ResponseWriter, r *http.Request) {
		var a wire.QuestionAnswer
		json.NewDecoder(r.Body).Decode(&a)
		b, _ := json.Marshal(a.Items)
		d.did("answer %s %s %s", r.PathValue("id"), b, a.Note)
		if a.ID == "gone" {
			webserver.WriteJSON(w, http.StatusBadRequest, wire.DaemonAnswerResult{Result: wire.AnswerError, Message: "The question is gone."})
			return
		}
		webserver.WriteJSON(w, http.StatusOK, wire.DaemonAnswerResult{Result: wire.AnswerSent})
	})
	mux.HandleFunc("GET /v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, wire.DaemonWorkspacesPage{Workspaces: []wire.DaemonWorkspace{{ID: "card1", Runtime: "orca",
			Terminals: []wire.DaemonTerminal{{ID: "old", Orphaned: true}, {ID: "t2"}}}}})
	})
	mux.HandleFunc("POST /v1/reveal", func(w http.ResponseWriter, r *http.Request) {
		var ref wire.SessionRef
		json.NewDecoder(r.Body).Decode(&ref)
		if !d.screen {
			webserver.WriteError(w, http.StatusNotImplemented, "not supported")
			return
		}
		d.did("reveal %s %s", ref.Workspace.Account.Provider, ref.ID)
		w.WriteHeader(http.StatusNoContent)
	})
}

// session is a live session of the runtime oversire.
func session(id, key string, change ...func(*wire.DaemonSession)) wire.DaemonSession {
	s := wire.DaemonSession{ID: id, Runtime: "oversire", Harness: "claude", Workspace: "w1", Cwd: "/code/fake", Key: key,
		State: wire.PhaseWorking, UpdatedAt: now}
	for _, f := range change {
		f(&s)
	}
	return s
}

func ended(s *wire.DaemonSession) { s.State = wire.PhaseDone }

func older(s *wire.DaemonSession) { s.UpdatedAt = now.Add(-time.Hour) }

func TestTalk(t *testing.T) {
	home := func(list ...wire.DaemonSession) func(*rig) { return func(r *rig) { r.self.live = list } }
	there := func(list ...wire.DaemonSession) func(*rig) { return func(r *rig) { r.mini.live = list } }
	const send = `{"key":"fake-1","text":"go on"}`
	door := flowtest.Abs("/work/door")
	for _, tc := range []struct {
		name  string
		setup func(*rig)
		id    string
		args  string
		agent string
		// status "" is ok.
		status  wire.AppCallStatus
		summary string
		data    string // a part of the data
		self    []string
		mini    []string
	}{
		{name: "send at home", setup: home(session("a", "work:FAKE-1")), id: "session.send", args: send,
			summary: "Sent to the session of FAKE-1.", self: []string{"send a go on"}},
		{name: "send to the second machine", setup: there(session("b", "work:FAKE-1")), id: "session.send", args: send,
			summary: "Sent to the session of FAKE-1.", mini: []string{"send b go on"}},
		{name: "two sessions of one item, the newest live one", id: "session.send", args: send,
			setup: func(r *rig) {
				r.self.live = []wire.DaemonSession{session("a", "work:FAKE-1", older), session("done", "work:FAKE-1", ended)}
				r.mini.live = []wire.DaemonSession{session("b", "work:FAKE-1")}
			},
			summary: "Sent to the session of FAKE-1.", mini: []string{"send b go on"}},
		{name: "a live Plan session before an ended Work session", id: "session.history", args: `{"key":"FAKE-1"}`,
			setup:   home(session("a", "work:FAKE-1", ended), session("p", "plan:FAKE-4+FAKE-1")),
			summary: "3 turns.", data: `"turns":3`, self: []string{"history p"}},
		{name: "an ended Work session alone", id: "session.history", args: `{"key":"FAKE-1"}`,
			setup: home(session("a", "work:FAKE-1", ended)), summary: "3 turns.", self: []string{"history a"}},
		{name: "the session of a runbook step", id: "session.history", args: `{"key":"FAKE-1"}`,
			setup: func(r *rig) {
				r.mini.live = []wire.DaemonSession{session("s", "runbook:rb_1.implement.1")}
				r.mini.runs = []wire.RunbookRun{{ID: "rb_1", Item: wire.ItemRef{Key: "FAKE-1"}, Steps: []wire.StepRun{{DaemonSession: "s"}}}}
			},
			summary: "3 turns.", mini: []string{"history s"}},
		{name: "the link of the item", id: "session.tail", args: `{"key":"FAKE-1"}`,
			setup: func(r *rig) {
				r.self.live = []wire.DaemonSession{session("p9", "")}
				r.link("FAKE-1", "p9", "mbp")
			},
			summary: "$ go test\nok", self: []string{"read p9 40"}},
		{name: "the only live session in the bound folder", id: "session.tail", args: `{"key":"FAKE-1","lines":900}`,
			setup: func(r *rig) {
				r.bind("FAKE-1", door)
				r.self.live = []wire.DaemonSession{session("f", "", func(s *wire.DaemonSession) { s.Cwd = filepath.Join(door, "cli") })}
			},
			summary: "$ go test\nok", self: []string{"read f 200"}},
		{name: "two sessions in the bound folder", id: "session.tail", args: `{"key":"FAKE-1"}`,
			setup: func(r *rig) {
				r.bind("FAKE-1", door)
				in := func(s *wire.DaemonSession) { s.Cwd = door }
				r.self.live = []wire.DaemonSession{session("f", "", in), session("g", "", in)}
			},
			status: wire.AppCallNotAllowed, summary: "FAKE-1 has no session."},
		{name: "no session", id: "session.send", args: send, status: wire.AppCallNotAllowed, summary: "FAKE-1 has no session."},
		{name: "no key", id: "session.history", args: `{}`, status: wire.AppCallNotAllowed,
			summary: "Give the key of an item, for example OVERSIRE-12."},
		{name: "the sessions machine is offline", setup: func(r *rig) { r.sessionsOn("gone") }, id: "session.send", args: send,
			status: wire.AppCallFailed, summary: "gone is offline. It was never seen."},
		{name: "an empty text", setup: home(session("a", "work:FAKE-1")), id: "session.send", args: `{"key":"FAKE-1","text":""}`,
			status: wire.AppCallNotAllowed, summary: "The text is empty."},
		{name: "an agent sends", setup: home(session("a", "work:FAKE-1")), id: "session.send", args: send, agent: "claude",
			status: wire.AppCallNotAllowed, summary: "An agent cannot run session.send. Ask the user to run it."},
		{name: "stop a session at home", setup: home(session("a", "work:FAKE-1")), id: "session.stop", args: `{"id":"a"}`,
			summary: "The session stops.", self: []string{"stop a"}},
		{name: "stop a session of another machine", setup: there(session("b", "")), id: "session.stop",
			args: `{"machine":"Mini","id":"b"}`, summary: "The session stops.", mini: []string{"stop b"}},
		{name: "stop no session", id: "session.stop", args: `{"machine":"mini","id":"zz"}`,
			status: wire.AppCallNotAllowed, summary: "No session with this id on mini."},
		{name: "stop an ended session", setup: home(session("a", "", ended)), id: "session.stop", args: `{"id":"a"}`,
			status: wire.AppCallNotAllowed, summary: "The session ended already."},
		{name: "an agent stops", setup: home(session("a", "")), id: "session.stop", args: `{"id":"a"}`, agent: "claude",
			status: wire.AppCallNotAllowed, summary: "An agent cannot run session.stop. Ask the user to run it."},

		{name: "the list of all machines", id: "session.list", args: `{}`,
			setup: func(r *rig) {
				r.self.live = []wire.DaemonSession{session("a", "work:FAKE-1")}
				r.mini.live = []wire.DaemonSession{session("b", "", func(s *wire.DaemonSession) {
					s.Cwd, s.Reason = "/code/fake/.wt/fake-4", wire.ReasonQuestion
				})}
			},
			summary: "2 sessions.", data: `"machine":"mini","id":"b","key":"FAKE-4","title":"Paint it","local":false,"agent":"claude","runtime":"oversire",` +
				`"state":"needsInput","since":"0001-01-01T00:00:00Z","workspace":"w1"}],"offline":[{"machine":"gone"}]`},

		{name: "the sessions of a machine", setup: there(session("b", "work:FAKE-1")), id: "machine.sessions", args: `{"machine":"Mini"}`,
			summary: "1 session.", data: `"machine":"mini"`},
		{name: "an offline machine", id: "machine.sessions", args: `{"machine":"gone"}`,
			summary: "gone is offline. It was never seen.", data: `{"offline":true}`},
		{name: "an unknown machine", id: "session.read", args: `{"machine":"nas","session":"b"}`,
			summary: "nas is not in the group.", data: `{"offline":true}`},
		{name: "read a session", id: "session.read", args: `{"machine":"mini","session":"b"}`,
			setup:   there(session("b", "work:FAKE-1", func(s *wire.DaemonSession) { s.LastMessage = "Ready." })),
			summary: "claude on mini: working. Ready.", data: `"screen":["$ go test","ok"]`, mini: []string{"read b 40"}},
		{name: "read no session", id: "session.read", args: `{"machine":"mini","session":"zz"}`,
			status: wire.AppCallFailed, summary: "Read session on mini: There is no session."},
		{name: "ask", id: "session.ask", args: `{"machine":"mini","session":"b","text":"done?","timeoutSec":600}`,
			summary: "yes", mini: []string{"ask b done? 600 true"}},
		{name: "ask with write, a short timeout", id: "session.ask", args: `{"machine":"mini","session":"b","text":"fix","timeoutSec":1,"readOnly":false}`,
			summary: "yes", mini: []string{"ask b fix 10 false"}},
		{name: "ask gets no reply", id: "session.ask", args: `{"machine":"mini","session":"b","text":"slow"}`,
			status: wire.AppCallFailed, summary: "Ask session on mini: No reply in time.\nScreen:\nbusy", mini: []string{"ask b slow 180 true"}},
		{name: "ask an empty text", id: "session.ask", args: `{"machine":"mini","session":"b","text":""}`,
			status: wire.AppCallNotAllowed, summary: "The text is empty."},
		{name: "an agent asks", id: "session.ask", args: `{"machine":"mini","session":"b","text":"done?"}`, agent: "claude",
			status: wire.AppCallNotAllowed, summary: "An agent cannot run session.ask. Ask the user to run it."},

		{name: "start with no repo", id: "order.start", args: `{"machine":"mini","key":"FAKE-1"}`,
			status: wire.AppCallNotAllowed, summary: "Give the repo path on mini."},
		{name: "start an item that is not loaded", id: "order.start", args: `{"machine":"mini","key":"FAKE-9","repo":"/r"}`,
			status: wire.AppCallNotAllowed, summary: "No loaded item FAKE-9."},
		{name: "start an agent of another machine", id: "order.start", args: `{"machine":"mbp","key":"FAKE-1","repo":"/r","agent":"there"}`,
			status: wire.AppCallNotAllowed, summary: "there runs only on mini. Run sessions on is mbp."},
		{name: "an order that is not there", id: "order.get", args: `{"machine":"mini","id":"wo-1"}`,
			status: wire.AppCallFailed, summary: "Order state on mini: not found"},

		{name: "answer a question", id: "question.answerRemote",
			args:    `{"machine":"mini","id":"q1","answers":{"b":["yes","no"],"a":"text"},"note":"n"}`,
			summary: "The answer is sent.",
			mini:    []string{`answer q1 [{"id":"a","choices":[],"other":"text"},{"id":"b","choices":["yes","no"]}] n`}},
		{name: "a refused answer", id: "question.answerRemote", args: `{"machine":"mini","id":"gone","answers":{"a":"x"}}`,
			status: wire.AppCallFailed, summary: "Answer on machine on mini: The question is gone.",
			mini: []string{`answer gone [{"id":"a","choices":[],"other":"x"}] `}},
		{name: "answer with no answers", id: "question.answerRemote", args: `{"machine":"mini","id":"q1","answers":{}}`,
			status: wire.AppCallNotAllowed, summary: "Give the answers."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			res := r.call(tc.id, tc.args, tc.agent)
			want := tc.status
			if want == "" {
				want = wire.AppCallOK
			}
			if res.Status != want || res.Summary != tc.summary || !strings.Contains(string(res.Data), tc.data) {
				t.Errorf("got %s %q %s", res.Status, res.Summary, res.Data)
			}
			if !slices.Equal(r.self.calls, tc.self) || !slices.Equal(r.mini.calls, tc.mini) {
				t.Errorf("calls at home %q, on mini %q", r.self.calls, r.mini.calls)
			}
		})
	}
}

// order.start does not wait for the session: order.get reads the order.
func TestStartOnMachine(t *testing.T) {
	r := newRig(t)
	res := r.call("order.start", `{"machine":"mini","key":"fake-1","repo":"/there/fake"}`, "")
	var data struct{ ID string }
	if err := json.Unmarshal(res.Data, &data); err != nil || res.Summary != "Order "+data.ID+" starts FAKE-1 on mini. Read it with order.get." {
		t.Fatalf("%s %q %s", res.Status, res.Summary, res.Data)
	}
	var got wire.AppCallResult
	for range 200 {
		if got = r.call("order.get", `{"machine":"mini","id":"`+data.ID+`"}`, ""); got.Summary == "The order is done." {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got.Summary != "The order is done." || !strings.Contains(string(got.Data), `"paneKey":"p1"`) {
		t.Fatalf("%q %s", got.Summary, got.Data)
	}
	p := r.mini.starts[0]
	if p.Repo != "/there/fake" || p.Command != "" || p.Agent != "claude" || p.Item.Key != "FAKE-1" ||
		!strings.HasPrefix(p.Prompt, "work on https://x/FAKE-1 in worktree group .wt/fake-1") {
		t.Fatalf("%+v", p)
	}
}

func TestReveal(t *testing.T) {
	orca := func(s *wire.DaemonSession) { s.Runtime, s.Terminal = "orca", "t1" }
	home := func(r *rig) {
		r.self.screen, r.self.live = true, []wire.DaemonSession{session("a", "work:FAKE-1", orca)}
	}
	for _, tc := range []struct {
		name    string
		setup   func(*rig)
		args    string
		from    string // the machine of the caller
		summary string
		calls   []string
	}{
		{name: "this machine", setup: home, args: `{"key":"fake-1"}`, summary: "Orca shows the terminal of FAKE-1.", calls: []string{"reveal orca t1"}},
		{name: "a session on another machine", args: `{"key":"FAKE-1"}`,
			setup:   func(r *rig) { r.mini.live = []wire.DaemonSession{session("b", "work:FAKE-1", orca)} },
			summary: "Orca cannot show the terminal: it runs on mini."},
		{name: "a caller of another Mac", setup: home, args: `{"key":"FAKE-1"}`, from: "mba",
			summary: "Orca cannot show the terminal: it runs on mbp."},
		{name: "a runtime with no screen", args: `{"key":"FAKE-1"}`,
			setup:   func(r *rig) { r.self.live = []wire.DaemonSession{session("a", "work:FAKE-1")} },
			summary: "Orca cannot show the terminal: it runs on mbp."},
		{name: "no session", args: `{"key":"FAKE-1"}`, summary: "Give the key of an item with a session."},
		{name: "a card", setup: home, args: `{"card":"card1"}`, summary: "Orca shows the worktree.", calls: []string{"reveal orca t2"}},
		{name: "a card that is not there", setup: home, args: `{"card":"no"}`,
			summary: "Orca cannot show the worktree: The worktree has no live terminal."},
		{name: "a card of the sessions machine", setup: func(r *rig) { r.sessionsOn("mini") }, args: `{"card":"no"}`,
			summary: "Orca cannot show the worktree: it runs on mini."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			who := event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: cmp.Or(tc.from, "mbp")}
			res, err := r.acts.Command(t.Context(), who, "session.reveal", wire.ActionRequest{Args: json.RawMessage(tc.args)})
			if err != nil || res.Summary != tc.summary || !slices.Equal(r.self.calls, tc.calls) {
				t.Errorf("%v %s %q %q", err, res.Status, res.Summary, r.self.calls)
			}
		})
	}
}
