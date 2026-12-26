package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/tracker"
)

func TestChanges(t *testing.T) {
	f := fullPulls(t)
	home := testHome(t)
	f.mustLoad(home, "FRITZ", "SLING")
	apply := func(ops ...tracker.Op) {
		t.Helper()
		withStore(t, home, func(d *ticketData) {
			if _, err := d.tickets.Apply(context.Background(), tracker.Batch{Ops: ops}); err != nil {
				t.Fatal(err)
			}
		})
	}
	apply(tracker.AddComment{Item: fid(1), Body: "a word before the cut over"})
	since := time.Now().Add(time.Millisecond) // the store has times in milliseconds
	for !time.Now().After(since) {
	}
	done := "FRITZ-completed"
	apply(
		tracker.CreateItem{Project: pidF, As: "n", ItemDraft: tracker.ItemDraft{Title: "Made after", Body: "## A heading\n\n~~~~\ncode\n~~~~"}},
		tracker.EditItem{Item: fid(1), ItemPatch: tracker.ItemPatch{Status: &done}},
		tracker.AddComment{Item: fid(1), Body: "a word after the cut over"},
		tracker.AddLink{Item: fid(1), URL: "https://example.com/new", Title: "New"},
	)

	var out strings.Builder
	args := []string{"changes", "--project", "FRITZ", "--since", since.Format(time.RFC3339Nano), "--data", home}
	if err := run(context.Background(), args, "", nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"2 items and epics",
		"## FRITZ-6: Made after (new)",
		"~~~~~markdown\n## A heading", // a longer fence than the body has
		"## FRITZ-1: ",
		"- status: completed",
		"a word after the cut over",
		"https://example.com/new New",
		"https://example.com/a A", // a link has no time
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q", want)
		}
	}
	if strings.Contains(out.String(), "a word before") {
		t.Error("a change before the time shows")
	}
	if t.Failed() {
		t.Log(out.String())
	}
}
