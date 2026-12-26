package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
	r := l.Routes(onHome)[0]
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

func (r *rowSink) AddSession(_ context.Context, _ string, d wire.EventDraft) {
	r.got = append(r.got, d)
}

func TestLoopWritesTheMovedRow(t *testing.T) {
	moved := Result{Latest: "0.2.2", Installed: "0.2.2", Exe: "/u/oversire", From: "/usr/local/bin/oversire"}
	sink := &rowSink{}
	l := NewLoop(&fakeChecker{r: moved}, "0.2.1", func() time.Time { return at }).WithEvents(sink)
	_, _ = l.Check(context.Background())
	l.done(context.Background(), l.lastResult())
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
	l.done(context.Background(), l.lastResult())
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

func (f *fakeGroup) HintUpdate(_ context.Context, machine string) (bool, bool) {
	return machine != "gone", machine == "mba"
}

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

func TestFollowHintsAgainWithGrowingGap(t *testing.T) {
	now := at
	l := NewLoop(&fakeChecker{}, "0.3.52", func() time.Time { return now })
	for _, c := range []struct {
		after time.Duration
		home  string
		hint  bool
	}{
		{0, "0.3.53", true},
		{30 * time.Second, "0.3.53", false},
		{30 * time.Second, "0.3.53", true}, // 1 min
		{90 * time.Second, "0.3.53", false},
		{30 * time.Second, "0.3.53", true}, // 2 min
		{0, "0.3.52", false},
		{0, "", false},
		{0, "0.3.54", true}, // a new home version hints at once
		{30 * time.Second, "0.3.54", false},
		{30 * time.Second, "0.3.54", true}, // 1 min
		{2 * time.Minute, "0.3.54", true},  // 2 min
		{4 * time.Minute, "0.3.54", true},  // 4 min
		{8 * time.Minute, "0.3.54", true},  // 8 min
		{16 * time.Minute, "0.3.54", true}, // 16 min
		{29 * time.Minute, "0.3.54", false},
		{time.Minute, "0.3.54", true},       // 30 min
		{29 * time.Minute, "0.3.54", false}, // stays at 30 min
		{time.Minute, "0.3.54", true},
	} {
		now = now.Add(c.after)
		l.Follow(c.home)
		if got := drained(l); got != c.hint {
			t.Fatalf("Follow(%q) at +%v hint %v, want %v", c.home, now.Sub(at), got, c.hint)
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

// onHome runs a route as the home does.
func onHome(h http.HandlerFunc) http.HandlerFunc { return h }

func TestUpdateRouteHint(t *testing.T) {
	for _, c := range []struct {
		query  string
		status int
		own    bool // the daemon asks itself to check
	}{
		{"hint=1", http.StatusAccepted, true},
		{"machine=mba", http.StatusAccepted, false},
		{"machine=mini", http.StatusBadGateway, false},
		{"machine=gone", http.StatusNotFound, false},
	} {
		f := &fakeChecker{r: Result{Latest: "0.2.2", Installed: "0.2.2"}}
		l := NewLoop(f, "0.2.1", nil).WithGroup(&fakeGroup{home: true})
		w := httptest.NewRecorder()
		l.Routes(onHome)[0].Handle(w, httptest.NewRequest(http.MethodPost, "/v1/update?"+c.query, nil))
		if w.Code != c.status || f.n != 0 || drained(l) != c.own {
			t.Error(c.query, w.Code, f.n, w.Body)
		}
	}
}

func TestLoopSetsTheMoveFix(t *testing.T) {
	f := &fakeChecker{r: Result{Latest: "0.2.2"}, err: &WriteError{Dir: "/usr/local/bin", Exe: "/usr/local/bin/oversire"}}
	l := NewLoop(f, "0.2.1", func() time.Time { return at })
	_, _ = l.Check(context.Background())
	if s := l.Status(); s.Fix != wire.UpdateFixMove || s.Error == "" {
		t.Fatalf("%+v", s)
	}
	// A plain error has no fix.
	f.err = errors.New("update: offline")
	_, _ = l.Check(context.Background())
	if s := l.Status(); s.Fix != "" || s.Error == "" {
		t.Fatalf("%+v", s)
	}
	f.err = &WriteError{Dir: "/usr/local/bin"}
	_, _ = l.Check(context.Background())
	f.err = nil
	_, _ = l.Check(context.Background())
	if s := l.Status(); s.Fix != "" || s.Error != "" {
		t.Fatalf("%+v", s)
	}
}

func TestLoopWritesOneFailedRow(t *testing.T) {
	sink := &rowSink{}
	f := &fakeChecker{r: Result{Latest: "0.2.2"}, err: &WriteError{Dir: "/usr/local/bin", Exe: "/usr/local/bin/oversire"}}
	l := NewLoop(f, "0.2.1", func() time.Time { return at }).WithEvents(sink)
	check := func(want int) {
		t.Helper()
		_, _ = l.Check(context.Background())
		if len(sink.got) != want {
			t.Fatalf("rows %d, want %d", len(sink.got), want)
		}
	}
	check(1)
	check(1) // the same text
	d := sink.got[0]
	if d.Kind != wire.KindDaemonUpdateFailed || d.Via != "daemon" || d.ActorType != wire.ActorSystem || d.ID != "daemon:update_failed:0.2.2:"+strconv.FormatInt(at.UnixMilli(), 10) {
		t.Fatalf("%+v", d)
	}
	var pl map[string]string
	if err := json.Unmarshal(d.Payload, &pl); err != nil || pl["latest"] != "0.2.2" || pl["fix"] != wire.UpdateFixMove || pl["error"] == "" {
		t.Fatalf("%s %v", d.Payload, err)
	}
	if !strings.HasPrefix(d.Summary, "Update to 0.2.2 failed: update: no write access") {
		t.Fatal(d.Summary)
	}

	f.err = errors.New("update: offline")
	check(2) // another text
	f.err = nil
	check(2) // a good check
	f.err = &WriteError{Dir: "/usr/local/bin", Exe: "/usr/local/bin/oversire"}
	check(3) // the first text again

	f.err = errors.New(strings.Repeat("long ", 100))
	check(4)
	if n := len([]rune(sink.got[3].Summary)); n != 200 {
		t.Fatalf("summary of %d characters", n)
	}

	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range sink.got {
		d.Actor = "oversire" // the capture writer sets it
		if p := cat.Problems(d); len(p) > 0 {
			t.Fatal(p)
		}
	}

	// A dev build writes no row.
	sink.got = nil
	l = NewLoop(&fakeChecker{err: ErrDev}, "dev", nil).WithEvents(sink)
	_, _ = l.Check(context.Background())
	if len(sink.got) != 0 {
		t.Fatalf("rows %+v", sink.got)
	}
}
