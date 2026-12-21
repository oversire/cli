package store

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

	"github.com/oversire/cli/wire"
)

var start = time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)

func fixture(t *testing.T, kind, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "contract", "fixtures", kind, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func storeOp(t *testing.T, name string) wire.StoreOp {
	t.Helper()
	var op wire.StoreOp
	if err := wire.Decode(fixture(t, "store-op", name), &op); err != nil {
		t.Fatal(err)
	}
	return op
}

func hlc(ms int64, counter int, device string) string {
	return fmt.Sprintf("%015d-%06d-%s", ms, counter, device)
}

func openLog(t *testing.T) *OpLog {
	t.Helper()
	l, err := Open(filepath.Join(t.TempDir(), "store.db"), func() time.Time { return start })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func mustApply(t *testing.T, l *OpLog, ops ...wire.StoreOp) wire.StoreApplyResult {
	t.Helper()
	res, err := l.Apply(ops)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func mustPull(t *testing.T, l *OpLog, after, limit int) wire.StorePull {
	t.Helper()
	p, err := l.Pull(after, limit)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func ids(ops []wire.StoreOp) []string {
	out := []string{}
	for _, o := range ops {
		out = append(out, o.ID)
	}
	return out
}

func sameOps(t *testing.T, want, got []wire.StoreOp) {
	t.Helper()
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(got)
	var x, y any
	json.Unmarshal(a, &x)
	json.Unmarshal(b, &y)
	if fmt.Sprint(x) != fmt.Sprint(y) {
		t.Fatalf("want %s\ngot  %s", a, b)
	}
}

// The tests below run the sequences of cloud/test/store.test.ts and expect the same answers.

func TestKeepsTheLastWrite(t *testing.T) {
	l := openLog(t)
	a, b := storeOp(t, "conflict-a.json"), storeOp(t, "conflict-b.json")
	first := mustApply(t, l, b)
	sameOps(t, []wire.StoreOp{b}, first.Accepted)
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
	sameOps(t, []wire.StoreOp{b}, p.Ops)
	if p := mustPull(t, l, 1, 0); len(p.Ops) != 0 || p.Cursor != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestPagesAndMovesTheCursor(t *testing.T) {
	l := openLog(t)
	put := storeOp(t, "put.json")
	var list []wire.StoreOp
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
	var patch map[string]any
	json.Unmarshal(fixture(t, "suggestion", "item-patch.json"), &patch)
	patch["state"] = "maybe"
	bad, _ := json.Marshal(patch)

	var bind map[string]any
	json.Unmarshal(fixture(t, "worktree-binding", "own.json"), &bind)
	delete(bind, "machine")
	noMachine, _ := json.Marshal(bind)
	bind["machine"], bind["group"] = "mbp", "../out"
	dotDot, _ := json.Marshal(bind)

	body := func(ops ...any) []byte { b, _ := json.Marshal(map[string]any{"ops": ops}); return b }
	with := func(f func(*wire.StoreOp)) wire.StoreOp { op := put; f(&op); return op }
	cases := []struct {
		name string
		body []byte
		want string
	}{
		{"schema", body(with(func(o *wire.StoreOp) { o.Schema = 9 })), "unknown store schema 9"},
		{"local collection", body(with(func(o *wire.StoreOp) { o.Collection = "queue-lane-state" })), "ops[0]: queue-lane-state does not sync"},
		{"hub only", body(with(func(o *wire.StoreOp) { o.Collection = "work-orders" })), "ops[0]: only the hub writes work-orders"},
		{"bad record", body(wire.StoreOp{Schema: 2, Collection: "suggestions", ID: "s", Op: wire.StorePut, Record: bad, HLC: put.HLC, Device: "mac"}),
			"ops[0].record.state: not one of open, accepted, dismissed, expired, done, failed"},
		{"binding without machine", body(wire.StoreOp{Schema: 2, Collection: "worktree-bindings", ID: "OVERSIRE-402", Op: wire.StorePut, Record: noMachine, HLC: put.HLC, Device: "mac"}),
			"ops[0].record.machine: missing"},
		{"binding group with ..", body(wire.StoreOp{Schema: 2, Collection: "worktree-bindings", ID: "OVERSIRE-402", Op: wire.StorePut, Record: dotDot, HLC: put.HLC, Device: "mac"}),
			"ops[0].record.group: has a .. part"},
		{"delete with record", body(with(func(o *wire.StoreOp) { o.Op = wire.StoreDelete })), "ops[0]: a delete has no record"},
		{"put without record", body(with(func(o *wire.StoreOp) { o.Record = nil })), "ops[0]: a put needs a record"},
		{"bad hlc", body(with(func(o *wire.StoreOp) { o.HLC = "now" })), "ops[0].hlc: not a hybrid clock"},
		{"unknown field", []byte(`{"ops":[{"schema":2,"collection":"pins","id":"p","op":"delete","hlc":"` + del.HLC + `","device":"d","x":1}]}`), "unknown field"},
		{"too many", body(slices.Repeat([]any{del}, MaxOps+1)...), "ops must be an array of at most 100"},
		{"no ops", []byte(`{}`), "ops must be an array of at most 100"},
	}
	for _, c := range cases {
		_, err := DecodeOps(c.body)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := DecodeOps(body(with(func(o *wire.StoreOp) { o.Schema = 1 }), del)); err != nil {
		t.Fatal("the schema before is still good:", err)
	}
}

func TestPrunesTombstonesAndResets(t *testing.T) {
	l := openLog(t)
	del := storeOp(t, "delete.json")
	del2 := del
	del2.ID = "p2"
	mustApply(t, l, storeOp(t, "conflict-a.json"), del, del2)
	if p := mustPull(t, l, 0, 0); len(p.Ops) != 3 {
		t.Fatalf("%+v", p)
	}
	if err := l.Prune(start.Add(TombstoneTTL - time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p := mustPull(t, l, 1, 0); p.Reset || len(p.Ops) != 2 {
		t.Fatalf("a young tombstone stays: %+v", p)
	}
	if err := l.Prune(start.Add(TombstoneTTL + 24*time.Hour)); err != nil {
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
	var n int
	l.db.QueryRow("SELECT COUNT(*) FROM ops").Scan(&n)
	if n != 1 {
		t.Fatal("the log keeps only the rows of live records:", n)
	}
	// The next write gets seq 4, not a used number.
	op := storeOp(t, "put.json")
	op.ID = "p3"
	if res := mustApply(t, l, op); res.Head != 4 {
		t.Fatal(res.Head)
	}
}

func TestHLCOrder(t *testing.T) {
	l := openLog(t)
	put := storeOp(t, "put.json")
	at := func(ms int64, counter int, device string) wire.StoreOp {
		op := put
		op.HLC = hlc(ms, counter, device)
		return op
	}
	steps := []struct {
		op   wire.StoreOp
		wins bool
	}{
		{at(1000, 0, "mac"), true},
		{at(1000, 0, "mac"), false}, // the same stamp loses
		{at(999, 9, "phone"), false},
		{at(1000, 1, "phone"), true}, // the counter breaks a tie of the time
		{at(1000, 1, "zz"), true},    // the device breaks a tie of the counter
		{wire.StoreOp{Schema: 2, Collection: "pins", ID: "p1", Op: wire.StoreDelete, HLC: hlc(2000, 0, "mac"), Device: "mac"}, true},
		{at(1500, 0, "mac"), false}, // a late put does not undo a newer delete
	}
	for i, s := range steps {
		if got := len(mustApply(t, l, s.op).Accepted) == 1; got != s.wins {
			t.Fatalf("step %d: wins %v", i, got)
		}
	}
	p := mustPull(t, l, 0, 0)
	if len(p.Ops) != 1 || p.Ops[0].Op != wire.StoreDelete || p.Ops[0].Record != nil || p.Cursor != 4 {
		t.Fatalf("%+v", p)
	}
}

func TestReopenKeepsTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	l, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, l, storeOp(t, "put.json"))
	l.Close()
	l, err = Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.Head() != 1 || len(mustPull(t, l, 0, 0).Ops) != 1 {
		t.Fatal("lost the log")
	}
}

// Each record fixture of a synced collection passes the record rules, like the decoders of the cloud.
func TestRecordFixturesPass(t *testing.T) {
	kinds := map[string]string{
		"suggestion": "suggestions", "memory-entry": "memory", "job": "jobs", "item-areas": "item-areas", "planner-settings": "planner-settings",
		"area-catalog": "area-catalog", "area-candidates": "area-candidates", "changed-paths": "changed-paths", "pin": "pins", "note": "notes",
		"snooze": "snoozes", "queue-lane": "queue-lanes", "agent-link": "agent-links", "ignored-failure": "ignored-failures",
		"queue-trigger": "queue-triggers", "ai-output": "ai-outputs", "agent-def": "agents", "agent-account-def": "agent-accounts",
		"worktree-binding": "worktree-bindings", "rate-card": "rate-cards", "account-pricing": "agent-prices",
		"queue-autopilot": "queue-autopilot", "queue-autopilot-item": "queue-autopilot-items", "queue-autopilot-global": "queue-autopilot-global",
	}
	for kind, collection := range kinds {
		paths, _ := filepath.Glob(filepath.Join("..", "contract", "fixtures", kind, "*.json"))
		if len(paths) == 0 {
			t.Fatal("no fixtures for", kind)
		}
		for _, p := range paths {
			if strings.HasPrefix(filepath.Base(p), "v1-") {
				continue // a schema 1 record that the cloud does not accept now
			}
			rec, _ := os.ReadFile(p)
			op := wire.StoreOp{Schema: 2, Collection: collection, ID: "x", Op: wire.StorePut, Record: rec, HLC: hlc(1, 0, "mac"), Device: "mac"}
			if err := check(op, "op"); err != nil {
				t.Errorf("%s/%s: %v", kind, filepath.Base(p), err)
			}
		}
	}
}

func TestOpenMakesTheFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "share", "oversire")
	l, err := Open(filepath.Join(dir, "store.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if st, err := os.Stat(dir); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o700) {
		t.Fatalf("folder: %v %v", st, err)
	}
}

func TestRecordAndOnApply(t *testing.T) {
	l := openLog(t)
	var got []wire.StoreOp
	l.OnApply(func(ops []wire.StoreOp) { got = append(got, ops...) })
	put := wire.StoreOp{Schema: 2, Collection: "agents", ID: "claude", Op: wire.StorePut, Record: json.RawMessage(`{"name":"claude","runsOn":["mba"]}`),
		HLC: hlc(1000, 0, "mac"), Device: "mac"}
	mustApply(t, l, put)
	if rec, ok, err := l.Record("agents", "claude"); !ok || err != nil || !strings.Contains(string(rec), `"runsOn":["mba"]`) {
		t.Fatalf("record = %s %v %v", rec, ok, err)
	}
	del := wire.StoreOp{Schema: 2, Collection: "agents", ID: "claude", Op: wire.StoreDelete, HLC: hlc(2000, 0, "mac"), Device: "mac"}
	mustApply(t, l, del)
	mustApply(t, l, put) // older: not accepted, no call
	if _, ok, err := l.Record("agents", "claude"); ok || err != nil {
		t.Fatalf("a tombstone gives a record: %v %v", ok, err)
	}
	if _, ok, _ := l.Record("agents", "nope"); ok {
		t.Fatal("a missing record")
	}
	if len(got) != 2 || got[1].Op != wire.StoreDelete {
		t.Fatalf("on apply = %+v", got)
	}
}

func TestRecordsGivesPuts(t *testing.T) {
	l := openLog(t)
	put := func(c, id string, ms int64) wire.StoreOp {
		return wire.StoreOp{Schema: 2, Collection: c, ID: id, Op: wire.StorePut, Record: json.RawMessage(`{"key":"` + id + `"}`),
			HLC: hlc(ms, 0, "mac"), Device: "mac"}
	}
	mustApply(t, l, put("worktree-bindings", "X-1", 1000), put("worktree-bindings", "X-2", 1000), put("agents", "X-3", 1000))
	mustApply(t, l, wire.StoreOp{Schema: 2, Collection: "worktree-bindings", ID: "X-2", Op: wire.StoreDelete, HLC: hlc(2000, 0, "mac"), Device: "mac"})
	recs, err := l.Records("worktree-bindings")
	if err != nil || len(recs) != 1 || string(recs["X-1"]) != `{"key":"X-1"}` {
		t.Fatalf("records = %v %v", recs, err)
	}
}

func TestApplyHeadIsTheLastSeq(t *testing.T) {
	l := openLog(t)
	put := func(id string, ms int64) wire.StoreOp {
		return wire.StoreOp{Schema: 1, Collection: "c", ID: id, Op: wire.StorePut, Record: json.RawMessage(`{}`), HLC: hlc(ms, 0, "d1"), Device: "d1"}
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

func agentPut(t *testing.T, collection string, record string) error {
	t.Helper()
	op := wire.StoreOp{Schema: 2, Collection: collection, ID: "x", Op: wire.StorePut, Record: json.RawMessage(record), HLC: hlc(1, 0, "mac"), Device: "mac"}
	return check(op, "op")
}

func TestShapeAgentsNewFields(t *testing.T) {
	const base = `"name":"claude","env":[],"updatedAt":"2026-12-14T12:00:00Z"`
	if err := agentPut(t, "agents", `{`+base+`,"account":"claude:btd","mode":"plan","flags":["--verbose","--add-dir ../docs"]}`); err != nil {
		t.Fatal(err)
	}
	for name, extra := range map[string]string{
		"bad mode":         `"mode":"yolo"`,
		"account no colon": `"account":"claude"`,
		"flag operator":    `"flags":["a;b"]`,
		"empty flag":       `"flags":[""]`,
		"21 flags":         `"flags":[` + strings.TrimSuffix(strings.Repeat(`"-v",`, 21), ",") + `]`,
		"unknown field":    `"price":1`,
	} {
		if err := agentPut(t, "agents", `{`+base+`,`+extra+`}`); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestShapeAgentAccounts(t *testing.T) {
	account := func(edit func(map[string]any)) string {
		m := map[string]any{"id": "claude:btd", "harness": "claude", "provider": "anthropic", "login": "oauth", "secretKey": "CLAUDE_CODE_OAUTH_TOKEN",
			"env": []any{}, "updatedAt": "2026-12-14T12:00:00Z"}
		edit(m)
		b, _ := json.Marshal(m)
		return string(b)
	}
	good := account(func(m map[string]any) {
		m["baseUrl"], m["models"], m["machines"] = "https://api.z.ai/api/anthropic", map[string]any{"opus": "m"}, []any{"mbp"}
	})
	if err := agentPut(t, "agent-accounts", good); err != nil {
		t.Fatal(err)
	}
	secretRows := make([]any, 33)
	for i := range secretRows {
		secretRows[i] = map[string]any{"key": "A", "secret": true}
	}
	for name, edit := range map[string]func(map[string]any){
		"unknown field":    func(m map[string]any) { m["price"] = 1 },
		"bad provider":     func(m map[string]any) { m["provider"] = "acme" },
		"bad login":        func(m map[string]any) { m["login"] = "token" },
		"no colon in id":   func(m map[string]any) { m["id"] = "claude" },
		"http public host": func(m map[string]any) { m["baseUrl"] = "http://api.example.com" },
		"bad model alias":  func(m map[string]any) { m["models"] = map[string]any{"tiny": "m"} },
		"empty model":      func(m map[string]any) { m["models"] = map[string]any{"opus": ""} },
		"33 env rows":      func(m map[string]any) { m["env"] = secretRows },
		"bad secret key":   func(m map[string]any) { m["secretKey"] = "1X" },
		"no env":           func(m map[string]any) { delete(m, "env") },
	} {
		if err := agentPut(t, "agent-accounts", account(edit)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestShapeRateCards(t *testing.T) {
	row := func(edit func(map[string]any)) map[string]any {
		m := map[string]any{"model": "glm-5.3", "validFrom": "2026-11-01", "input": 0.125, "output": 2.2, "write5m": 0, "write1h": 0, "cacheRead": 0.11}
		if edit != nil {
			edit(m)
		}
		return m
	}
	card := func(rows ...map[string]any) string {
		b, _ := json.Marshal(map[string]any{"id": "zai", "name": "Z.ai", "discountPct": 10, "rows": rows, "updatedAt": "2026-12-14T12:00:00Z"})
		return string(b)
	}
	if err := agentPut(t, "rate-cards", card(row(nil))); err != nil {
		t.Fatal(err)
	}
	for name, rec := range map[string]string{
		"unknown field":    strings.Replace(card(row(nil)), `"name"`, `"fee":1,"name"`, 1),
		"negative price":   card(row(func(m map[string]any) { m["input"] = -1 })),
		"7 decimals":       card(row(func(m map[string]any) { m["input"] = 0.1234567 })),
		"price over limit": card(row(func(m map[string]any) { m["output"] = 10001 })),
		"bad day":          card(row(func(m map[string]any) { m["validFrom"] = "2026-13-01" })),
		"no model":         card(row(func(m map[string]any) { m["model"] = "" })),
		"row field":        card(row(func(m map[string]any) { m["extra"] = 1 })),
		"bad id":           strings.Replace(card(row(nil)), `"zai"`, `"Z ai"`, 1),
		"discount over":    strings.Replace(card(row(nil)), `"discountPct":10`, `"discountPct":101`, 1),
	} {
		if err := agentPut(t, "rate-cards", rec); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestShapeAgentPrices(t *testing.T) {
	price := func(edit func(map[string]any)) string {
		m := map[string]any{"account": "claude:personal", "kind": "subscription", "fee": 200, "period": "monthly", "renewDay": 3,
			"weighCard": "anthropic-api", "updatedAt": "2026-12-14T12:00:00Z"}
		edit(m)
		b, _ := json.Marshal(m)
		return string(b)
	}
	if err := agentPut(t, "agent-prices", price(func(m map[string]any) { m["fee"] = 20.125 })); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(map[string]any){
		"unknown field":  func(m map[string]any) { m["currency"] = "EUR" },
		"bad kind":       func(m map[string]any) { m["kind"] = "free" },
		"zero fee":       func(m map[string]any) { m["fee"] = 0 },
		"negative fee":   func(m map[string]any) { m["fee"] = -5 },
		"7 decimals":     func(m map[string]any) { m["fee"] = 1.0000001 },
		"bad period":     func(m map[string]any) { m["period"] = "weekly" },
		"renew day 32":   func(m map[string]any) { m["renewDay"] = 32 },
		"renew month 13": func(m map[string]any) { m["renewMonth"] = 13 },
		"fraction day":   func(m map[string]any) { m["renewDay"] = 1.5 },
		"bad account":    func(m map[string]any) { m["account"] = "claude" },
		"bad card id":    func(m map[string]any) { m["card"] = "Z.ai" },
		"discount 101":   func(m map[string]any) { m["discountPct"] = 101 },
	} {
		if err := agentPut(t, "agent-prices", price(edit)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// OVERSIRE-1098: the three autopilot collections sync. Each record fixture passes, and the shapes refuse a bad record.
func TestShapeQueueAutopilot(t *testing.T) {
	put := func(collection, id string, record []byte) []byte {
		op := wire.StoreOp{Schema: 2, Collection: collection, ID: id, Op: wire.StorePut, Record: record, HLC: hlc(1, 0, "mac"), Device: "mac"}
		b, _ := json.Marshal(map[string]any{"ops": []wire.StoreOp{op}})
		return b
	}
	for _, c := range []struct{ collection, id, kind, name string }{
		{"queue-autopilot", "plane/ocral/b1f0c2d4", "queue-autopilot", "on"},
		{"queue-autopilot-items", "OVERSIRE-1099", "queue-autopilot-item", "running-ship"},
		{"queue-autopilot-global", "all", "queue-autopilot-global", "paused"},
	} {
		ops, err := DecodeOps(put(c.collection, c.id, fixture(t, c.kind, c.name+".json")))
		if err != nil || len(ops) != 1 || ops[0].Collection != c.collection {
			t.Errorf("%s: %v (%d ops)", c.collection, err, len(ops))
		}
	}
	const item = `"key":"OVERSIRE-1099","project":"plane/ocral/b1f0c2d4","step":"ship","startedAt":"2026-12-21T09:14:00Z","updatedAt":"2026-12-21T09:14:00Z"`
	for name, c := range map[string]struct{ collection, id, record, want string }{
		"bad mode":      {"queue-autopilot", "plane/ocral/b1f0c2d4", `{"project":"plane/ocral/b1f0c2d4","identifier":"OVERSIRE","mode":"auto","updatedAt":"2026-12-21T09:12:00Z"}`, "mode: not one of on, off"},
		"bad plans":     {"queue-autopilot", "plane/ocral/b1f0c2d4", `{"project":"plane/ocral/b1f0c2d4","identifier":"OVERSIRE","mode":"on","plans":"always","updatedAt":"2026-12-21T09:12:00Z"}`, "plans: not one of auto, review"},
		"no updatedAt":  {"queue-autopilot", "plane/ocral/b1f0c2d4", `{"project":"plane/ocral/b1f0c2d4","identifier":"OVERSIRE","mode":"on"}`, "updatedAt: missing"},
		"bad id":        {"queue-autopilot-global", "x", `{"id":"x","updatedAt":"2026-12-21T09:12:00Z"}`, "id: not one of all"},
		"bad date":      {"queue-autopilot-global", "all", `{"id":"all","pausedUntil":"tomorrow","updatedAt":"2026-12-21T09:12:00Z"}`, "pausedUntil: not an ISO 8601 date-time"},
		"bad state":     {"queue-autopilot-items", "OVERSIRE-1099", `{` + item + `,"state":"done"}`, "state: not one of running, waits, stopped, merged, skipped"},
		"bad step":      {"queue-autopilot-items", "OVERSIRE-1099", `{"key":"OVERSIRE-1099","project":"plane/ocral/b1f0c2d4","step":"close","state":"running","startedAt":"2026-12-21T09:14:00Z","updatedAt":"2026-12-21T09:14:00Z"}`, "step: not one of plan, ship, merge"},
		"empty stop":    {"queue-autopilot-items", "OVERSIRE-1099", `{` + item + `,"state":"stopped","stop":""}`, "stop: empty"},
		"long note":     {"queue-autopilot-items", "OVERSIRE-1099", `{` + item + `,"state":"stopped","note":"` + strings.Repeat("é", 201) + `"}`, "note: not 0 to 200 characters"},
		"unknown field": {"queue-autopilot-items", "OVERSIRE-1099", `{` + item + `,"state":"running","agent":"claude"}`, "agent: unknown field"},
		"not a sync":    {"queue-autopilot-item", "OVERSIRE-1099", `{` + item + `,"state":"running"}`, "does not sync"},
	} {
		if _, err := DecodeOps(put(c.collection, c.id, []byte(c.record))); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

func TestNextHLC(t *testing.T) {
	l := openLog(t)
	ms := start.UnixMilli()
	got, err := l.NextHLC("agents", "a", "dev")
	if err != nil || got != hlc(ms, 0, "dev") {
		t.Fatalf("empty = %q %v", got, err)
	}
	// A record from a device with a fast clock: the next write goes after it.
	mustApply(t, l, wire.StoreOp{Schema: 2, Collection: "agents", ID: "a", Op: wire.StorePut, HLC: hlc(ms+5000, 3, "app"), Device: "app",
		Record: json.RawMessage(`{"name":"a","env":[],"updatedAt":"2026-11-02T10:00:00Z"}`)})
	got, _ = l.NextHLC("agents", "a", "dev")
	if got != hlc(ms+5000, 4, "dev") {
		t.Fatalf("after a fast clock = %q", got)
	}
	res := mustApply(t, l, wire.StoreOp{Schema: 2, Collection: "agents", ID: "a", Op: wire.StoreDelete, HLC: got, Device: "dev"})
	if len(res.Accepted) != 1 {
		t.Fatal("the next clock did not win")
	}
	// A tombstone counts too.
	if next, _ := l.NextHLC("agents", "a", "dev"); next != hlc(ms+5000, 5, "dev") {
		t.Fatalf("after a tombstone = %q", next)
	}
}

func TestCheckOp(t *testing.T) {
	op := wire.StoreOp{Schema: 2, Collection: "agent-accounts", ID: "claude:btd", Op: wire.StorePut, HLC: hlc(1, 0, "d"), Device: "d",
		Record: json.RawMessage(`{"id":"claude:btd","harness":"claude","provider":"anthropic","login":"subscription","env":[],"updatedAt":"2026-11-02T10:00:00Z"}`)}
	if err := CheckOp(op); err != nil {
		t.Fatal(err)
	}
	op.Record = json.RawMessage(`{"id":"btd","harness":"claude","provider":"anthropic","login":"subscription","env":[],"updatedAt":"2026-11-02T10:00:00Z"}`)
	if err := CheckOp(op); err == nil {
		t.Fatal("a bad account id passed")
	}
}
