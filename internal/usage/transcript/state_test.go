package transcript

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

// realRig is a rig with the real store on the file of the state, so that rows and state share a transaction.
type realRig struct {
	*rig
	rows *usage.Store
	// sent are the ids of the rows that were new, in the order of their writes.
	sent []string
}

func newRealRig(t *testing.T) *realRig {
	r := &realRig{rig: newRig(t)}
	ctx, core := context.Background(), newDB(t)
	log, err := event.New(ctx, core)
	if err != nil {
		t.Fatal(err)
	}
	if r.rows, err = usage.NewStore(ctx, core, r.db, log, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	r.rows.SubscribeUsage(func(rows []usage.TokenUsage) {
		for _, u := range rows {
			r.sent = append(r.sent, u.ID)
		}
	})
	return r
}

// start does what Run does at the start of the daemon.
func (r *realRig) start() error {
	c := NewCapture(CaptureOptions{Store: r.rows, DB: r.db, Sessions: r.book, Ledger: r.ledger, Machine: "mini", Projects: r.root,
		Clock: func() time.Time { return now }})
	if err := c.firstRead(context.Background()); err != nil {
		return err
	}
	return c.scan(context.Background(), false, false)
}

func (r *realRig) storedIDs() []string {
	r.t.Helper()
	page, err := r.rows.UsageTail(context.Background(), 0, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for _, u := range page.Rows {
		ids = append(ids, u.ID)
	}
	return ids
}

func (r *realRig) exec(q string) {
	r.t.Helper()
	if _, err := r.db.ExecContext(context.Background(), q); err != nil {
		r.t.Fatal(err)
	}
}

// refuse makes the write of each document of kind fail, until the trigger stop is dropped.
func (r *realRig) refuse(kind string) {
	r.exec("CREATE TRIGGER stop BEFORE INSERT ON docs WHEN NEW.kind = '" + kind + "' BEGIN SELECT RAISE(ABORT, 'stop'); END")
}

func TestMoveState(t *testing.T) {
	at := now.Add(-time.Hour)
	first, second := line(sess, "m1", 5, at, "/x"), line(sess, "m2", 6, at, "/x")
	held := `"held":[{"span":{"id":"cmd:mini:s-1:1:ci","start":"2026-12-10T11:50:00Z","end":"2026-12-10T11:51:00Z","session":"s-1"},"until":"2026-12-14T13:00:00Z"}]`
	// %[1]s is the path of the transcript, %[2]s its time, %[3]d the offset after its first line, %[4]d its size.
	const times = `"backfilled":%[2]s,"spansBackfilled":%[2]s,"transcriptsBackfilled":%[2]s`
	cursor := func(offset string, done bool) string {
		return `{` + times + `,"transcripts":{"claude:s-1":{"harness":"claude","session":"s-1","cursor":{"offset":` + offset +
			`},"size":%[4]d,"modTime":%[2]s,"info":{"id":"s-1"},"done":` + fmt.Sprint(done) + `}}}`
	}
	for _, tc := range []struct {
		name, old string
		sent      []string
		held      int
		seq       uint64
	}{
		{name: "an offset for each file", sent: []string{"claude:m2"},
			old: `{"backfilled":%[2]s,"files":{%[1]q:{"offset":%[3]d,"size":%[4]d,"modTime":%[2]s}}}`},
		{name: "offsets with the span state, the visor and held spans", sent: []string{"claude:m2"}, held: 1, seq: 7,
			old: `{"backfilled":%[2]s,"spansBackfilled":%[2]s,"files":{%[1]q:{"offset":%[3]d,"size":%[4]d,"modTime":%[2]s,"spans":{}}},` +
				`"visorSeq":{"v-pane-1":7},` + held + `}`},
		{name: "a cursor after the first line", sent: []string{"claude:m2"}, old: cursor("%[3]d", false)},
		{name: "a cursor at the end", old: cursor("%[4]d", true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, ctx, data := newRealRig(t), context.Background(), t.TempDir()
			r.ledger[sess] = []session.TicketSession{{Key: "L-1", Session: sess, Role: "work", At: at}}
			path := r.write("-p/"+sess+".jsonl", at, first, second)
			// The old daemon wrote the rows before its offset.
			seeded := []string{"claude:m1"}
			if len(tc.sent) == 0 {
				seeded = append(seeded, "claude:m2")
			}
			for _, id := range seeded {
				if _, err := r.rows.AppendUsage(ctx, []usage.TokenUsage{{ID: id, At: at, Machine: "mini", Harness: "claude",
					Model: "claude-opus-4-7", Session: sess}}); err != nil {
					t.Fatal(err)
				}
			}
			r.sent = nil
			stamp := `"` + at.Format(time.RFC3339Nano) + `"`
			old := filepath.Join(data, "usage-state.json")
			move := func(body string) {
				t.Helper()
				if err := os.WriteFile(old, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := MoveState(ctx, data, r.db); err != nil {
					t.Fatal(err)
				}
			}
			move(fmt.Sprintf(tc.old, path, stamp, len(first), len(first+second)))
			c := r.stored()
			if len(c.state.Transcripts) != 1 || len(c.held) != tc.held || c.state.VisorSeq["v-pane-1"] != tc.seq {
				t.Fatalf("copied %+v held %+v", c.state, c.held)
			}
			for range 2 {
				if err := r.start(); err != nil {
					t.Fatal(err)
				}
				move(`{"transcripts":{"claude:other":{}}}`) // a second start copies nothing
			}
			if !slices.Equal(r.sent, tc.sent) || !slices.Equal(r.storedIDs(), []string{"claude:m1", "claude:m2"}) {
				t.Fatalf("sent %v, stored %v", r.sent, r.storedIDs())
			}
			if _, ok := r.stored().state.Transcripts["claude:other"]; ok {
				t.Fatal("a second copy")
			}
		})
	}
}

func TestMoveStateOfADamagedOrStoppedCopy(t *testing.T) {
	r, ctx, data := newRealRig(t), context.Background(), t.TempDir()
	old := filepath.Join(data, "usage-state.json")
	write := func(body string) {
		if err := os.WriteFile(old, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := MoveState(ctx, data, r.db); err != nil || r.stateText() != "" {
		t.Fatalf("no old file: %v %s", err, r.stateText())
	}
	write(`{"backfilled":"2026-12-10T11:00:00Z","transcripts":{"claude:s-1":{}},"visorSeq":{"v":1}}`)
	r.refuse(captureKind)
	if err := MoveState(ctx, data, r.db); err == nil || r.stateText() != "" {
		t.Fatalf("a stopped copy leaves a part: %v %s", err, r.stateText())
	}
	r.exec("DROP TRIGGER stop")
	if err := MoveState(ctx, data, r.db); err != nil || len(r.stored().state.Transcripts) != 1 {
		t.Fatalf("the copy starts again: %v %s", err, r.stateText())
	}

	r, data = newRealRig(t), t.TempDir()
	old = filepath.Join(data, "usage-state.json")
	write(`{"transcripts":{`)
	if err := MoveState(ctx, data, r.db); err == nil {
		t.Fatal("a damaged file gives no error")
	}
	if err := MoveState(ctx, data, r.db); err != nil || r.stateText() != "" {
		t.Fatalf("one error only, and no state: %v %s", err, r.stateText())
	}
}

// A stop between the rows and the state leaves neither: the next start reads the file again.
func TestCaptureStopBetweenRowsAndState(t *testing.T) {
	r := newRealRig(t)
	at := now.Add(-time.Hour)
	r.write("-p/"+sess+".jsonl", at, line(sess, "m1", 5, at, "/x"), line(sess, "m2", 6, at, "/x"))
	r.refuse(transcriptKind)
	if err := r.start(); err == nil {
		t.Fatal("the start gives no error")
	}
	if ids := r.storedIDs(); len(ids) != 0 || len(r.stored().state.Transcripts) != 0 {
		t.Fatalf("rows without their state: %v %s", ids, r.stateText())
	}
	r.exec("DROP TRIGGER stop")
	for range 2 {
		if err := r.start(); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"claude:m1", "claude:m2"}
	if !slices.Equal(r.storedIDs(), want) || !slices.Equal(r.sent, want) || len(r.stored().state.Transcripts) != 1 {
		t.Fatalf("sent %v, stored %v", r.sent, r.storedIDs())
	}
}
