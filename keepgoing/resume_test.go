package keepgoing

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

	"github.com/oversire/cli/approve"
	"github.com/oversire/cli/hooks"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/wire"
)

var resumeNow = time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC)

type resumeRig struct {
	res  *Resumer
	book *sessions.Book
	set  *fakeSettings
	rows *fakeRows
	sw   *approve.Switches
	now  time.Time
}

func newResumeRig(t *testing.T) *resumeRig {
	t.Helper()
	set := wire.DefaultApprovalSettings()
	r := &resumeRig{set: &fakeSettings{set}, rows: &fakeRows{}, now: resumeNow,
		sw: approve.NewSwitches(filepath.Join(t.TempDir(), "switches.json"))}
	r.book = sessions.NewBook("mbp", "", nil, func() time.Time { return r.now })
	r.res = NewResumer(r.set, r.book, r.sw, r.rows, func() time.Time { return r.now })
	return r
}

func ptr[T any](v T) *T { return &v }

func (r *resumeRig) applyLimited(session string, resets *time.Time) {
	st := wire.PhaseLimited
	var limit *wire.SessionLimit
	if resets == nil {
		limit = &wire.SessionLimit{Provider: "zai-coding-plan", Code: "1308", Message: "limit"}
	} else {
		limit = &wire.SessionLimit{Provider: "zai-coding-plan", Code: "1308", Message: "limit", ResetsAt: ptr(*resets)}
	}
	r.book.Apply(sessions.Patch{ID: session, Source: sessions.SourceHook, At: r.now, Runtime: ptr(wire.RuntimeCLI), Harness: ptr("opencode"),
		Cwd: ptr("/work"), State: &st, Limit: limit})
}

func (r *resumeRig) stopFailure(session, instance string) {
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "StopFailure", "instance": instance})
	r.res.OnHook(hooks.Event{Harness: "opencode", Name: "StopFailure", Payload: raw, Session: session})
}

func (r *resumeRig) limit(session string, resets *time.Time, instance string) {
	r.applyLimited(session, resets)
	r.stopFailure(session, instance)
}

func (r *resumeRig) nextLimit(session string, resets time.Time, instance string) {
	r.applyLimited(session, &resets)
	r.stopFailure(session, instance)
}

func (r *resumeRig) answerResume(session, instance string) wire.HookAnswer {
	sid := strings.TrimPrefix(session, "cli:")
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "LimitResume", "session_id": sid, "instance": instance})
	return r.res.Answer(hooks.Event{Harness: "opencode", Name: "LimitResume", Payload: raw, Session: session})
}

func (r *resumeRig) answerPending(harness, instance, dir string) wire.HookAnswer {
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "LimitPending", "instance": instance, "directory": dir})
	return r.res.Answer(hooks.Event{Harness: harness, Name: "LimitPending", Payload: raw})
}

func (r *resumeRig) prompt(session, text string, own bool) {
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": text})
	r.res.OnHook(hooks.Event{Harness: "opencode", Name: "UserPromptSubmit", Payload: raw, Session: session, Own: own})
}

func (r *resumeRig) resumed(session string, ok bool, errText string) {
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "LimitResumed", "resume_id": "p1", "ok": ok, "error": errText})
	r.res.OnHook(hooks.Event{Harness: "opencode", Name: "LimitResumed", Payload: raw, Session: session})
}

func (r *resumeRig) stop(session string) {
	st, reason := wire.PhaseDone, wire.ReasonTurnEnd
	r.book.Apply(sessions.Patch{ID: session, Source: sessions.SourceHook, At: r.now, State: &st, Reason: &reason})
	raw := []byte(`{"hook_event_name":"Stop","is_interrupt":false}`)
	r.res.OnHook(hooks.Event{Harness: "opencode", Name: "Stop", Payload: raw, Session: session})
}

func (r *resumeRig) lastRow(t *testing.T) wire.EventDraft {
	t.Helper()
	if len(r.rows.got) == 0 {
		t.Fatal("no rows")
	}
	return r.rows.got[len(r.rows.got)-1]
}

func TestResumePlannedAtResetPlusOneMinute(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(44*time.Minute + 3*time.Second)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	if s.State != wire.PhaseLimited || s.Limit == nil {
		t.Fatalf("session %+v", s)
	}
	l := s.Limit
	wantAt := resets.Add(time.Minute)
	if l.Resume != wire.LimitPlanned || l.ResumeAt == nil || !l.ResumeAt.Equal(wantAt) || l.InRow != 0 || l.Cap != 3 {
		t.Fatalf("limit %+v", l)
	}
	row := r.lastRow(t)
	if row.Kind != wire.KindSessionLimited || row.ActorType != wire.ActorSystem || row.Actor != "auto-resume" || row.Via != "hook" {
		t.Fatalf("row %+v", row)
	}
	wantID := "limit:s1:" + itoa(resets.Unix()) + ":limited:0"
	if row.ID != wantID || row.Summary != "Usage limit of zai-coding-plan, resume planned at "+wantAt.Format(time.RFC3339) {
		t.Fatalf("row %+v", row)
	}
	var pl map[string]any
	_ = json.Unmarshal(row.Payload, &pl)
	if pl["resume"] != "planned" || pl["provider"] != "zai-coding-plan" || pl["code"] != "1308" || pl["resumeAt"] != wantAt.Format(time.RFC3339) || pl["inRow"] != 0.0 || pl["cap"] != 3.0 {
		t.Fatalf("payload %v", pl)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if p := cat.Problems(row); len(p) > 0 {
		t.Fatalf("row problems: %v", p)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestUnknownResetPlansNothing(t *testing.T) {
	r := newResumeRig(t)
	r.limit("s1", nil, "inst-1")
	s, _ := r.book.Get("s1")
	if s.Limit.Resume != wire.LimitUnknownReset || s.Limit.ResumeAt != nil {
		t.Fatalf("limit %+v", s.Limit)
	}
	if ans := r.answerResume("s1", "inst-1"); ans.Resume == nil || ans.Resume.Go || ans.Resume.Drop {
		t.Fatalf("answer %+v", ans)
	}
	row := r.lastRow(t)
	if row.Summary != "Usage limit, reset time unknown" || row.ID != "limit:s1:-:limited:0" {
		t.Fatalf("row %+v", row)
	}
}

func TestPastResetPlansNothing(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(-time.Minute)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	if s.Limit.Resume != wire.LimitOutOfRange || s.Limit.ResumeAt != nil {
		t.Fatalf("limit %+v", s.Limit)
	}
	if ans := r.answerResume("s1", "inst-1"); ans.Resume == nil || ans.Resume.Go {
		t.Fatalf("answer %+v", ans)
	}
}

func TestFarResetPlansNothing(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(8 * 24 * time.Hour)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	if s.Limit.Resume != wire.LimitOutOfRange || s.Limit.ResumeAt != nil {
		t.Fatalf("limit %+v", s.Limit)
	}
}

func TestGlobalAfterLimitOffPlansNothing(t *testing.T) {
	r := newResumeRig(t)
	r.set.s.AfterLimit = &wire.AfterLimitSettings{On: false, WaitSec: 60, Text: "continue", Cap: 3}
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	if s.Limit.Resume != wire.LimitOff || s.Limit.ResumeAt != nil {
		t.Fatalf("limit %+v", s.Limit)
	}
}

func TestWaitAndTextFromSettings(t *testing.T) {
	r := newResumeRig(t)
	r.set.s.AfterLimit = &wire.AfterLimitSettings{On: true, WaitSec: 300, Text: "go on", Cap: 3}
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	if s.Limit.ResumeAt == nil || !s.Limit.ResumeAt.Equal(resets.Add(5*time.Minute)) {
		t.Fatalf("resumeAt %v", s.Limit.ResumeAt)
	}
	r.now = s.Limit.ResumeAt.Add(time.Second)
	ans := r.answerResume("s1", "inst-1")
	if ans.Resume == nil || !ans.Resume.Go || ans.Resume.Text != "go on" {
		t.Fatalf("answer %+v", ans.Resume)
	}
}

func TestCapFromSettings(t *testing.T) {
	r := newResumeRig(t)
	r.set.s.AfterLimit = &wire.AfterLimitSettings{On: true, WaitSec: 60, Text: "continue", Cap: 1}
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	r.now = s.Limit.ResumeAt.Add(time.Second)
	if ans := r.answerResume("s1", "inst-1"); ans.Resume == nil || !ans.Resume.Go {
		t.Fatalf("answer %+v", ans)
	}
	r.prompt("s1", "continue", false)
	s, _ = r.book.Get("s1")
	if s.Limit.InRow != 1 {
		t.Fatalf("inRow %d", s.Limit.InRow)
	}
	r.nextLimit("s1", resets.Add(time.Hour), "inst-1")
	s, _ = r.book.Get("s1")
	if s.Limit.Resume != wire.LimitStopped || s.Limit.ResumeAt != nil || s.Limit.Cap != 1 {
		t.Fatalf("limit %+v", s.Limit)
	}
}

func TestResumeNowPlansAtNow(t *testing.T) {
	r := newResumeRig(t)
	r.limit("s1", nil, "inst-1")
	s, err := r.res.ResumeAt("s1", r.now, "now")
	if err != nil {
		t.Fatal(err)
	}
	if s.Limit.Resume != wire.LimitPlanned || s.Limit.ResumeAt == nil || !s.Limit.ResumeAt.Equal(r.now) {
		t.Fatalf("limit %+v", s.Limit)
	}
	row := r.lastRow(t)
	if row.Kind != wire.KindSessionResumePlanned || row.ActorType != wire.ActorHuman {
		t.Fatalf("row %+v", row)
	}
	if row.ID != "limit:s1:-:planned:"+itoa(r.now.Unix()) || row.Summary != "Resume planned at "+r.now.Format(time.RFC3339) {
		t.Fatalf("row %+v", row)
	}
	var pl map[string]any
	_ = json.Unmarshal(row.Payload, &pl)
	if pl["by"] != "now" || pl["resumeAt"] != r.now.Format(time.RFC3339) {
		t.Fatalf("payload %v", pl)
	}
	cat, _ := wire.LoadEventCatalog()
	if p := cat.Problems(row); len(p) > 0 {
		t.Fatalf("problems %v", p)
	}
	ans := r.answerResume("s1", "inst-1")
	if ans.Resume == nil || !ans.Resume.Go || ans.Resume.Text != "continue" {
		t.Fatalf("answer %+v", ans)
	}
}

func TestResumeNowRefusesANotLimitedSession(t *testing.T) {
	r := newResumeRig(t)
	if _, err := r.res.ResumeAt("nope", r.now, "now"); !errors.Is(err, ErrNoSession) {
		t.Fatalf("unknown session: %v", err)
	}
	st := wire.PhaseWorking
	r.book.Apply(sessions.Patch{ID: "s1", Source: sessions.SourceHook, At: r.now, Runtime: ptr(wire.RuntimeCLI), State: &st})
	if _, err := r.res.ResumeAt("s1", r.now, "now"); !errors.Is(err, ErrNotLimited) {
		t.Fatalf("not limited: %v", err)
	}
}

func TestLimitResumeDropsAClearedSession(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	r.book.ClearLimit("s1")
	ans := r.answerResume("s1", "inst-1")
	if ans.Resume == nil || !ans.Resume.Drop || ans.Resume.Go {
		t.Fatalf("answer %+v", ans)
	}
}

func TestResumeRoute(t *testing.T) {
	r := newResumeRig(t)
	mux := http.NewServeMux()
	for _, rt := range r.res.Routes() {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	w := post("/v1/sessions/s1/resume", `{}`)
	var s wire.DaemonSession
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &s) != nil || s.Limit == nil || s.Limit.Resume != wire.LimitPlanned || s.Limit.ResumeAt == nil || !s.Limit.ResumeAt.Equal(resumeNow) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := post("/v1/sessions/none/resume", `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("404: %d %s", w.Code, w.Body)
	}
	st := wire.PhaseDone
	r.book.Apply(sessions.Patch{ID: "s2", Source: sessions.SourceHook, At: r.now, Runtime: ptr(wire.RuntimeCLI), State: &st})
	if w := post("/v1/sessions/s2/resume", `{}`); w.Code != http.StatusConflict {
		t.Fatalf("409: %d %s", w.Code, w.Body)
	}
	far := resumeNow.Add(8 * 24 * time.Hour).Format(time.RFC3339)
	if w := post("/v1/sessions/s1/resume", `{"at":"`+far+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("400: %d %s", w.Code, w.Body)
	}
	at := resumeNow.Add(30 * time.Minute).Format(time.RFC3339)
	if w := post("/v1/sessions/s1/resume", `{"at":"`+at+`"}`); w.Code != http.StatusOK {
		t.Fatalf("at: %d %s", w.Code, w.Body)
	} else if json.Unmarshal(w.Body.Bytes(), &s) != nil || s.Limit.ResumeAt == nil || s.Limit.ResumeAt.Format(time.RFC3339) != at {
		t.Fatalf("at body %s", w.Body)
	}
}

func TestResumeGoesOnce(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	r.now = *s.Limit.ResumeAt
	first := r.answerResume("s1", "inst-1")
	second := r.answerResume("s1", "inst-1")
	if first.Resume == nil || !first.Resume.Go || second.Resume == nil || second.Resume.Go {
		t.Fatalf("first %+v second %+v", first.Resume, second.Resume)
	}
	if !r.res.FromResume("s1", "continue") {
		t.Fatal("FromResume false after go")
	}
}

func TestNotDueYetIsNoGo(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	r.now = s.Limit.ResumeAt.Add(-time.Second)
	ans := r.answerResume("s1", "inst-1")
	if ans.Resume == nil || ans.Resume.Go || ans.Resume.Drop {
		t.Fatalf("answer %+v", ans.Resume)
	}
}

func TestHumanPromptCancelsResume(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	r.prompt("s1", "hello", false)
	s, _ := r.book.Get("s1")
	if s.Limit != nil {
		t.Fatalf("limit stays %+v", s.Limit)
	}
	row := r.lastRow(t)
	if row.Kind != wire.KindSessionResumeCanceled || row.ActorType != wire.ActorSystem || row.Via != "daemon" {
		t.Fatalf("row %+v", row)
	}
	var pl map[string]any
	_ = json.Unmarshal(row.Payload, &pl)
	if pl["reason"] != "prompt" || row.ID != "limit:s1:"+itoa(resets.Unix())+":canceled" || row.Summary != "Resume canceled: you sent a prompt" {
		t.Fatalf("row %+v payload %v", row, pl)
	}
	cat, _ := wire.LoadEventCatalog()
	if p := cat.Problems(row); len(p) > 0 {
		t.Fatalf("problems %v", p)
	}
}

func TestOwnResumePromptKeepsTheCount(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	session := "cli:s1"
	r.limit(session, &resets, "inst-1")
	s, _ := r.book.Get(session)
	r.now = *s.Limit.ResumeAt
	if ans := r.answerResume(session, "inst-1"); ans.Resume == nil || !ans.Resume.Go {
		t.Fatalf("answer %+v", ans)
	}
	g := hooks.NewIngest(r.book, nil).WithEvents(r.rows).
		WithPromptSource(func(s, p string) bool { return r.res.FromResume(s, p) }).AlsoTo(r.res)
	raw := []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"s1","cwd":"/work","prompt":"continue"}`)
	if _, err := g.Ingest(context.Background(), "opencode", server.HookCall{Payload: raw}); err != nil {
		t.Fatal(err)
	}
	s, _ = r.book.Get(session)
	if s.Limit == nil || s.Limit.InRow != 1 || s.Limit.Resume != wire.LimitSent || s.Limit.ResumeAt != nil {
		t.Fatalf("limit %+v", s.Limit)
	}
	for _, d := range r.rows.got {
		if d.Kind == wire.KindPromptSubmitted {
			t.Fatalf("own prompt wrote a row: %+v", d)
		}
	}
}

func TestSwitchOffCancelsResume(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	r.res.Switched("s1", false)
	s, _ := r.book.Get("s1")
	if s.Limit == nil || s.Limit.Resume != wire.LimitOff || s.Limit.ResumeAt != nil {
		t.Fatalf("limit %+v", s.Limit)
	}
	row := r.lastRow(t)
	if row.Kind != wire.KindSessionResumeCanceled || !strings.Contains(string(row.Payload), `"reason":"off"`) {
		t.Fatalf("row %+v", row)
	}
}

func TestSwitchOnPlansAgain(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	r.res.Switched("s1", false)
	r.res.Switched("s1", true)
	s, _ := r.book.Get("s1")
	want := resets.Add(time.Minute)
	if s.Limit == nil || s.Limit.Resume != wire.LimitPlanned || s.Limit.ResumeAt == nil || !s.Limit.ResumeAt.Equal(want) {
		t.Fatalf("limit %+v", s.Limit)
	}
	r.now = want
	if ans := r.answerResume("s1", "inst-1"); ans.Resume == nil || !ans.Resume.Go {
		t.Fatalf("answer %+v", ans)
	}
}

func TestCapStopsAfterThreeInARow(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	for i := 0; i < 3; i++ {
		s, _ := r.book.Get("s1")
		if s.Limit.Resume != wire.LimitPlanned {
			t.Fatalf("round %d: limit %+v", i, s.Limit)
		}
		r.now = *s.Limit.ResumeAt
		if ans := r.answerResume("s1", "inst-1"); ans.Resume == nil || !ans.Resume.Go {
			t.Fatalf("round %d: answer %+v", i, ans.Resume)
		}
		r.prompt("s1", "continue", false)
		resets = resets.Add(time.Hour)
		r.nextLimit("s1", resets, "inst-1")
	}
	s, _ := r.book.Get("s1")
	if s.Limit.InRow != 3 || s.Limit.Resume != wire.LimitStopped || s.Limit.ResumeAt != nil {
		t.Fatalf("limit %+v", s.Limit)
	}
	row := r.lastRow(t)
	if row.Kind != wire.KindSessionLimited || !strings.Contains(string(row.Payload), `"resume":"stopped"`) {
		t.Fatalf("row %+v payload %s", row, row.Payload)
	}
}

func TestTurnEndResetsTheCount(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	r.now = *s.Limit.ResumeAt
	if ans := r.answerResume("s1", "inst-1"); ans.Resume == nil || !ans.Resume.Go {
		t.Fatalf("answer %+v", ans)
	}
	r.prompt("s1", "continue", false)
	r.stop("s1")
	s, _ = r.book.Get("s1")
	if s.Limit != nil {
		t.Fatalf("limit stays %+v", s.Limit)
	}
	resets2 := r.now.Add(time.Hour)
	r.applyLimited("s1", &resets2)
	r.stopFailure("s1", "inst-1")
	s, _ = r.book.Get("s1")
	if s.Limit.InRow != 0 || s.Limit.Resume != wire.LimitPlanned {
		t.Fatalf("limit %+v", s.Limit)
	}
}

func TestPendingListsOnlyThisInstance(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-A")
	r.limit("s2", &resets, "inst-B")
	ans := r.answerPending("opencode", "inst-A", "/work")
	if len(ans.Sessions) != 1 || ans.Sessions[0] != "s1" {
		t.Fatalf("sessions %v", ans.Sessions)
	}
	// A harness session id is used when present.
	r.applyLimited("cli:ses_9", &resets)
	r.stopFailure("cli:ses_9", "inst-A")
	r.book.Apply(sessions.Patch{ID: "cli:ses_9", Source: sessions.SourceHook, At: r.now, HarnessSession: ptr("ses_9")})
	ans = r.answerPending("opencode", "inst-A", "/work")
	if len(ans.Sessions) != 2 || ans.Sessions[0] != "s1" || ans.Sessions[1] != "ses_9" {
		t.Fatalf("sessions %v", ans.Sessions)
	}
}

func TestStaleHolderHandsOver(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-A")
	s, _ := r.book.Get("s1")
	due := *s.Limit.ResumeAt
	// Before the grace, another instance gets no go.
	r.now = due
	if ans := r.answerResume("s1", "inst-B"); ans.Resume == nil || ans.Resume.Go {
		t.Fatalf("fresh holder gave go to B: %+v", ans.Resume)
	}
	// The holder gets the go.
	if ans := r.answerResume("s1", "inst-A"); ans.Resume == nil || !ans.Resume.Go {
		t.Fatalf("holder A: %+v", ans.Resume)
	}
	// Another session: the holder is silent past HolderGrace, so another instance takes over.
	resets2 := r.now.Add(time.Hour)
	r.limit("s2", &resets2, "inst-A")
	s, _ = r.book.Get("s2")
	r.now = s.Limit.ResumeAt.Add(HolderGrace + time.Second)
	if ans := r.answerResume("s2", "inst-B"); ans.Resume == nil || !ans.Resume.Go {
		t.Fatalf("stale holder did not hand over: %+v", ans.Resume)
	}
}

func TestFailedReportCancels(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	r.now = *s.Limit.ResumeAt
	_ = r.answerResume("s1", "inst-1")
	r.resumed("s1", false, "prompt failed")
	s, _ = r.book.Get("s1")
	if s.Limit.Resume != wire.LimitFailed || s.Limit.ResumeAt != nil {
		t.Fatalf("limit %+v", s.Limit)
	}
	row := r.lastRow(t)
	if row.Kind != wire.KindSessionResumeCanceled || !strings.Contains(string(row.Payload), `"reason":"failed"`) {
		t.Fatalf("row %+v payload %s", row, row.Payload)
	}
}

func TestResumeSurvivesADaemonRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	now := resumeNow
	book := sessions.NewBook("mbp", path, nil, func() time.Time { return now })
	set := &fakeSettings{wire.DefaultApprovalSettings()}
	rows := &fakeRows{}
	sw := approve.NewSwitches(filepath.Join(t.TempDir(), "switches.json"))
	res := NewResumer(set, book, sw, rows, func() time.Time { return now })
	resets := now.Add(time.Hour)
	st := wire.PhaseLimited
	book.Apply(sessions.Patch{ID: "s1", Source: sessions.SourceHook, At: now, Runtime: ptr(wire.RuntimeCLI), Harness: ptr("opencode"), Cwd: ptr("/work"),
		State: &st, Limit: &wire.SessionLimit{Provider: "zai-coding-plan", Code: "1308", Message: "limit", ResetsAt: &resets}})
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "StopFailure", "instance": "inst-1"})
	res.OnHook(hooks.Event{Harness: "opencode", Name: "StopFailure", Payload: raw, Session: "s1"})
	if err := book.Save(true); err != nil {
		t.Fatal(err)
	}
	book2 := sessions.NewBook("mbp", path, nil, func() time.Time { return now })
	res2 := NewResumer(set, book2, sw, rows, func() time.Time { return now })
	raw, _ = json.Marshal(map[string]any{"hook_event_name": "LimitPending", "instance": "inst-2", "directory": "/work"})
	ans := res2.Answer(hooks.Event{Harness: "opencode", Name: "LimitPending", Payload: raw})
	if len(ans.Sessions) != 1 || ans.Sessions[0] != "s1" {
		t.Fatalf("sessions %v", ans.Sessions)
	}
}

func TestResumedRowAndCatalog(t *testing.T) {
	r := newResumeRig(t)
	resets := resumeNow.Add(time.Hour)
	r.limit("s1", &resets, "inst-1")
	s, _ := r.book.Get("s1")
	r.now = s.Limit.ResumeAt.Add(61 * time.Second)
	if ans := r.answerResume("s1", "inst-1"); ans.Resume == nil || !ans.Resume.Go {
		t.Fatalf("answer %+v", ans.Resume)
	}
	r.prompt("s1", "continue", false)
	r.resumed("s1", true, "")
	row := r.lastRow(t)
	var pl map[string]any
	_ = json.Unmarshal(row.Payload, &pl)
	if row.Kind != wire.KindSessionResumed || row.Via != "hook" || pl["inRow"] != 1.0 || pl["text"] != "continue" || pl["waitedSec"] != 121.0 {
		t.Fatalf("row %+v payload %v", row, pl)
	}
	cat, _ := wire.LoadEventCatalog()
	if p := cat.Problems(row); len(p) > 0 {
		t.Fatalf("problems %v", p)
	}
}
