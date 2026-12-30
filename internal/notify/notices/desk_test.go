package notices_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/notify/notices"
	"github.com/oversire/cli/internal/notify/problems"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/usagetest"
)

var (
	shim  = webserver.Caller{Loopback: true}
	phone = webserver.Caller{DeviceID: "D-phone", Kind: string(fleet.DeviceWeb), Access: fleet.WebFull}
)

// screens is the server of the desk: real routes, and fake clients that record their frames.
type screens struct {
	*webserver.Server
	list    []notify.Screen
	notices []notices.Notice
	sentTo  []uint64
	removed []string
}

func (s *screens) Screens() []notify.Screen { return s.list }

func (s *screens) SendScreen(id uint64, msg any) bool {
	switch f := msg.(type) {
	case notices.NoticeFrame:
		s.notices, s.sentTo = append(s.notices, f.Notice), append(s.sentTo, id)
	case notices.NoticeRemovedFrame:
		s.removed = append(s.removed, f.IDs...)
	}
	return true
}

// last gives the newest notice with the id that a client got.
func (s *screens) last(t *testing.T, id string) notices.Notice {
	t.Helper()
	for _, n := range slices.Backward(s.notices) {
		if n.ID == id {
			return n
		}
	}
	t.Fatalf("no notice %s in %+v", id, s.notices)
	return notices.Notice{}
}

func labels(n notices.Notice) (out []string) {
	for _, b := range n.Buttons {
		out = append(out, b.Label)
	}
	return out
}

type rig struct {
	desk      *notices.Desk
	srv       *screens
	events    *usage.Events
	core      *store.DB
	now       time.Time
	set       settings.Settings
	home      bool
	state     fleet.StateOwner
	rows      []work.NeedsRow
	questions []session.QuestionRow
	problems  []problems.Problem
	joins     []fleet.Pending
	runs      []checks.VerifyRun
	calls     []string // "METHOD path body" of the routes that a press ran
	items     map[string]notices.Item
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{now: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), home: true, items: map[string]notices.Item{
		"A-1": {Title: "Approve", Project: "Alpha", Me: "me", Mine: true, Assigned: true, Changes: true, Startable: true,
			Done: func(s string) bool { return s == "Done" }},
	}}
	clock := func() time.Time { return r.now }
	book, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json")})
	if err != nil {
		t.Fatal(err)
	}
	r.set = book.Now()
	r.srv = &screens{Server: webserver.NewServer(config.ServeConfig{}, nil, nil, nil, nil, nil),
		list: []notify.Screen{{ID: 1, Viewer: shim.Viewer(), Notices: true}, {ID: 2, Viewer: phone.Viewer(), Notices: true}}}
	record := func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.calls = append(r.calls, req.Method+" "+req.URL.Path+" "+string(body))
		w.WriteHeader(http.StatusNoContent)
	}
	r.srv.Handle(
		webserver.Route{Pattern: "POST /v1/actions/{id}", Access: webserver.Member, Handle: record},
		webserver.Route{Pattern: "POST /v1/group/requests/{id}/approve", Access: webserver.HostOnly, Handle: record},
		webserver.Route{Pattern: "POST /v1/group/requests/{id}/deny", Access: webserver.HostOnly, Handle: record},
	)
	r.events, r.core = usagetest.OpenCore(t, clock)
	r.desk = notices.NewDesk(notices.Sources{
		Log:       r.events.Log(),
		Home:      func() bool { return r.home },
		State:     func() fleet.StateOwner { return r.state },
		Settings:  func() settings.Settings { return r.set },
		Needs:     func(context.Context) work.NeedsList { return work.NeedsList{Rows: r.rows} },
		Questions: func(context.Context) []session.QuestionRow { return r.questions },
		Item:      func(key string) (notices.Item, bool) { it, ok := r.items[key]; return it, ok },
		Problems:  func() []problems.Problem { return r.problems },
		Joins:     func() []fleet.Pending { return r.joins },
		Runs:      func(context.Context) []checks.VerifyRun { return r.runs },
		Flaky:     func(_, run string) bool { return run == "9" },
	}, r.srv, clock)
	return r
}

func (r *rig) step() { r.desk.Step(context.Background()) }

// add writes event rows to the store, as a poll does, and runs a step.
func (r *rig) add(t *testing.T, drafts ...event.Draft) {
	t.Helper()
	for i := range drafts {
		drafts[i].At, drafts[i].Via = r.now, "poll"
		if drafts[i].ActorType == "" {
			drafts[i].ActorType = event.ActorProvider
		}
		if drafts[i].Actor == "" {
			drafts[i].Actor = "github"
		}
	}
	if _, err := r.events.Append(context.Background(), drafts); err != nil {
		t.Fatal(err)
	}
	r.step()
}

func (r *rig) row(kind work.NeedsKind, key, page string, acts ...work.NeedsAct) work.NeedsRow {
	return work.NeedsRow{ID: string(kind) + "|" + key, Kind: kind, Key: key, Title: "Fix it", Reason: "Why", At: r.now, Page: page, Acts: acts}
}

func ciDraft(run, conclusion string) event.Draft {
	payload, _ := json.Marshal(map[string]any{"workflow": "Test", "branch": "main", "conclusion": conclusion, "durationSec": 90,
		"failed": []map[string]string{{"job": "go", "step": "vet"}}})
	return event.Draft{ID: "github:" + run + ":1:completed", Kind: "ci.completed", Repo: "o/r", Item: "A-1", Payload: payload}
}

func state(id, from, to string) event.Draft {
	payload, _ := json.Marshal(map[string]string{"from": from, "to": to})
	return event.Draft{ID: "plane:" + id, Kind: "item.state_changed", Item: "A-1", Actor: "other", Payload: payload}
}

func TestNotices(t *testing.T) {
	r := newRig(t)
	key := "A-1"
	r.questions = []session.QuestionRow{{ID: "daemon:mbp:q1", Answerable: true, Key: &key,
		Items: []session.QuestionRowItem{{Kind: session.QuestionSingle, Text: "Which?", Options: []string{"rm -rf /", "Keep"}}}}}
	r.rows = []work.NeedsRow{r.row(work.NeedsQuestion, "A-1", "needs/daemon:mbp:q1")}

	// A new row gives one notice with its buttons, on the shim only. The text of the agent is in the body, never in a label.
	r.step()
	r.step()
	n := r.srv.last(t, "need:A-1")
	if len(r.srv.notices) != 1 || r.srv.sentTo[0] != 1 || n.Title != "? Question · A-1" || n.Level != notices.NoticeTimeSensitive || n.Sound ||
		n.Body != "Why\n1. rm -rf /\n2. Keep" || !slices.Equal(labels(n), []string{"1", "2", "Open session", "Open"}) ||
		n.Buttons[0].Call.Path != "/v1/notices/need:A-1/press" || n.Buttons[2].Route != "item/A-1/session" {
		t.Fatalf("question: %+v", r.srv.notices)
	}
	r.rows = nil
	r.step()
	if !slices.Equal(r.srv.removed, []string{"need:A-1"}) || len(r.desk.Page(shim.Viewer()).Notices) != 0 {
		t.Fatalf("removed %v", r.srv.removed)
	}

	// Two questions with no item in one folder are two notices. Each one opens its session.
	r.questions = []session.QuestionRow{{ID: "daemon:mbp:q2", Session: "tab:1"}, {ID: "daemon:mbp:q3", Session: "tab:2"}}
	r.rows = []work.NeedsRow{r.row(work.NeedsQuestion, "sling", "needs/daemon:mbp:q2"), r.row(work.NeedsQuestion, "sling", "needs/daemon:mbp:q3")}
	r.srv.notices = nil
	r.step()
	r.step()
	if len(r.srv.notices) != 2 || r.srv.notices[0].ID == r.srv.notices[1].ID || r.srv.notices[0].Title != "? Question · sling" ||
		r.srv.notices[0].Subtitle != "Fix it" || r.srv.notices[0].Buttons[0].Route != "session/tab:1" || r.srv.notices[1].Buttons[0].Route != "session/tab:2" {
		t.Fatalf("questions with no item: %+v", r.srv.notices)
	}
	r.rows, r.srv.notices = nil, r.srv.notices[:1]
	r.step()

	// An event gives a notice one time. A passed run and a run that the daemon runs again follow the settings.
	r.set.Notices.CI.Succeeded = false
	r.add(t, ciDraft("7", "failure"), ciDraft("8", "success"), ciDraft("9", "failure"))
	r.add(t, ciDraft("7", "failure"))
	n = r.srv.last(t, "end-7")
	if len(r.srv.notices) != 2 || n.Title != "✕ CI failed · r" || n.Subtitle != "Test · main · 1m30s" ||
		n.Body != "Failed at go › vet. Linked to A-1." || !slices.Equal(labels(n), []string{"Open logs", "Re-run failed"}) {
		t.Fatalf("ci: %+v", r.srv.notices)
	}

	// A changed item with no field names gives no notice.
	r.set.Notices.Items.OtherFields = settings.NotifyScope{Any: true}
	r.add(t, event.Draft{ID: "plane:0", Kind: "item.updated", Item: "A-1", Actor: "other"})
	if len(r.srv.notices) != 2 {
		t.Fatalf("no fields: %+v", r.srv.notices)
	}

	// The changes of an item in 2 minutes are one notice of the net change.
	r.add(t, state("1", "Todo", "Done"))
	n = r.srv.last(t, "project:A-1")
	if n.Title != "✓ Done · A-1" || n.Body != "Was Todo." {
		t.Fatalf("done: %+v", n)
	}
	r.now = r.now.Add(time.Minute)
	r.add(t, state("2", "Done", "Todo"))
	n = r.srv.last(t, "project:A-1")
	if n.Title != "→ Todo · A-1" || n.Body != "Changed and set back. No net change." || n.Level != notices.NoticePassive {
		t.Fatalf("net: %+v", n)
	}

	// Quiet hours make a notice passive and silent.
	r.set.Notices.Sound.Asks = true
	r.set.Notices.Quiet = settings.QuietHours{From: "00:00", To: "23:59"}
	r.now = time.Date(2026, 12, 25, 12, 0, 0, 0, time.Local)
	r.rows = []work.NeedsRow{r.row(work.NeedsInput, "A-1", "session/s-1", work.NeedsAct{Label: "Open"})}
	r.step()
	if n = r.srv.last(t, "need:A-1"); n.Level != notices.NoticePassive || n.Sound {
		t.Fatalf("quiet: %+v", n)
	}
	r.set.Notices.Quiet = settings.QuietHours{}

	// A home with no state of the automatic work tells it until the state is there.
	r.state = fleet.StateOwner{Owner: fleet.OwnerNone, Text: "Automations: run oversire group take-state on mbp."}
	r.step()
	if n = r.srv.last(t, "state"); n.Title != "⚠ Automations are off" || n.Body != r.state.Text || n.Route != "settings/machines" {
		t.Fatalf("state: %+v", n)
	}
	r.state = fleet.StateOwner{Owner: fleet.OwnerDaemon}
	r.step()
	if !slices.Contains(r.srv.removed, "state") {
		t.Fatalf("state stays: %v", r.srv.removed)
	}

	// With no client the notice waits, and the first client that shows notices gets it. A browser that reads and
	// answers gets no button that does a different thing.
	all := r.srv.list
	r.srv.list, r.srv.notices = nil, nil
	r.rows = []work.NeedsRow{r.row(work.NeedsInput, "A-2", "session/s-2")}
	r.step()
	reader := notify.Screen{ID: 3, Viewer: webserver.Caller{Kind: string(fleet.DeviceWeb), Access: fleet.WebAnswer}.Viewer(), Notices: true}
	r.srv.list = []notify.Screen{reader}
	r.desk.Screen(reader)
	r.desk.Screen(reader)
	if len(r.srv.notices) != 1 || !slices.Equal(labels(r.srv.notices[0]), []string{"Open"}) {
		t.Fatalf("late client: %+v", r.srv.notices)
	}
	r.srv.list = all

	// A project with no agent notices, and a muted one, give none. A daemon that is not home removes all.
	r.set.Notices.Items.AgentWaiting = false
	r.srv.notices = nil
	r.rows = []work.NeedsRow{r.row(work.NeedsInput, "B-1", "session/s-3")}
	r.step()
	if len(r.srv.notices) != 0 {
		t.Fatalf("switched off: %+v", r.srv.notices)
	}
	r.rows, r.home = nil, false
	r.step()
	if len(r.desk.Page(shim.Viewer()).Notices) != 0 {
		t.Fatalf("not home: %+v", r.desk.Page(shim.Viewer()))
	}

	// A new home gives no notice of the rows that it got before the move.
	r.add(t, ciDraft("10", "failure"))
	r.home = true
	r.step()
	if got := r.desk.Page(shim.Viewer()).Notices; len(got) != 0 {
		t.Fatalf("new home: %+v", got)
	}
}

// A failed write of the cursor, for example on a full disk, does not send a notice again.
func TestNoticeCursorWriteFails(t *testing.T) {
	r := newRig(t)
	exec := func(query string) {
		t.Helper()
		if err := r.core.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.ExecContext(tx.Context(), query)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	r.step()
	exec("CREATE TRIGGER full BEFORE UPDATE ON event_cursors BEGIN SELECT RAISE(ABORT, 'disk full'); END")
	r.add(t, ciDraft("7", "failure"))
	r.step()
	r.step()
	if len(r.srv.notices) != 1 {
		t.Fatalf("%d notice frames: %+v", len(r.srv.notices), r.srv.notices)
	}

	// The next write that works puts the cursor past the row, so a restart does not read it.
	exec("DROP TRIGGER full")
	r.step()
	rows, _, err := r.events.Log().Unread(t.Context(), "notify.notices", []string{"ci.completed"}, time.Time{})
	if err != nil || len(rows) != 0 {
		t.Fatalf("unread %+v %v", rows, err)
	}
}

func TestNoticePress(t *testing.T) {
	r := newRig(t)
	r.questions = []session.QuestionRow{{ID: "daemon:mbp:q1", Answerable: true,
		Items: []session.QuestionRowItem{{Kind: session.QuestionApprove, Text: "Delete all?"}}}}
	question := r.row(work.NeedsPermission, "A-1", "needs/daemon:mbp:q1")
	r.joins = []fleet.Pending{{Request: "r-1", Machine: "mini", Confirm: "1234"}}
	r.rows = []work.NeedsRow{question}
	r.step()

	mux := http.NewServeMux()
	for _, route := range webserver.NoticeRoutes(r.desk, r.srv.Do, func(h http.HandlerFunc) http.HandlerFunc { return h }) {
		mux.HandleFunc(route.Pattern, route.Handle)
	}
	press := func(by webserver.Caller, id, button, text string, header ...string) int {
		body, _ := json.Marshal(notices.NoticePress{Button: button, Text: text})
		req := httptest.NewRequest("POST", "/v1/notices/"+id+"/press", strings.NewReader(string(body)))
		if len(header) == 2 {
			req.Header.Set(header[0], header[1])
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req.WithContext(webserver.WithCaller(req.Context(), by)))
		return w.Code
	}
	reader := webserver.Caller{Kind: string(fleet.DeviceWeb), Access: fleet.WebAnswer}
	remote := webserver.Caller{Kind: string(fleet.DeviceApp), DeviceID: "D-mba", Machine: "mba"}
	daemon := webserver.Caller{Kind: string(fleet.DeviceDaemon), Machine: "mini"}

	for _, tc := range []struct {
		name       string
		by         webserver.Caller
		id, button string
		header     []string
		want       int
	}{
		{name: "an agent", by: shim, id: "need:A-1", button: "approve", header: []string{app.AgentHeader, "claude s-1"}, want: 403},
		{name: "a daemon", by: daemon, id: "need:A-1", button: "approve", want: 403},
		{name: "a closed notice", by: shim, id: "need:Z-9", button: "approve", want: 409},
		{name: "a button that opens a page", by: shim, id: "need:A-1", button: "open", want: 400},
		{name: "a remote app approves a join request", by: remote, id: "join-r-1", button: "approve", want: 403},
		{name: "a remote browser approves a join request", by: phone, id: "join-r-1", button: "approve", want: 403},
		{name: "a reader denies a join request", by: reader, id: "join-r-1", button: "deny", want: 403},
	} {
		if got := press(tc.by, tc.id, tc.button, "", tc.header...); got != tc.want || len(r.calls) != 0 {
			t.Errorf("%s: %d %v", tc.name, got, r.calls)
		}
	}
	// A client that is not on the home machine gets no button for a join request.
	if got := r.desk.Page(remote.Viewer()).Notices; !slices.Equal(labels(got[slices.IndexFunc(got, func(n notices.Notice) bool { return n.ID == "join-r-1" })]), []string{"Open"}) {
		t.Fatalf("remote: %+v", got)
	}

	// Each button that the daemon runs calls the route of its command. A reader can answer a question.
	for _, tc := range []struct {
		name   string
		rows   []work.NeedsRow
		events []event.Draft
		by     webserver.Caller
		id     string
		button string
		text   string
		want   string
	}{
		{name: "answer", by: reader, id: "need:A-1", button: "approve",
			want: `POST /v1/actions/question.answer {"args":{"answer":"Allow","id":"daemon:mbp:q1"}}`},
		{name: "join", by: shim, id: "join-r-1", button: "approve", want: "POST /v1/group/requests/r-1/approve {}"},
		{name: "session reply", rows: []work.NeedsRow{r.row(work.NeedsInput, "A-3", "session/s-3")}, by: remote, id: "need:A-3",
			button: "reply", text: "go on", want: `POST /v1/actions/session.send {"args":{"key":"A-3","text":"go on"}}`},
		{name: "mention reply", rows: []work.NeedsRow{r.row(work.NeedsMention, "A-4", "item/A-4")}, by: shim, id: "need:A-4",
			button: "reply", text: "ok", want: `POST /v1/actions/item.comment {"args":{"body":"ok","key":"A-4"}}`},
		{name: "rerun", events: []event.Draft{ciDraft("7", "failure")}, by: phone, id: "end-7", button: "re-run-failed",
			want: `POST /v1/actions/ci.rerun {"args":{"failedOnly":true,"repo":"o/r","run":"7"}}`},
		{name: "mark read", events: []event.Draft{state("9", "Todo", "Doing")}, by: shim, id: "project:A-1", button: "mark-read",
			want: `POST /v1/actions/item.markRead {"args":{"key":"A-1"}}`},
	} {
		r.rows = tc.rows
		if tc.name == "answer" || tc.name == "join" {
			r.rows = []work.NeedsRow{question}
		}
		r.calls = nil
		r.add(t, tc.events...)
		if got := press(tc.by, tc.id, tc.button, tc.text); got != 204 || len(r.calls) != 1 || r.calls[0] != tc.want {
			t.Errorf("%s: %d %q", tc.name, got, r.calls)
		}
		// A press closes the notice.
		if got := press(tc.by, tc.id, tc.button, tc.text); got != 409 {
			t.Errorf("%s again: %d", tc.name, got)
		}
	}
	// Labels, methods and paths come from the daemon only. A client posts only the press of the notice.
	allowed := []string{"Approve", "Deny", "Open session", "Open", "Reply", "Open logs", "Re-run failed", "Mark read"}
	for _, n := range r.srv.notices {
		for _, label := range labels(n) {
			if !slices.Contains(allowed, label) {
				t.Errorf("%s has the label %q", n.ID, label)
			}
		}
		for _, b := range n.Buttons {
			if b.Call != nil && (b.Call.Method != "POST" || b.Call.Path != "/v1/notices/"+n.ID+"/press") {
				t.Errorf("%s calls %s %s", n.ID, b.Call.Method, b.Call.Path)
			}
		}
	}
}
