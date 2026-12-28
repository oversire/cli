package event_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

// write adds the drafts, as usage.Events.Append does.
func write(t *testing.T, db *store.DB, drafts ...event.Draft) {
	t.Helper()
	err := db.Tx(context.Background(), func(tx *store.Tx) error {
		for _, d := range drafts {
			if _, err := event.EmitDraft(tx, d, false); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func hookDraft(id, kind, item string) event.Draft {
	return event.Draft{ID: id, At: day, Kind: kind, Item: item, ActorType: event.ActorAgent, Actor: "claude/opus-5-5",
		Via: "hook", Summary: kind + " " + item}
}

func pageIDs(p event.EventPage) string {
	var out []string
	for _, e := range p.Events {
		out = append(out, e.ID)
	}
	return strings.Join(out, " ")
}

func TestResolver(t *testing.T) {
	_, log := open(t)
	ctx := context.Background()
	log.SetLinks(ctx, []event.Link{{Item: "OVERSIRE-374", Parent: "OVERSIRE-371"}}) //nolint:errcheck // the check of Fill sees it
	r := event.NewResolver(log, func(run string) string {
		if run == "r1" {
			return "oversire-374"
		}
		return ""
	})
	for h, want := range map[event.Hint]string{
		{SessionKey: "work:OVERSIRE-374"}:                            "OVERSIRE-374",
		{SessionKey: "plan:oversire-12"}:                             "OVERSIRE-12",
		{SessionKey: "runbook:r1.build.0"}:                           "OVERSIRE-374",
		{Path: "/Users/x/ws/.wt/oversire-377/cli"}:                   "OVERSIRE-377",
		{Branch: "oversire-381"}:                                     "OVERSIRE-381",
		{Branch: "fritz/towertail-2-fix"}:                            "TOWERTAIL-2",
		{Message: "Fix the build\n\nItem: OVERSIRE-380\n"}:           "OVERSIRE-380",
		{Branch: "main", Path: "/Users/x/repo"}:                      "",
		{SessionKey: "runbook:zz.build.0", Path: "/a/.wt/sling-3/x"}: "SLING-3",
	} {
		if got := r.Item(h); got != want {
			t.Errorf("%+v: %q, want %q", h, got, want)
		}
	}
	var item, parent string
	r.Fill(ctx, &item, &parent, event.Hint{SessionKey: "work:OVERSIRE-374"})
	if item != "OVERSIRE-374" || parent != "OVERSIRE-371" {
		t.Fatalf("%s %s", item, parent)
	}
}

func TestQueryAllReadsKindsAcrossItems(t *testing.T) {
	db, log := open(t)
	ctx := context.Background()
	rows := []event.Draft{hookDraft("git:1", "git.merge", "APP-1"), hookDraft("git:2", "git.commit", "APP-1"), hookDraft("git:3", "git.merge", "APP-2"),
		hookDraft("git:4", "git.merge", "")}
	write(t, db, rows...)
	page, err := log.QueryAll(ctx, event.EventQuery{Kinds: []string{"git.merge"}, Limit: 1})
	if err != nil || pageIDs(page) != "git:1" || !page.More {
		t.Fatalf("%v %+v", err, page)
	}
	page, err = log.QueryAll(ctx, event.EventQuery{Kinds: []string{"git.merge"}, After: page.Next})
	if err != nil || pageIDs(page) != "git:3" || page.More {
		t.Fatalf("%v %+v", err, page)
	}
}

func TestBetweenReadsKindsInThePeriod(t *testing.T) {
	db, log := open(t)
	ctx := context.Background()
	at := func(d event.Draft, h int) event.Draft { d.At = day.Add(time.Duration(h) * time.Hour); return d }
	rows := []event.Draft{
		at(hookDraft("hook:late", "turn.ended", "APP-1"), 3),
		at(hookDraft("hook:before", "turn.ended", "APP-1"), -1),
		at(hookDraft("hook:early", "turn.ended", ""), 1),
		at(hookDraft("hook:until", "turn.ended", "APP-1"), 5),
		at(hookDraft("hook:other", "turn.started", "APP-1"), 2),
		at(hookDraft("hook:since", "turn.ended", "APP-2"), 0),
	}
	write(t, db, rows...)
	got, err := log.Between(ctx, []string{"turn.ended"}, day, day.Add(5*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range got {
		names = append(names, e.ID)
	}
	if strings.Join(names, ",") != "hook:since,hook:early,hook:late" {
		t.Fatalf("rows %v", names)
	}
	if got, err := log.Between(ctx, []string{"turn.ended"}, day, day.Add(5*time.Hour), 2); err != nil || len(got) != 2 || got[1].ID != "hook:early" {
		t.Fatalf("limit: %+v %v", got, err)
	}
	if _, err := log.Between(ctx, nil, day, day.Add(time.Hour), 10); err == nil {
		t.Fatal("empty kinds must fail")
	}
}
