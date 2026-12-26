package server_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
)

var start = time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)

const clock1 = "000000000000001-000000-mac"

func fixture(t *testing.T, kind, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "contract", "fixtures", kind, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// decode reads the body of POST /v1/store/ops with the record rules of RecordShapes.
func decode(t *testing.T, body []byte) ([]fleet.StoreOp, error) {
	t.Helper()
	l, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), server.RecordShapes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.DecodeOps(body)
}

// check decodes one put of record.
func check(t *testing.T, collection string, record []byte) error {
	t.Helper()
	op := fleet.StoreOp{Schema: 2, Collection: collection, ID: "x", Op: fleet.StorePut, Record: record, HLC: clock1, Device: "mac"}
	body, err := json.Marshal(map[string]any{"ops": []fleet.StoreOp{op}})
	if err != nil {
		return err
	}
	_, err = decode(t, body)
	return err
}

func TestShapeRefusesABadRecord(t *testing.T) {
	var patch, bind map[string]any
	if err := json.Unmarshal(fixture(t, "suggestion", "item-patch.json"), &patch); err != nil {
		t.Fatal(err)
	}
	patch["state"] = "maybe"
	bad, _ := json.Marshal(patch)
	if err := json.Unmarshal(fixture(t, "worktree-binding", "own.json"), &bind); err != nil {
		t.Fatal(err)
	}
	delete(bind, "machine")
	noMachine, _ := json.Marshal(bind)
	bind["machine"], bind["group"] = "mbp", "../out"
	dotDot, _ := json.Marshal(bind)

	for _, c := range []struct {
		name, collection string
		record           []byte
		want             string
	}{
		{"bad record", "suggestions", bad, "ops[0].record.state: not one of open, accepted, dismissed, expired, done, failed"},
		{"binding without machine", "worktree-bindings", noMachine, "ops[0].record.machine: missing"},
		{"binding group with ..", "worktree-bindings", dotDot, "ops[0].record.group: has a .. part"},
	} {
		if err := check(t, c.collection, c.record); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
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
		"queue-lane-state": "queue-lane-state", "read-mark": "read-marks",
	}
	for kind, collection := range kinds {
		paths, _ := filepath.Glob(filepath.Join("..", "..", "contract", "fixtures", kind, "*.json"))
		if len(paths) == 0 {
			t.Fatal("no fixtures for", kind)
		}
		for _, p := range paths {
			if strings.HasPrefix(filepath.Base(p), "v1-") {
				continue // a schema 1 record that the cloud does not accept now
			}
			rec, _ := os.ReadFile(p)
			if err := check(t, collection, rec); err != nil {
				t.Errorf("%s/%s: %v", kind, filepath.Base(p), err)
			}
		}
	}
}

func TestShapeAgentsNewFields(t *testing.T) {
	const base = `"name":"claude","env":[],"updatedAt":"2026-12-14T12:00:00Z"`
	if err := check(t, "agents", []byte(`{`+base+`,"account":"claude:btd","mode":"plan","flags":["--verbose","--add-dir ../docs"]}`)); err != nil {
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
		if err := check(t, "agents", []byte(`{`+base+`,`+extra+`}`)); err == nil {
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
	if err := check(t, "agent-accounts", []byte(good)); err != nil {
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
		if err := check(t, "agent-accounts", []byte(account(edit))); err == nil {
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
	if err := check(t, "rate-cards", []byte(card(row(nil)))); err != nil {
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
		if err := check(t, "rate-cards", []byte(rec)); err == nil {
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
	if err := check(t, "agent-prices", []byte(price(func(m map[string]any) { m["fee"] = 20.125 }))); err != nil {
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
		if err := check(t, "agent-prices", []byte(price(edit))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The collections of the queue and the read marks sync. Each record fixture passes, and the shapes refuse a bad record.
func TestShapeQueueAndReadMarks(t *testing.T) {
	put := func(collection, id string, record []byte) []byte {
		op := fleet.StoreOp{Schema: 2, Collection: collection, ID: id, Op: fleet.StorePut, Record: record, HLC: clock1, Device: "mac"}
		b, _ := json.Marshal(map[string]any{"ops": []fleet.StoreOp{op}})
		return b
	}
	for _, c := range []struct{ collection, id, kind, name string }{
		{"queue-autopilot", "plane/ocral/b1f0c2d4", "queue-autopilot", "on"},
		{"queue-autopilot-items", "OVERSIRE-1099", "queue-autopilot-item", "running-ship"},
		{"queue-autopilot-global", "all", "queue-autopilot-global", "paused"},
		{"read-marks", "OVERSIRE-1256", "read-mark", "read"},
	} {
		ops, err := decode(t, put(c.collection, c.id, fixture(t, c.kind, c.name+".json")))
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
		"mark no id":    {"read-marks", "OVERSIRE-1256", `{"readAt":"2026-12-23T09:00:00Z"}`, "id: missing"},
		"mark bad time": {"read-marks", "OVERSIRE-1256", `{"id":"OVERSIRE-1256","readAt":"today"}`, "readAt: not an ISO 8601 date-time"},
		"not a sync":    {"queue-autopilot-item", "OVERSIRE-1099", `{` + item + `,"state":"running"}`, "does not sync"},
	} {
		if _, err := decode(t, put(c.collection, c.id, []byte(c.record))); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}
