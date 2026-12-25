package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReviewFixtures(t *testing.T) {
	roundTrip[ReviewsPage](t, "reviews-page")
	roundTrip[ReviewDetail](t, "review-detail")
	roundTrip[BackfillRequest](t, "backfill-request")
	roundTrip[BackfillResult](t, "backfill-result")
	roundTrip[FileDiff](t, "file-diff")
	roundTrip[CommentDraft](t, "comment-draft")
	roundTrip[CommentEdit](t, "comment-edit")
	roundTrip[CommentReply](t, "comment-reply")
	roundTrip[ViewedMark](t, "viewed-mark")
	roundTrip[SubmitReview](t, "submit-review")
	roundTrip[ReviewRound](t, "review-round")
	roundTrip[ReviewReady](t, "review-ready")
	roundTrip[MergeRequest](t, "merge-request")
	roundTrip[MergeResult](t, "merge-result")
	roundTrip[PlanDoc](t, "plan-doc")
	roundTrip[ReviewEvent](t, "review-event")
	roundTrip[PRUpdate](t, "pr-update")
	roundTrip[PRUpdateResult](t, "pr-update-result")
	roundTrip[ReviewLinks](t, "review-links")
}

func TestMergeCallerFind(t *testing.T) {
	book := []DaemonSession{
		{ID: "p-7", HarnessSession: "h1"},
		{ID: "v-1", HarnessSession: "h0"},
		{ID: "cli:h2", HarnessSession: "h2"},
	}
	for _, tc := range []struct {
		name string
		c    MergeCaller
		want string
	}{
		{"pane wins", MergeCaller{PaneKey: "p-7", Session: "v-1", HarnessSession: "h1"}, "p-7"},
		{"session", MergeCaller{Session: "v-1"}, "v-1"},
		{"plain terminal", MergeCaller{HarnessSession: "h2"}, "cli:h2"},
		{"pane of another harness session", MergeCaller{PaneKey: "p-7", HarnessSession: "h9"}, ""},
	} {
		s, ok := tc.c.Find(book)
		if ok != (tc.want != "") || s.ID != tc.want {
			t.Errorf("%s: got %q %v, want %q", tc.name, s.ID, ok, tc.want)
		}
	}
	var none MergeCaller
	if !none.Empty() {
		t.Error("Empty is false for the zero caller")
	}
	if _, ok := none.Find(book); ok {
		t.Error("an empty caller finds a session")
	}
}

func TestMergeCallerFindSharedBook(t *testing.T) {
	for _, tc := range []struct {
		name string
		book []DaemonSession
		c    MergeCaller
		want string
	}{
		{"harness session beats a pane with no id",
			[]DaemonSession{{ID: "p2"}, {ID: "p1", HarnessSession: "s1"}},
			MergeCaller{PaneKey: "p2", HarnessSession: "s1"}, "p1"},
		{"harness session beats a pane of another id",
			[]DaemonSession{{ID: "p2", HarnessSession: "s2"}, {ID: "p1", HarnessSession: "s1"}},
			MergeCaller{PaneKey: "p2", HarnessSession: "s1"}, "p1"},
		{"pane with the same id wins",
			[]DaemonSession{{ID: "p2", HarnessSession: "s1"}, {ID: "p1", HarnessSession: "s1"}},
			MergeCaller{PaneKey: "p2", HarnessSession: "s1"}, "p2"},
	} {
		s, ok := tc.c.Find(tc.book)
		if ok != (tc.want != "") || s.ID != tc.want {
			t.Errorf("%s: got %q %v, want %q", tc.name, s.ID, ok, tc.want)
		}
	}
}

func TestMergeCallerOwns(t *testing.T) {
	c := MergeCaller{HarnessSession: "s1"}
	for _, tc := range []struct {
		name string
		c    MergeCaller
		s    DaemonSession
		want bool
	}{
		{"same id", c, DaemonSession{HarnessSession: "s1"}, true},
		{"no id", c, DaemonSession{}, false},
		{"another id", c, DaemonSession{HarnessSession: "s2"}, false},
		{"no caller id", MergeCaller{}, DaemonSession{HarnessSession: "s1"}, false},
	} {
		if got := tc.c.Owns(tc.s); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// OVERSIRE-789: an app before the rename sends landMerges. shipMerges wins, and Marshal writes only shipMerges.
func TestProjectReviewReadsOldLandMerges(t *testing.T) {
	var old ProjectReview
	if err := json.Unmarshal([]byte(`{"project":"P","landMerges":true}`), &old); err != nil || !old.ShipMerges || old.Project != "P" {
		t.Fatal(err, old)
	}
	var both ProjectReview
	if err := json.Unmarshal([]byte(`{"shipMerges":false,"landMerges":true}`), &both); err != nil || both.ShipMerges {
		t.Fatal(err, both)
	}
	b, _ := json.Marshal(old)
	if !strings.Contains(string(b), `"shipMerges":true`) || strings.Contains(string(b), "landMerges") {
		t.Fatal(string(b))
	}
}
