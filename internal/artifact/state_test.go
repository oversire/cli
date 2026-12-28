package artifact_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"testing"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/store"
)

// The old files of a data folder: records.json, targets.json, shares.json and the two databases, as the last
// daemon with files wrote them.
const (
	oldRecords = `{"v":2,"records":{
		"notes-7k2q":{"id":"notes-7k2q","name":"notes","title":"Notes","kind":"page","tier":"a","versions":[{"n":1},{"n":2}],"target":"oversire",
			"copies":{},"tracker":{},"tickets":["ACME-1"],"comments":1,"updatedAt":"2026-12-01T10:00:00Z","linkToken":"token-notes",
			"session":{"session":"s1","harnessSession":"h1","version":2,"at":"2026-12-01T10:00:00Z"},
			"links":[{"session":"s0","version":1,"at":"2026-11-01T10:00:00Z","until":"2026-12-01T10:00:00Z"}]},
		"board-9x1m":{"id":"board-9x1m","name":"board","kind":"canvas","tier":"b","versions":[{"n":1}],"target":"claude:work",
			"copies":{},"tracker":{},"comments":0,"updatedAt":"2026-12-02T10:00:00Z","linkToken":"token-board"}}}`
	oldShares = `{"v":1,"shares":[
		{"id":"one","artifact":"notes-7k2q","scope":"tailnet","version":2,"createdAt":"2026-12-01T10:00:00Z","by":"you","token":"token-one"},
		{"id":"two","artifact":"notes-7k2q","scope":"tailnet","createdAt":"2026-12-02T10:00:00Z","revokedAt":"2026-12-03T10:00:00Z","by":"you","token":"token-two"}]}`
	oldComments = `
		CREATE TABLE comments (id INTEGER PRIMARY KEY AUTOINCREMENT, artifact TEXT NOT NULL, version INTEGER NOT NULL,
			parent INTEGER NOT NULL DEFAULT 0, anchor TEXT NOT NULL, text TEXT NOT NULL, author_kind TEXT NOT NULL, author TEXT NOT NULL,
			state TEXT NOT NULL, batch INTEGER NOT NULL DEFAULT 0, addressed INTEGER NOT NULL DEFAULT 0, revision INTEGER NOT NULL,
			created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, crop_state TEXT NOT NULL DEFAULT '', crop_reason TEXT NOT NULL DEFAULT '',
			crop_w INTEGER NOT NULL DEFAULT 0, crop_h INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE batches (id INTEGER PRIMARY KEY AUTOINCREMENT, artifact TEXT NOT NULL, version INTEGER NOT NULL,
			note TEXT NOT NULL, author TEXT NOT NULL, created_at INTEGER NOT NULL, delivery_state TEXT NOT NULL DEFAULT 'queued',
			delivery_path TEXT NOT NULL DEFAULT '', delivery_session TEXT NOT NULL DEFAULT '', delivery_error TEXT NOT NULL DEFAULT '',
			delivered_at INTEGER);
		CREATE TABLE comment_anchors (comment INTEGER, version INTEGER, status TEXT, check_by TEXT, anchor TEXT,
			changes TEXT, at INTEGER, PRIMARY KEY(comment, version));
		CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO meta VALUES ('imported', 'yes');
		INSERT INTO batches VALUES (1, 'notes-7k2q', 1, 'Please', 'you', 1000, 'delivered', 'typed', 'h1', '', 2000);
		INSERT INTO comments VALUES (1, 'notes-7k2q', 1, 0, '{"block":"b1"}', 'First', 'user', 'you', 'open', 1, 0, 2, 1000, 2000, 'ready', '', 40, 30);
		INSERT INTO comments VALUES (2, 'notes-7k2q', 1, 1, '{}', 'Done', 'agent', 'claude', 'open', 0, 0, 1, 3000, 3000, '', '', 0, 0);
		INSERT INTO comments VALUES (3, 'notes-7k2q', 1, 0, '{}', 'Deleted', 'user', 'you', 'pending', 0, 0, 1, 4000, 4000, '', '', 0, 0);
		DELETE FROM comments WHERE id = 3;
		INSERT INTO comment_anchors VALUES (1, 2, 'changed', 'source', '{"block":"b2"}', NULL, 5000);`
	oldPageData = `
		CREATE TABLE docs (artifact TEXT NOT NULL, collection TEXT NOT NULL, viewer TEXT NOT NULL, key TEXT NOT NULL,
			doc BLOB NOT NULL, revision INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY (artifact, collection, viewer, key));
		CREATE TABLE usage (artifact TEXT PRIMARY KEY, docs INTEGER NOT NULL, bytes INTEGER NOT NULL);
		INSERT INTO docs VALUES ('notes-7k2q', 'notes', '', 'a', CAST('{"text":"Milk"}' AS BLOB), 3, 1000);
		INSERT INTO docs VALUES ('notes-7k2q', 'prefs', 'owner', 'me', CAST('{"dark":true}' AS BLOB), 1, 2000);
		INSERT INTO usage VALUES ('notes-7k2q', 2, 28);`
)

func writeOld(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func execOld(t *testing.T, root, name, script string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(script); err != nil {
		t.Fatal(err)
	}
}

// The first start copies each old file, and the public API gives the same data. A copy that fails runs again at the
// next start. A later start copies nothing.
func TestMoveState(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	root := filepath.Join(data, "artifacts")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	writeOld(t, root, "records.json", oldRecords)
	writeOld(t, root, "targets.json", `{"projects":{"ACME":"claude:work"}}`)
	writeOld(t, root, "shares.json", oldShares)
	execOld(t, root, "comments.db", oldComments)
	writeOld(t, root, "pagedata.db", "not a database")

	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := artifact.MoveState(ctx, data, db); err == nil {
		t.Fatal("a damaged pagedata.db gave no error")
	}
	if err := os.Remove(filepath.Join(root, "pagedata.db")); err != nil {
		t.Fatal(err)
	}
	execOld(t, root, "pagedata.db", oldPageData)
	if err := artifact.MoveState(ctx, data, db); err != nil {
		t.Fatal(err)
	}
	checkMoved(t, root, db)

	// A change of an old file has no effect now.
	writeOld(t, root, "records.json", `{"v":2,"records":{}}`)
	writeOld(t, root, "targets.json", `{"projects":{}}`)
	writeOld(t, root, "shares.json", `{"v":1,"shares":[]}`)
	execOld(t, root, "comments.db", `UPDATE comments SET text = 'Later'`)
	execOld(t, root, "pagedata.db", `UPDATE docs SET doc = CAST('{}' AS BLOB)`)
	if err := artifact.MoveState(ctx, data, db); err != nil {
		t.Fatal(err)
	}
	checkMoved(t, root, db)

	// The id of the deleted comment does not come again.
	c, err := artifact.NewCommentStore(db, nil, nil).Add(ctx, "notes-7k2q", 2, artifacts.CommentsAddArgs{Anchor: artifacts.Anchor{Block: "b1"}, Text: "New"})
	if err != nil || c.ID != "c4" {
		t.Fatalf("new comment %q %v", c.ID, err)
	}
}

// checkMoved reads each artifact, target, share, comment, batch, match and document of the old files.
func checkMoved(t *testing.T, root string, db *store.DB) {
	t.Helper()
	ctx := context.Background()
	var want struct {
		Records map[string]artifact.Record `json:"records"`
	}
	if err := json.Unmarshal([]byte(oldRecords), &want); err != nil {
		t.Fatal(err)
	}
	book, err := artifact.OpenBook(db)
	if err != nil || !reflect.DeepEqual(book.Records(), want.Records) {
		t.Fatalf("records %+v %v", book, err)
	}
	if got := newService(t, t.TempDir(), db).Targets().Projects; !reflect.DeepEqual(got, map[string]string{"ACME": "claude:work"}) {
		t.Fatalf("targets %v", got)
	}

	shares, err := artifact.NewShareBook(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	list := shares.List("notes-7k2q")
	one, live := shares.ByToken("token-one")
	two, _ := shares.ByToken("token-two")
	if len(list) != 2 || !live || two.RevokedAt == nil || one.ID != "one" || one.Version != 2 || !shares.Active("one") || shares.Active("two") {
		t.Fatalf("shares %+v", list)
	}

	comments := artifact.NewCommentStore(db, nil, nil)
	got := listComments(t, comments, "notes-7k2q")
	if len(got) != 2 || got[0].ID != "c1" || got[0].Text != "First" || got[0].Anchor.Block != "b1" || got[0].Crop == nil || got[0].Crop.W != 40 ||
		got[0].CreatedAt.UnixMilli() != 1000 || got[1].ID != "c2" || got[1].ParentID != "c1" || got[1].AuthorKind != artifacts.AuthorAgent {
		t.Fatalf("comments %+v", got)
	}
	batches, err := comments.Batches(ctx, artifact.BatchFilter{Artifact: "notes-7k2q"})
	if err != nil || len(batches) != 1 || batches[0].ID != "b1" || batches[0].Note != "Please" || !reflect.DeepEqual(batches[0].Comments, []string{"c1"}) ||
		batches[0].Delivery == nil || batches[0].Delivery.State != artifacts.DeliveryState("delivered") {
		t.Fatalf("batches %+v %v", batches, err)
	}
	matches, err := comments.Matches(ctx, "notes-7k2q", 0)
	if m := matches["c1"][2]; err != nil || m.Status != artifacts.AnchorStatus("changed") || m.Anchor == nil || m.Anchor.Block != "b2" {
		t.Fatalf("matches %+v %v", matches, err)
	}

	pages, err := artifact.NewPageData(db, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	manifest := &artifacts.Manifest{Type: artifacts.KindApp, Entry: "index.html", Capabilities: map[string]json.RawMessage{
		"db": json.RawMessage(`{"collections":{"notes":{"scope":"shared"},"prefs":{"scope":"viewer"}}}`)}}
	page := artifacts.Page{Version: artifacts.Version{ArtifactID: "notes-7k2q", N: 1, Manifest: manifest},
		Cap: artifacts.Cap{ArtifactID: "notes-7k2q", N: 1, Viewer: artifacts.ViewerOwner}}
	for _, doc := range []struct {
		collection, key, body string
		revision              int64
	}{{"notes", "a", `{"text":"Milk"}`, 3}, {"prefs", "me", `{"dark":true}`, 1}} {
		args, err := json.Marshal(artifacts.DBGetArgs{Collection: doc.collection, Key: doc.key})
		if err != nil {
			t.Fatal(err)
		}
		res, err := pages.Handle(ctx, page, artifacts.Request{V: artifacts.Protocol, Type: artifacts.FrameRequest, ID: "r1", Capability: artifacts.CapDB, Method: "get", Args: args})
		out, ok := res.(artifacts.DBGetResult)
		if err != nil || !ok || out.Record == nil || string(out.Record.Doc) != doc.body || out.Record.Revision != doc.revision {
			t.Fatalf("%s: %+v %v", doc.key, res, err)
		}
	}
}

// Writes at the same time to one artifact lose nothing.
func TestWritesAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	db := openState(t, t.TempDir())
	comments := artifact.NewCommentStore(db, nil, nil)
	pages, err := artifact.NewPageData(db, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	manifest := &artifacts.Manifest{Type: artifacts.KindApp, Entry: "index.html", Capabilities: map[string]json.RawMessage{
		"db": json.RawMessage(`{"collections":{"notes":{"scope":"shared"}}}`)}}
	page := artifacts.Page{Version: artifacts.Version{ArtifactID: "checklist", N: 1, Manifest: manifest},
		Cap: artifacts.Cap{ArtifactID: "checklist", N: 1, Viewer: artifacts.ViewerOwner}}
	call := func(method string, args any) any {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Error(err)
		}
		res, err := pages.Handle(ctx, page, artifacts.Request{V: artifacts.Protocol, Type: artifacts.FrameRequest, ID: "r1", Capability: artifacts.CapDB, Method: method, Args: raw})
		if err != nil {
			t.Error(err)
		}
		return res
	}
	const writes = 20
	var wg sync.WaitGroup
	for i := range writes {
		wg.Go(func() {
			call("put", artifacts.DBPutArgs{Collection: "notes", Key: "k" + strconv.Itoa(i), Doc: json.RawMessage(`{}`)})
		})
		wg.Go(func() {
			if _, err := comments.Add(ctx, "checklist", 1, artifacts.CommentsAddArgs{Anchor: artifacts.Anchor{Block: "b1"}, Text: "A note."}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	docs, ok := call("list", artifacts.DBListArgs{Collection: "notes"}).(artifacts.DBListResult)
	if !ok || len(docs.Items) != writes || len(listComments(t, comments, "checklist")) != writes {
		t.Fatalf("%d documents and %d comments, not %d", len(docs.Items), len(listComments(t, comments, "checklist")), writes)
	}
}
