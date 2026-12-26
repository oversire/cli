package server_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/internal/session/questions"
	"github.com/oversire/cli/internal/vendors"
)

var asked = time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)

const pane = "tab1:leaf1"

// typed records the texts that the channel types. Its screen is empty.
type typed struct {
	mu    sync.Mutex
	sends []string
}

func (f *typed) Read(context.Context, string, int) ([]string, error) { return nil, nil }

func (f *typed) Send(_ context.Context, _, text string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, text)
	return nil
}

func (f *typed) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.sends...)
}

type appends struct {
	mu sync.Mutex
	n  int
}

func (a *appends) Append(vendors.ProviderEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
}

func (a *appends) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.n
}

// askingDaemon is the question channel of one machine, with its routes on a server.
type askingDaemon struct {
	book   *session.Book
	screen *typed
	log    *appends
	ch     *questions.Channel
	url    string
}

func newAskingDaemon(t *testing.T) *askingDaemon {
	t.Helper()
	d := &askingDaemon{book: session.NewBook("mbp", "", nil, func() time.Time { return asked }), screen: &typed{}, log: &appends{}}
	d.ch = questions.NewChannel(d.book, d.screen, nil, d.log, func() time.Time { return asked })
	mux := http.NewServeMux()
	for _, rt := range server.QuestionRoutes(d.ch) {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	d.url = srv.URL
	return d
}

// session puts an Orca session into the book.
func (d *askingDaemon) session(state session.SessionPhase, message string) {
	harness, terminal, cwd, runtime := "claude", "term_form", "/w", agentdef.RuntimeOrca
	d.book.Apply(session.Patch{ID: pane, Source: session.FromHook, At: asked, Runtime: &runtime, Harness: &harness,
		Terminal: &terminal, Cwd: &cwd, State: &state, LastMessage: &message})
}

func (d *askingDaemon) hook(t *testing.T, file, name string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "session", "questions", "testdata", "hooks", file+".json"))
	if err != nil {
		t.Fatal(err)
	}
	d.ch.OnHook(hooks.Event{Harness: "claude", Name: name, Payload: data, At: asked.Add(time.Second), Session: pane})
}

func TestQuestionRoutes(t *testing.T) {
	d := newAskingDaemon(t)
	d.session(session.PhaseWaiting, "")
	d.hook(t, "PreToolUse-AskUserQuestion", "PreToolUse")

	code, body := doReq(t, "GET", d.url+"/v1/questions", "")
	var page session.DaemonQuestionsPage
	if err := json.Unmarshal([]byte(body), &page); err != nil || code != http.StatusOK || len(page.Questions) != 1 ||
		page.Questions[0].ID != "form:toolu_01Q" {
		t.Fatalf("page: %d %s %v", code, body, err)
	}
	for _, tc := range []struct {
		name, method, path, body string
		code                     int
		want                     string
	}{
		{"gone", "POST", "/v1/questions/form:gone/answer", `{"id":"form:gone","items":[]}`, http.StatusOK, `{"result":"gone"}`},
		{"bad answer", "POST", "/v1/questions/form:toolu_01Q/answer", `{"id":"form:toolu_01Q","items":[{"id":"q9","choices":[]}]}`,
			http.StatusBadRequest, `"code":"bad_answer"`},
		{"bad body", "POST", "/v1/questions/form:toolu_01Q/answer", `{`, http.StatusBadRequest, `"code":"bad_request"`},
		{"given", "GET", "/v1/questions/form:toolu_01Q/given", "", http.StatusOK, `{"answer":null}`},
	} {
		if code, body := doReq(t, tc.method, d.url+tc.path, tc.body); code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s", tc.name, code, body)
		}
	}
}

// A dismissed question leaves GET /v1/questions. Recent keeps it, and each closed one with how it ended.
func TestDismissAndRecent(t *testing.T) {
	answer := func(t *testing.T, d *askingDaemon, id string) {
		t.Helper()
		a := session.QuestionAnswer{ID: id, Items: []session.QuestionAnswerItem{{ID: session.ItemReply, Other: "Yes"}}}
		if _, err := d.ch.Answer(context.Background(), id, a); err != nil {
			t.Fatal(err)
		}
	}
	check := func(d *askingDaemon) { d.ch.Check(context.Background(), pane) }
	for _, tc := range []struct {
		name  string
		close func(t *testing.T, d *askingDaemon, id string)
		want  string
	}{
		{"our answer", answer, session.QuestionAnswered},
		{"the terminal", func(_ *testing.T, d *askingDaemon, _ string) { d.session(session.PhaseWorking, ""); check(d) }, session.QuestionAnswered},
		{"an answer after the terminal", func(t *testing.T, d *askingDaemon, id string) {
			d.session(session.PhaseWorking, "")
			answer(t, d, id)
		}, session.QuestionRaced},
		{"the session failed", func(_ *testing.T, d *askingDaemon, _ string) { d.session(session.PhaseFailed, ""); check(d) }, session.QuestionGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newAskingDaemon(t)
			d.session(session.PhaseDone, "Added it.\n\nShall I go on?")
			check(d)
			q := d.ch.Open()[0]
			list := func(query string) []session.QuestionView {
				t.Helper()
				_, body := doReq(t, "GET", d.url+"/v1/questions"+query, "")
				var page struct{ Questions []session.QuestionView }
				_ = json.Unmarshal([]byte(body), &page)
				return page.Questions
			}
			dismiss := func(id string) int {
				t.Helper()
				code, _ := doReq(t, "POST", d.url+"/v1/questions/"+id+"/dismiss", "{}")
				return code
			}
			events := d.log.count()
			if got, unknown := dismiss(q.ID), dismiss("form:nope"); got != http.StatusOK || unknown != http.StatusNotFound || d.log.count() != events+1 {
				t.Fatalf("dismiss %d, unknown %d, events %d", got, unknown, d.log.count()-events)
			}
			if all := list("?all=1"); len(list("")) != 0 || len(d.ch.Open()) != 1 || len(all) != 1 || !all[0].Dismissed || all[0].State != session.QuestionOpen {
				t.Fatalf("list %+v, all %+v", list(""), all)
			}
			tc.close(t, d, q.ID)
			if all := list("?all=1"); len(all) != 1 || all[0].State != tc.want || len(d.ch.Open()) != 0 {
				t.Fatalf("all: %+v", all)
			}
		})
	}
}

type groupSecrets map[string]string

func (s groupSecrets) Set(_ context.Context, account, value string) error {
	s[account] = value
	return nil
}
func (s groupSecrets) Get(_ context.Context, account string) (string, error) {
	return s[account], nil
}
func (s groupSecrets) Delete(_ context.Context, account string) { delete(s, account) }

// TestQuestionActions has two daemons, mbp and mini, and a member that is offline.
func TestQuestionActions(t *testing.T) {
	mbp, mini := newAskingDaemon(t), newAskingDaemon(t)
	mbp.session(session.PhaseWaiting, "")
	mbp.hook(t, "PermissionRequest", "PermissionRequest")
	terminal, claude, message := "term_form", "claude", "Added it.\n\nShall I go on?"
	orca, cli, done, waiting := agentdef.RuntimeOrca, agentdef.RuntimeCLI, session.PhaseDone, session.PhaseWaiting
	mini.book.Apply(session.Patch{ID: pane, Source: session.FromHook, At: asked.Add(-time.Minute), Runtime: &orca, Harness: &claude,
		Terminal: &terminal, State: &done, LastMessage: &message})
	mini.ch.Check(context.Background(), pane)
	mini.book.Apply(session.Patch{ID: "cli1", Source: session.FromHook, At: asked.Add(time.Minute), Runtime: &cli, Harness: &claude, State: &waiting})
	mini.ch.Check(context.Background(), "cli1")

	self := fleet.GroupMember{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}
	_, port, err := net.SplitHostPort(strings.TrimPrefix(mbp.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	self.Port, _ = strconv.Atoi(port)
	g := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), groupSecrets{}, peer.New(http.DefaultClient), nil)
	if err := g.EnsureCreated(self); err != nil {
		t.Fatal(err)
	}
	if err := g.Adopt(fleet.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: fleet.Group{ID: "g1", Home: "mbp",
		Members: []fleet.GroupMember{self, {Machine: "mini", Host: mini.url, Roles: []string{"serve"}},
			{Machine: "gone", Host: "127.0.0.1:1", Roles: []string{"serve"}}},
		Devices: []fleet.GroupDevice{{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: fleet.DeviceDaemon, Machine: "mbp"}}}}); err != nil {
		t.Fatal(err)
	}
	board := questions.NewBoard(g, func(s session.DaemonSession) string { return s.Key }, func(context.Context) []session.DaemonSession {
		return []session.DaemonSession{{ID: pane, Machine: "mini", Key: "A-1"}}
	})
	actions := server.QuestionActions(board)
	run := func(id, args string) (server.Answer, error) {
		for _, a := range actions {
			if a.ID == id {
				return a.Run(context.Background(), server.Call{Args: json.RawMessage(args)})
			}
		}
		t.Fatal("no action", id)
		return server.Answer{}, nil
	}
	rows := func(args string) []session.QuestionRow {
		t.Helper()
		a, err := run("question.list", args)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(a.Data)
		var out struct{ Questions []session.QuestionRow }
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		return out.Questions
	}
	ids := func(list []session.QuestionRow) (out []string) {
		for _, r := range list {
			out = append(out, r.ID+" "+r.State)
		}
		return out
	}

	list := rows(`{}`)
	perm := "daemon:mbp:" + mbp.ch.Open()[0].ID
	turn := "daemon:mini:" + mini.ch.Open()[0].ID
	wait := "daemon:mini:" + mini.ch.Open()[1].ID
	if want := []string{turn + " open", perm + " open", wait + " open"}; !reflect.DeepEqual(ids(list), want) {
		t.Fatalf("list %v, want %v", ids(list), want)
	}
	first := list[0]
	if first.Key == nil || *first.Key != "A-1" || list[1].Key != nil || first.AskedAt.Format(time.RFC3339) != "2026-10-22T08:59:00Z" ||
		list[2].Via != session.ViaWaiting || !reflect.DeepEqual(list[1].Items[0].Options, []string{"Allow", "Deny"}) {
		t.Fatalf("rows: %+v", list)
	}

	for _, tc := range []struct{ name, id, args, want string }{
		{"unknown", "question.answer", `{"id":"daemon:mbp:nope","answer":"x"}`, "No open question daemon:mbp:nope."},
		{"offline", "question.answer", `{"id":"daemon:gone:x","answer":"x"}`, "gone does not answer."},
		{"no session to type into", "question.answer", `{"id":"` + wait + `","answer":"x"}`, "This question takes no answer here. Open the session."},
		{"no answer", "question.answer", `{"id":"` + perm + `"}`, "Give an answer for item permission: rm -rf build"},
		{"not an option", "question.answer", `{"id":"` + perm + `","answer":"maybe"}`, "Item permission takes only: Allow, Deny."},
		{"two options", "question.answer", `{"id":"` + perm + `","answers":{"permission":["allow","Deny"]}}`, "Item permission takes one option."},
		{"no id", "question.dismiss", `{}`, "Give the question id."},
	} {
		if _, err := run(tc.id, tc.args); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}

	// The id of one machine alone finds its machine. A dismissed question leaves the list and keeps its answer.
	for _, id := range []string{perm, "daemon:mbp:nope"} {
		if a, err := run("question.dismiss", `{"id":"`+id+`"}`); err != nil || a.Summary != "The question is hidden." {
			t.Fatalf("dismiss %s: %+v %v", id, a, err)
		}
	}
	if got := ids(rows(`{"all":true}`)); !reflect.DeepEqual(got, []string{turn + " open", wait + " open"}) {
		t.Fatalf("after dismiss: %v", got)
	}
	for _, want := range []string{"The answer is sent.", "Another client answered this question already."} {
		a, err := run("question.answer", `{"id":"`+mini.ch.Recent()[0].ID+`","answer":"Yes"}`)
		if err != nil || a.Summary != want {
			t.Fatalf("answer: %+v %v, want %q", a, err, want)
		}
	}
	if got := mini.screen.sent(); !reflect.DeepEqual(got, []string{"Yes"}) {
		t.Errorf("mini got %q", got)
	}
	if got := ids(rows(`{"all":true}`)); !reflect.DeepEqual(got, []string{turn + " answered", wait + " open"}) {
		t.Errorf("all: %v", got)
	}
}
