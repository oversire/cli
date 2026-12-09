package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

type fakeChecker struct {
	r   Result
	err error
	n   int
}

func (f *fakeChecker) Check(context.Context) (Result, error) { f.n++; return f.r, f.err }

var at = time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)

func TestLoopKeepsTheFailure(t *testing.T) {
	f := &fakeChecker{r: Result{Latest: "0.2.2"}, err: errors.New("update: no write access to /usr/local/bin")}
	l := NewLoop(f, "0.2.1", func() time.Time { return at })
	if l.Status() != nil {
		t.Fatal("status before a check")
	}
	_, _ = l.Check(context.Background())
	want := wire.UpdateStatus{CheckedAt: at, Latest: "0.2.2", Error: "update: no write access to /usr/local/bin"}
	if s := l.Status(); s == nil || *s != want {
		t.Fatalf("%+v", s)
	}
	// A later good check clears the error.
	f.err = nil
	_, _ = l.Check(context.Background())
	if s := l.Status(); s.Error != "" || s.Latest != "0.2.2" {
		t.Fatalf("%+v", s)
	}
}

func TestLoopDevBuild(t *testing.T) {
	l := NewLoop(&fakeChecker{err: ErrDev}, "dev", nil)
	if s, err := l.Check(context.Background()); !errors.Is(err, ErrDev) || s.Error == "" || l.Status() != nil {
		t.Fatal(s, err, l.Status())
	}
}

func TestUpdateRoute(t *testing.T) {
	f := &fakeChecker{r: Result{Latest: "0.2.2", Installed: "0.2.2"}}
	l := NewLoop(f, "0.2.1", func() time.Time { return at })
	r := l.Routes()[0]
	if r.Pattern != "POST /v1/update" || r.Access != server.Member {
		t.Fatalf("%+v", r)
	}
	w := httptest.NewRecorder()
	r.Handle(w, httptest.NewRequest(http.MethodPost, "/v1/update", nil))
	var got wire.UpdateStatus
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Installed != "0.2.2" || !got.CheckedAt.Equal(at) {
		t.Fatal(w.Body.String(), err)
	}
	select {
	case r := <-l.Installed():
		if r.Installed != "0.2.2" {
			t.Fatal(r)
		}
	default:
		t.Fatal("no restart after the install")
	}
}

func TestLoopHint(t *testing.T) {
	f := &fakeChecker{r: Result{Latest: "0.2.2", Installed: "0.2.2"}}
	l := NewLoop(f, "0.2.1", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l.Hint()
	go l.Run(ctx)
	select {
	case <-l.Installed():
	case <-ctx.Done():
		t.Fatal("the hint made no check")
	}
}

type rowSink struct{ got []wire.EventDraft }

func (r *rowSink) Add(_ string, d wire.EventDraft) { r.got = append(r.got, d) }

func TestLoopWritesTheMovedRow(t *testing.T) {
	moved := Result{Latest: "0.2.2", Installed: "0.2.2", Exe: "/u/oversire", From: "/usr/local/bin/oversire"}
	sink := &rowSink{}
	l := NewLoop(&fakeChecker{r: moved}, "0.2.1", func() time.Time { return at }).WithEvents(sink)
	_, _ = l.Check(context.Background())
	l.done(l.lastResult())
	if r := <-l.Installed(); r != moved {
		t.Fatal(r)
	}
	if len(sink.got) != 1 {
		t.Fatalf("rows %+v", sink.got)
	}
	d := sink.got[0]
	if d.Kind != wire.KindDaemonMoved || d.Via != "daemon" || d.ActorType != wire.ActorSystem || d.ID != "daemon:moved:0.2.2:"+strconv.FormatInt(at.UnixMilli(), 10) {
		t.Fatalf("%+v", d)
	}
	var pl map[string]string
	if err := json.Unmarshal(d.Payload, &pl); err != nil || pl["from"] != moved.From || pl["to"] != moved.Exe || pl["version"] != "0.2.2" || pl["reason"] != "no-write-access" {
		t.Fatalf("%s %v", d.Payload, err)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	d.Actor = "oversire" // the capture writer sets it
	if p := cat.Problems(d); len(p) > 0 {
		t.Fatal(p)
	}

	// An install in place writes no row.
	sink.got = nil
	l = NewLoop(&fakeChecker{r: Result{Latest: "0.2.2", Installed: "0.2.2"}}, "0.2.1", nil).WithEvents(sink)
	_, _ = l.Check(context.Background())
	l.done(l.lastResult())
	if len(sink.got) != 0 {
		t.Fatalf("rows %+v", sink.got)
	}
}

type fakeGroup struct {
	home  bool
	hints chan struct{}
}

func (f *fakeGroup) Home() bool                  { return f.home }
func (f *fakeGroup) HintUpdates(context.Context) { f.hints <- struct{}{} }

func TestLoopEvery(t *testing.T) {
	l := NewLoop(&fakeChecker{}, "0.3.52", nil)
	if l.every() != memberEvery {
		t.Fatal("no group", l.every())
	}
	if l.WithGroup(&fakeGroup{home: true}); l.every() != leadEvery {
		t.Fatal("home", l.every())
	}
	if l.WithGroup(&fakeGroup{}); l.every() != memberEvery {
		t.Fatal("member", l.every())
	}
}

func drained(l *Loop) bool {
	select {
	case <-l.hints:
		return true
	default:
		return false
	}
}

func TestFollowHintsOncePerVersion(t *testing.T) {
	l := NewLoop(&fakeChecker{}, "0.3.52", nil)
	for _, c := range []struct {
		home string
		hint bool
	}{{"0.3.53", true}, {"0.3.53", false}, {"0.3.52", false}, {"", false}, {"0.3.54", true}} {
		l.Follow(c.home)
		if got := drained(l); got != c.hint {
			t.Fatalf("Follow(%q) hint %v, want %v", c.home, got, c.hint)
		}
	}
}

func TestArrived(t *testing.T) {
	sink := &rowSink{}
	g := &fakeGroup{home: true, hints: make(chan struct{}, 4)}
	l := NewLoop(&fakeChecker{}, "0.3.53", func() time.Time { return at }).WithEvents(sink).WithGroup(g)
	l.Arrived(t.Context(), "0.3.52")
	select {
	case <-g.hints:
	case <-time.After(5 * time.Second):
		t.Fatal("the home hinted no member")
	}
	if len(sink.got) != 1 {
		t.Fatalf("rows %+v", sink.got)
	}
	d := sink.got[0]
	if d.Kind != wire.KindDaemonUpdated || d.Via != "daemon" || d.ActorType != wire.ActorSystem || d.ID != "daemon:updated:0.3.53:"+strconv.FormatInt(at.UnixMilli(), 10) {
		t.Fatalf("%+v", d)
	}
	var pl map[string]string
	if err := json.Unmarshal(d.Payload, &pl); err != nil || pl["from"] != "0.3.52" || pl["to"] != "0.3.53" || pl["exe"] == "" {
		t.Fatalf("%s %v", d.Payload, err)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	d.Actor = "oversire"
	if p := cat.Problems(d); len(p) > 0 {
		t.Fatal(p)
	}

	// The same version, an empty version and a newer previous version write nothing.
	for _, prev := range []string{"0.3.53", "", "0.3.54"} {
		l.Arrived(t.Context(), prev)
	}
	if len(sink.got) != 1 || len(g.hints) != 0 {
		t.Fatalf("rows %d, hints %d", len(sink.got), len(g.hints))
	}

	// A member writes the row and sends no hint.
	sink.got = nil
	member := &fakeGroup{hints: make(chan struct{}, 1)}
	l = NewLoop(&fakeChecker{}, "0.3.53", nil).WithEvents(sink).WithGroup(member)
	l.Arrived(t.Context(), "0.3.52")
	if len(sink.got) != 1 || len(member.hints) != 0 {
		t.Fatalf("rows %d, hints %d", len(sink.got), len(member.hints))
	}
}

func TestUpdateRouteHint(t *testing.T) {
	f := &fakeChecker{r: Result{Latest: "0.2.2", Installed: "0.2.2"}}
	l := NewLoop(f, "0.2.1", nil)
	w := httptest.NewRecorder()
	l.Routes()[0].Handle(w, httptest.NewRequest(http.MethodPost, "/v1/update?hint=1", nil))
	if w.Code != http.StatusAccepted || f.n != 0 || !drained(l) {
		t.Fatal(w.Code, f.n)
	}
}
