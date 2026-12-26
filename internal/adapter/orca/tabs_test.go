package orca

import (
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"testing"
	"time"
)

func TestTabBookSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tabs", "orca-tabs.json")
	b := NewTabBook(path)
	if _, ok := b.get("epic:e1"); ok {
		t.Fatal("a new book has a tab")
	}
	e := tabEntry{Worktree: main, TabID: "t1", Title: "DIS · Discovery v0"}
	if err := b.put("epic:e1", e); err != nil {
		t.Fatal(err)
	}

	// A new book on the same file reads the tab, as a daemon after a restart does.
	again := NewTabBook(path)
	if got, ok := again.get("epic:e1"); !ok || got != e {
		t.Fatalf("got %+v, %v", got, ok)
	}
	if ids := again.tabIDs(main); !slices.Equal(ids, []string{"t1"}) || len(again.tabIDs("other")) != 0 {
		t.Fatalf("tabs of the workspace %q", ids)
	}
	if err := again.put("epic:e2", tabEntry{Worktree: main, TabID: "t2", Title: "Other"}); err != nil {
		t.Fatal(err)
	}
	if err := again.forget("t1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := again.get("epic:e1"); ok {
		t.Fatal("the tab with no pane stayed in the book")
	}
	if got, ok := NewTabBook(path).get("epic:e2"); !ok || got.TabID != "t2" {
		t.Fatalf("the other tab changed: %+v %v", got, ok)
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the temporary file stayed: %v", err)
	}
	if st, err := os.Stat(path); err != nil || (goruntime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Fatalf("mode %v, %v", st, err)
	}
}

func TestTabBookLockIsForEachKey(t *testing.T) {
	b := NewTabBook(filepath.Join(t.TempDir(), "orca-tabs.json"))
	unlock := b.lock("k")
	ran := make(chan struct{})
	go func() {
		u := b.lock("k")
		close(ran)
		u()
	}()
	select {
	case <-ran:
		unlock()
		t.Fatal("two starts of one tab ran at the same time")
	case <-time.After(30 * time.Millisecond):
	}
	// A start of another tab does not wait.
	other := b.lock("other")
	if len(b.locks) != 2 {
		t.Fatalf("locks %d", len(b.locks))
	}
	other()
	unlock()
	<-ran
	waitFor(t, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return len(b.locks) == 0
	})
}
