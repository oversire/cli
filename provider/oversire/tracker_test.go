package oversire_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/oversire"
	"github.com/oversire/cli/provider/oversire/oversiretest"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

func open(t *testing.T) (oversiretest.Tracker, *event.Log) {
	t.Helper()
	b, _, _, log := oversiretest.Open(t)
	return b, log
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func project(t *testing.T, b oversiretest.Tracker, key string) wire.ProjectRef {
	t.Helper()
	p, err := b.CreateProject(t.Context(), provider.ProjectDraft{Key: key, Name: key})
	must(t, err)
	return p.Ref
}

func create(t *testing.T, b oversiretest.Tracker, p wire.ProjectRef, title string) wire.ItemRef {
	t.Helper()
	ref, err := b.Create(t.Context(), p, provider.ItemDraft{Title: title})
	must(t, err)
	return ref
}

func TestSuites(t *testing.T) {
	b, _ := open(t)
	must(t, providertest.Provider(t.Context(), func(s providertest.Scenario) (provider.Provider, error) {
		if s == providertest.Unauthorized {
			return nil, nil // it has no token
		}
		return b, nil
	}))
	project(t, b, "ABC")
	must(t, providertest.TrackerReads(t.Context(), b))
	must(t, providertest.Tracker(t.Context(), b))
}

func TestWrites(t *testing.T) {
	ctx := provider.WithAgent(t.Context(), "reviewer")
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
	edit := b.(provider.CommentEditor)
	if err := edit.EditComment(ctx, other, c.ID, "x"); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("an edit by another item: %v", err)
	}
	must(t, edit.EditComment(ctx, i, c.ID, "second"))
	if comments, err = b.Comments(ctx, i); err != nil || comments[0].Body != "second" {
		t.Fatalf("after the edit: %+v, %v", comments, err)
	}
	must(t, edit.DeleteComment(ctx, i, c.ID))

	id, err := b.(provider.AttachmentUploader).Attach(ctx, i, provider.Upload{Name: "a.txt", MimeType: "text/plain", Data: []byte("bytes")})
	must(t, err)
	r, a, err := b.(provider.FileOpener).OpenFile(ctx, i, id)
	must(t, err)
	data, err := io.ReadAll(r)
	must(t, errors.Join(err, r.Close()))
	if string(data) != "bytes" || a.Name != "a.txt" {
		t.Fatalf("file = %q, %+v", data, a)
	}
	if _, _, err := b.(provider.FileOpener).OpenFile(ctx, other, id); !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("a file by another item: %v", err)
	}
	bytesOf := b.(provider.BytesKeeper)
	sha := "277089d91c0bdf4f2e6862ba7e4a07605119431f5d13f726dd352b06f1b206a9" // of "bytes"
	if err := bytesOf.PutBytes(ctx, sha, strings.NewReader("other")); !errors.Is(err, provider.ErrHash) {
		t.Fatalf("bytes of a different hash: %v", err)
	}
	must(t, bytesOf.PutBytes(ctx, sha, strings.NewReader("bytes")))
	if has, err := bytesOf.HasBytes(ctx, sha); err != nil || !has {
		t.Fatalf("has = %t, %v", has, err)
	}
	must(t, b.Comment(ctx, i, "kept"))
	must(t, b.(provider.LinkManager).AddLink(ctx, i, "https://x.test/0", "zero"))
	details, err := b.(provider.DetailLister).Details(ctx, []wire.ItemRef{i, other})
	must(t, err)
	if d, e := details[i.Key], details[other.Key]; len(d.Comments) != 1 || d.Comments[0].Body != "kept" ||
		!slices.Equal(d.Links, []string{"https://x.test/0"}) || len(d.Files) != 1 || d.Files[0].ID != id ||
		len(e.Comments)+len(e.Links)+len(e.Files) != 0 {
		t.Fatalf("details = %+v", details)
	}
	address, err := b.(provider.AttachmentReader).AttachmentURL(ctx, i, details[i.Key].Files[0])
	if err != nil || details[i.Key].Files[0].URL != address {
		t.Fatalf("url %q, want %q, %v", details[i.Key].Files[0].URL, address, err)
	}
	kept, err := bytesOf.OpenBytes(ctx, sha)
	must(t, err)
	got, err := io.ReadAll(kept)
	must(t, errors.Join(err, kept.Close()))
	if _, err := bytesOf.OpenBytes(ctx, strings.Repeat("0", 64)); string(got) != "bytes" || !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("bytes %q, of an unknown hash %v", got, err)
	}
	must(t, b.(provider.LinkRemover).RemoveLink(ctx, i, "https://x.test/0"))
	must(t, b.(provider.AttachmentRemover).RemoveAttachment(ctx, i, id))

	links := b.(provider.LinkManager)
	must(t, links.AddLink(ctx, i, "https://x.test/1", "one"))
	must(t, b.(provider.LinkRemover).RemoveLink(ctx, i, "https://x.test/1"))
	if list, err := links.Links(ctx, i); err != nil || len(list) != 0 {
		t.Fatalf("links = %v, %v", list, err)
	}

	// A write of the text with a revision before the last text change is refused.
	read, err := b.Item(ctx, i)
	must(t, err)
	body := "new text"
	must(t, b.Update(ctx, i, wire.ItemPatch{BodyMarkdown: &body, Revision: &read.Revision}))
	if err := b.Update(ctx, i, wire.ItemPatch{BodyMarkdown: &body, Revision: &read.Revision}); !errors.Is(err, provider.ErrStale) {
		t.Fatalf("a stale write: %v", err)
	}

	// A linked item keeps the account of its tracker.
	linked := wire.ItemRef{ID: "u1", Key: "DCE-1", URL: "https://plane.test/DCE-1",
		Project: wire.ProjectRef{Account: wire.AccountID{Provider: "plane", ID: "acme"}, ID: "p1", Key: "DCE"}}
	must(t, b.(provider.RelationManager).Relate(ctx, i, wire.RelationPatch{Add: []wire.ItemRelation{
		{Kind: wire.RelBlockedBy, Item: linked}}}))
	all, err := b.(provider.RelationLister).ProjectRelations(ctx, p)
	must(t, err)
	if got := all[i.Key]; len(got) != 1 || got[0].Kind != wire.RelBlockedBy || got[0].Item != linked {
		t.Fatalf("relations = %+v", all)
	}

	items := b.(provider.ItemRemover)
	listed := func() bool {
		list, err := b.Items(ctx, p, time.Time{}, 50)
		must(t, err)
		return slices.ContainsFunc(list, func(x provider.Item) bool { return x.ID == i.ID })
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
// tickets gives an empty ticket store.
func tickets(t *testing.T) *tracker.Store {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	log, err := event.New(t.Context(), db)
	must(t, err)
	s := tracker.New(db, log, t.TempDir(), time.Now)
	must(t, db.Migrate(t.Context(), "tracker", s.Module().Schema))
	return s
}

// A new home copies the rows and the files of the old home. The old home refuses writes until it releases them.
func TestHomeTakesTickets(t *testing.T) {
	old, taken := tickets(t), tickets(t)
	from, to := oversire.NewHome(old), oversire.NewHome(taken)
	var broken atomic.Bool
	mux := http.NewServeMux()
	for pattern, handle := range from.Routes() {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("sha") != "" && broken.Load() {
				http.Error(w, "no", http.StatusInternalServerError)
				return
			}
			handle(w, r)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	if records, offline, err := to.TakeHome(t.Context(), srv.URL, ""); err != nil || offline || records != 0 {
		t.Fatalf("a home with no tickets: %d %v %v", records, offline, err)
	}
	from.Release()
	sha, _, err := old.PutBytes(t.Context(), strings.NewReader("a screenshot"))
	must(t, err)
	projects, err := old.Apply(t.Context(), tracker.Batch{Ops: []tracker.Op{
		tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: "ABC", Name: "ABC"}},
	}})
	must(t, err)
	_, err = old.Apply(t.Context(), tracker.Batch{Ops: []tracker.Op{
		tracker.CreateItem{Project: projects[0].ID, As: "i", ItemDraft: tracker.ItemDraft{Title: "one"}},
		tracker.AddComment{Item: "@i", Body: "note"},
		tracker.AddFile{Item: "@i", Name: "a.png", SHA256: sha},
	}})
	must(t, err)

	// A copy that fails leaves the old home frozen until the release.
	broken.Store(true)
	if _, _, err := to.TakeHome(t.Context(), srv.URL, ""); err == nil {
		t.Fatal("a copy with no file passed")
	}
	from.Release()
	_, err = old.EnsureUser(t.Context(), "flarco")
	must(t, err)

	broken.Store(false)
	records, offline, err := to.TakeHome(t.Context(), srv.URL, "")
	if err != nil || offline || records == 0 {
		t.Fatal(records, offline, err)
	}
	want, err := old.Export(t.Context(), io.Discard)
	must(t, err)
	got, err := taken.Export(t.Context(), io.Discard)
	must(t, err)
	if !maps.Equal(got, want) || got["items"] != 1 || got["comments"] != 1 || got["files"] != 1 {
		t.Errorf("counts %v, want %v", got, want)
	}
	hashes, err := taken.Hashes(t.Context())
	if err != nil || len(hashes) != 1 {
		t.Fatalf("%q %v", hashes, err)
	}
	if data, err := os.ReadFile(taken.Path(hashes[0])); err != nil || string(data) != "a screenshot" {
		t.Errorf("file %q %v", data, err)
	}
	_, err = old.EnsureUser(t.Context(), "flarco")
	if !errors.Is(err, tracker.ErrFrozen) || err.Error() != "The home moves now. Try again in a minute." {
		t.Errorf("a write of the old home: %v", err)
	}
}

func TestFrozenWrite(t *testing.T) {
	s := tickets(t)
	p, err := oversire.Descriptor(s, func() string { return "" }).Make(provider.Account{ID: oversiretest.Account}, provider.Env{})
	must(t, err)
	must(t, s.Freeze(t.Context(), time.Minute))
	_, err = p.(provider.ProjectMaker).CreateProject(t.Context(), provider.ProjectDraft{Key: "ABC", Name: "a"})
	if !errors.Is(err, provider.ErrStale) || err.Error() != tracker.ErrFrozen.Error() {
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
	started := statuses[slices.IndexFunc(statuses, func(s provider.StatusOption) bool { return s.Name == "In Progress" })]
	must(t, b.Update(ctx, i, wire.ItemPatch{Status: &started.ID}))
	title := "two"
	must(t, b.Update(ctx, i, wire.ItemPatch{Title: &title}))
	must(t, b.Comment(ctx, i, "text"))
	epics := b.(provider.EpicTracker)
	epic, err := epics.CreateEpic(ctx, p, provider.EpicDraft{Title: "epic"})
	must(t, err)
	must(t, epics.SetEpic(ctx, i, epic.ID))
	must(t, b.(provider.EpicUpdater).PostEpicUpdate(ctx, epic, "at_risk", "late"))
	must(t, epics.SetEpic(ctx, i, ""))
	done := provider.EpicDone
	_, err = epics.UpdateEpic(ctx, epic, provider.EpicPatch{State: &done})
	must(t, err)
	_, _, err = b.(provider.IntakeCreator).CreateIntake(ctx, p, provider.ItemDraft{Title: "new"})
	must(t, err)

	page, err := log.Page(ctx, event.Query{Limit: 100})
	must(t, err)
	got := map[string]string{}
	for _, r := range page.Rows {
		var payload map[string]any
		must(t, json.Unmarshal(r.Payload, &payload))
		got[r.Kind] = strings.Join(slices.Sorted(maps.Keys(payload)), ",")
	}
	// The keys of poll/rows.go. The url of comment.created is not here: the store has no address of a page.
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
	signals := make(chan provider.LiveKind, 10)
	ended := make(chan error, 1)
	go func() {
		ended <- b.(provider.LiveFeeder).LiveFeed(ctx, "", func(s provider.LiveSignal) { signals <- s.Kind })
	}()
	next := func(want provider.LiveKind) {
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
	next(provider.LiveAlive)
	create(t, b, p, "one")
	next(provider.LiveChanged)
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
