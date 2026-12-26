package fleet_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

var start = time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)

func fixture(t *testing.T, kind, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "contract", "fixtures", kind, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func storeOp(t *testing.T, name string) fleet.StoreOp {
	t.Helper()
	var op fleet.StoreOp
	if err := app.Decode(fixture(t, "store-op", name), &op); err != nil {
		t.Fatal(err)
	}
	return op
}

func hlc(ms int64, counter int, device string) string {
	return fmt.Sprintf("%015d-%06d-%s", ms, counter, device)
}

func openLog(t *testing.T, shapes fleet.Shapes) *fleet.Records {
	t.Helper()
	l, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), shapes, func() time.Time { return start })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func mustApply(t *testing.T, l *fleet.Records, ops ...fleet.StoreOp) fleet.StoreApplyResult {
	t.Helper()
	res, err := l.Apply(ops)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func mustPull(t *testing.T, l *fleet.Records, after, limit int) fleet.StorePull {
	t.Helper()
	p, err := l.Pull(after, limit)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func ids(ops []fleet.StoreOp) []string {
	out := []string{}
	for _, o := range ops {
		out = append(out, o.ID)
	}
	return out
}

func sameOps(t *testing.T, want, got []fleet.StoreOp) {
	t.Helper()
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(got)
	var x, y any
	_ = json.Unmarshal(a, &x)
	_ = json.Unmarshal(b, &y)
	if fmt.Sprint(x) != fmt.Sprint(y) {
		t.Fatalf("want %s\ngot  %s", a, b)
	}
}

// The tests below run the sequences of cloud/test/store.test.ts and expect the same answers.

func TestKeepsTheLastWrite(t *testing.T) {
	l := openLog(t, nil)
	a, b := storeOp(t, "conflict-a.json"), storeOp(t, "conflict-b.json")
	first := mustApply(t, l, b)
	sameOps(t, []fleet.StoreOp{b}, first.Accepted)
	if first.Head != 1 {
		t.Fatal(first.Head)
	}
	if res := mustApply(t, l, a); len(res.Accepted) != 0 || res.Head != 1 {
		t.Fatalf("an older hlc loses: %+v", res)
	}
	p := mustPull(t, l, 0, 0)
	if p.Cursor != 1 || p.More || p.Reset {
		t.Fatalf("%+v", p)
	}
	sameOps(t, []fleet.StoreOp{b}, p.Ops)
	if p := mustPull(t, l, 1, 0); len(p.Ops) != 0 || p.Cursor != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestPagesAndMovesTheCursor(t *testing.T) {
	l := openLog(t, nil)
	put := storeOp(t, "put.json")
	var list []fleet.StoreOp
	for i := 1; i <= 3; i++ {
		op := put
		op.ID, op.HLC = fmt.Sprintf("n%d", i), hlc(1_790_000_000_000+int64(i), 0, "mac")
		op.Record = json.RawMessage(strings.Replace(string(put.Record), `"id": "p1"`, fmt.Sprintf(`"id": "n%d"`, i), 1))
		list = append(list, op)
	}
	mustApply(t, l, list...)
	one := mustPull(t, l, 0, 2)
	if one.Cursor != 2 || !one.More || !slices.Equal(ids(one.Ops), []string{"n1", "n2"}) {
		t.Fatalf("%+v", one)
	}
	two := mustPull(t, l, 2, 2)
	if two.Cursor != 3 || two.More || !slices.Equal(ids(two.Ops), []string{"n3"}) {
		t.Fatalf("%+v", two)
	}
}

func TestRejectsBadBatches(t *testing.T) {
	put := storeOp(t, "put.json")
	del := storeOp(t, "delete.json")
	body := func(ops ...any) []byte { b, _ := json.Marshal(map[string]any{"ops": ops}); return b }
	with := func(f func(*fleet.StoreOp)) fleet.StoreOp { op := put; f(&op); return op }
	cases := []struct {
		name string
		body []byte
		want string
	}{
		{"schema", body(with(func(o *fleet.StoreOp) { o.Schema = 9 })), "unknown store schema 9"},
		{"local collection", body(with(func(o *fleet.StoreOp) { o.Collection = "snapshots" })), "ops[0]: snapshots does not sync"},
		{"hub only", body(with(func(o *fleet.StoreOp) { o.Collection = "work-orders" })), "ops[0]: only the hub writes work-orders"},
		{"delete with record", body(with(func(o *fleet.StoreOp) { o.Op = fleet.StoreDelete })), "ops[0]: a delete has no record"},
		{"put without record", body(with(func(o *fleet.StoreOp) { o.Record = nil })), "ops[0]: a put needs a record"},
		{"bad hlc", body(with(func(o *fleet.StoreOp) { o.HLC = "now" })), "ops[0].hlc: not a hybrid clock"},
		{"unknown field", []byte(`{"ops":[{"schema":2,"collection":"pins","id":"p","op":"delete","hlc":"` + del.HLC + `","device":"d","x":1}]}`), "unknown field"},
		{"too many", body(slices.Repeat([]any{del}, fleet.MaxOps+1)...), "ops must be an array of at most 100"},
		{"no ops", []byte(`{}`), "ops must be an array of at most 100"},
	}
	l := openLog(t, nil)
	for _, c := range cases {
		_, err := l.DecodeOps(c.body)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := l.DecodeOps(body(with(func(o *fleet.StoreOp) { o.Schema = 1 }), del)); err != nil {
		t.Fatal("the schema before is still good:", err)
	}
}

func TestPrunesTombstonesAndResets(t *testing.T) {
	l := openLog(t, nil)
	del := storeOp(t, "delete.json")
	del2 := del
	del2.ID = "p2"
	mustApply(t, l, storeOp(t, "conflict-a.json"), del, del2)
	if p := mustPull(t, l, 0, 0); len(p.Ops) != 3 {
		t.Fatalf("%+v", p)
	}
	if err := l.Prune(start.Add(fleet.TombstoneTTL - time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p := mustPull(t, l, 1, 0); p.Reset || len(p.Ops) != 2 {
		t.Fatalf("a young tombstone stays: %+v", p)
	}
	if err := l.Prune(start.Add(fleet.TombstoneTTL + 24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	fresh := mustPull(t, l, 0, 0)
	if fresh.Reset || !slices.Equal(ids(fresh.Ops), []string{"n1"}) || fresh.Cursor != 3 {
		t.Fatalf("a read from the start is no reset: %+v", fresh)
	}
	behind := mustPull(t, l, 1, 0)
	if !behind.Reset || !slices.Equal(ids(behind.Ops), []string{"n1"}) || behind.Cursor != 3 {
		t.Fatalf("%+v", behind)
	}
	if p := mustPull(t, l, 3, 0); p.Reset || len(p.Ops) != 0 {
		t.Fatalf("a client at the head gets no reset: %+v", p)
	}
	if l.Head() != 3 {
		t.Fatal("seq never goes back:", l.Head())
	}
	if n, err := l.LogRows(); err != nil || n != 1 {
		t.Fatal("the log keeps only the rows of live records:", n, err)
	}
	// The next write gets seq 4, not a used number.
	op := storeOp(t, "put.json")
	op.ID = "p3"
	if res := mustApply(t, l, op); res.Head != 4 {
		t.Fatal(res.Head)
	}
}

func TestHLCOrder(t *testing.T) {
	l := openLog(t, nil)
	put := storeOp(t, "put.json")
	at := func(ms int64, counter int, device string) fleet.StoreOp {
		op := put
		op.HLC = hlc(ms, counter, device)
		return op
	}
	steps := []struct {
		op   fleet.StoreOp
		wins bool
	}{
		{at(1000, 0, "mac"), true},
		{at(1000, 0, "mac"), false}, // the same stamp loses
		{at(999, 9, "phone"), false},
		{at(1000, 1, "phone"), true}, // the counter breaks a tie of the time
		{at(1000, 1, "zz"), true},    // the device breaks a tie of the counter
		{fleet.StoreOp{Schema: 2, Collection: "pins", ID: "p1", Op: fleet.StoreDelete, HLC: hlc(2000, 0, "mac"), Device: "mac"}, true},
		{at(1500, 0, "mac"), false}, // a late put does not undo a newer delete
	}
	for i, s := range steps {
		if got := len(mustApply(t, l, s.op).Accepted) == 1; got != s.wins {
			t.Fatalf("step %d: wins %v", i, got)
		}
	}
	p := mustPull(t, l, 0, 0)
	if len(p.Ops) != 1 || p.Ops[0].Op != fleet.StoreDelete || p.Ops[0].Record != nil || p.Cursor != 4 {
		t.Fatalf("%+v", p)
	}
}

func TestReopenKeepsTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	l, err := fleet.Open(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, l, storeOp(t, "put.json"))
	l.Close()
	l, err = fleet.Open(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.Head() != 1 || len(mustPull(t, l, 0, 0).Ops) != 1 {
		t.Fatal("lost the log")
	}
}

func TestOpenMakesTheFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "share", "oversire")
	l, err := fleet.Open(filepath.Join(dir, "store.db"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if st, err := os.Stat(dir); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o700) {
		t.Fatalf("folder: %v %v", st, err)
	}
}

func TestRecordAndOnApply(t *testing.T) {
	l := openLog(t, nil)
	var got []fleet.StoreOp
	var order []string
	l.OnApply(func(ops []fleet.StoreOp, _ int) { got, order = append(got, ops...), append(order, "first") })
	l.OnApply(func([]fleet.StoreOp, int) { order = append(order, "second") })
	put := fleet.StoreOp{Schema: 2, Collection: "agents", ID: "claude", Op: fleet.StorePut, Record: json.RawMessage(`{"name":"claude","runsOn":["mba"]}`),
		HLC: hlc(1000, 0, "mac"), Device: "mac"}
	mustApply(t, l, put)
	if rec, ok, err := l.Record("agents", "claude"); !ok || err != nil || !strings.Contains(string(rec), `"runsOn":["mba"]`) {
		t.Fatalf("record = %s %v %v", rec, ok, err)
	}
	del := fleet.StoreOp{Schema: 2, Collection: "agents", ID: "claude", Op: fleet.StoreDelete, HLC: hlc(2000, 0, "mac"), Device: "mac"}
	mustApply(t, l, del)
	mustApply(t, l, put) // older: not accepted, no call
	if _, ok, err := l.Record("agents", "claude"); ok || err != nil {
		t.Fatalf("a tombstone gives a record: %v %v", ok, err)
	}
	if _, ok, _ := l.Record("agents", "nope"); ok {
		t.Fatal("a missing record")
	}
	if len(got) != 2 || got[1].Op != fleet.StoreDelete || !slices.Equal(order, []string{"first", "second", "first", "second"}) {
		t.Fatalf("on apply = %+v %v", got, order)
	}
}

func TestRecordsGivesPuts(t *testing.T) {
	l := openLog(t, nil)
	put := func(c, id string, ms int64) fleet.StoreOp {
		return fleet.StoreOp{Schema: 2, Collection: c, ID: id, Op: fleet.StorePut, Record: json.RawMessage(`{"key":"` + id + `"}`),
			HLC: hlc(ms, 0, "mac"), Device: "mac"}
	}
	mustApply(t, l, put("worktree-bindings", "X-1", 1000), put("worktree-bindings", "X-2", 1000), put("agents", "X-3", 1000))
	mustApply(t, l, fleet.StoreOp{Schema: 2, Collection: "worktree-bindings", ID: "X-2", Op: fleet.StoreDelete, HLC: hlc(2000, 0, "mac"), Device: "mac"})
	recs, err := l.Records("worktree-bindings")
	if err != nil || len(recs) != 1 || string(recs["X-1"]) != `{"key":"X-1"}` {
		t.Fatalf("records = %v %v", recs, err)
	}
	// The log keeps the collection after a read. The map belongs to the caller, and a later write shows.
	clear(recs)
	mustApply(t, l, put("worktree-bindings", "X-3", 1000), put("worktree-bindings", "X-1", 500)) // X-1 is older
	mustApply(t, l, fleet.StoreOp{Schema: 2, Collection: "worktree-bindings", ID: "X-1", Op: fleet.StoreDelete, HLC: hlc(3000, 0, "mac"), Device: "mac"})
	if recs, err = l.Records("worktree-bindings"); err != nil || len(recs) != 1 || string(recs["X-3"]) != `{"key":"X-3"}` {
		t.Fatalf("records after a read = %v %v", recs, err)
	}
}

func TestApplyHeadIsTheLastSeq(t *testing.T) {
	l := openLog(t, nil)
	put := func(id string, ms int64) fleet.StoreOp {
		return fleet.StoreOp{Schema: 1, Collection: "c", ID: id, Op: fleet.StorePut, Record: json.RawMessage(`{}`), HLC: hlc(ms, 0, "d1"), Device: "d1"}
	}
	res := mustApply(t, l, put("a", 100), put("b", 101), put("c", 102))
	if len(res.Accepted) != 3 || res.Head != 3 || l.Head() != 3 {
		t.Fatalf("head %d, stored %d, accepted %d", res.Head, l.Head(), len(res.Accepted))
	}
	res = mustApply(t, l, put("a", 50))
	if len(res.Accepted) != 0 || res.Head != 3 || l.Head() != 3 {
		t.Fatalf("an old op: %+v, stored %d", res, l.Head())
	}
}
