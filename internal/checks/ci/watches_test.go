package ci

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
)

// lists records the watch lists that the reader gets.
type lists struct {
	Reader
	mu  sync.Mutex
	got [][]checks.CIWatch
}

func (l *lists) Watch(ws []checks.CIWatch) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.got = append(l.got, ws)
}

func (l *lists) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.got)
}

func (l *lists) last() []checks.CIWatch {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.got[len(l.got)-1]
}

func newWatches(t *testing.T) (*env, *Watches, *lists) {
	t.Helper()
	a := newEnv(t)
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", checkstest.Run("9001", "test", "in_progress", "", sha1, "main")),
		checkstest.Doc("code.prs", "o/r", checks.CIPRsDoc{PRs: []checks.CIPullRef{{Number: 212, HeadRefName: "feat", HeadSha: sha1}}}))
	f := &lists{}
	w := NewWatches(a.x, a.clk.now)
	w.Reader = f
	return a, w, f
}

func TestWatchesAddResolves(t *testing.T) {
	_, w, f := newWatches(t)
	ans, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "#212"}, "mba")
	if err != nil {
		t.Fatal(err)
	}
	x := ans.Watch
	if ans.Done || x == nil || x.SHA != sha1 || x.PR != 212 || x.Branch != "feat" || x.TTL != 1800 || x.Machine != "mba" || x.ID != "o/r@"+sha1 ||
		!x.ExpiresAt.Equal(t0.Add(1800*time.Second)) || ans.Rollup == nil || ans.Rollup.Ref != "#212" {
		t.Fatalf("%+v", ans)
	}
	if f.count() != 1 || len(f.last()) != 1 {
		t.Fatalf("lists: %+v", f.got)
	}
}

func TestWatchesDoneGivesNoWatch(t *testing.T) {
	a, w, f := newWatches(t)
	a.put(checkstest.RunsDoc("o/r", checkstest.Run("9001", "test", "completed", "success", sha1, "main")))
	ans, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "main"}, "mba")
	if err != nil {
		t.Fatal(err)
	}
	if !ans.Done || ans.Watch != nil || ans.Rollup == nil || ans.Rollup.State != checks.CISuccess || f.count() != 0 || len(w.List()) != 0 {
		t.Fatalf("%+v lists %d", ans, f.count())
	}
}

func TestWatchesUnknownRunGivesNoWatch(t *testing.T) {
	_, w, f := newWatches(t)
	ans, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "9002"}, "mba")
	if err != nil {
		t.Fatal(err)
	}
	if ans.Done || ans.Watch != nil || ans.Rollup == nil || ans.Rollup.State != checks.CINone || ans.Rollup.Ref != "9002" || f.count() != 0 || len(w.List()) != 0 {
		t.Fatalf("%+v lists %d", ans, f.count())
	}
	if _, err := w.Add(checks.CIWatchRequest{Repo: "o/x", Ref: "9002"}, "mba"); !errors.Is(err, ErrUntracked) {
		t.Fatal(err)
	}
}

func TestWatchesDedupe(t *testing.T) {
	a, w, f := newWatches(t)
	first, _ := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "#212", TTL: 600}, "mba")
	a.clk.add(time.Minute)
	second, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: sha1[:10], TTL: 600}, "mini")
	if err != nil {
		t.Fatal(err)
	}
	list := w.List()
	if len(list) != 1 || !list[0].ExpiresAt.Equal(*second.Watch.ExpiresAt) || !list[0].ExpiresAt.After(*first.Watch.ExpiresAt) || list[0].Ref != "#212" {
		t.Fatalf("%+v", list)
	}
	// An earlier end does not shorten the watch.
	if _, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "#212", TTL: 60}, "mba"); err != nil {
		t.Fatal(err)
	}
	if got := w.List()[0]; !got.ExpiresAt.Equal(*second.Watch.ExpiresAt) || got.TTL != 600 || f.count() != 3 {
		t.Fatalf("%+v lists %d", got, f.count())
	}
}

func TestWatchesTTL(t *testing.T) {
	_, w, _ := newWatches(t)
	for _, ttl := range []int{9000, 30, -5} {
		if _, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "main", TTL: ttl}, "mba"); err != ErrBadTTL {
			t.Fatalf("ttl %d: %v", ttl, err)
		}
	}
	if _, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "main", TTL: 7200}, "mba"); err != nil {
		t.Fatal(err)
	}
	if w.List()[0].TTL != 7200 {
		t.Fatalf("%+v", w.List())
	}
	w2 := NewWatches(w.index, w.now)
	if ans, _ := w2.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "main"}, "mba"); ans.Watch.TTL != 1800 {
		t.Fatalf("%+v", ans.Watch)
	}
}

func TestWatchesSweepSendsEmptyList(t *testing.T) {
	a, w, f := newWatches(t)
	if _, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "main", TTL: 60}, "mba"); err != nil {
		t.Fatal(err)
	}
	n := f.count()
	w.sweep()
	if f.count() != n {
		t.Fatal("the sweep sent a list with no change")
	}
	a.clk.add(61 * time.Second)
	w.sweep()
	if f.count() != n+1 || len(f.last()) != 0 || len(w.List()) != 0 {
		t.Fatalf("%+v", f.last())
	}
}

func TestWatchesCap(t *testing.T) {
	a, w, _ := newWatches(t)
	for i := 0; i < maxWatches; i++ {
		a.clk.add(time.Second)
		sha := fmt.Sprintf("a%039x", i)
		if _, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: sha}, "mba"); err != nil {
			t.Fatal(err)
		}
	}
	if len(w.List()) != maxWatches {
		t.Fatalf("%d watches", len(w.List()))
	}
	a.clk.add(time.Second)
	if _, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: strings.Repeat("f", 40)}, "mba"); err != nil {
		t.Fatal(err)
	}
	list := w.List()
	ids := map[string]bool{}
	for _, x := range list {
		ids[x.SHA] = true
	}
	if len(list) != maxWatches || ids[fmt.Sprintf("a%039x", 0)] || !ids[strings.Repeat("f", 40)] || !ids[fmt.Sprintf("a%039x", 1)] {
		t.Fatalf("%d watches, first kept: %v", len(list), ids[fmt.Sprintf("a%039x", 0)])
	}
}

func TestWatchesRunDropsEnded(t *testing.T) {
	a, w, f := newWatches(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = w.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	if _, err := w.Add(checks.CIWatchRequest{Repo: "o/r", Ref: "main"}, "mba"); err != nil {
		t.Fatal(err)
	}
	if len(w.List()) != 1 {
		t.Fatal("the run dropped a live watch")
	}
	a.put(checkstest.RunsDoc("o/r", checkstest.Run("9001", "test", "completed", "success", sha1, "main")))
	deadline := time.Now().Add(5 * time.Second)
	for len(w.List()) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the watch stayed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for f.count() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("no list")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(f.last()) != 0 {
		t.Fatalf("%+v", f.last())
	}
}
