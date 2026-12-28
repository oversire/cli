package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/builtin"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

func open(t *testing.T) (builtintest.Tracker, *event.Log) {
	t.Helper()
	b, _, _, log := builtintest.Open(t)
	return b, log
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func project(t *testing.T, b builtintest.Tracker, key string) vendors.ProjectRef {
	t.Helper()
	p, err := b.CreateProject(t.Context(), source.ProjectDraft{Key: key, Name: key})
	must(t, err)
	return p.Ref
}

func create(t *testing.T, b builtintest.Tracker, p vendors.ProjectRef, title string) vendors.ItemRef {
	t.Helper()
	ref, err := b.Create(t.Context(), p, source.ItemDraft{Title: title})
	must(t, err)
	return ref
}

func TestSuites(t *testing.T) {
	b, _ := open(t)
	must(t, adaptertest.Provider(t.Context(), func(s adaptertest.Scenario) (vendors.Adapter, error) {
		if s == adaptertest.Unauthorized {
			return nil, nil // it has no token
		}
		return b, nil
	}))
	project(t, b, "ABC")
	must(t, adaptertest.TrackerReads(t.Context(), b))
	must(t, adaptertest.Tracker(t.Context(), b))
}

func TestWrites(t *testing.T) {
	ctx := source.WithAgent(t.Context(), "reviewer")
	b, _ := open(t)
	p := project(t, b, "ABC")
	i, other := create(t, b, p, "one"), create(t, b, create(t, b, p, "two").Project, "three")

	// A comment has the agent. The author stays the user.
	must(t, b.Comment(ctx, i, "first"))
	comments, err := b.Comments(ctx, i)
	must(t, err)
	c := comments[0]
	if c.Agent != "reviewer" || c.Author == "" || c.Author == "reviewer" {
		t.Fatalf("comment = %+v", c)
	}
	edit := b.(source.CommentEditor)
	if err := edit.EditComment(ctx, other, c.ID, "x"); !errors.Is(err, vendors.ErrNotFound) {
		t.Fatalf("an edit by another item: %v", err)
	}
	must(t, edit.EditComment(ctx, i, c.ID, "second"))
	if comments, err = b.Comments(ctx, i); err != nil || comments[0].Body != "second" {
		t.Fatalf("after the edit: %+v, %v", comments, err)
	}
	must(t, edit.DeleteComment(ctx, i, c.ID))

	id, err := b.(source.AttachmentUploader).Attach(ctx, i, source.Upload{Name: "a.txt", MimeType: "text/plain", Data: []byte("bytes")})
	must(t, err)
	r, a, err := b.(source.FileOpener).OpenFile(ctx, i, id)
	must(t, err)
	data, err := io.ReadAll(r)
	must(t, errors.Join(err, r.Close()))
	if string(data) != "bytes" || a.Name != "a.txt" {
		t.Fatalf("file = %q, %+v", data, a)
	}
	if _, _, err := b.(source.FileOpener).OpenFile(ctx, other, id); !errors.Is(err, vendors.ErrNotFound) {
		t.Fatalf("a file by another item: %v", err)
	}
	bytesOf := b.(source.BytesKeeper)
	sha := "277089d91c0bdf4f2e6862ba7e4a07605119431f5d13f726dd352b06f1b206a9" // of "bytes"
	if err := bytesOf.PutBytes(ctx, sha, strings.NewReader("other")); !errors.Is(err, vendors.ErrHash) {
		t.Fatalf("bytes of a different hash: %v", err)
	}
	must(t, bytesOf.PutBytes(ctx, sha, strings.NewReader("bytes")))
	if has, err := bytesOf.HasBytes(ctx, sha); err != nil || !has {
		t.Fatalf("has = %t, %v", has, err)
	}
	must(t, b.Comment(ctx, i, "kept"))
	must(t, b.(source.LinkManager).AddLink(ctx, i, "https://x.test/0", "zero"))
	details, err := b.(source.DetailLister).Details(ctx, []vendors.ItemRef{i, other})
	must(t, err)
	if d, e := details[i.Key], details[other.Key]; len(d.Comments) != 1 || d.Comments[0].Body != "kept" ||
		!slices.Equal(d.Links, []string{"https://x.test/0"}) || len(d.Files) != 1 || d.Files[0].ID != id ||
		len(e.Comments)+len(e.Links)+len(e.Files) != 0 {
		t.Fatalf("details = %+v", details)
	}
	address, err := b.(source.AttachmentReader).AttachmentURL(ctx, i, details[i.Key].Files[0])
	if err != nil || details[i.Key].Files[0].URL != address {
		t.Fatalf("url %q, want %q, %v", details[i.Key].Files[0].URL, address, err)
	}
	kept, err := bytesOf.OpenBytes(ctx, sha)
	must(t, err)
	got, err := io.ReadAll(kept)
	must(t, errors.Join(err, kept.Close()))
	if _, err := bytesOf.OpenBytes(ctx, strings.Repeat("0", 64)); string(got) != "bytes" || !errors.Is(err, vendors.ErrNotFound) {
		t.Fatalf("bytes %q, of an unknown hash %v", got, err)
	}
	must(t, b.(source.LinkRemover).RemoveLink(ctx, i, "https://x.test/0"))
	must(t, b.(source.AttachmentRemover).RemoveAttachment(ctx, i, id))

	links := b.(source.LinkManager)
	must(t, links.AddLink(ctx, i, "https://x.test/1", "one"))
	must(t, b.(source.LinkRemover).RemoveLink(ctx, i, "https://x.test/1"))
	if list, err := links.Links(ctx, i); err != nil || len(list) != 0 {
		t.Fatalf("links = %v, %v", list, err)
	}

	// A write of the text with a revision before the last text change is refused.
	read, err := b.Item(ctx, i)
	must(t, err)
	body := "new text"
	must(t, b.Update(ctx, i, source.ItemPatch{BodyMarkdown: &body, Revision: &read.Revision}))
	if err := b.Update(ctx, i, source.ItemPatch{BodyMarkdown: &body, Revision: &read.Revision}); !errors.Is(err, vendors.ErrStale) {
		t.Fatalf("a stale write: %v", err)
	}

	// A linked item keeps the account of its tracker.
	linked := vendors.ItemRef{ID: "u1", Key: "DCE-1", URL: "https://plane.test/DCE-1",
		Project: vendors.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "acme"}, ID: "p1", Key: "DCE"}}
	must(t, b.(source.RelationManager).Relate(ctx, i, source.RelationPatch{Add: []source.ItemRelation{
		{Kind: source.RelBlockedBy, Item: linked}}}))
	all, err := b.(source.RelationLister).ProjectRelations(ctx, p)
	must(t, err)
	if got := all[i.Key]; len(got) != 1 || got[0].Kind != source.RelBlockedBy || got[0].Item != linked {
		t.Fatalf("relations = %+v", all)
	}

	items := b.(source.ItemRemover)
	listed := func() bool {
		list, err := b.Items(ctx, p, time.Time{}, 50)
		must(t, err)
		return slices.ContainsFunc(list, func(x source.Item) bool { return x.ID == i.ID })
	}
	for _, c := range []struct {
		name string
		call func() error
		want bool
	}{
		{"archive", func() error { return items.ArchiveItem(ctx, i, true) }, false},
		{"back from the archive", func() error { return items.ArchiveItem(ctx, i, false) }, true},
		{"delete", func() error { return items.DeleteItem(ctx, i) }, false},
		{"restore", func() error { return items.RestoreItem(ctx, i) }, true},
	} {
		must(t, c.call())
		if listed() != c.want {
			t.Fatalf("%s: listed = %t", c.name, !c.want)
		}
	}
}

// A write while the home moves is a conflict with its own text.
func TestFrozenWrite(t *testing.T) {
	s, _, _ := builtintest.Store(t)
	p, err := builtin.Descriptor(s, func() string { return "" }).Make(vendors.Account{ID: builtintest.Account})
	must(t, err)
	must(t, s.Freeze(t.Context(), time.Minute))
	_, err = p.(source.ProjectMaker).CreateProject(t.Context(), source.ProjectDraft{Key: "ABC", Name: "a"})
	if !errors.Is(err, vendors.ErrStale) || err.Error() != tracker.ErrFrozen.Error() {
		t.Fatalf("got %v", err)
	}
}

// A row of the store has the payload keys of the row that the poll writes for a linked tracker.
func TestEventPayloadKeys(t *testing.T) {
	ctx := t.Context()
	b, log := open(t)
	p := project(t, b, "ABC")
	i := create(t, b, p, "one")
	statuses, err := b.Statuses(ctx, p)
	must(t, err)
	started := statuses[slices.IndexFunc(statuses, func(s source.StatusOption) bool { return s.Name == "In Progress" })]
	must(t, b.Update(ctx, i, source.ItemPatch{Status: &started.ID}))
	title := "two"
	must(t, b.Update(ctx, i, source.ItemPatch{Title: &title}))
	must(t, b.Comment(ctx, i, "text"))
	epics := b.(source.EpicTracker)
	epic, err := epics.CreateEpic(ctx, p, source.EpicDraft{Title: "epic"})
	must(t, err)
	must(t, epics.SetEpic(ctx, i, epic.ID))
	must(t, b.(source.EpicUpdater).PostEpicUpdate(ctx, epic, "at_risk", "late"))
	must(t, epics.SetEpic(ctx, i, ""))
	done := source.EpicDone
	_, err = epics.UpdateEpic(ctx, epic, source.EpicPatch{State: &done})
	must(t, err)
	_, _, err = b.(source.IntakeCreator).CreateIntake(ctx, p, source.ItemDraft{Title: "new"})
	must(t, err)

	page, err := log.Page(ctx, event.Query{Limit: 100})
	must(t, err)
	got := map[string]string{}
	for _, r := range page.Rows {
		var payload map[string]any
		must(t, json.Unmarshal(r.Payload, &payload))
		got[r.Kind] = strings.Join(slices.Sorted(maps.Keys(payload)), ",")
	}
	// The keys of internal/tracker/source/rows.go. The url of comment.created is not here: the store has no address of a page.
	for kind, keys := range map[string]string{
		"item.created":       "state,title",
		"item.state_changed": "from,group,to",
		"item.updated":       "fields",
		"comment.created":    "comment",
		"epic.created":       "epic,title",
		"epic.updated":       "epic,fields,health,title",
		"epic.closed":        "epic,open,state,title",
		"epic.item_added":    "epic,title",
		"epic.item_removed":  "epic,title",
		"intake.created":     "intake,title",
	} {
		if got[kind] != keys {
			t.Errorf("%s has the keys %q, not %q", kind, got[kind], keys)
		}
	}
}

func TestLiveFeedSignal(t *testing.T) {
	b, _ := open(t)
	p := project(t, b, "ABC")
	before, err := b.Poll(t.Context(), "")
	must(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	signals := make(chan vendors.LiveKind, 10)
	ended := make(chan error, 1)
	go func() {
		ended <- b.(vendors.LiveFeeder).LiveFeed(ctx, "", func(s vendors.LiveSignal) { signals <- s.Kind })
	}()
	next := func(want vendors.LiveKind) {
		t.Helper()
		select {
		case got := <-signals:
			if got != want {
				t.Fatalf("signal = %v, want %v", got, want)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("no signal")
		}
	}
	next(vendors.LiveAlive)
	create(t, b, p, "one")
	next(vendors.LiveChanged)
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("end = %v", err)
	}

	after, err := b.Poll(t.Context(), before.Cursor)
	must(t, err)
	if before.Baseline == false || after.Baseline || len(after.Events) != 1 || after.Events[0].Subject.Kind != "project" {
		t.Fatalf("polls = %+v, %+v", before, after)
	}
}
