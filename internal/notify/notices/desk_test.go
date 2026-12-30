package notices_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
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
	sessions  []session.DaemonSession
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
	r.start()
	return r
}

// start makes the desk, as a start of the daemon does.
func (r *rig) start() {
	clock := func() time.Time { return r.now }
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
		Run: func(_, run string) (checks.CIRun, bool) {
			if run == "gone" {
				return checks.CIRun{}, false
			}
			return checks.CIRun{ID: run, DisplayTitle: "Fix the wire"}, true
		},
		FailLine: func(ctx context.Context, _, run string) string {
			if run == "slow" {
				<-ctx.Done()
				return ""
			}
			return "wire.go:197 too complex"
		},
		Sessions: func(context.Context) []session.DaemonSession { return r.sessions },
		SessionName: func(_ context.Context, s session.DaemonSession) string {
			return "Name of " + s.ID
		},
	}, r.srv, clock)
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
	// The log takes the time of the machine, not the clock of the rig.
	r.exec(t, "UPDATE events SET seen_at = at")
	r.step()
}

func (r *rig) exec(t *testing.T, query string) {
	t.Helper()
	if err := r.core.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), query)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) row(kind work.NeedsKind, key, page string, acts ...work.NeedsAct) work.NeedsRow {
	return work.NeedsRow{ID: string(kind) + "|" + key, Kind: kind, Key: key, Title: "Fix it", Reason: "Why", At: r.now, Page: page, Acts: acts}
}

func ciDraft(run, conclusion string) event.Draft {
	payload, _ := json.Marshal(map[string]any{"workflow": "Test", "branch": "main", "conclusion": conclusion, "durationSec": 90,
		"run": 51, "failed": []map[string]string{{"job": "go", "step": "vet"}}})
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

	// A closed session gives no notice, and an item that looks done gives none.
	r.rows = []work.NeedsRow{r.row(work.NeedsDone, "A-1", "item/A-1")}
	r.add(t, event.Draft{ID: "session:s-1:end", Kind: "session.ended", Session: "s-1", Item: "A-1", Machine: "mbp", ActorType: event.ActorSystem, Actor: "oversire"})
	if len(r.srv.notices) != 1 {
		t.Fatalf("closed session: %+v", r.srv.notices)
	}
	r.rows = nil

	// An event gives a notice one time. A passed run and a run that the daemon runs again follow the settings.
	r.set.Notices.CI.Succeeded = false
	r.add(t, ciDraft("7", "failure"), ciDraft("8", "success"), ciDraft("9", "failure"))
	r.add(t, ciDraft("7", "failure"))
	n = r.srv.last(t, "end-7")
	if len(r.srv.notices) != 2 || n.Title != "✕ CI failed · r" || n.Subtitle != "Fix the wire" ||
		n.Body != "Test #51 · main · go › vet\nwire.go:197 too complex" || !slices.Equal(labels(n), []string{"Open logs", "Re-run failed"}) {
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

// The texts of the CI runs and of the usage limits.
func TestNoticeTexts(t *testing.T) {
	ci := func(run, repo, conclusion string, sec int, failed ...string) event.Draft {
		var jobs []map[string]string
		for _, j := range failed {
			jobs = append(jobs, map[string]string{"job": j})
		}
		payload, _ := json.Marshal(map[string]any{"workflow": "Build Dev", "run": 1421, "attempt": 1, "branch": "v1.6.11", "conclusion": conclusion,
			"durationSec": sec, "failed": jobs})
		return event.Draft{ID: "github:" + run + ":1:completed", Kind: "ci.completed", Repo: repo, Payload: payload}
	}
	limit := func(kind, payload string) event.Draft {
		return event.Draft{ID: "daemon:limit", Kind: kind, ActorType: event.ActorSystem, Actor: "daemon", Payload: json.RawMessage(payload)}
	}
	soon := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) // the clock of the rig
	later := soon.AddDate(0, 0, 3)
	for _, c := range []struct {
		name  string
		draft event.Draft
		want  string // title|subtitle|body|route
	}{
		{"a slow read of the error line", ci("slow", "o/r", "failure", 90, "a", "b"),
			"✕ CI failed · r|Fix the wire|Build Dev #1421 · v1.6.11 · a (+1 job)|run/o/r/slow"},
		{"3 failed jobs and a run that is not stored", ci("gone", "o/r", "failure", 90, "a", "b", "c"),
			"✕ CI failed · r||Build Dev #1421 · v1.6.11 · a (+2 or more jobs)\nwire.go:197 too complex|run/o/r/gone"},
		{"a cancelled run", ci("1", "o/r", "cancelled", 21), "⊘ CI cancelled · r|Fix the wire|Build Dev #1421 · v1.6.11 · after 21 s|run/o/r/1"},
		{"a repo with the name _", ci("1", "flarco/_", "cancelled", 0), "⊘ CI cancelled · _|Fix the wire|Build Dev #1421 · v1.6.11|run/flarco/_/1"},
		{"a limit reached", limit("limits.reached", `{"account":"x-12ad8","harness":"claude","plan":"GLM Coding Max","window":"five_hour","usedPercent":100,"resetsAt":"`+soon.Format(time.RFC3339)+`"}`),
			"◆ Limit reached · GLM Coding Max|5 h window · resets at " + soon.Local().Format("15:04") + "|Claude account …2ad8 is at 100 %.|settings/accounts"},
		{"a limit warning with a reset on another day", limit("limits.warned", `{"account":"x-12ad8","harness":"claude","window":"seven_day","level":"warn","usedPercent":81.6,"resetsAt":"`+later.Format(time.RFC3339)+`"}`),
			"▲ Limit warning · Claude|seven day window · resets at " + later.Local().Format("2 Jan 15:04") + "|Claude account …2ad8 is at 81 %.|settings/accounts"},
		{"a refused call", limit("limits.reached", `{"account":"x-12ad8","harness":"codex","plan":"pro","window":"rejected","resetsAt":"`+soon.Format(time.RFC3339)+`","rejected":true}`),
			"◆ Limit reached · Pro||The vendor refused a call of Codex account …2ad8.|settings/accounts"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.set.Notices.CI.Cancelled = true
				r.step()
				r.add(t, c.draft)
				var got []string
				for _, n := range r.srv.notices {
					got = append(got, strings.Join([]string{n.Title, n.Subtitle, n.Body, n.Route}, "|"))
				}
				if !slices.Equal(got, []string{c.want}) {
					t.Fatalf("got  %q\nwant %q", got, c.want)
				}
			})
		})
	}
}

func TestFinishes(t *testing.T) {
	const answer = "## Result\n\n```sh\nmake. Done\n```\n\n**SLING-712** is in v1.6.11. All tests pass.\n\nMore."
	turn := func(sec int, more string) event.Draft {
		return event.Draft{ID: "session:s-1:1:turn.ended", Kind: "turn.ended", Session: "s-1", Item: "A-1", Machine: "mbp",
			ActorType: event.ActorAgent, Actor: "claude", Payload: json.RawMessage(fmt.Sprintf(`{"turn":1,"tools":0,"durationSec":%d%s}`, sec, more))}
	}
	free := turn(300, "")
	free.Item = ""
	later := func(kind string) *event.Draft {
		return &event.Draft{ID: "session:s-1:2", Kind: kind, Session: "s-1", Machine: "mbp", ActorType: event.ActorAgent, Actor: "claude"}
	}
	of := func(change func(s *session.DaemonSession)) session.DaemonSession {
		s := session.DaemonSession{ID: "s-1", Machine: "mbp", Runtime: "orca", Cwd: "/work/sling", State: session.PhaseDone,
			Reason: session.ReasonTurnEnd, LastMessage: answer}
		if change != nil {
			change(&s)
		}
		return s
	}
	const finished = "✓ Finished · A-1|Approve|SLING-712 is in v1.6.11.|item/A-1/session|Reply, Open session, Review changes"
	for _, c := range []struct {
		name    string
		end     *event.Draft // nil: a turn of 5 minutes of A-1
		session session.DaemonSession
		later   *event.Draft // a row 30 s after the end
		rows    []work.NeedsRow
		set     func(s *settings.Settings)
		want    string
	}{
		{name: "a turn of 5 minutes", session: of(nil), want: finished},
		{name: "a row of the start key", session: of(func(s *session.DaemonSession) { s.ID, s.Key = "tab:1", "s-1" }), want: finished},
		{name: "no item", end: &free, session: of(nil), want: "✓ Finished · sling|Name of s-1|SLING-712 is in v1.6.11.|session/s-1|Reply, Open session"},
		{name: "no terminal of a runtime", end: &free, session: of(func(s *session.DaemonSession) { s.Runtime = "cli" }),
			want: "✓ Finished · sling|Name of s-1|SLING-712 is in v1.6.11.|session/s-1|Open session"},
		{name: "an error after 10 s", end: new(turn(10, "")), session: of(func(s *session.DaemonSession) {
			s.Reason, s.LastMessage = session.ReasonError, "API error 529: the server is overloaded. Try again."
		}), want: "✕ Agent stopped · A-1|Approve|API error 529: the server is overloaded. Try again.|item/A-1/session|Reply, Open session, Review changes"},
		{name: "4 min 59 s", end: new(turn(299, "")), session: of(nil)},
		{name: "an interrupted turn", end: new(turn(300, `,"interrupted":true`)), session: of(nil)},
		{name: "a new turn", session: of(nil), later: later("turn.started")},
		{name: "a subagent that ends later", session: of(nil), later: later("subagent.ended")},
		{name: "a closed session", session: of(nil), later: later("session.ended")},
		{name: "monitoring", session: of(func(s *session.DaemonSession) { s.Reason = session.ReasonMonitoring })},
		{name: "a question", session: of(func(s *session.DaemonSession) { s.Reason = session.ReasonQuestion })},
		{name: "it works again", session: of(func(s *session.DaemonSession) { s.State, s.Reason = session.PhaseWorking, "" })},
		{name: "an overseer", session: of(func(s *session.DaemonSession) { s.Overseer = "s-0" })},
		{name: "enhance", session: of(func(s *session.DaemonSession) { s.Key = "enhance:A-1" })},
		{name: "groom", session: of(func(s *session.DaemonSession) { s.Key = "groom:A" })},
		{name: "a step of a runbook", session: of(func(s *session.DaemonSession) { s.Key = "runbook:r1.build.1" })},
		{name: "a session of another machine", session: of(func(s *session.DaemonSession) { s.Machine = "mini" })},
		{name: "sessionDone off", session: of(nil), set: func(s *settings.Settings) { s.Notices.SessionDone = false }},
		{name: "agentDone off", session: of(nil), set: func(s *settings.Settings) { s.Notices.Items.AgentDone = false }},
		{name: "a muted machine", session: of(nil), set: func(s *settings.Settings) { s.Notices.MutedMachines = []string{"mbp"} }},
		{name: "an item that waits on the user", session: of(nil), rows: []work.NeedsRow{{Kind: work.NeedsBlocked, Key: "A-1"}}},
		{name: "an item that looks done", session: of(nil), rows: []work.NeedsRow{{Kind: work.NeedsDone, Key: "A-1"}}, want: finished},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.sessions, r.rows = []session.DaemonSession{c.session}, c.rows
			if c.set != nil {
				c.set(&r.set)
			}
			end := turn(300, "")
			if c.end != nil {
				end = *c.end
			}
			r.step()
			r.add(t, end)
			r.now = r.now.Add(30 * time.Second)
			if c.later != nil {
				r.add(t, *c.later)
			}
			r.now = r.now.Add(29 * time.Second)
			r.step()
			if len(r.srv.notices) != 0 {
				t.Fatalf("at 59 s: %+v", r.srv.notices)
			}
			// A desk after a restart reads the row that did not settle.
			r.start()
			r.now = r.now.Add(time.Second)
			r.step()
			r.step()
			got := ""
			for _, n := range r.srv.notices {
				got += strings.Join([]string{n.Title, n.Subtitle, n.Body, n.Route, strings.Join(labels(n), ", ")}, "|")
			}
			if got != c.want {
				t.Fatalf("got  %q\nwant %q", got, c.want)
			}
		})
	}

	// The blocker that the daemon finds after the finish replaces its notice with no second sound.
	r := newRig(t)
	r.set.Notices.Sound = settings.NoticeSounds{Asks: true, Fails: true, Ready: true}
	r.sessions = []session.DaemonSession{of(nil)}
	r.step()
	r.add(t, turn(300, ""))
	r.now = r.now.Add(time.Minute)
	r.step()
	if n := r.srv.last(t, "done:A-1"); !n.Sound || n.Level != notices.NoticeActive {
		t.Fatalf("finish: %+v", n)
	}
	r.rows = []work.NeedsRow{r.row(work.NeedsBlocked, "A-1", "item/A-1")}
	r.step()
	if n := r.srv.last(t, "need:A-1"); n.Sound || n.Level != notices.NoticePassive || !slices.Equal(r.srv.removed, []string{"done:A-1"}) {
		t.Fatalf("blocked: %+v, removed %v", n, r.srv.removed)
	}
}

// A failed write of the cursor, for example on a full disk, does not send a notice again.
func TestNoticeCursorWriteFails(t *testing.T) {
	r := newRig(t)
	r.step()
	r.exec(t, "CREATE TRIGGER full BEFORE UPDATE ON event_cursors BEGIN SELECT RAISE(ABORT, 'disk full'); END")
	r.add(t, ciDraft("7", "failure"))
	r.step()
	r.step()
	if len(r.srv.notices) != 1 {
		t.Fatalf("%d notice frames: %+v", len(r.srv.notices), r.srv.notices)
	}

	// The next write that works puts the cursor past the row, so a restart does not read it.
	r.exec(t, "DROP TRIGGER full")
	r.step()
	rows, _, err := r.events.Log().Unread(t.Context(), "notify.notices", []string{"ci.completed"}, time.Time{}, r.now)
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
	r.sessions = []session.DaemonSession{{ID: "s-1", Machine: "mini", Runtime: "orca", Cwd: "/work/sling", State: session.PhaseDone}}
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
		settle bool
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
		{name: "reply to a finish with no item", settle: true, events: []event.Draft{{ID: "session:s-1:1:turn.ended", Kind: "turn.ended",
			Session: "s-1", Machine: "mini", Payload: json.RawMessage(`{"turn":1,"tools":0,"durationSec":600}`)}}, by: remote, id: "done:s-1",
			button: "reply", text: "go on", want: `POST /v1/actions/session.send {"args":{"machine":"mini","session":"s-1","text":"go on"}}`},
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
		if tc.settle {
			r.now = r.now.Add(time.Minute)
			r.step()
		}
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
