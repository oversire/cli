package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func sampleQuestions() []wire.DaemonQuestion {
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	one := wire.DaemonQuestionItem{ID: "i1", Text: "Which\ndatabase?", Kind: wire.QuestionSingle, Options: []wire.QuestionOption{{Label: "SQLite"}, {Label: "Postgres"}}}
	two := wire.DaemonQuestionItem{ID: "i2", Text: "Why?", Kind: wire.QuestionFree}
	return []wire.DaemonQuestion{
		{ID: "q1", Session: "s1", Harness: "claude", Via: "hook", Items: []wire.DaemonQuestionItem{one}, Answerable: true, AskedAt: at},
		{ID: "q2", Session: "s2", Harness: "codex", Via: "terminal", Items: []wire.DaemonQuestionItem{one, two}, AskedAt: at},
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

func TestQuestionLsAllAsksTheApp(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "1 question.", `{"questions":[{"id":"q1","key":"OVERSIRE-12","state":"answered","via":"hook","answerable":true,"askedAt":"2026-11-09T09:00:00Z","items":[{"id":"i1","text":"Which database?"}]}]}`)
	_ = out
	if err := c.dispatch(context.Background(), []string{"question", "ls", "--all"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "question.list" || string(app.last(t).Args) != `{"all":true}` {
		t.Fatal(app.last(t))
	}
	if got := out.String(); !strings.HasPrefix(got, "1 question.\n") || !strings.Contains(got, "OVERSIRE-12") || !strings.Contains(got, "answered") {
		t.Fatalf("got\n%s", got)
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
	for result, want := range map[wire.AnswerOutcome]string{wire.AnswerAlreadyAnswered: "Another client answered", wire.AnswerGone: "The question is gone"} {
		res := result
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				json.NewEncoder(w).Encode(wire.DaemonQuestionsPage{Questions: sampleQuestions()})
				return
			}
			json.NewEncoder(w).Encode(wire.DaemonAnswerResult{Result: res})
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
	answerWith(app, wire.AppCallOK, "The question is hidden.", `null`)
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
			json.NewEncoder(w).Encode(map[string]any{"answer": wire.QuestionAnswer{ID: "q1", Note: "n", Items: []wire.QuestionAnswerItem{{ID: "i1", Choices: []string{"SQLite"}}}}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"answer": nil})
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
