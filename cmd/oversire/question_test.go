package main

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/ai"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/aijobs"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/questions"
)

func sampleQuestions() []session.DaemonQuestion {
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	one := session.DaemonQuestionItem{ID: "i1", Text: "Which\ndatabase?", Kind: session.QuestionSingle, Options: []session.QuestionOption{{Label: "SQLite"}, {Label: "Postgres"}}}
	two := session.DaemonQuestionItem{ID: "i2", Text: "Why?", Kind: session.QuestionFree}
	return []session.DaemonQuestion{
		{ID: "q1", Session: "s1", Harness: "claude", Via: "hook", Items: []session.DaemonQuestionItem{one}, Answerable: true, AskedAt: at},
		{ID: "q2", Session: "s2", Harness: "codex", Via: "terminal", Items: []session.DaemonQuestionItem{one, two}, AskedAt: at},
	}
}

func TestQuestionLs(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &sesDaemon{questions: sampleQuestions()}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"question", "ls"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "q1  s1") || !strings.Contains(got, "Which database?") || !strings.Contains(got, "q2  s2") {
		t.Fatalf("got\n%s", got)
	}
	out.Reset()
	d.questions = nil
	if err := c.dispatch(context.Background(), []string{"question", "ls"}); err != nil || out.String() != "No open questions.\n" {
		t.Fatal(err, out)
	}
}

// With no app, the daemon lists and hides the questions, and takes the action of a session result.
func TestQuestionsAndResultsOfTheDaemon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	ops, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), webserver.RecordShapes(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ops.Close() })
	book := session.NewBook("mbp", "", nil, time.Now)
	runtime, state, message := agent.RuntimeCLI, session.PhaseDone, "Added it.\n\nShall I go on?"
	book.Apply(session.Patch{ID: "s1", Source: session.FromHook, Runtime: &runtime, State: &state, LastMessage: &message})
	asks := questions.NewChannel(book, nil, nil, nil, nil)
	asks.Check(context.Background(), "s1")
	machines := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), &memSecrets{m: map[string]string{}}, peer.New(http.DefaultClient), nil)

	results := ai.NewOutputs(fleet.NewCollection[ai.AIOutput](ops, "ai-outputs", func() string { return "mbp" }), time.Now)
	if err := results.Put("session-status", "OVERSIRE-12", "", aijobs.Record{ID: "r1", Key: "OVERSIRE-12", Reply: aijobs.Reply{State: "done"}}, 10); err != nil {
		t.Fatal(err)
	}
	var freed []string
	status := aijobs.NewStatus(aijobs.Options{Out: results, Now: time.Now}, aijobs.World{}).
		WithHooks(aijobs.Hooks{Release: func(key string) { freed = append(freed, key) }})

	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	acts.Add(status.Actions()...)
	acts.Add(webserver.QuestionActions(questions.NewBoard(machines, func(session.DaemonSession) string { return "OVERSIRE-12" },
		func(context.Context) []session.DaemonSession { return book.All() }))...)
	app := appDaemon(t, c, append(acts.Routes(), webserver.QuestionRoutes(asks)...)...)
	cfg, _, err := c.paths.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := machines.EnsureCreated(fleet.GroupMember{Machine: "mbp", Host: "mbp", Port: cfg.Serve.Port, Roles: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}

	id := "daemon:mbp:" + asks.Open()[0].ID
	for _, tc := range []struct{ args, want string }{
		{"question ls --all", "1 question."},
		{"question dismiss " + id, "The question is hidden."},
		{"question ls --all", "0 questions."},
		{"session result approve oversire-12", "Approve result: OVERSIRE-12."},
	} {
		out.Reset()
		if err := c.dispatch(context.Background(), strings.Fields(tc.args)); err != nil {
			t.Fatal(tc.args, err)
		}
		if !strings.HasPrefix(out.String(), tc.want) {
			t.Errorf("%s: %q, want %q", tc.args, out, tc.want)
		}
	}
	if app.count() != 0 || !slices.Equal(freed, []string{"OVERSIRE-12"}) {
		t.Errorf("app calls %d, freed %v", app.count(), freed)
	}
}

func TestQuestionAnswerOne(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &sesDaemon{questions: sampleQuestions()}
	fakeDaemon(t, c, d)
	// A text that is an option label picks the option.
	if err := c.dispatch(context.Background(), []string{"question", "answer", "q1", "SQLite", "--note", "small"}); err != nil {
		t.Fatal(err)
	}
	if got := d.last(); got != `POST /v1/questions/q1/answer {"id":"q1","items":[{"id":"i1","choices":["SQLite"]}],"note":"small"}` {
		t.Fatal(got)
	}
	if out.String() != "The answer is sent.\n" {
		t.Fatalf("got %q", out)
	}
	if err := c.dispatch(context.Background(), []string{"question", "answer", "q1", "Something else"}); err != nil {
		t.Fatal(err)
	}
	if got := d.last(); got != `POST /v1/questions/q1/answer {"id":"q1","items":[{"id":"i1","choices":[],"other":"Something else"}]}` {
		t.Fatal(got)
	}
	if err := c.dispatch(context.Background(), []string{"question", "answer", "q2", "--item", "i2", "Because."}); err != nil {
		t.Fatal(err)
	}
	if got := d.last(); !strings.Contains(got, `"items":[{"id":"i2","choices":[],"other":"Because."}]`) {
		t.Fatal(got)
	}
	n := len(d.log)
	for _, args := range [][]string{
		{"question", "answer", "q2", "text"},
		{"question", "answer", "q1"},
		{"question", "answer", "q1", "--choice", "A", "text"},
		{"question", "answer", "q2", "--item", "nope", "text"},
	} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d", args, exitCode(err))
		}
	}
	for _, x := range d.log[n:] {
		if strings.HasPrefix(x, "POST") {
			t.Fatal("a usage error posted", x)
		}
	}
	err := c.dispatch(context.Background(), []string{"question", "answer", "q9", "x"})
	if err == nil || !strings.Contains(err.Error(), "no open question q9") {
		t.Fatal(err)
	}
}

func TestQuestionAnswerOutcomes(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &sesDaemon{questions: sampleQuestions(), routes: map[string]func(http.ResponseWriter, *http.Request){}}
	fakeDaemon(t, c, d)
	// The default handler answers "sent". A route entry cannot override it, so use a second daemon for the other outcomes.
	for result, want := range map[session.AnswerOutcome]string{session.AnswerAlreadyAnswered: "Another client answered", session.AnswerGone: "The question is gone"} {
		res := result
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(session.DaemonQuestionsPage{Questions: sampleQuestions()})
				return
			}
			_ = json.NewEncoder(w).Encode(session.DaemonAnswerResult{Result: res})
		}))
		out.Reset()
		if err := c.dispatch(context.Background(), []string{"question", "answer", "q1", "x"}); err != nil || !strings.Contains(out.String(), want) {
			t.Fatal(result, err, out)
		}
	}
}

func TestQuestionAnswerViaApp(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	if err := c.dispatch(context.Background(), []string{"question", "answer", "q1", "--app", "--choice", "SQLite", "--note", "n"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "question.answer" || string(call.Args) != `{"answer":["SQLite"],"id":"q1","note":"n"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if err := c.dispatch(context.Background(), []string{"question", "answer", "q2", "--app", "--item", "i2", "Because."}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); string(call.Args) != `{"answers":{"i2":"Because."},"id":"q2"}` {
		t.Fatal(string(call.Args))
	}
}

func TestQuestionDismissAndShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "The question is hidden.", `null`)
	if err := c.dispatch(context.Background(), []string{"question", "dismiss", "q1", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "question.dismiss" || string(call.Args) != `{"id":"q1"}` || call.Agent != "agent s1" {
		t.Fatal(call)
	}
	if err := c.dispatch(context.Background(), []string{"question", "dismiss"}); exitCode(err) != 2 {
		t.Fatal(err)
	}

	c2, out2, _ := testCLI(t, "")
	fakeDaemon(t, c2, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/questions/q1/given" {
			_ = json.NewEncoder(w).Encode(map[string]any{"answer": session.QuestionAnswer{ID: "q1", Note: "n", Items: []session.QuestionAnswerItem{{ID: "i1", Choices: []string{"SQLite"}}}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answer": nil})
	}))
	if err := c2.dispatch(context.Background(), []string{"question", "show", "q1"}); err != nil {
		t.Fatal(err)
	}
	if got := out2.String(); !strings.Contains(got, "i1: SQLite") || !strings.Contains(got, "Note: n") {
		t.Fatalf("got %q", got)
	}
	out2.Reset()
	if err := c2.dispatch(context.Background(), []string{"question", "show", "q2"}); err != nil || out2.String() != "No answer is given yet.\n" {
		t.Fatal(err, out2)
	}
	_ = out
}
