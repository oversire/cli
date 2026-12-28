package poll_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

var (
	at    = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	nanos = time.Date(2026, 11, 21, 12, 0, 0, 123456789, time.FixedZone("", 3600))
	ref   = session.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "ws"}, ID: "p1"}
	proj  = source.Project{Ref: ref, Identifier: "ENG", Title: "Engine", URL: "https://plane.test/ws/p1"}
	// The types of the adapters give empty lists, not nil.
	bare = source.Item{ID: "i1", Key: "ENG-1", Title: "Bare", URL: "https://plane.test/i1", Fields: map[string]string{},
		Assignees: []string{}, Labels: []string{}, UpdatedAt: at, ActivityAt: at}
)

// bodies are the bodies that TestBodiesMatchFixtures compares. The fixture <name>.json is the body of the app.
func bodies() map[string]any {
	full := bare
	full.ID, full.Body, full.UpdatedAt, full.CreatedAt, full.CommentsAt = "i2", "Text <b> & more", nanos, at, nanos
	full.LastComment = &source.Comment{ID: "c1", Author: "ann", CreatedAt: nanos, URL: "https://plane.test/c1"}
	full.Fields, full.Assignees = map[string]string{"Priority": "high"}, []string{"ann"}
	state := []source.StatusOption{{ID: "s1", Name: "Todo", Color: "#fff", Group: "unstarted"}}
	read := source.TrackerRead{Summary: proj, StatusOptions: state, Items: []source.Item{}, FetchedAt: nanos}
	on := read
	on.Index, on.Intake, on.Epics = []source.ItemStub{}, []source.IntakeItem{}, []source.Epic{}
	pr := code.ChangeRequest{Number: 7, Title: "ENG-1 fix", State: "OPEN", Author: code.ChangeAuthor{Login: "ann"},
		HeadRefName: "eng-1", BaseRefName: "main", URL: "https://code.test/7", CreatedAt: "2026-11-20T10:00:00Z",
		UpdatedAt: "2026-11-21T10:00:00Z", Labels: []code.ChangeLabel{}}
	merged := pr
	merged.Number, merged.State, merged.MergeSHA = 6, "MERGED", "abc"
	return map[string]any{
		"item-no-body":              bare,
		"item-nanoseconds":          full,
		"project-no-epics":          source.ProjectSnapshot{TrackerRead: read, Fields: []source.Field{{ID: "state", Name: "Status", Options: state}}},
		"project-empty-lists":       source.ProjectSnapshot{TrackerRead: on, Fields: []source.Field{}, Me: "ann", MeID: "u1"},
		"runs-empty":                checks.CIRunsDoc{Runs: []checks.CIRun{}},
		"runs-one":                  checks.CIRunsDoc{Runs: []checks.CIRun{{ID: "1", Name: "CI", DisplayTitle: "Fix", Status: "queued", HeadBranch: "main", HeadSha: "a", Event: "push", URL: "https://code.test/r/1", UpdatedAt: "2026-11-21T10:00:00Z", CreatedAt: "2026-11-21T10:00:00Z", Number: 1}}},
		"prs-ended":                 poll.PRs{PRs: []code.ChangeRequest{pr}, Ended: []code.ChangeRequest{merged}},
		"activity-status":           source.NewActivityEntry("plane/ws/p1", "i1", source.ItemChange{Kind: "status", From: "Todo", To: "Done"}, "ann", "https://plane.test/i1", nanos),
		"activity-added":            source.NewActivityEntry("plane/ws/p1", "i1", source.ItemChange{Kind: "added"}, "", "https://plane.test/i1", at),
		"ci-jobs-job-with-no-steps": checks.CIJobsDoc{Repo: "o/r", Run: "1", Attempt: 1, Status: "in_progress", HeadSha: "a", HeadBranch: "main", Event: "push", URL: "https://code.test/r/1", Jobs: []checks.CIJob{{ID: "9", Name: "build", Status: "queued"}}, Failures: []checks.CIFailureView{}, FetchedAt: nanos},
	}
}

// normal makes two bodies compare as decoded values: a time as an instant in milliseconds, and no empty text.
func normal(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if e == "" {
				delete(x, k)
			} else {
				x[k] = normal(e)
			}
		}
	case []any:
		for i, e := range x {
			x[i] = normal(e)
		}
	case string:
		if t, err := time.Parse(time.RFC3339Nano, x); err == nil {
			return t.UnixMilli()
		}
	}
	return v
}

func decoded(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return normal(v)
}

func TestBodiesMatchFixtures(t *testing.T) {
	r := newRig(t, nil)
	for name, value := range bodies() {
		if err := r.book.Write(t.Context(), []ci.Doc{{Kind: "tracker.project", ID: name, Body: value}}); err != nil {
			t.Fatal(err)
		}
		got, _ := body[json.RawMessage](r, "tracker.project", name)
		want, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "fixtures", "mirror-body", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decoded(t, got), decoded(t, want)) {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
}
