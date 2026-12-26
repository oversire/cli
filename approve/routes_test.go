package approve

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

type fakeRows struct {
	rows        []wire.Event
	kinds       []string
	since, till time.Time
}

func (f *fakeRows) Between(_ context.Context, kinds []string, since, until time.Time, _ int) ([]wire.Event, error) {
	f.kinds, f.since, f.till = kinds, since, until
	return f.rows, nil
}

type fakeEvents struct{ got []wire.EventDraft }

func (f *fakeEvents) AddSession(_ context.Context, _ string, d wire.EventDraft) {
	f.got = append(f.got, d)
}

type passWrap struct{}

func (passWrap) Wrap(h http.HandlerFunc) http.HandlerFunc { return h }

type rig struct {
	st     *Store
	rows   *fakeRows
	events *fakeEvents
	mux    *http.ServeMux
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, _ := newStore(t)
	g := &rig{st: st, rows: &fakeRows{}, events: &fakeEvents{}, mux: http.NewServeMux()}
	rt := NewRoutes(st, g.rows, g.events, passWrap{}, func() string { return "mini" }, func() time.Time { return t0 })
	for _, r := range rt.Routes() {
		if r.Access != server.Member {
			t.Fatalf("%s is not a Member route", r.Pattern)
		}
		g.mux.HandleFunc(r.Pattern, r.Handle)
	}
	return g
}

func (g *rig) do(method, path string, body any) *httptest.ResponseRecorder {
	var rd bytes.Buffer
	if body != nil {
		json.NewEncoder(&rd).Encode(body)
	}
	req := httptest.NewRequest(method, path, &rd)
	req = req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true}))
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)
	return w
}

func TestSettingsRoundTrip(t *testing.T) {
	g := newRig(t)
	w := g.do("GET", "/v1/approvals/settings", nil)
	var s wire.ApprovalSettings
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &s) != nil || !reflect.DeepEqual(s, wire.DefaultApprovalSettings()) {
		t.Fatalf("get %d %s", w.Code, w.Body)
	}
	s.AutoApprove = true
	w = g.do("PUT", "/v1/approvals/settings?by=cli", s)
	var out wire.ApprovalSettings
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out.Revision != 1 || !out.AutoApprove || out.UpdatedBy != "cli@mini" {
		t.Fatalf("put %d %s", w.Code, w.Body)
	}
	w = g.do("GET", "/v1/approvals/settings", nil)
	var again wire.ApprovalSettings
	json.Unmarshal(w.Body.Bytes(), &again)
	if !reflect.DeepEqual(again, out) {
		t.Fatalf("get after put %+v, want %+v", again, out)
	}
}

func TestPutRefusesUnknownFieldAndBadValue(t *testing.T) {
	g := newRig(t)
	w := g.do("PUT", "/v1/approvals/settings", map[string]any{"revision": 0, "extra": 1})
	if w.Code != 400 {
		t.Fatalf("unknown field: %d %s", w.Code, w.Body)
	}
	s := wire.DefaultApprovalSettings()
	s.KeepGoing.Limit = 2
	w = g.do("PUT", "/v1/approvals/settings", s)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "limit") {
		t.Fatalf("bad value: %d %s", w.Code, w.Body)
	}
}

func TestPutStaleIs409WithCurrent(t *testing.T) {
	g := newRig(t)
	s := g.st.Get()
	if w := g.do("PUT", "/v1/approvals/settings", s); w.Code != 200 {
		t.Fatalf("first put %d", w.Code)
	}
	w := g.do("PUT", "/v1/approvals/settings", s)
	var body struct {
		Error   string
		Current wire.ApprovalSettings
	}
	json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != 409 || body.Error == "" || body.Current.Revision != 1 {
		t.Fatalf("stale %d %s", w.Code, w.Body)
	}
}

func TestPutWritesSettingsChanged(t *testing.T) {
	g := newRig(t)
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
	json.Unmarshal(d.Payload, &p)
	if d.Kind != wire.KindSettingsChanged || d.ActorType != wire.ActorHuman || p.Section != "approvals" || !reflect.DeepEqual(p.Keys, []string{"keepGoing"}) || p.From != "mini" {
		t.Fatalf("row %+v payload %+v", d, p)
	}
	// A PUT with no change writes no row.
	g.do("PUT", "/v1/approvals/settings", g.st.Get())
	if len(g.events.got) != 1 {
		t.Fatalf("rows %d after a no-op", len(g.events.got))
	}
}

func row(seq int64, kind, rule string) wire.Event {
	p, _ := json.Marshal(map[string]string{"rule": rule})
	return wire.Event{Seq: seq, EventDraft: wire.EventDraft{ID: kind + rule, At: t0.Add(time.Duration(seq) * time.Minute), Kind: kind, Payload: p}}
}

func TestActivityCountsAndOrder(t *testing.T) {
	g := newRig(t)
	g.rows.rows = []wire.Event{
		row(1, wire.KindApprovalAllowed, "worktreeBash"),
		row(2, wire.KindApprovalAllowed, "worktreeBash"),
		row(3, wire.KindApprovalAllowed, "testsBuilds"),
		row(4, wire.KindApprovalHeld, "allBash"),
		row(5, wire.KindKeepGoingAnswered, ""),
		row(6, wire.KindKeepGoingSkipped, ""),
	}
	since := t0.Add(-time.Hour)
	w := g.do("GET", "/v1/approvals/activity?since="+since.Format(time.RFC3339)+"&limit=3", nil)
	var a wire.ApprovalActivity
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &a) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	want := map[wire.ApprovalRule]int{wire.RuleWorktreeBash: 2, wire.RuleTestsBuilds: 1, wire.RuleWorktreeEdits: 0, wire.RuleAllBash: 0}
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
	g := newRig(t)
	for i := int64(1); i <= 70; i++ {
		g.rows.rows = append(g.rows.rows, row(i, wire.KindApprovalHeld, ""))
	}
	a, err := NewRoutes(g.st, g.rows, nil, nil, func() string { return "mini" }, func() time.Time { return t0 }).Activity(context.Background(), t0, 500)
	if err != nil || len(a.Recent) != 50 || a.Recent[0].Seq != 70 {
		t.Fatalf("recent %d, %v", len(a.Recent), err)
	}
	empty := newRig(t)
	if a, _ := NewRoutes(empty.st, nil, nil, nil, nil, nil).Activity(context.Background(), t0, 5); a.Recent == nil || a.Counts == nil {
		t.Fatal("recent and counts must not be nil")
	}
}
