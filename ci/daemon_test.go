package ci

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// fakeReader is the daemon reader. It records its calls.
type fakeReader struct {
	mu     sync.Mutex
	active bool
	calls  []string
}

func (f *fakeReader) record(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *fakeReader) Active() bool { return f.active }

func (f *fakeReader) Refresh(context.Context, string) error { f.record("ci.refresh"); return nil }

func (f *fakeReader) Jobs(context.Context, string, string, int) (wire.CIJobsDoc, error) {
	f.record("ci.jobs")
	return wire.CIJobsDoc{}, nil
}

func (f *fakeReader) Log(context.Context, string, string) (string, error) {
	f.record("ci.log")
	return "2026-11-21T14:00:00Z ##[group]x\n2026-11-21T14:00:01Z \x1b[31mboom\x1b[0m\n", nil
}

func (f *fakeReader) Workflows(context.Context, string) (wire.CIWorkflows, error) {
	f.record("ci.workflows")
	return wire.CIWorkflows{}, nil
}

func (f *fakeReader) Watch([]wire.CIWatch) { f.record("ci.watches") }

func TestCIReadsTheDaemon(t *testing.T) {
	for _, c := range []struct {
		name, path string
	}{
		{"ci.refresh", "/v1/ci/status?repo=o/r&ref=main&fresh=1"},
		{"ci.jobs", "/v1/ci/runs/9001?repo=o/r&fresh=1"},
		{"ci.log", "/v1/ci/jobs/70001/log?repo=o/r"},
		{"ci.workflows", "/v1/ci/workflows?repo=o/r"},
	} {
		for _, active := range []bool{true, false} {
			t.Run(c.name, func(t *testing.T) {
				a := logAPI(t, "completed")
				a.read.active = active
				a.get(c.path)
				if got := slices.Contains(a.read.calls, c.name); got != active {
					t.Fatal("reader", a.read.calls)
				}
				if got := slices.Contains(a.calls.actions(), c.name); got == active {
					t.Fatal("app", a.calls.actions())
				}
			})
		}
	}
	t.Run("a log is clean in the store", func(t *testing.T) {
		a := logAPI(t, "completed")
		a.read.active = true
		var v wire.CILogView
		a.getJSON("/v1/ci/jobs/70001/log?repo=o/r", 200, &v)
		if cached, _, err := a.book.Log("o/r", "70001"); err != nil || !slices.Equal(cached.Lines, []string{"boom"}) {
			t.Fatal(cached.Lines, err)
		}
	})
	for _, active := range []bool{true, false} {
		t.Run("watches", func(t *testing.T) {
			a, w, f := newWatches(t)
			a.read.active, w.Reader = active, a.read
			if _, err := w.Add(wire.CIWatchRequest{Repo: "o/r", Ref: "#212"}, "mba"); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(a.read.calls, "ci.watches") || (f.count() == 0) != active {
				t.Fatal(a.read.calls, f.count())
			}
		})
	}
	t.Run("a rerun goes to the app", func(t *testing.T) {
		w := writesAPI(t)
		w.read.active = true
		w.as(server.Caller{Loopback: true})
		w.calls.reply = okData(actionResult(false, 2))
		w.post("/v1/ci/runs/9/rerun", wire.CIActionRequest{Repo: "o/r"})
		if c, _ := w.last(); c.Action != "ci.rerun" || len(w.read.calls) != 0 {
			t.Fatal(c.Action, w.read.calls)
		}
	})
}
