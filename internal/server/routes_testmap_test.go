package server_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/testmap"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

var mapsAt = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

func openMaps(t *testing.T) *testmap.Book {
	t.Helper()
	b, err := testmap.Open(filepath.Join(t.TempDir(), "testmaps.db"), func() time.Time { return mapsAt })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func goSuites() []checks.TestMapSuite {
	return []checks.TestMapSuite{{ID: "go:.", Kind: checks.TestMapGo, Root: ".", Rules: testmap.DefaultRules()}}
}

type mapsHome struct{}

func (mapsHome) MirrorHome() (string, string, bool) { return "", "", true }
func (mapsHome) Info() (string, string)             { return "g1", "mbp" }
func (mapsHome) Self() fleet.GroupMember            { return fleet.GroupMember{Machine: "mbp"} }

type mapRows struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (e *mapRows) AddFor(_ context.Context, _ session.DaemonSession, d event.Draft) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rows = append(e.rows, d)
}

type noCheckouts struct{}

func (noCheckouts) Find(context.Context, string) (string, bool) { return "", false }

type mapRig struct {
	book   *testmap.Book
	events *mapRows
	frames int // the changes that the routes told
	mux    *http.ServeMux
}

func newMapRig(t *testing.T) *mapRig {
	r := &mapRig{book: openMaps(t), events: &mapRows{}}
	rt := server.NewTestMapRoutes(r.book, nil, noCheckouts{}, listedGit{}, server.NewForward(mapsHome{}, nil), r.events,
		func() { r.frames++ }, mapsHome{}.Self, func() time.Time { return mapsAt })
	r.mux = http.NewServeMux()
	for _, route := range rt.Routes() {
		h := route.Handle
		r.mux.HandleFunc(route.Pattern, func(w http.ResponseWriter, req *http.Request) {
			h(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
		})
	}
	return r
}

func (r *mapRig) call(t *testing.T, method, target string, body any, out any) int {
	t.Helper()
	var rd *bytes.Reader
	data, _ := json.Marshal(body)
	rd = bytes.NewReader(data)
	req := httptest.NewRequest(method, target, rd)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.mux.ServeHTTP(w, req)
	if out != nil && w.Code < 300 {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	return w.Code
}

func TestRoutesPutEvent(t *testing.T) {
	r := newMapRig(t)
	var m checks.TestMap
	if code := r.call(t, "PUT", "/v1/test-maps?repo=o/m", checks.TestMapPut{Base: 0, State: checks.TestMapActive, Suites: goSuites(), Project: "OVERSIRE"}, &m); code != 200 || m.Revision != 1 {
		t.Fatalf("%d %+v", code, m)
	}
	if len(r.events.rows) != 1 || r.frames != 1 {
		t.Fatalf("rows %+v frames %d", r.events.rows, r.frames)
	}
	row := r.events.rows[0]
	if row.ID != "testmap:o/m:1" || row.Kind != checks.KindVerifyMapChanged || row.ActorType != event.ActorHuman || row.Via != "verify" ||
		row.Project != "OVERSIRE" || !strings.HasSuffix(row.Summary, "(rev 1)") {
		t.Fatalf("row %+v", row)
	}
	var page checks.TestMapsPage
	if code := r.call(t, "GET", "/v1/test-maps?repo=o/m", nil, &page); code != 200 || len(page.Maps) != 1 {
		t.Fatalf("%d %+v", code, page)
	}
	var h checks.TestMapHistory
	if code := r.call(t, "GET", "/v1/test-maps/history?repo=o/m", nil, &h); code != 200 || len(h.Revisions) != 1 || h.Revisions[0].Via != "app@mbp" {
		t.Fatalf("%d %+v", code, h)
	}
}

func TestRoutesStale409(t *testing.T) {
	r := newMapRig(t)
	r.call(t, "PUT", "/v1/test-maps?repo=o/m", checks.TestMapPut{State: checks.TestMapActive, Suites: goSuites()}, nil)
	if code := r.call(t, "PUT", "/v1/test-maps?repo=o/m", checks.TestMapPut{Base: 0, State: checks.TestMapOff, Suites: goSuites()}, nil); code != http.StatusConflict {
		t.Fatalf("stale put %d", code)
	}
	if code := r.call(t, "POST", "/v1/test-maps/decide?repo=o/m", checks.TestMapDecide{Base: 1, Approve: true}, nil); code != http.StatusConflict {
		t.Fatalf("no proposal %d", code)
	}
	if code := r.call(t, "PUT", "/v1/test-maps?repo=bad", checks.TestMapPut{}, nil); code != http.StatusBadRequest {
		t.Fatalf("bad repo %d", code)
	}
}

func TestRoutesGraphEvent(t *testing.T) {
	r := newMapRig(t)
	r.call(t, "PUT", "/v1/test-maps?repo=o/m", checks.TestMapPut{State: checks.TestMapActive, Suites: goSuites()}, nil)
	g := checks.TestGraph{Suite: "go:.", Kind: checks.TestMapGo, BuiltAt: mapsAt, Units: []checks.TestGraphUnit{{Name: "a"}}}
	if code := r.call(t, "PUT", "/v1/test-maps/graph?repo=o/m", g, nil); code != http.StatusNoContent {
		t.Fatalf("graph %d", code)
	}
	if len(r.events.rows) != 2 {
		t.Fatalf("rows %+v", r.events.rows)
	}
	row := r.events.rows[1]
	if row.ActorType != event.ActorSystem || !strings.HasPrefix(row.ID, "testmap:o/m:refreshed:") || strings.Contains(row.Summary, "(rev") {
		t.Fatalf("row %+v", row)
	}
	// The same graph again is no change and gives no row.
	r.call(t, "PUT", "/v1/test-maps/graph?repo=o/m", g, nil)
	if len(r.events.rows) != 2 {
		t.Fatalf("rows %d", len(r.events.rows))
	}
}

func TestRoutesSettings(t *testing.T) {
	r := newMapRig(t)
	var s checks.VerifyRepoSettings
	if code := r.call(t, "GET", "/v1/verify/settings?repo=o/m", nil, &s); code != 200 || s.PushCheck != checks.PushCheckWarn {
		t.Fatalf("%d %+v", code, s)
	}
	s.PushCheck = checks.PushCheckBlock
	if code := r.call(t, "PUT", "/v1/verify/settings?repo=o/m&project=OVERSIRE", s, &s); code != 200 || s.PushCheck != checks.PushCheckBlock {
		t.Fatalf("%d %+v", code, s)
	}
	if len(r.events.rows) != 1 || r.events.rows[0].Kind != "project.settings_changed" {
		t.Fatalf("rows %+v", r.events.rows)
	}
}

func TestRoutesRefreshNoCheckout(t *testing.T) {
	r := newMapRig(t)
	for _, target := range []string{"/v1/test-maps/refresh?repo=o/m", "/v1/test-maps/outline?repo=o/m"} {
		method := "POST"
		if strings.Contains(target, "outline") {
			method = "GET"
		}
		if code := r.call(t, method, target, nil, nil); code != http.StatusNotFound {
			t.Fatalf("%s %d", target, code)
		}
	}
	if code := r.call(t, "POST", "/v1/test-maps/explain", checks.TestMapExplain{Dir: "/x", Argv: []string{"go", "test"}}, nil); code != http.StatusNotImplemented {
		t.Fatalf("explain %d", code)
	}
}

func TestPutRepoSettingsBadJobs(t *testing.T) {
	r := newMapRig(t)
	many := make([]checks.VerifyJobCover, 51)
	for i := range many {
		many[i] = checks.VerifyJobCover{Job: "j", Commands: []string{"go test ./..."}}
	}
	for name, jobs := range map[string][]checks.VerifyJobCover{
		"no name":       {{Commands: []string{"go test ./..."}}},
		"empty command": {{Job: "test", Commands: []string{" "}}},
		"star alone":    {{Job: "*"}},
		"51 jobs":       many,
	} {
		s := checks.VerifyRepoSettings{Repo: "o/m", PushCheck: checks.PushCheckWarn, Jobs: jobs}
		if code := r.call(t, "PUT", "/v1/verify/settings?repo=o/m", s, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	// The app writes a workflow with no command.
	s := checks.VerifyRepoSettings{Repo: "o/m", PushCheck: checks.PushCheckWarn, Jobs: []checks.VerifyJobCover{{Workflow: "CI", Job: "*", Commands: []string{}}}}
	if code := r.call(t, "PUT", "/v1/verify/settings?repo=o/m", s, nil); code != http.StatusOK {
		t.Fatalf("workflow %d", code)
	}
}

func TestPutRepoSettingsBadPins(t *testing.T) {
	r := newMapRig(t)
	many := make([]string, 33)
	for i := range many {
		many[i] = fmt.Sprintf("tool%d@1.0.0", i)
	}
	for name, pins := range map[string][]string{
		"range":      {"node@22"},
		"no version": {"node"},
		"daemon":     {"daemon@1.0.0"},
		"two pins":   {"node@22.19.0", "node@20.1.0"},
		"33 pins":    many,
	} {
		s := checks.VerifyRepoSettings{Repo: "o/m", PushCheck: checks.PushCheckWarn, Pins: pins}
		if code := r.call(t, "PUT", "/v1/verify/settings?repo=o/m", s, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
}

func TestRoutesSettingsPinsEvent(t *testing.T) {
	for field, s := range map[string]checks.VerifyRepoSettings{
		"verify.pins": {Pins: []string{"node@22.19.0", "golangci-lint@2.14.0"}},
		"verify.os":   {OS: []string{"mac", "linux"}},
	} {
		t.Run(field, func(t *testing.T) {
			r := newMapRig(t)
			s.Repo, s.PushCheck = "o/m", checks.PushCheckWarn
			for range 2 {
				if code := r.call(t, "PUT", "/v1/verify/settings?repo=o/m&project=OVERSIRE", s, nil); code != http.StatusOK {
					t.Fatalf("%d", code)
				}
			}
			if len(r.events.rows) != 1 || !strings.Contains(r.events.rows[0].Summary, field) {
				t.Fatalf("rows %+v", r.events.rows)
			}
		})
	}
}

type oneCheckout struct{}

func (oneCheckout) Find(context.Context, string) (string, bool) { return "/co", true }

type listedGit struct{}

func (listedGit) Run(_ context.Context, _ string, args ...string) (string, error) {
	if args[0] == "ls-files" {
		return "go.mod\x00pkg/a.go\x00", nil
	}
	return "", errors.New("no " + args[0])
}

func TestTestMapAsk(t *testing.T) {
	const good = "Here is the map.\n```json\n" + `{"suites":[{"kind":"go","root":".","rules":[{"glob":"docs/**","target":"none"}]}],"notes":["One Go module.",""]}` + "\n```"
	for _, tc := range []struct {
		name, mode, reply string
		fail              error
		code              int
		want              string
	}{
		{name: "a draft", reply: good, code: http.StatusOK},
		{name: "a check", mode: "check", reply: good, code: http.StatusOK},
		{name: "bad mode", mode: "guess", code: http.StatusBadRequest, want: "draft"},
		{name: "no engine", fail: errors.New("Set an AI engine."), code: http.StatusConflict, want: "Set an AI engine."},
		{name: "no JSON", reply: "no", code: http.StatusBadGateway, want: "The reply is not a JSON object."},
		{name: "no suites", reply: `{"suites":[]}`, code: http.StatusBadGateway, want: "The reply has no suites."},
		{name: "unknown kind", reply: `{"suites":[{"kind":"ruby"}]}`, code: http.StatusBadGateway, want: "Unknown suite kind ruby."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			book, events := openMaps(t), &mapRows{}
			rt := server.NewTestMapRoutes(book, nil, oneCheckout{}, listedGit{}, server.NewForward(mapsHome{}, nil), events, func() {}, mapsHome{}.Self, func() time.Time { return mapsAt })
			var task ai.AITask
			rt.AI = func(_ context.Context, in ai.AITask) (ai.AIResult, error) {
				task = in
				return ai.AIResult{Text: tc.reply, Engine: "key"}, tc.fail
			}
			mux := http.NewServeMux()
			for _, route := range rt.Routes() {
				mux.HandleFunc(route.Pattern, route.Handle)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/test-maps/ask?repo=o/m&mode="+tc.mode, nil)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatal(w.Code, w.Body)
			}
			m, _, err := book.Map("o/m")
			if err != nil {
				t.Fatal(err)
			}
			if tc.code != http.StatusOK {
				if m.Pending != nil || len(events.rows) != 0 {
					t.Fatalf("%+v %+v", m.Pending, events.rows)
				}
				return
			}
			p := m.Pending
			if p == nil || p.Mode != cmp.Or(tc.mode, "draft") || p.Engine != "key" || len(p.Suites) != 1 || p.Suites[0].ID != "go:." ||
				p.Suites[0].Rules[0].Source != checks.SourceAI || len(p.Notes) != 1 {
				t.Fatalf("%+v", p)
			}
			if task.Kind != "testMap" || !strings.Contains(task.Input.Text, "pkg/a.go") || len(events.rows) != 1 || events.rows[0].Kind != checks.KindVerifyMapChanged {
				t.Fatalf("%+v %+v", task, events.rows)
			}
		})
	}
}
