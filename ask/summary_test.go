package ask

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/flow/aijobs"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

// summaryRig is one machine, mbp: its routes, its AI engine, and a group whose calls reach the routes.
type summaryRig struct {
	mux      *http.ServeMux
	ran      []wire.AITask
	noEngine bool
	history  []wire.LastTurn
	screen   []string
}

func (r *summaryRig) Run(_ context.Context, t wire.AITask) (wire.AIResult, error) {
	if r.noEngine {
		return wire.AIResult{}, ai.ErrNotConfigured
	}
	r.ran = append(r.ran, t)
	if t.Kind == "question" {
		return wire.AIResult{Text: "It added the relay."}, nil
	}
	return wire.AIResult{Text: `{"done":["a fix"],"files":["a.go"]}`}, nil
}

func (r *summaryRig) Self() wire.GroupMember                       { return wire.GroupMember{Machine: "mbp"} }
func (r *summaryRig) MemberEndpoint(string) (string, string, bool) { return "", "", false }

func (r *summaryRig) Call(_ context.Context, machine, method, path string, body, out any) error {
	if machine != "mbp" {
		return errors.New(machine + " does not answer")
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	r.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		var e struct{ Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &e)
		return &fleet.RemoteError{Code: w.Code, Text: e.Error}
	}
	return json.Unmarshal(w.Body.Bytes(), out)
}

type oneSession struct{}

func (oneSession) Get(id string) (wire.DaemonSession, bool) {
	return wire.DaemonSession{ID: "s1"}, id == "s1"
}

type noChat struct{}

func (noChat) Chat(context.Context, wire.DaemonSession) (runtime.TurnSource, error) {
	return nil, runtime.ErrNoView
}

// OVERSIRE-1312: the summary of a session and a question about it, through the actions and the routes.
func TestSessionSummary(t *testing.T) {
	ops, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), store.Shapes(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ops.Close() })
	r := &summaryRig{mux: http.NewServeMux(), history: []wire.LastTurn{{Prompt: "fix it", Text: "I fixed it."}}}
	at := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	s := aijobs.NewSummaries(aijobs.SummaryOptions{Book: oneSession{}, Chats: noChat{}, AI: r, Group: r, Now: func() time.Time { return at },
		Out: ai.NewOutputs(fleet.NewCollection[wire.AIOutput](ops, "ai-outputs", func() string { return "mbp" }), time.Now),
		History: func(context.Context, wire.DaemonSession, wire.HistoryBudget) (wire.SessionDigest, error) {
			if r.history == nil {
				return wire.SessionDigest{}, errors.New("no history")
			}
			return wire.SessionDigest{Last: r.history}, nil
		},
		Screen: func(context.Context, wire.DaemonSession) ([]string, error) { return r.screen, nil },
		Item:   func(wire.DaemonSession) (string, string) { return "FAKE-1", "Fix the door" },
	})
	for _, route := range webserver.SummaryRoutes(s, r) {
		r.mux.HandleFunc(route.Pattern, route.Handle)
	}
	book := action.NewBook(action.Options{Machine: "mbp"})
	book.Add(s.Actions()...)

	for _, tc := range []struct {
		name, id, args string
		setup          func()
		summary, data  string // data: a part of the JSON
		refused        string
		input          string // the text that the AI reads
	}{
		{name: "no summary yet", id: "session.summary", args: `{"id":"s1"}`, summary: "The session has no summary.", data: "null"},
		{name: "a new summary", id: "session.summarize", args: `{"id":"s1"}`, summary: "The summary is ready.",
			data: `{"done":["a fix"],"files":["a.go"],"decisions":[],"questions":[],"at":"2026-10-22T09:00:00Z"}`, input: "user: fix it\nassistant: I fixed it."},
		{name: "the summary stays", id: "session.summary", args: `{"id":"s1","machine":"mbp"}`, summary: "The summary is ready.", data: `"done":["a fix"]`},
		{name: "a question", id: "session.about", args: `{"id":"s1","question":"what?"}`, summary: "It added the relay.", data: `"answer"`,
			input: "user: fix it\nassistant: I fixed it."},
		{name: "no history: the screen", setup: func() { r.history, r.screen = nil, []string{"$ go test", "ok"} }, id: "session.about",
			args: `{"id":"s1","question":"what?"}`, summary: "It added the relay.", input: "$ go test\nok"},
		{name: "no text", setup: func() { r.screen = nil }, id: "session.summarize", args: `{"id":"s1"}`, refused: "The session has no text yet."},
		{name: "no engine", setup: func() { r.noEngine, r.screen = true, []string{"ok"} }, id: "session.summarize", args: `{"id":"s1"}`,
			refused: ai.ErrNotConfigured.Error()},
		{name: "no session", id: "session.summarize", args: `{"id":"zz"}`, refused: "No session with this id on mbp."},
		{name: "a machine that does not answer", id: "session.summary", args: `{"id":"s1","machine":"mini"}`, refused: "mini does not answer"},
	} {
		if tc.setup != nil {
			tc.setup()
		}
		r.ran = nil
		a, err := book.Run(context.Background(), tc.id, action.Call{Args: json.RawMessage(tc.args)})
		if tc.refused != "" {
			if err == nil || err.Error() != tc.refused {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		data, _ := json.Marshal(a.Data)
		if err != nil || a.Summary != tc.summary || !strings.Contains(string(data), tc.data) {
			t.Errorf("%s: %v %q %s", tc.name, err, a.Summary, data)
		}
		if tc.input != "" && (len(r.ran) != 1 || r.ran[0].Input.Text != tc.input) {
			t.Errorf("%s: the AI read %+v", tc.name, r.ran)
		}
	}
}
