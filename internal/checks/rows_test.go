package checks_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

var rowContext = vendors.RowContext{Machine: "mba", Now: time.Date(2026, 10, 29, 16, 0, 0, 0, time.UTC)}

// checked gives the ids of the rows, after the check of each row against event-kinds.json.
func checked(t *testing.T, ds []event.Draft) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "contract", "schema", "event-kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Kinds []struct {
			Kind       string            `json:"kind"`
			ActorTypes []event.ActorType `json:"actorTypes"`
			Private    bool              `json:"private"`
			Payload    struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"payload"`
		} `json:"kinds"`
	}
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, d := range ds {
		if slices.Contains(ids, d.ID) {
			t.Errorf("%s: a repeated id", d.ID)
		}
		ids = append(ids, d.ID)
		var got map[string]any
		if err := json.Unmarshal(d.Payload, &got); err != nil {
			t.Fatalf("%s: payload %s", d.ID, d.Payload)
		}
		i := 0
		for i < len(cat.Kinds) && cat.Kinds[i].Kind != d.Kind {
			i++
		}
		if i == len(cat.Kinds) {
			t.Errorf("%s: %s is not in the catalog", d.ID, d.Kind)
			continue
		}
		k := cat.Kinds[i]
		if !slices.Contains(k.ActorTypes, d.ActorType) || k.Private != d.Private || utf8.RuneCountInString(d.Summary) > event.MaxSummary {
			t.Errorf("%s: actor type %s, private %v, summary %q", d.ID, d.ActorType, d.Private, d.Summary)
		}
		for name := range got {
			if _, ok := k.Payload.Properties[name]; !ok {
				t.Errorf("%s: payload field %s", d.ID, name)
			}
		}
		for _, name := range k.Payload.Required {
			if _, ok := got[name]; !ok {
				t.Errorf("%s: payload needs %s", d.ID, name)
			}
		}
	}
	return ids
}

func same(t *testing.T, name string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %v, want %v", name, got, want)
	}
}

func field(d event.Draft, key string) any {
	var p map[string]any
	_ = json.Unmarshal(d.Payload, &p) // checked reads each payload
	return p[key]
}

func ciRun(status, conclusion string, attempt int) checks.CIRun {
	return checks.CIRun{ID: "812", Name: "test", WorkflowName: "test", DisplayTitle: "Fix merge", Status: status, Conclusion: conclusion,
		HeadBranch: "oversire-374/fix", HeadSha: "9d1e07a2c0ffee", Number: 2243, CreatedAt: "2026-10-29T15:19:00Z",
		StartedAt: "2026-10-29T15:20:00Z", UpdatedAt: "2026-10-29T15:25:12Z", ActorLogin: "fritz", Attempt: attempt}
}

func release(n int, status, created, updated string) checks.CIRun {
	r := checks.CIRun{ID: strconv.Itoa(n) + "id", Name: "release", Number: n, Status: status, HeadBranch: "main", CreatedAt: created, UpdatedAt: updated, Attempt: 1}
	if status == "completed" {
		r.Conclusion = "success"
	}
	return r
}

func TestRunRows(t *testing.T) {
	queued := ciRun("queued", "", 2)
	queued.StartedAt = ""
	old := ciRun("completed", "success", 1)
	old.ID, old.UpdatedAt = "700", "2026-10-01T10:00:00Z"
	mark := func(attempt int) []vendors.VendorMark {
		return []vendors.VendorMark{{Kind: "run", ID: "812", Attempt: attempt, ActorType: event.ActorAgent, Actor: "codex", Via: "cli@mba"}}
	}
	for _, c := range []struct {
		name     string
		old, new []checks.CIRun
		marks    []vendors.VendorMark
		actor    string
		want     []string
	}{
		{"started", nil, []checks.CIRun{ciRun("in_progress", "", 1)}, nil, "github-actions", []string{"gha:812:1:started"}},
		{"failed", []checks.CIRun{ciRun("in_progress", "", 1)}, []checks.CIRun{ciRun("completed", "failure", 1)}, nil, "github-actions", []string{"gha:812:1:completed"}},
		{"no change", []checks.CIRun{ciRun("completed", "failure", 1)}, []checks.CIRun{ciRun("completed", "failure", 1)}, nil, "", nil},
		{"rerun", []checks.CIRun{ciRun("completed", "failure", 1)}, []checks.CIRun{queued}, nil, "fritz", []string{"gha:812:2:rerun", "gha:812:2:queued"}},
		{"rerun with a mark", nil, []checks.CIRun{queued}, mark(2), "codex", []string{"gha:812:2:rerun", "gha:812:2:queued"}},
		{"a mark of another attempt", nil, []checks.CIRun{queued}, mark(3), "fritz", []string{"gha:812:2:rerun", "gha:812:2:queued"}},
		{"a re-run of the daemon", nil, []checks.CIRun{queued}, []vendors.VendorMark{{Kind: "run", ID: "812", Attempt: 2, ActorType: event.ActorSystem, Actor: "flaky", Via: "daemon"}}, "flaky", []string{"gha:812:2:rerun", "gha:812:2:queued"}},
		{"cancelled and old", nil, []checks.CIRun{ciRun("completed", "cancelled", 1), old}, nil, "github-actions", []string{"gha:812:1:started", "gha:812:1:completed"}},
	} {
		rows := checks.RunRows(rowContext, "github-actions", "oversire/cli", c.old, c.new, c.marks, func(checks.CIRun) string { return "OVERSIRE-374" })
		same(t, c.name, checked(t, rows), c.want)
		if len(rows) > 0 && rows[0].Actor != c.actor {
			t.Errorf("%s: actor %s", c.name, rows[0].Actor)
		}
	}

	rows := checks.RunRows(rowContext, "github-actions", "oversire/cli", nil, []checks.CIRun{ciRun("completed", "failure", 1)}, nil, func(checks.CIRun) string { return "" })
	end := checks.WithFailures(rows[1], []checks.CIFailureView{{Job: "go test", Step: "TestMergePartialFail"}})
	if field(end, "durationSec") != 312.0 || end.Summary != "cli test #2243 failed: TestMergePartialFail" || len(checked(t, []event.Draft{end})) != 1 {
		t.Error(end.Summary, string(end.Payload))
	}

	at := vendors.RowContext{Machine: "mbp", Now: time.Date(2026, 12, 2, 17, 30, 0, 0, time.UTC)}
	none := func(checks.CIRun) string { return "" }
	stuck := func(runs ...checks.CIRun) []event.Draft {
		rows := checks.RunRows(at, "github-actions", "trebi-ai/trebi-ui", runs, runs, nil, none)
		checked(t, rows)
		return rows
	}
	superseded := stuck(release(136, "completed", "2026-12-02T17:17:00Z", "2026-12-02T17:24:00Z"),
		release(135, "queued", "2026-12-02T17:13:00Z", "2026-12-02T17:13:00Z"), release(134, "queued", "2026-12-02T16:58:00Z", "2026-12-02T16:58:00Z"))
	ids := checked(t, superseded)
	slices.Sort(ids)
	same(t, "superseded", ids, []string{"gha:134id:1:stuck", "gha:135id:1:stuck"})
	if long := stuck(release(7, "queued", "2026-12-02T16:00:00Z", "2026-12-02T16:00:00Z")); len(long) != 1 || long[0].Summary != "trebi-ui release #7 is stuck: queued 1 h" {
		t.Error("queued too long", long)
	}
	same(t, "queued under one hour", checked(t, stuck(release(7, "queued", "2026-12-02T17:00:00Z", "2026-12-02T17:00:00Z"))), nil)
}
