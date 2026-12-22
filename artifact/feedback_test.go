package artifact

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/wire"
)

// TestFeedbackMessageFormat: the message of a batch has the header, the note, each comment with the line of its
// place, and the two commands (testdata/feedback-b7.txt). The version of --addressed is the one after the latest.
// One comment is singular, and no note gives no note line.
func TestFeedbackMessageFormat(t *testing.T) {
	rec := Record{ID: "onboarding-flow-7k2q", Versions: []wire.ArtifactVersion{{N: 4}}}
	list := []artifacts.Comment{
		{ID: "c1", Anchor: artifacts.Anchor{Board: "phone", Element: &artifacts.ElementAnchor{OID: "cta", Tag: "button", Text: "Get started"}},
			Text: "Make this full width on the phone board too."},
		{ID: "c2", Anchor: artifacts.Anchor{Board: "phone", Quote: "Ship faster", Element: &artifacts.ElementAnchor{Tag: "h1", Text: "Hero heading"}},
			Text: "Shorten this to one line."},
		{ID: "c3", Anchor: artifacts.Anchor{Board: "desktop", Block: "pricing card"}, Text: "Add the price under the title."},
	}
	b := artifacts.Batch{ID: "b7", ArtifactID: rec.ID, Version: 4, Note: "Please look at the phone board first.", Author: "fritz"}
	want, err := os.ReadFile("testdata/feedback-b7.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := feedbackMessage(rec, b, list); got != string(want) {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := feedbackMessage(rec, artifacts.Batch{ID: "b8", Version: 4, Author: "fritz"}, list[:1]); !strings.HasPrefix(got,
		"Feedback b8 on artifact onboarding-flow-7k2q, v4 (1 comment, from fritz).\nc1 element board phone button \"Get started\" [data-oid=cta]\n") {
		t.Fatalf("one comment and no note:\n%s", got)
	}
	for line, a := range map[string]artifacts.Anchor{
		"element board welcome button \"Get started\" [data-oid=cta]": {Board: "welcome", Element: &artifacts.ElementAnchor{OID: "cta", Tag: "button", Text: "Get started"}},
		"element button [data-oid=cta]":                               {Element: &artifacts.ElementAnchor{OID: "cta", Tag: "button"}},
		"element img":                                                 {Element: &artifacts.ElementAnchor{Tag: "img"}},
		"block pricing":                                               {Block: "pricing"},
		"board desktop":                                               {Board: "desktop"},
		"text in steps \"Three steps\"":                               {Block: "steps", Quote: "Three steps"},
		"text p \"Intro\"":                                            {Quote: "Intro", Element: &artifacts.ElementAnchor{Tag: "p"}},
	} {
		if got := anchorLine(a); got != line {
			t.Errorf("anchor %+v gave %q, want %q", a, got, line)
		}
	}
}

// TestFeedbackMessageCaps: a message has 20 comments at most, then the count of the rest. A long note and a long
// comment text are cut at 400 characters. A message of long comments stays under the cap.
func TestFeedbackMessageCaps(t *testing.T) {
	rec := Record{ID: "ui-preview-7k2q"}
	b := artifacts.Batch{ID: "b7", Version: 1, Author: "fritz", Note: strings.Repeat("n", 500)}
	list := make([]artifacts.Comment, 30)
	for i := range list {
		list[i] = artifacts.Comment{ID: fmt.Sprintf("c%d", i+1), Anchor: cta, Text: "Short."}
	}
	got := feedbackMessage(rec, b, list)
	if n := strings.Count(got, "\nc"); n != 20 || strings.Contains(got, strings.Repeat("n", 401)) || !strings.HasSuffix(got,
		"… and 10 more: oversire artifact feedback show b7\nCrops: oversire artifact feedback show b7 --crops\nAnswer: oversire artifact comment reply <c> \"<text>\" [--addressed v1]") {
		t.Fatalf("%d comments:\n%s", n, got)
	}
	long := strings.Repeat("é", 500)
	list[0].Text = long
	for i := 1; i < len(list); i++ {
		list[i].Text = strings.Repeat("y", 400)
		list[i].Anchor = artifacts.Anchor{Board: strings.Repeat("b", 200), Block: strings.Repeat("k", 200)}
	}
	if got = feedbackMessage(rec, b, list); strings.Contains(got, long) || !strings.Contains(got, strings.Repeat("é", 399)+"…") ||
		len(got) > maxFeedbackMessage || !strings.Contains(got, "… and ") {
		t.Fatalf("len %d:\n%s", len(got), got)
	}
}
