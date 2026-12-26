package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/launch"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

func init() {
	coverRoute("GET /v1/sessions", "session ls")
	coverRoute("GET /v1/sessions/{id}", "session show")
	coverRoute("POST /v1/sessions/{id}/ask", "session ask")
	coverRoute("POST /v1/sessions/{id}/handover", "session handover")
	// The daemon action session.reveal does the same as this route.
	coverRoute("POST /v1/reveal", "session reveal")
	coverRoute("GET /v1/sessions/{id}/stream", "session watch")
	coverRoute("GET /v1/sessions/{id}/turns", "session turns")
	coverRoutes("session answer", "POST /v1/runner-sessions/{id}/permission", "POST /v1/runner-sessions/{id}/answer")
	coverRoute("GET /v1/questions", "question ls")
	coverRoute("POST /v1/questions/{id}/answer", "question answer")
	coverRoute("GET /v1/questions/{id}/given", "question show")
	coverRoute("POST /v1/questions/{id}/hold", "question hold")
	coverRoute("POST /v1/questions/{id}/dismiss", "question dismiss")
	coverRoute("PUT /v1/sessions/{id}/keep-going", "session keep-going")
	coverRoute("POST /v1/sessions/{id}/resume", "session resume")
	coverRoutes("session summary", "GET /v1/sessions/{id}/summary", "POST /v1/sessions/{id}/summary")
	coverRoute("POST /v1/sessions/{id}/about", "session about")
	coverRoute("PUT /v1/session-accounts/{session}", "session account")
	coverRoute("GET /v1/session-accounts/{session}", "session account")
}

// sesDaemon is a fake daemon for the session and question routes. It records each request as "METHOD path?query body".
type sesDaemon struct {
	mu        sync.Mutex
	sessions  []wire.DaemonSession
	questions []wire.DaemonQuestion
	askCode   int
	askReply  wire.SessionAskReply
	log       []string
	routes    map[string]func(w http.ResponseWriter, r *http.Request)
}

func (d *sesDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	buf := new(strings.Builder)
	if r.Body != nil {
		var raw json.RawMessage
		if json.NewDecoder(r.Body).Decode(&raw) == nil {
			buf.Write(raw)
		}
	}
	d.mu.Lock()
	d.log = append(d.log, r.Method+" "+r.URL.RequestURI()+" "+buf.String())
	d.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		json.NewEncoder(w).Encode(wire.DaemonSessionsPage{Sessions: d.sessions})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sessions/") && strings.Count(r.URL.Path, "/") == 3:
		for _, s := range d.sessions {
			if s.ID == strings.TrimPrefix(r.URL.Path, "/v1/sessions/") {
				json.NewEncoder(w).Encode(s)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": "no session"})
	case strings.HasSuffix(r.URL.Path, "/ask"):
		w.WriteHeader(d.askCode)
		json.NewEncoder(w).Encode(d.askReply)
	case r.URL.Path == "/v1/questions":
		json.NewEncoder(w).Encode(wire.DaemonQuestionsPage{Questions: d.questions})
	case strings.HasSuffix(r.URL.Path, "/answer") && strings.HasPrefix(r.URL.Path, "/v1/questions/"):
		json.NewEncoder(w).Encode(wire.DaemonAnswerResult{Result: wire.AnswerSent})
	default:
		if h := d.routes[r.Method+" "+r.URL.Path]; h != nil {
			h(w, r)
			return
		}
		http.NotFound(w, r)
	}
}

func (d *sesDaemon) last() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.log) == 0 {
		return ""
	}
	return d.log[len(d.log)-1]
}

func sampleSessions() []wire.DaemonSession {
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	return []wire.DaemonSession{
		{ID: "s1", Machine: "mbp", Runtime: wire.RuntimeOversire, Harness: "codex", Key: "work:OVERSIRE-12", State: wire.PhaseDone, UpdatedAt: at, StateSince: at, Repo: "oversire", Branch: "main"},
		{ID: "s2", Machine: "mbp", Runtime: wire.RuntimeOrca, Harness: "claude", Key: "work:OVERSIRE-12", State: wire.PhaseWaiting, Reason: wire.ReasonQuestion, UpdatedAt: at.Add(-time.Hour), StateSince: at, Terminal: "t1"},
		{ID: "s3", Machine: "mbp", Runtime: wire.RuntimeOrca, Harness: "claude", State: wire.PhaseWorking, UpdatedAt: at.Add(-2 * time.Hour), StateSince: at},
	}
}

func TestSessionLs(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &sesDaemon{sessions: sampleSessions()}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "ls"}); err != nil {
		t.Fatal(err)
	}
	want := `ID  ITEM         HARNESS  RUNTIME   STATE               REPO      BRANCH
s1  OVERSIRE-12  codex    oversire  done                oversire  main
s2  OVERSIRE-12  claude   orca      waiting (question)  -         -
s3  -            claude   orca      working             -         -
`
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var page wire.DaemonSessionsPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || len(page.Sessions) != 3 {
		t.Fatal(err, out)
	}
	if err := c.dispatch(context.Background(), []string{"session", "ls", "extra"}); exitCode(err) != 2 {
		t.Fatalf("exit %d", exitCode(err))
	}
}

func TestSessionLsMachineAsksTheApp(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "2 sessions.", `{"sessions":[{"machine":"studio","key":"OVERSIRE-3","agent":"claude","state":"working","repo":"r"},{"machine":"mbp","key":"X-1","agent":"codex","state":"done"}]}`)
	if err := c.dispatch(context.Background(), []string{"session", "ls", "--machine", "studio"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "studio   OVERSIRE-3") || strings.Contains(got, "X-1") {
		t.Fatalf("got\n%s", got)
	}
	if app.last(t).Action != "session.list" {
		t.Fatal(app.last(t))
	}
}

// OVERSIRE-1312: --machine passes a call to another machine of the group. session.list gives its sessions.
func TestSessionCommandsOfAnotherMachine(t *testing.T) {
	c, _, _ := testCLI(t, "")
	list := wire.MachineSessions{Sessions: []wire.SessionRow{
		{Machine: "mbp", ID: "a", Key: "OVERSIRE-12", Agent: "claude", Runtime: wire.RuntimeOrca, State: "working"},
		{Machine: "mini", ID: "old", Key: "OVERSIRE-12", Agent: "claude", Runtime: wire.RuntimeOrca, State: "done"},
		{Machine: "mini", ID: "b", Key: "OVERSIRE-12", Agent: "claude", Runtime: wire.RuntimeOversire, State: "working"},
	}}
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	answer := func(v any) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) { json.NewEncoder(w).Encode(v) }
	}
	d := &sesDaemon{routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/actions/session.list":  answer(wire.AppCallResult{Status: wire.AppCallOK, Data: data}),
		"GET /v1/sessions/b/turns":      answer(wire.SessionTurnsPage{Turns: []wire.SessionTurn{}}),
		"POST /v1/sessions/b/handover":  answer(struct{}{}),
		"PUT /v1/sessions/b/keep-going": answer(wire.SessionAuto{KeepGoing: true}),
		"POST /v1/sessions/b/resume":    answer(wire.DaemonSession{ID: "b"}),
		"GET /v1/questions/q1/given":    answer(map[string]any{}),
		"POST /v1/questions/q1/hold":    answer(wire.KeepGoingPlan{State: wire.KeepGoingHeld}),
		"GET /v1/sessions/b/stream": func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			_, _, _ = conn.Read(r.Context())
			_ = conn.Close(websocket.StatusNormalClosure, "")
		},
	}}
	fakeDaemon(t, c, d)
	// This machine is "mbp", not the host name: a CI runner can have the name "mini".
	cfg, _, err := c.paths.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Name = "mbp"
	if err := c.paths.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ args, want string }{
		{"session turns OVERSIRE-12 --machine mini", "GET /v1/sessions/b/turns?after=0&machine=mini "},
		{"session watch b --machine mini", "GET /v1/sessions/b/stream?machine=mini "},
		{"session handover b --view chat --machine Mini", `POST /v1/sessions/b/handover?machine=mini {"view":"chat"}`},
		{"session keep-going b on --machine mini", `PUT /v1/sessions/b/keep-going?machine=mini {"on":true}`},
		{"session resume b --machine mini", "POST /v1/sessions/b/resume?machine=mini {}"},
		{"question show q1 --machine mini", "GET /v1/questions/q1/given?machine=mini "},
		{"question hold q1 --machine mini", "POST /v1/questions/q1/hold?machine=mini {}"},
	} {
		if err := c.dispatch(context.Background(), strings.Fields(tc.args)); err != nil || d.last() != tc.want {
			t.Errorf("%s: %v, sent %q", tc.args, err, d.last())
		}
	}
	// The commands that run an action of the daemon.
	var ran []string
	for _, id := range []string{"session.stop", "session.summary", "session.summarize", "session.about"} {
		d.routes["POST /v1/actions/"+id] = func(w http.ResponseWriter, r *http.Request) {
			ran = append(ran, d.last())
			json.NewEncoder(w).Encode(wire.AppCallResult{Status: wire.AppCallOK, Summary: "Done it.",
				Data: json.RawMessage(`{"done":["a fix"],"files":[],"decisions":[],"questions":["why?"],"at":"2026-10-22T09:33:20Z"}`)})
		}
	}
	var out strings.Builder
	c.out = &out
	for _, tc := range []struct{ args, action, body string }{
		{"session stop b --machine mini", "session.stop", `{"id":"b","machine":"mini"}`},
		{"session summary OVERSIRE-12 --machine mini", "session.summary", `{"id":"b","machine":"mini"}`},
		{"session summary b --new --machine mini", "session.summarize", `{"id":"b","machine":"mini"}`},
		{"session about b why --machine mini", "session.about", `{"id":"b","machine":"mini","question":"why"}`},
	} {
		ran, out = nil, strings.Builder{}
		err := c.dispatch(context.Background(), strings.Fields(tc.args))
		if err != nil || len(ran) != 1 || !strings.HasPrefix(ran[0], "POST /v1/actions/"+tc.action+" ") || !strings.Contains(ran[0], `"args":`+tc.body) {
			t.Errorf("%s: %v, sent %q", tc.args, err, ran)
		}
		if strings.HasPrefix(tc.args, "session summary") && !strings.Contains(out.String(), "Open questions:\n- why?") {
			t.Errorf("%s printed %q", tc.args, out.String())
		}
	}
	if err := c.dispatch(context.Background(), strings.Fields("session turns zz --machine mini")); err == nil ||
		!strings.Contains(err.Error(), "There is no session zz on mini.") {
		t.Error(err)
	}
}

func TestSessionShowByKey(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &sesDaemon{sessions: sampleSessions()}
	fakeDaemon(t, c, d)
	// s1 is done. s2 is live, so the key finds s2.
	if err := c.dispatch(context.Background(), []string{"session", "show", "oversire-12"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "Id:") || !strings.Contains(got, "s2") || !strings.Contains(got, "waiting (question)") || !strings.Contains(got, "OVERSIRE-12") {
		t.Fatalf("got\n%s", got)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "show", "s1", "--json"}); err != nil {
		t.Fatal(err)
	}
	var s wire.DaemonSession
	if err := json.Unmarshal(out.Bytes(), &s); err != nil || s.ID != "s1" {
		t.Fatal(err, out)
	}
	err := c.dispatch(context.Background(), []string{"session", "show", "OVERSIRE-99"})
	if err == nil || !strings.Contains(err.Error(), "no session for OVERSIRE-99") {
		t.Fatal(err)
	}
}

// OVERSIRE-1087: a key finds the Plan session of many items that holds it.
func TestSessionOfKeyFindsASharedPlanSession(t *testing.T) {
	c, out, _ := testCLI(t, "")
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	d := &sesDaemon{sessions: []wire.DaemonSession{
		{ID: "p1", Machine: "mbp", Runtime: wire.RuntimeOrca, Harness: "claude", Key: "plan:CAR-1+CAR-2", State: wire.PhaseWorking, UpdatedAt: at, StateSince: at, Terminal: "t1"},
	}}
	fakeDaemon(t, c, d)
	for _, key := range []string{"car-2", "CAR-1"} {
		out.Reset()
		if err := c.dispatch(context.Background(), []string{"session", "show", key, "--json"}); err != nil {
			t.Fatal(err)
		}
		var s wire.DaemonSession
		if err := json.Unmarshal(out.Bytes(), &s); err != nil || s.ID != "p1" {
			t.Fatalf("%s: %v %s", key, err, out)
		}
	}
	err := c.dispatch(context.Background(), []string{"session", "show", "CAR-3"})
	if err == nil || !strings.Contains(err.Error(), "no session for CAR-3") {
		t.Fatal(err)
	}
}

func TestSessionResume(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	now := time.Date(2026, 12, 20, 17, 44, 0, 0, time.UTC)
	c.clock = func() time.Time { return now }
	resets := time.Date(2026, 12, 20, 17, 44, 3, 0, time.UTC)
	base := wire.DaemonSession{ID: "s1", Machine: "mbp", Runtime: wire.RuntimeCLI, Harness: "opencode", Key: "work:CAR-32",
		Cwd: "/work", State: wire.PhaseLimited, Limit: &wire.SessionLimit{Provider: "zai-coding-plan", Code: "1308", Resume: wire.LimitPlanned, ResetsAt: &resets, InRow: 0, Cap: 3}}
	ats := []time.Time{now, time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 20, 15, 0, 0, time.UTC)}
	calls := 0
	d := &sesDaemon{sessions: []wire.DaemonSession{base}, routes: map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/sessions/s1/resume": func(w http.ResponseWriter, r *http.Request) {
			at := ats[calls]
			if calls < len(ats)-1 {
				calls++
			}
			s := base
			l := *base.Limit
			l.ResumeAt = &at
			s.Limit = &l
			json.NewEncoder(w).Encode(s)
		},
	}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "resume", "s1"}); err != nil {
		t.Fatal(err)
	}
	if d.last() != "POST /v1/sessions/s1/resume {}" || !strings.Contains(out.String(), "Resumes CAR-32 at 17:44.") {
		t.Fatalf("last %q out %q", d.last(), out.String())
	}
	if prev := d.log[len(d.log)-2]; prev != "GET /v1/sessions/s1?schema=3 " {
		t.Fatalf("lookup %q", prev)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "resume", "s1", "--at", "18:00"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Resumes CAR-32 at 18:00.") {
		t.Fatalf("out %q", out.String())
	}
	if d.last() != `POST /v1/sessions/s1/resume {"at":"2026-12-20T18:00:00Z"}` {
		t.Fatalf("body %q", d.last())
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "resume", "s1", "--at", "2026-12-20T20:15:00Z", "--json"}); err != nil {
		t.Fatal(err)
	}
	var s wire.DaemonSession
	if json.Unmarshal(out.Bytes(), &s) != nil || s.ID != "s1" || s.Limit == nil || s.Limit.ResumeAt == nil || !s.Limit.ResumeAt.Equal(ats[2]) {
		t.Fatalf("json %q", out.String())
	}
	if d.last() != `POST /v1/sessions/s1/resume {"at":"2026-12-20T20:15:00Z"}` {
		t.Fatalf("body %q", d.last())
	}
	n := len(d.log)
	for _, args := range [][]string{{"session", "resume"}, {"session", "resume", "s1", "--at", "nope"}, {"session", "resume", "s1", "extra"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d", args, exitCode(err))
		}
	}
	if len(d.log) != n {
		t.Fatal("a usage error called the daemon")
	}
}

func TestSessionShowLimited(t *testing.T) {
	c, out, _ := testCLI(t, "")
	resets := time.Date(2026, 12, 20, 14, 44, 3, 0, time.Local)
	at := time.Date(2026, 12, 20, 14, 45, 3, 0, time.Local)
	d := &sesDaemon{sessions: []wire.DaemonSession{
		{ID: "s1", Machine: "mbp", Runtime: wire.RuntimeCLI, Harness: "opencode", Key: "work:CAR-32", Cwd: "/work",
			State: wire.PhaseLimited, StateSince: resets, Limit: &wire.SessionLimit{Provider: "zai-coding-plan", Code: "1308",
				Message: "Usage limit reached", ResetsAt: &resets, Resume: wire.LimitPlanned, ResumeAt: &at, InRow: 0, Cap: 3}},
		{ID: "s2", Machine: "mbp", Runtime: wire.RuntimeCLI, Harness: "opencode", Cwd: "/work", State: wire.PhaseLimited,
			Limit: &wire.SessionLimit{Resume: wire.LimitUnknownReset, InRow: 0, Cap: 3}},
	}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "show", "s1"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"limited (resets 14:44, resumes 14:45)", "Limit:", "provider zai-coding-plan", "code 1308", "resume planned", "in a row 0 of 3", "message: Usage limit reached"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "show", "s2"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "limited (reset unknown)") || !strings.Contains(got, "resume unknownReset") {
		t.Fatalf("got\n%s", got)
	}
}

func TestSessionNoDaemonExitsThree(t *testing.T) {
	c, _, _ := testCLI(t, "")
	closedPort(t, c)
	for _, args := range [][]string{{"session", "ls"}, {"session", "ask", "s1", "hi"}, {"question", "ls"}, {"session", "watch", "s1"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 3 {
			t.Errorf("%v: exit %d, %v", args, exitCode(err), err)
		}
	}
}

func TestSessionAskSendsText(t *testing.T) {
	c, out, _ := testCLI(t, "")
	at := time.Now()
	d := &sesDaemon{sessions: sampleSessions(), askCode: 200, askReply: wire.SessionAskReply{Reply: "It is fine.\n", TurnEndedAt: &at}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "ask", "s2", "How is it?", "--timeout", "30s"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "It is fine.\n" {
		t.Fatalf("got %q", out)
	}
	if got := d.last(); got != `POST /v1/sessions/s2/ask {"text":"How is it?","timeoutSec":30}` {
		t.Fatal(got)
	}
	if err := c.dispatch(context.Background(), []string{"session", "ask", "s2", "Fix it", "--write"}); err != nil {
		t.Fatal(err)
	}
	if got := d.last(); !strings.Contains(got, `"readOnly":false`) || !strings.Contains(got, `"timeoutSec":180`) {
		t.Fatal(got)
	}
}

func TestSessionAskBusyShowsMessageAndScreen(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &sesDaemon{sessions: sampleSessions(), askCode: http.StatusConflict,
		askReply: wire.SessionAskReply{Error: wire.AskBusy, Message: "The agent is in a turn.", ScreenTail: "building..."}}
	fakeDaemon(t, c, d)
	err := c.dispatch(context.Background(), []string{"session", "ask", "s2", "hi"})
	if exitCode(err) == 2 || err == nil || !strings.Contains(err.Error(), "The agent is in a turn.") || !strings.Contains(err.Error(), "building...") {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"session", "ask", "s2"}, {"session", "ask", "s2", " "}, {"session", "ask", "s2", "x", "--timeout", "20m"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d", args, exitCode(err))
		}
	}
}

func TestSessionTurnsAndHandover(t *testing.T) {
	c, out, _ := testCLI(t, "")
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	d := &sesDaemon{sessions: sampleSessions(), routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/sessions/s1/turns": func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(wire.SessionTurnsPage{More: true, Turns: []wire.SessionTurn{
				{Seq: 3, Role: wire.RoleUser, At: at, Text: "Go."}, {Seq: 4, Role: wire.RoleAssistant, At: at, Text: "Done."}}})
		},
		"POST /v1/sessions/s1/handover": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte("{}"))
		},
	}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "turns", "s1", "--after", "2", "--limit", "5"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "turns 3-4") || !strings.Contains(got, "[you] Go.") || !strings.Contains(got, "--after 4") {
		t.Fatalf("got\n%s", got)
	}
	if got := d.log[len(d.log)-1]; got != "GET /v1/sessions/s1/turns?after=2&limit=5 " {
		t.Fatal(got)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "handover", "s1", "--view", "terminal"}); err != nil {
		t.Fatal(err)
	}
	if d.last() != `POST /v1/sessions/s1/handover {"view":"terminal"}` || !strings.Contains(out.String(), "terminal view") {
		t.Fatal(d.last(), out)
	}
	if err := c.dispatch(context.Background(), []string{"session", "handover", "s1", "--view", "x"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestSessionAnswerPermission(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &sesDaemon{routes: map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/runner-sessions/s9/permission": func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) },
		"POST /v1/runner-sessions/s9/answer":     func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) },
	}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "answer", "s9", "--permission", "p1", "--deny"}); err != nil {
		t.Fatal(err)
	}
	if got := d.last(); got != `POST /v1/runner-sessions/s9/permission {"allow":false,"permission":"p1"}` {
		t.Fatal(got)
	}
	if err := c.dispatch(context.Background(), []string{"session", "answer", "s9", "--question", "q1", "--item", "i1", "--choice", "Yes", "--choice", "No", "--note", "ok"}); err != nil {
		t.Fatal(err)
	}
	if got := d.last(); got != `POST /v1/runner-sessions/s9/answer {"id":"q1","items":[{"id":"i1","choices":["Yes","No"]}],"note":"ok"}` {
		t.Fatal(got)
	}
	if err := c.dispatch(context.Background(), []string{"session", "answer", "s9", "--question", "q1", "--item", "i1", "free text"}); err != nil {
		t.Fatal(err)
	}
	if got := d.last(); got != `POST /v1/runner-sessions/s9/answer {"id":"q1","items":[{"id":"i1","choices":[],"other":"free text"}]}` {
		t.Fatal(got)
	}
	n := len(d.log)
	for _, args := range [][]string{
		{"session", "answer", "s9"},
		{"session", "answer", "s9", "--permission", "p1"},
		{"session", "answer", "s9", "--permission", "p1", "--allow", "--deny"},
		{"session", "answer", "s9", "--permission", "p1", "--question", "q1", "--allow"},
		{"session", "answer", "s9", "--question", "q1", "text"},
		{"session", "answer", "s9", "--question", "q1", "--item", "i1"},
		{"session", "answer", "s9", "--question", "q1", "--item", "i1", "--choice", "A", "text"},
	} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d", args, exitCode(err))
		}
	}
	if len(d.log) != n || !strings.Contains(out.String(), "Answered the session.") {
		t.Fatal("a usage error called the daemon")
	}
}

func TestSessionWatchPrintsTurns(t *testing.T) {
	c, out, _ := testCLI(t, "")
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	var attach wire.StreamAttach
	d := &sesDaemon{sessions: sampleSessions(), routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/sessions/s1/stream": func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			_, data, _ := conn.Read(r.Context())
			m, _ := wire.DecodeClientFrame(data)
			attach, _ = m.(wire.StreamAttach)
			for _, f := range []wire.Message{
				wire.StreamAttached{Source: wire.SourceWire},
				wire.StreamTurns{From: 1, To: 1, Turns: []wire.SessionTurn{{Seq: 1, Role: wire.RoleAssistant, At: at, Text: "Working on it."}}},
				wire.StreamEnded{Reason: "exited"},
			} {
				b, _ := wire.Encode(f)
				conn.Write(r.Context(), websocket.MessageText, b)
			}
		},
	}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "watch", "s1", "--after", "0"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "Working on it.\n") || !strings.Contains(got, "The session ended: exited.") {
		t.Fatalf("got %q", got)
	}
	if attach.View != wire.ViewChat {
		t.Fatalf("view %q: an oversire session shows the chat", attach.View)
	}
}

func TestSessionWatchTerminalAcks(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var acked uint64
	var wg sync.WaitGroup
	wg.Add(1)
	d := &sesDaemon{sessions: sampleSessions(), routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/sessions/s2/stream": func(w http.ResponseWriter, r *http.Request) {
			defer wg.Done()
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			_, data, _ := conn.Read(r.Context())
			m, _ := wire.DecodeClientFrame(data)
			if at, _ := m.(wire.StreamAttach); at.View != wire.ViewTerminal {
				t.Errorf("view %q", at.View)
			}
			conn.Write(r.Context(), websocket.MessageBinary, wire.EncodeBinary(wire.OpSnapshot, 5, []byte("hello")))
			_, data, err = conn.Read(r.Context())
			if err == nil {
				if m, _ := wire.DecodeClientFrame(data); m != nil {
					acked = m.(wire.StreamAck).Seq
				}
			}
			b, _ := wire.Encode(wire.StreamEnded{Reason: "closed"})
			conn.Write(r.Context(), websocket.MessageText, b)
		},
	}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "watch", "s2"}); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if !strings.HasPrefix(out.String(), "hello") || acked != 5 {
		t.Fatalf("out %q, acked %d", out, acked)
	}
}

func TestSessionResultApprove(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Approve result: OVERSIRE-12.", `null`)
	if err := c.dispatch(context.Background(), []string{"session", "result", "approve", "oversire-12", "--harness", "claude", "--session", "s1"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "status.approve" || string(call.Args) != `{"key":"OVERSIRE-12"}` || call.Agent != "claude s1" {
		t.Fatal(call)
	}
	if out.String() != "Approve result: OVERSIRE-12.\n" {
		t.Fatalf("got %q", out)
	}
	for sub, action := range map[string]string{"ask": "status.ask", "hold": "status.hold", "blocked": "status.markBlocked", "snooze": "status.snooze"} {
		if err := c.dispatch(context.Background(), []string{"session", "result", sub, "OVERSIRE-12"}); err != nil {
			t.Fatal(sub, err)
		}
		if app.last(t).Action != action {
			t.Fatal(sub, app.last(t))
		}
	}
	n := app.count()
	for _, args := range [][]string{{"session", "result"}, {"session", "result", "done", "OVERSIRE-12"}, {"session", "result", "hold"}, {"session", "result", "hold", "nokey"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d", args, exitCode(err))
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
}

func TestSessionRefresh(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Read the status of 1 sessions.", `[{"key":"OVERSIRE-12","reply":{"state":"done","headline":"Shipped."}}]`)
	for args, want := range map[string]string{
		"oversire-12": `{"all":false,"keys":["OVERSIRE-12"]}`,
		"--all":       `{"all":true,"keys":[]}`,
	} {
		out.Reset()
		if err := c.dispatch(context.Background(), []string{"session", "refresh", args}); err != nil {
			t.Fatal(args, err)
		}
		if call := app.last(t); call.Action != "status.refresh" || string(call.Args) != want {
			t.Fatal(args, call.Action, string(call.Args))
		}
		if out.String() != "Read the status of 1 sessions.\nOVERSIRE-12: done: Shipped.\n" {
			t.Fatalf("got %q", out)
		}
	}
	for _, args := range [][]string{{"session", "refresh"}, {"session", "refresh", "nokey"}, {"session", "refresh", "OVERSIRE-12", "--all"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// With no app, the daemon takes a start and a plan.
func TestSessionStartOfTheDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	m, err := mirror.Open(filepath.Join(t.TempDir(), "mirror.db"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	board := work.NewBoard(work.Options{Docs: docs.New(docs.Config{Store: m}), Log: c.log})
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	acts.Add(launch.NewDesk(launch.Options{Board: board}).Actions()...)
	app := appDaemon(t, c, acts.Routes()...)
	for _, args := range []string{"session start OVERSIRE-12", "session plan OVERSIRE-12"} {
		err := c.dispatch(context.Background(), strings.Fields(args))
		if err == nil || err.Error() != "OverSire has no loaded item OVERSIRE-12." || app.count() != 0 {
			t.Errorf("%s: %v, %d app calls", args, err, app.count())
		}
	}
}

// With no app, the daemon lists the sessions of a machine.
func TestSessionsOfAMachineOfTheDaemon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	ops, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), store.Shapes(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ops.Close() })
	machines := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), &memSecrets{m: map[string]string{}}, peer.New(http.DefaultClient), nil)
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	acts.Add(launch.NewDesk(launch.Options{Group: machines, Bindings: binding.NewIndex("mbp", nil),
		Links: fleet.NewCollection[wire.AgentLink](ops, wire.CollectionAgentLinks, func() string { return "mbp" })}).Actions()...)
	app := appDaemon(t, c, acts.Routes()...)
	cfg, _, err := c.paths.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Name = "laptop" // the command then takes mbp for another machine
	if err := c.paths.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := machines.EnsureCreated(wire.GroupMember{Machine: "mbp", Host: "mbp", Port: cfg.Serve.Port, Roles: []string{"serve"}}); err != nil {
		t.Fatal(err)
	}
	harness, state, key := "claude", wire.PhaseWorking, "work:OVERSIRE-3"
	appBook.Apply(session.Patch{ID: "s1", Harness: &harness, State: &state, Key: &key})
	for args, want := range map[string]string{"session ls --machine mbp": "mbp      OVERSIRE-3", "machine sessions mbp": "s1  claude"} {
		out.Reset()
		if err := c.dispatch(context.Background(), strings.Fields(args)); err != nil {
			t.Fatal(args, err)
		}
		if got := out.String(); !strings.Contains(got, want) || app.count() != 0 {
			t.Errorf("%s: %d app calls\n%s", args, app.count(), got)
		}
	}
}

func TestSessionStartAgentRefused(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = func(call appCall) wire.AppCallResult {
		if call.Agent != "" {
			return wire.AppCallResult{ID: call.ID, Status: wire.AppCallNotAllowed, Summary: "An agent cannot run " + call.Action + ". Ask the user to run it."}
		}
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "A session for OVERSIRE-12 starts in repo."}
	}
	if err := c.dispatch(context.Background(), []string{"session", "start", "OVERSIRE-12", "--root", "/work/repo", "--agent", "codex"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "session.start" || string(call.Args) != `{"agent":"codex","key":"OVERSIRE-12","root":"/work/repo"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	err := c.dispatch(context.Background(), []string{"session", "start", "OVERSIRE-12", "--harness", "claude", "--session", "s1"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "An agent cannot run session.start") {
		t.Fatal(err)
	}
	err = c.dispatch(context.Background(), []string{"session", "send", "OVERSIRE-12", "go on", "--session", "s1"})
	if exitCode(err) != 1 || app.last(t).Action != "session.send" || string(app.last(t).Args) != `{"key":"OVERSIRE-12","text":"go on"}` {
		t.Fatal(err, app.last(t))
	}
}

func TestSessionAppReadsAndReveal(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Orca shows the terminal of OVERSIRE-12.", `null`)
	if err := c.dispatch(context.Background(), []string{"session", "reveal", "oversire-12"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "session.reveal" || string(app.last(t).Args) != `{"key":"OVERSIRE-12"}` {
		t.Fatal(app.last(t))
	}
	answerWith(app, wire.AppCallOK, "line 1\nline 2", `null`)
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "tail", "OVERSIRE-12", "--lines", "2"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"key":"OVERSIRE-12","lines":2}` || out.String() != "line 1\nline 2\n" {
		t.Fatal(string(app.last(t).Args), out)
	}
	answerWith(app, wire.AppCallOK, "3 turns.", `{"turns":3}`)
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "history", "OVERSIRE-12"}); err != nil {
		t.Fatal(err)
	}
	if app.last(t).Action != "session.history" || !strings.HasPrefix(out.String(), "3 turns.\n") || !strings.Contains(out.String(), `"turns": 3`) {
		t.Fatal(app.last(t), out)
	}
	if err := c.dispatch(context.Background(), []string{"session", "tail", "OVERSIRE-12", "--lines", "500"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestSessionUnknownAndHelp(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{{"session"}, {"session", "nope"}, {"question"}, {"question", "nope"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d", args, exitCode(err))
		}
	}
}

func TestQuestionHold(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &sesDaemon{routes: map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/questions/q1/hold": func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(wire.KeepGoingPlan{State: wire.KeepGoingHeld, Reason: wire.KeepReasonHeld})
		},
		"POST /v1/questions/q9/hold": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "Keep going has no plan for this question."})
		},
	}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"question", "hold", "q1"}); err != nil {
		t.Fatal(err)
	}
	if d.last() != "POST /v1/questions/q1/hold {}" || !strings.Contains(out.String(), "waits for you") {
		t.Fatal(d.last(), out)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"question", "hold", "q1", "--json"}); err != nil || !strings.Contains(out.String(), `"state": "held"`) {
		t.Fatal(err, out)
	}
	if err := c.dispatch(context.Background(), []string{"question", "hold", "q9"}); err == nil || !strings.Contains(err.Error(), "no plan") {
		t.Fatal(err)
	}
	if err := c.dispatch(context.Background(), []string{"question", "hold"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestSessionKeepGoingOff(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &sesDaemon{sessions: sampleSessions(), routes: map[string]func(http.ResponseWriter, *http.Request){
		"PUT /v1/sessions/s2/keep-going": func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(wire.SessionAuto{Allowed: 4, Answered: 2, InRow: 1})
		},
	}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "keep-going", "s2", "off"}); err != nil {
		t.Fatal(err)
	}
	if d.last() != `PUT /v1/sessions/s2/keep-going {"on":false}` || !strings.Contains(out.String(), "Keep going is off for s2.") || !strings.Contains(out.String(), "Answered: 2") {
		t.Fatal(d.last(), out)
	}
	if err := c.dispatch(context.Background(), []string{"session", "keep-going", "s2", "maybe"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
	if err := c.dispatch(context.Background(), []string{"session", "keep-going"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestSessionKeepGoingShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	ss := sampleSessions()
	ss[1].Auto = &wire.SessionAuto{KeepGoing: true, Allowed: 7, Answered: 3, InRow: 2}
	d := &sesDaemon{sessions: ss}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "keep-going", "s2"}); err != nil {
		t.Fatal(err)
	}
	want := "Keep going is on for s2.\nAllowed: 7\nAnswered: 3\nIn a row: 2\n"
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
	for _, l := range d.log {
		if strings.HasPrefix(l, "PUT") {
			t.Fatal("show makes no change", l)
		}
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "keep-going", "s3"}); err != nil || !strings.Contains(out.String(), "Keep going is on for s3.") {
		t.Fatal(err, out)
	}
}

func TestSessionAccountRecordAndShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &sesDaemon{routes: map[string]func(w http.ResponseWriter, r *http.Request){
		"PUT /v1/session-accounts/h1": func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(wire.SessionAccount{Session: "h1", Account: "btd", Source: "cli", At: time.Now()})
		},
		"GET /v1/session-accounts/h1": func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(wire.SessionAccount{Session: "h1", Account: "btd", Source: "defined", At: time.Now()})
		},
		"GET /v1/session-accounts/none": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "No account is recorded for none."})
		},
	}}
	fakeDaemon(t, c, d)
	if err := c.dispatch(context.Background(), []string{"session", "account", "h1", "btd"}); err != nil {
		t.Fatal(err)
	}
	if d.last() != `PUT /v1/session-accounts/h1 {"account":"btd"}` || out.String() != "Recorded btd (cli) for h1.\n" {
		t.Fatalf("%s %q", d.last(), out)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "account", "h1"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "btd (defined)\n" {
		t.Fatalf("show %q", out)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"session", "account", "none"}); exitCode(err) != 1 || out.String() != "Not recorded.\n" {
		t.Fatalf("not recorded %d %q", exitCode(err), out)
	}
	for _, bad := range []string{"claude:btd", "BTD", ""} {
		if err := c.dispatch(context.Background(), []string{"session", "account", "h1", bad}); exitCode(err) != 2 {
			t.Fatalf("%q: exit %d", bad, exitCode(err))
		}
	}
	if err := c.dispatch(context.Background(), []string{"session", "account"}); exitCode(err) != 2 {
		t.Fatalf("usage: exit %d", exitCode(err))
	}
	if err := c.dispatch(context.Background(), []string{"session", "account", "h1", "btd", "extra"}); exitCode(err) != 2 {
		t.Fatalf("extra: exit %d", exitCode(err))
	}
}

// OVERSIRE-1073: --in picks the place of one start.
func TestSessionStartIn(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = func(call appCall) wire.AppCallResult {
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "A session for OVERSIRE-12 starts in repo."}
	}
	ctx := context.Background()
	for _, place := range []string{"tab", "workspace"} {
		if err := c.dispatch(ctx, []string{"session", "start", "OVERSIRE-12", "--in", place}); err != nil {
			t.Fatal(err)
		}
		if call := app.last(t); call.Action != "session.start" || string(call.Args) != `{"in":"`+place+`","key":"OVERSIRE-12"}` {
			t.Fatal(call.Action, string(call.Args))
		}
	}
	n := app.count()
	if err := c.dispatch(ctx, []string{"session", "start", "OVERSIRE-12", "--in", "card"}); exitCode(err) != 2 || app.count() != n {
		t.Fatalf("exit %d, calls %d", exitCode(err), app.count())
	}
	if !strings.Contains(sessionUsage, "[--in tab|workspace]") || !usageHas("session", "start") {
		t.Fatal("the usage does not name --in")
	}
}

// OVERSIRE-1077: --model picks the model of the agent of one start.
func TestSessionStartModel(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = func(call appCall) wire.AppCallResult {
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "A session for OVERSIRE-12 starts in repo."}
	}
	ctx := context.Background()
	args := []string{"session", "start", "OVERSIRE-12", "--agent", "orca:opencode", "--model", "opencode-go/deepseek-v4.1-flash"}
	if err := c.dispatch(ctx, args); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "session.start" || string(call.Args) != `{"agent":"orca:opencode","key":"OVERSIRE-12","model":"opencode-go/deepseek-v4.1-flash"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	// The model goes alone too: it is for the default agent of the project.
	if err := c.dispatch(ctx, []string{"session", "start", "OVERSIRE-12", "--model", "claude-opus-5-5"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"key":"OVERSIRE-12","model":"claude-opus-5-5"}` {
		t.Fatal(string(app.last(t).Args))
	}
	// No model: the arg stays out.
	if err := c.dispatch(ctx, []string{"session", "start", "OVERSIRE-12"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"key":"OVERSIRE-12"}` {
		t.Fatal(string(app.last(t).Args))
	}
	if !strings.Contains(sessionUsage, "[--model M]") || !strings.Contains(sessionHelp, "[--model M]") {
		t.Fatal("the usage does not name --model")
	}
}

// OVERSIRE-1313: session new uploads its files first, then sends their paths.
func TestSessionNewCommand(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c, server.Route{Pattern: "POST /v1/files", Access: server.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
		server.WriteJSON(w, http.StatusOK, wire.WorkspaceFilesResult{Paths: []string{"/up/1a/notes.txt"}})
	}})
	app.answer = func(call appCall) wire.AppCallResult {
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "A session starts in repo."}
	}
	file := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(file, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		args         []string
		action, want string
	}{
		{[]string{"new", "--project", "oversire", "Fix the door"}, "session.new",
			`{"agent":"","intake":false,"machine":"","project":"OVERSIRE","prompt":"Fix the door","title":""}`},
		{[]string{"new", "--project", "OVERSIRE", "--intake", "--title", "Door", "--agent", "codex", "--machine", "mini", "--file", file}, "session.new",
			`{"agent":"codex","files":["/up/1a/notes.txt"],"intake":true,"machine":"mini","project":"OVERSIRE","title":"Door"}`},
		{[]string{"options"}, "session.options", `{}`},
	} {
		if err := c.dispatch(t.Context(), append([]string{"session"}, x.args...)); err != nil {
			t.Fatal(err)
		}
		if call := app.last(t); call.Action != x.action || string(call.Args) != x.want {
			t.Fatal(call.Action, string(call.Args))
		}
	}
	if err := c.dispatch(t.Context(), []string{"session", "new", "Fix the door"}); err == nil || app.count() != 3 {
		t.Fatal("a session with no project started", err)
	}
}

// OVERSIRE-1088: session plan sends the keys in the given order, in upper case, with the reason line.
func TestSessionPlanSendsKeysInOrder(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = func(call appCall) wire.AppCallResult {
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "One Plan session for OVERSIRE-12 and OVERSIRE-13 starts in repo."}
	}
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"session", "plan", "oversire-12", "OVERSIRE-13", "--why", "They ship together."}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "session.plan" || string(call.Args) != `{"keys":["OVERSIRE-12","OVERSIRE-13"],"why":"They ship together."}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if out.String() != "One Plan session for OVERSIRE-12 and OVERSIRE-13 starts in repo.\n" {
		t.Fatal(out.String())
	}
	// No --why: the arg stays out.
	if err := c.dispatch(ctx, []string{"session", "plan", "OVERSIRE-12"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"keys":["OVERSIRE-12"]}` {
		t.Fatal(string(app.last(t).Args))
	}
	// A refusal of the app is a failure of the command.
	app.answer = func(call appCall) wire.AppCallResult {
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallNotAllowed, Summary: "OVERSIRE-13 is not an item of the same project."}
	}
	err := c.dispatch(ctx, []string{"session", "plan", "OVERSIRE-12", "OVERSIRE-13"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "not an item of the same project") {
		t.Fatal(err)
	}
}

// The usage names session plan, and a bad count or a bad key is a usage error.
func TestSessionPlanUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "One Plan session for OVERSIRE-12 starts in repo.", `null`)
	ctx := context.Background()
	n := app.count()
	many := []string{"session", "plan"}
	for i := 1; i <= 21; i++ {
		many = append(many, "OVERSIRE-"+strconv.Itoa(i))
	}
	for _, args := range [][]string{{"session", "plan"}, many, {"session", "plan", "nope"}, {"session", "plan", "OVERSIRE-12", "--why"}} {
		if err := c.dispatch(ctx, args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d", args, exitCode(err))
		}
	}
	if app.count() != n {
		t.Fatal("a usage error called the app")
	}
	if !usageHas("session", "plan") || !strings.Contains(sessionUsage, "oversire session plan KEY [KEY...] [--why TEXT]") || !strings.Contains(sessionHelp, "[--why TEXT]") {
		t.Fatal("the usage does not name session plan")
	}
}

// TestSessionStateShowsThePacePark: a session that the pace parked shows its wake time, or that it needs the user.
func TestSessionStateShowsThePacePark(t *testing.T) {
	wake := time.Date(2026, 12, 22, 1, 23, 0, 0, time.Local)
	s := wire.DaemonSession{State: wire.PhaseLimited, Limit: &wire.SessionLimit{Provider: wire.LimitProviderPace, Resume: wire.LimitPlanned, ResumeAt: &wake}}
	if got := sessionState(s); got != "parked by pace (wake 01:23)" {
		t.Fatalf("got %q", got)
	}
	s.Limit.Resume = wire.LimitStopped
	if got := sessionState(s); got != "parked by pace (needs you)" {
		t.Fatalf("stopped: %q", got)
	}
	// A limit of a vendor keeps its text.
	s.Limit = &wire.SessionLimit{Provider: "zai-coding-plan", ResetsAt: &wake, Resume: wire.LimitPlanned, ResumeAt: &wake}
	if got := sessionState(s); got != "limited (resets 01:23, resumes 01:23)" {
		t.Fatalf("a vendor: %q", got)
	}
}
