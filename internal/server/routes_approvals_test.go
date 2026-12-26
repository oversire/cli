package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/approve"
	"github.com/oversire/cli/internal/settings"
)

type activityRows struct {
	rows        []event.Record
	kinds       []string
	since, till time.Time
}

func (f *activityRows) Between(_ context.Context, kinds []string, since, until time.Time, _ int) ([]event.Record, error) {
	f.kinds, f.since, f.till = kinds, since, until
	return f.rows, nil
}

type approvalEvents struct{ got []event.Draft }

func (f *approvalEvents) AddSession(_ context.Context, _ string, d event.Draft) {
	f.got = append(f.got, d)
}

type approvalRig struct {
	st     *approve.Store
	rows   *activityRows
	events *approvalEvents
	mux    *http.ServeMux
}

func approvalStore(t *testing.T) *approve.Store {
	t.Helper()
	return approve.NewStore(filepath.Join(t.TempDir(), "approvals.json"), func() time.Time { return t0 })
}

// approvalDesk makes a desk of the machine mini.
func approvalDesk(st *approve.Store, rows approve.ActivityRows, events approve.EventAdder) *approve.Desk {
	return approve.NewDesk(st, rows, events, func() string { return "mini" }, func() time.Time { return t0 })
}

func newApprovalRig(t *testing.T) *approvalRig {
	t.Helper()
	g := &approvalRig{st: approvalStore(t), rows: &activityRows{}, events: &approvalEvents{}, mux: http.NewServeMux()}
	routes := server.ApprovalRoutes(approvalDesk(g.st, g.rows, g.events), nil, func() string { return "mini" }, func() time.Time { return t0 })
	for _, r := range routes {
		if r.Access != server.Member {
			t.Fatalf("%s is not a Member route", r.Pattern)
		}
		g.mux.HandleFunc(r.Pattern, r.Handle)
	}
	return g
}

func (g *approvalRig) do(method, path string, body any) *httptest.ResponseRecorder {
	var rd bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&rd).Encode(body) // a test body always encodes
	}
	req := httptest.NewRequest(method, path, &rd)
	req = req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true}))
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)
	return w
}

func TestSettingsRoundTrip(t *testing.T) {
	g := newApprovalRig(t)
	w := g.do("GET", "/v1/approvals/settings", nil)
	var s session.ApprovalSettings
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &s) != nil || !reflect.DeepEqual(s, session.DefaultApprovalSettings()) {
		t.Fatalf("get %d %s", w.Code, w.Body)
	}
	s.AutoApprove = true
	w = g.do("PUT", "/v1/approvals/settings?by=cli", s)
	var out session.ApprovalSettings
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || out.Revision != 1 || !out.AutoApprove || out.UpdatedBy != "cli@mini" {
		t.Fatalf("put %d %s", w.Code, w.Body)
	}
	w = g.do("GET", "/v1/approvals/settings", nil)
	var again session.ApprovalSettings
	if err := json.Unmarshal(w.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, out) {
		t.Fatalf("get after put %+v, want %+v", again, out)
	}
}

func TestPutRefusesUnknownFieldAndBadValue(t *testing.T) {
	g := newApprovalRig(t)
	w := g.do("PUT", "/v1/approvals/settings", map[string]any{"revision": 0, "extra": 1})
	if w.Code != 400 {
		t.Fatalf("unknown field: %d %s", w.Code, w.Body)
	}
	s := session.DefaultApprovalSettings()
	s.KeepGoing.Limit = 2
	w = g.do("PUT", "/v1/approvals/settings", s)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "limit") {
		t.Fatalf("bad value: %d %s", w.Code, w.Body)
	}
}

func TestPutStaleIs409WithCurrent(t *testing.T) {
	g := newApprovalRig(t)
	s := g.st.Get()
	if w := g.do("PUT", "/v1/approvals/settings", s); w.Code != 200 {
		t.Fatalf("first put %d", w.Code)
	}
	w := g.do("PUT", "/v1/approvals/settings", s)
	var body struct {
		Error   string
		Current session.ApprovalSettings
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 409 || body.Error == "" || body.Current.Revision != 1 {
		t.Fatalf("stale %d %s", w.Code, w.Body)
	}
}

func TestPutWritesSettingsChanged(t *testing.T) {
	g := newApprovalRig(t)
	s := g.st.Get()
	s.KeepGoing.On = true
	g.do("PUT", "/v1/approvals/settings", s)
	if len(g.events.got) != 1 {
		t.Fatalf("rows %d", len(g.events.got))
	}
	d := g.events.got[0]
	var p struct {
		Section string
		Keys    []string
		From    string
	}
	if err := json.Unmarshal(d.Payload, &p); err != nil {
		t.Fatal(err)
	}
	if d.Kind != settings.KindSettingsChanged || d.ActorType != event.ActorHuman || p.Section != "approvals" || !reflect.DeepEqual(p.Keys, []string{"keepGoing"}) || p.From != "mini" {
		t.Fatalf("row %+v payload %+v", d, p)
	}
	// A PUT with no change writes no row.
	g.do("PUT", "/v1/approvals/settings", g.st.Get())
	if len(g.events.got) != 1 {
		t.Fatalf("rows %d after a no-op", len(g.events.got))
	}
}

func approvalRow(seq int64, kind, rule string) event.Record {
	p, _ := json.Marshal(map[string]string{"rule": rule})
	return event.Record{Seq: seq, EventDraft: event.Draft{ID: kind + rule, At: t0.Add(time.Duration(seq) * time.Minute), Kind: kind, Payload: p}}
}

func TestActivityCountsAndOrder(t *testing.T) {
	g := newApprovalRig(t)
	g.rows.rows = []event.Record{
		approvalRow(1, session.KindApprovalAllowed, "worktreeBash"),
		approvalRow(2, session.KindApprovalAllowed, "worktreeBash"),
		approvalRow(3, session.KindApprovalAllowed, "testsBuilds"),
		approvalRow(4, session.KindApprovalHeld, "allBash"),
		approvalRow(5, session.KindKeepGoingAnswered, ""),
		approvalRow(6, session.KindKeepGoingSkipped, ""),
	}
	since := t0.Add(-time.Hour)
	w := g.do("GET", "/v1/approvals/activity?since="+since.Format(time.RFC3339)+"&limit=3", nil)
	var a session.ApprovalActivity
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &a) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	want := map[session.ApprovalRule]int{session.RuleWorktreeBash: 2, session.RuleTestsBuilds: 1, session.RuleWorktreeEdits: 0, session.RuleAllBash: 0}
	if !reflect.DeepEqual(a.Counts, want) || a.Answered != 1 || !a.Since.Equal(since) {
		t.Fatalf("activity %+v", a)
	}
	if len(a.Recent) != 3 || a.Recent[0].Seq != 6 || a.Recent[1].Seq != 5 || a.Recent[2].Seq != 4 {
		t.Fatalf("recent %+v", a.Recent)
	}
	if len(g.rows.kinds) != 4 || !g.rows.since.Equal(since) {
		t.Fatalf("query kinds %v since %v", g.rows.kinds, g.rows.since)
	}
	if w := g.do("GET", "/v1/approvals/activity?limit=0", nil); w.Code != 400 {
		t.Fatalf("limit 0: %d", w.Code)
	}
}

func TestActivityLimitCapsAtFifty(t *testing.T) {
	g := newApprovalRig(t)
	for i := int64(1); i <= 70; i++ {
		g.rows.rows = append(g.rows.rows, approvalRow(i, session.KindApprovalHeld, ""))
	}
	a, err := approvalDesk(g.st, g.rows, nil).Activity(context.Background(), t0, 500)
	if err != nil || len(a.Recent) != 50 || a.Recent[0].Seq != 70 {
		t.Fatalf("recent %d, %v", len(a.Recent), err)
	}
	empty := newApprovalRig(t)
	if a, _ := approve.NewDesk(empty.st, nil, nil, nil, nil).Activity(context.Background(), t0, 5); a.Recent == nil || a.Counts == nil {
		t.Fatal("recent and counts must not be nil")
	}
}
