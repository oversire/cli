package testmap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

type selfHome struct{}

func (selfHome) MirrorHome() (string, string, bool) { return "", "", true }
func (selfHome) Info() (string, string)             { return "g1", "mbp" }
func (selfHome) Self() wire.GroupMember             { return wire.GroupMember{Machine: "mbp"} }

type fakeEvents struct {
	mu   sync.Mutex
	rows []wire.EventDraft
}

func (e *fakeEvents) AddFor(_ context.Context, _ wire.DaemonSession, d wire.EventDraft) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rows = append(e.rows, d)
}

type noCheckouts struct{}

func (noCheckouts) Find(context.Context, string) (string, bool) { return "", false }

type routesRig struct {
	book   *Book
	events *fakeEvents
	frames int // the changes that the routes told
	mux    *http.ServeMux
}

func newRoutesRig(t *testing.T) *routesRig {
	r := &routesRig{book: openBook(t), events: &fakeEvents{}}
	rt := NewRoutes(r.book, nil, noCheckouts{}, execGit{}, webserver.NewForward(selfHome{}, nil), r.events,
		func() { r.frames++ }, selfHome{}.Self, func() time.Time { return t0 })
	r.mux = http.NewServeMux()
	for _, route := range rt.Routes() {
		h := route.Handle
		r.mux.HandleFunc(route.Pattern, func(w http.ResponseWriter, req *http.Request) {
			h(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
		})
	}
	return r
}

func (r *routesRig) call(t *testing.T, method, target string, body any, out any) int {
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
	r := newRoutesRig(t)
	var m wire.TestMap
	if code := r.call(t, "PUT", "/v1/test-maps?repo=o/m", wire.TestMapPut{Base: 0, State: wire.TestMapActive, Suites: goSuite(), Project: "OVERSIRE"}, &m); code != 200 || m.Revision != 1 {
		t.Fatalf("%d %+v", code, m)
	}
	if len(r.events.rows) != 1 || r.frames != 1 {
		t.Fatalf("rows %+v frames %d", r.events.rows, r.frames)
	}
	row := r.events.rows[0]
	if row.ID != "testmap:o/m:1" || row.Kind != wire.KindVerifyMapChanged || row.ActorType != wire.ActorHuman || row.Via != "verify" ||
		row.Project != "OVERSIRE" || !strings.HasSuffix(row.Summary, "(rev 1)") {
		t.Fatalf("row %+v", row)
	}
	var page wire.TestMapsPage
	if code := r.call(t, "GET", "/v1/test-maps?repo=o/m", nil, &page); code != 200 || len(page.Maps) != 1 {
		t.Fatalf("%d %+v", code, page)
	}
	var h wire.TestMapHistory
	if code := r.call(t, "GET", "/v1/test-maps/history?repo=o/m", nil, &h); code != 200 || len(h.Revisions) != 1 || h.Revisions[0].Via != "app@mbp" {
		t.Fatalf("%d %+v", code, h)
	}
}

func TestRoutesStale409(t *testing.T) {
	r := newRoutesRig(t)
	r.call(t, "PUT", "/v1/test-maps?repo=o/m", wire.TestMapPut{State: wire.TestMapActive, Suites: goSuite()}, nil)
	if code := r.call(t, "PUT", "/v1/test-maps?repo=o/m", wire.TestMapPut{Base: 0, State: wire.TestMapOff, Suites: goSuite()}, nil); code != http.StatusConflict {
		t.Fatalf("stale put %d", code)
	}
	if code := r.call(t, "POST", "/v1/test-maps/decide?repo=o/m", wire.TestMapDecide{Base: 1, Approve: true}, nil); code != http.StatusConflict {
		t.Fatalf("no proposal %d", code)
	}
	if code := r.call(t, "PUT", "/v1/test-maps?repo=bad", wire.TestMapPut{}, nil); code != http.StatusBadRequest {
		t.Fatalf("bad repo %d", code)
	}
}

func TestRoutesGraphEvent(t *testing.T) {
	r := newRoutesRig(t)
	r.call(t, "PUT", "/v1/test-maps?repo=o/m", wire.TestMapPut{State: wire.TestMapActive, Suites: goSuite()}, nil)
	g := wire.TestGraph{Suite: "go:.", Kind: wire.TestMapGo, BuiltAt: t0, Units: []wire.TestGraphUnit{{Name: "a"}}}
	if code := r.call(t, "PUT", "/v1/test-maps/graph?repo=o/m", g, nil); code != http.StatusNoContent {
		t.Fatalf("graph %d", code)
	}
	if len(r.events.rows) != 2 {
		t.Fatalf("rows %+v", r.events.rows)
	}
	row := r.events.rows[1]
	if row.ActorType != wire.ActorSystem || !strings.HasPrefix(row.ID, "testmap:o/m:refreshed:") || strings.Contains(row.Summary, "(rev") {
		t.Fatalf("row %+v", row)
	}
	// The same graph again is no change and gives no row.
	r.call(t, "PUT", "/v1/test-maps/graph?repo=o/m", g, nil)
	if len(r.events.rows) != 2 {
		t.Fatalf("rows %d", len(r.events.rows))
	}
}

func TestRoutesSettings(t *testing.T) {
	r := newRoutesRig(t)
	var s wire.VerifyRepoSettings
	if code := r.call(t, "GET", "/v1/verify/settings?repo=o/m", nil, &s); code != 200 || s.PushCheck != wire.PushCheckWarn {
		t.Fatalf("%d %+v", code, s)
	}
	s.PushCheck = wire.PushCheckBlock
	if code := r.call(t, "PUT", "/v1/verify/settings?repo=o/m&project=OVERSIRE", s, &s); code != 200 || s.PushCheck != wire.PushCheckBlock {
		t.Fatalf("%d %+v", code, s)
	}
	if len(r.events.rows) != 1 || r.events.rows[0].Kind != "project.settings_changed" {
		t.Fatalf("rows %+v", r.events.rows)
	}
}

func TestRoutesRefreshNoCheckout(t *testing.T) {
	r := newRoutesRig(t)
	for _, target := range []string{"/v1/test-maps/refresh?repo=o/m", "/v1/test-maps/outline?repo=o/m"} {
		method := "POST"
		if strings.Contains(target, "outline") {
			method = "GET"
		}
		if code := r.call(t, method, target, nil, nil); code != http.StatusNotFound {
			t.Fatalf("%s %d", target, code)
		}
	}
	if code := r.call(t, "POST", "/v1/test-maps/explain", wire.TestMapExplain{Dir: "/x", Argv: []string{"go", "test"}}, nil); code != http.StatusNotImplemented {
		t.Fatalf("explain %d", code)
	}
}

func TestPutRepoSettingsBadJobs(t *testing.T) {
	r := newRoutesRig(t)
	many := make([]wire.VerifyJobCover, 51)
	for i := range many {
		many[i] = wire.VerifyJobCover{Job: "j", Commands: []string{"go test ./..."}}
	}
	for name, jobs := range map[string][]wire.VerifyJobCover{
		"no name":       {{Commands: []string{"go test ./..."}}},
		"empty command": {{Job: "test", Commands: []string{" "}}},
		"star alone":    {{Job: "*"}},
		"51 jobs":       many,
	} {
		s := wire.VerifyRepoSettings{Repo: "o/m", PushCheck: wire.PushCheckWarn, Jobs: jobs}
		if code := r.call(t, "PUT", "/v1/verify/settings?repo=o/m", s, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	// The app writes a workflow with no command.
	s := wire.VerifyRepoSettings{Repo: "o/m", PushCheck: wire.PushCheckWarn, Jobs: []wire.VerifyJobCover{{Workflow: "CI", Job: "*", Commands: []string{}}}}
	if code := r.call(t, "PUT", "/v1/verify/settings?repo=o/m", s, nil); code != http.StatusOK {
		t.Fatalf("workflow %d", code)
	}
}

func TestPutRepoSettingsBadPins(t *testing.T) {
	r := newRoutesRig(t)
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
		s := wire.VerifyRepoSettings{Repo: "o/m", PushCheck: wire.PushCheckWarn, Pins: pins}
		if code := r.call(t, "PUT", "/v1/verify/settings?repo=o/m", s, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
}

func TestRoutesSettingsPinsEvent(t *testing.T) {
	for field, s := range map[string]wire.VerifyRepoSettings{
		"verify.pins": {Pins: []string{"node@22.19.0", "golangci-lint@2.14.0"}},
		"verify.os":   {OS: []string{"mac", "linux"}},
	} {
		t.Run(field, func(t *testing.T) {
			r := newRoutesRig(t)
			s.Repo, s.PushCheck = "o/m", wire.PushCheckWarn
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
