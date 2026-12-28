package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

func testDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestStoreReadsTheDatabaseOnce(t *testing.T) {
	db := testDB(t)
	if err := NewStore(db).Save(Record{Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	b := NewStore(db)
	if rec, err := b.Load("s1"); err != nil || rec.Session != "s1" {
		t.Fatalf("%+v %v", rec, err)
	}
	if err := db.Docs(stateKind).Put(t.Context(), "s2", Record{Session: "s2"}); err != nil {
		t.Fatal(err)
	}
	if all, err := b.List(); err != nil || len(all) != 1 || all[0].Session != "s1" {
		t.Fatalf("%+v %v", all, err)
	}
}

func TestStoreLoadGivesACopy(t *testing.T) {
	s := NewStore(testDB(t))
	in := Record{Session: "s1", Cursors: map[string]int{"a": 1}, Escalation: &Escalation{Question: "Q", Reason: ReasonBudget}}
	if err := s.Save(in); err != nil {
		t.Fatal(err)
	}
	in.Cursors["a"] = 9
	in.Escalation.Question = "changed"
	check := func(step string) {
		t.Helper()
		rec, err := s.Load("s1")
		if err != nil || rec.Cursors["a"] != 1 || rec.Escalation.Question != "Q" {
			t.Fatalf("%s: %+v %v", step, rec, err)
		}
	}
	check("after change of the saved value")
	rec, _ := s.Load("s1")
	rec.Cursors["a"] = 7
	rec.Escalation.Question = "other"
	check("after change of the loaded value")
	all, _ := s.List()
	all[0].Cursors["a"] = 5
	check("after change of the listed value")
}

func TestStoreSaveErrorKeepsTheOldRecord(t *testing.T) {
	db := testDB(t)
	s := NewStore(db)
	if err := s.Save(Record{Session: "s1", Note: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(Record{Session: "s1", Note: "b"}); err == nil {
		t.Fatal("Save in a closed database must fail")
	}
	if rec, err := s.Load("s1"); err != nil || rec.Note != "a" {
		t.Fatalf("%+v %v", rec, err)
	}
}

func TestMoveState(t *testing.T) {
	data, db := t.TempDir(), testDB(t)
	move := func() *Store {
		t.Helper()
		if err := MoveState(t.Context(), data, db); err != nil {
			t.Fatal(err)
		}
		return NewStore(db)
	}
	if all, err := move().List(); err != nil || len(all) != 0 {
		t.Fatalf("no old folder: %+v %v", all, err)
	}
	write := func(name, body string) {
		t.Helper()
		dir := filepath.Join(data, "worker-sessions")
		if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	write("s1.json", "{")
	write("s2.json", `{"session":"s2","key":"work:X-2","state":"working","cursors":{"overseer":4},"escalation":{"reason":"pace","at":"2026-12-01T09:00:00Z"}}`)
	write("s3.json.tmp", `{"session":"s3"}`)
	write(".s4.json", `{"session":"s4"}`)

	s := move()
	all, err := s.List()
	if err != nil || len(all) != 1 || all[0].Session != "s2" || all[0].State != StateWorking || all[0].Cursors["overseer"] != 4 ||
		all[0].Escalation == nil || all[0].Escalation.Reason != ReasonPace {
		t.Fatalf("%+v %v", all, err)
	}
	// A damaged file stays damaged until the next Save.
	if _, err := s.Load("s1"); err == nil || !strings.HasPrefix(err.Error(), "s1.json:") {
		t.Fatalf("%v", err)
	}
	if err := s.Save(Record{Session: "s1", Note: "new"}); err != nil {
		t.Fatal(err)
	}
	if rec, err := s.Load("s1"); err != nil || rec.Session != "s1" {
		t.Fatalf("%+v %v", rec, err)
	}

	write("s1.json", `{"session":"s1","note":"old"}`)
	write("s2.json", `{"session":"s2","note":"old"}`)
	again := move()
	for id, want := range map[string]string{"s1": "new", "s2": ""} {
		if rec, err := again.Load(id); err != nil || rec.Note != want {
			t.Errorf("a second start copied %s: %+v %v", id, rec, err)
		}
	}
}

func TestStoreListOrder(t *testing.T) {
	s := NewStore(testDB(t))
	for _, id := range []string{"b", "a", "a-b"} {
		if err := s.Save(Record{Session: id, Key: "work:X-1", UpdatedAt: t0}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.List()
	if err != nil || len(all) != 3 || all[0].Session != "a-b" || all[1].Session != "a" || all[2].Session != "b" {
		t.Fatalf("%+v %v", all, err)
	}
	if rec, ok, err := s.ByKey("work:X-1"); err != nil || !ok || rec.Session != "a-b" {
		t.Fatalf("%+v %v %v", rec, ok, err)
	}
}

func TestStoreBadSessionID(t *testing.T) {
	s := NewStore(testDB(t))
	if _, err := s.Load("../x"); err == nil || !strings.Contains(err.Error(), "bad session id") {
		t.Fatalf("%v", err)
	}
	if err := s.Save(Record{Session: ".x"}); err == nil || !strings.Contains(err.Error(), "bad session id") {
		t.Fatalf("%v", err)
	}
}

func TestStoreConcurrentCalls(t *testing.T) {
	db := testDB(t)
	s := NewStore(db)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprintf("s%d", g%4)
			for i := 0; i < 200; i++ {
				if err := s.Save(Record{Session: id, Key: "work:" + id, Note: fmt.Sprint(g, ":", i), Cursors: map[string]int{"a": i}}); err != nil {
					t.Error(err)
					return
				}
				if _, err := s.Load(id); err != nil {
					t.Error(err)
				}
				if _, err := s.List(); err != nil {
					t.Error(err)
				}
				if _, _, err := s.ByKey("work:" + id); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("s%d", i)
		rec, err := s.Load(id)
		if err != nil || rec.Session != id || rec.Note == "" {
			t.Fatalf("%+v %v", rec, err)
		}
		disk, err := NewStore(db).Load(id)
		if err != nil || disk.Note != rec.Note {
			t.Fatalf("memory %q, disk %q, %v", rec.Note, disk.Note, err)
		}
	}
}

func TestEngineRunWithRoutesHasNoRace(t *testing.T) {
	r := newRig(t, turnsTo(3), overseen("s1", "work:OVERSIRE-12"))
	r.e.Tick, r.e.Poll = time.Millisecond, time.Millisecond
	if err := r.store.Save(Record{Session: "s1", Key: "work:OVERSIRE-12", State: StateWorking, StartedAt: t0, Budget: DefaultBudget}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = r.e.Run(ctx); close(done) }()
	var wg sync.WaitGroup
	deadline := time.Now().Add(100 * time.Millisecond)
	for _, fn := range []func(){
		func() { _ = r.e.Commit("s1", "overseer", 2) },
		func() { _, _ = r.e.Wait(ctx, "s1", 5*time.Millisecond) },
		func() { _, _ = r.e.Get("s1") },
		func() { _ = r.e.Stop(ctx, "s1") },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(deadline) {
				fn()
			}
		}()
	}
	wg.Wait()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}
