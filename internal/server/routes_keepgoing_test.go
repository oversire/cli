package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/approve"
	"github.com/oversire/cli/internal/session/keepgoing"
)

type keepGoingOn struct{}

func (keepGoingOn) Get() session.ApprovalSettings {
	s := session.DefaultApprovalSettings()
	s.KeepGoing.On = true
	return s
}

type silentQuestions struct{}

func (silentQuestions) Lookup(string) (session.DaemonQuestion, session.DaemonSession, bool) {
	return session.DaemonQuestion{}, session.DaemonSession{}, false
}

func (silentQuestions) AnswerSystem(context.Context, string, session.QuestionAnswer) (session.DaemonAnswerResult, error) {
	return session.DaemonAnswerResult{}, nil
}

func (silentQuestions) Touch(string) {}

// keepGoingRig has the session s1 at a usage limit and the session s2 done. A plan waits for the question q1 of s1.
func keepGoingRig(t *testing.T) (*approve.Switches, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	clock := func() time.Time { return t0 }
	book := session.NewBook("mbp", "", nil, clock)
	limited, done := session.PhaseLimited, session.PhaseDone
	resets := t0.Add(time.Hour)
	book.Apply(session.Patch{ID: "s1", Source: session.FromHook, At: t0, State: &limited,
		Limit: &session.SessionLimit{Provider: "zai-coding-plan", ResetsAt: &resets}})
	book.Apply(session.Patch{ID: "s2", Source: session.FromHook, At: t0, State: &done})
	sw := approve.NewSwitches(filepath.Join(t.TempDir(), "switches.json"))
	driver := keepgoing.NewDriver(keepGoingOn{}, silentQuestions{}, book, nil, sw, clock)
	driver.Opened(session.DaemonSession{ID: "s1"}, session.DaemonQuestion{ID: "q1", Session: "s1", Via: session.ViaTurn, Answerable: true,
		AskedAt: t0, Items: []session.DaemonQuestionItem{{ID: session.ItemReply, Text: "Shall I go on?"}}})
	mux := http.NewServeMux()
	for _, r := range server.KeepGoingRoutes(driver, keepgoing.NewResumer(keepGoingOn{}, book, sw, nil, clock)) {
		if r.Access != server.Member {
			t.Fatalf("%s is not a Member route", r.Pattern)
		}
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	return sw, func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
}

func TestHoldRoute(t *testing.T) {
	_, do := keepGoingRig(t)
	w := do(http.MethodPost, "/v1/questions/q1/hold", "")
	var p session.KeepGoingPlan
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil || p.State != session.KeepGoingHeld {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPost, "/v1/questions/q9/hold", ""); w.Code != http.StatusNotFound {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestKeepGoingRoute(t *testing.T) {
	sw, do := keepGoingRig(t)
	w := do(http.MethodPut, "/v1/sessions/s1/keep-going", `{"on":false}`)
	var a session.SessionAuto
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &a) != nil || a.KeepGoing || !sw.Off("s1") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = do(http.MethodPut, "/v1/sessions/s1/keep-going", `{"on":true}`)
	if w.Code != http.StatusOK || sw.Off("s1") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPut, "/v1/sessions/none/keep-going", `{"on":true}`); w.Code != http.StatusNotFound {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPut, "/v1/sessions/s1/keep-going", `{"on":`); w.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestResumeRoute(t *testing.T) {
	_, do := keepGoingRig(t)
	post := func(id, body string) *httptest.ResponseRecorder {
		return do(http.MethodPost, "/v1/sessions/"+id+"/resume", body)
	}
	at := t0.Add(30 * time.Minute)
	far := t0.Add(8 * 24 * time.Hour).Format(time.RFC3339)
	for _, c := range []struct {
		id, body string
		code     int
		resumeAt time.Time
	}{
		{"s1", `{}`, http.StatusOK, t0},
		{"s1", ``, http.StatusOK, t0},
		{"s1", `{"at":"` + at.Format(time.RFC3339) + `"}`, http.StatusOK, at},
		{"s1", `{"at":"` + far + `"}`, http.StatusBadRequest, time.Time{}},
		{"s1", `{"at":`, http.StatusBadRequest, time.Time{}},
		{"s2", `{}`, http.StatusConflict, time.Time{}},
		{"none", `{}`, http.StatusNotFound, time.Time{}},
	} {
		w := post(c.id, c.body)
		if w.Code != c.code {
			t.Fatalf("%s %s: %d %s", c.id, c.body, w.Code, w.Body)
		}
		if c.code != http.StatusOK {
			continue
		}
		var s session.DaemonSession
		if json.Unmarshal(w.Body.Bytes(), &s) != nil || s.Limit == nil || s.Limit.Resume != session.LimitPlanned ||
			s.Limit.ResumeAt == nil || !s.Limit.ResumeAt.Equal(c.resumeAt) {
			t.Fatalf("%s %s: %s", c.id, c.body, w.Body)
		}
	}
}
