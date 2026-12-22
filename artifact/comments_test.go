package artifact

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// agent is an agent that answers a comment from the CLI.
var agent = Actor{Type: wire.ActorAgent, Name: "claude", Via: "cli"}

// cta is the anchor of the comment tests: the element with the data-oid cta-start.
var cta = artifacts.Anchor{Element: &artifacts.ElementAnchor{OID: "cta-start", Tag: "button", Text: "Get started"}}

// review is the artifact of the store tests.
const review = "ui-preview-7k2q"

// openComments opens a comment store under root. It closes at the end of the test.
func openComments(t *testing.T, root string) *CommentStore {
	t.Helper()
	c, err := OpenCommentStore(root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// commentStore opens a comment store in a temporary folder.
func commentStore(t *testing.T) *CommentStore {
	t.Helper()
	return openComments(t, t.TempDir())
}

// writeComment keeps a pending comment of a person on v1 of the artifact id.
func writeComment(t *testing.T, c *CommentStore, id, text string) artifacts.Comment {
	t.Helper()
	com, err := c.New(context.Background(), id, artifacts.CommentNewArgs{Version: 1, Anchor: cta, Text: text}, human)
	if err != nil {
		t.Fatal(err)
	}
	return com
}

// listComments gives each comment of the artifact id.
func listComments(t *testing.T, c *CommentStore, id string) []artifacts.Comment {
	t.Helper()
	list, err := c.List(context.Background(), id, 0, artifacts.CommentsListArgs{})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// TestCommentStorePending: a person writes a pending comment and an agent an open one, each with
// its author. The file keeps them, so a new store reads them.
func TestCommentStorePending(t *testing.T) {
	root := t.TempDir()
	c := openComments(t, root)
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		by    Actor
		id    string
		state artifacts.CommentState
		kind  string
	}{
		{"person", human, "c1", artifacts.CommentPending, artifacts.AuthorUser},
		{"agent", agent, "c2", artifacts.CommentOpen, artifacts.AuthorAgent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			com, err := c.New(ctx, review, artifacts.CommentNewArgs{Version: 1, Anchor: cta, Text: "  Too close to the form. "}, tc.by)
			if err != nil || com.ID != tc.id || com.ArtifactID != review || com.Version != 1 || com.State != tc.state || com.AuthorKind != tc.kind ||
				com.Author != tc.by.Name || com.Revision != 1 || com.Text != "Too close to the form." || com.Anchor.Element == nil || com.Anchor.Element.OID != "cta-start" ||
				!com.CreatedAt.Equal(com.UpdatedAt) {
				t.Fatalf("%+v %v", com, err)
			}
		})
	}
	// A new store reads the file, with the times to the millisecond.
	again := openComments(t, root)
	first, _ := c.Get(ctx, "c1")
	got, err := again.Get(ctx, "c1")
	if err != nil || got.Text != first.Text || got.State != artifacts.CommentPending || !got.CreatedAt.Equal(first.CreatedAt.Truncate(time.Millisecond)) || c.Count(review) != 1 {
		t.Fatalf("%+v %v count %d", got, err, c.Count(review))
	}
	// The bridge add of a doc writes a pending comment of the owner of this Mac.
	doc, err := again.Add(ctx, "notes-7k2q", 3, artifacts.CommentsAddArgs{Anchor: artifacts.Anchor{Block: "b1"}, Text: "A note."})
	if err != nil || doc.State != artifacts.CommentPending || doc.AuthorKind != artifacts.AuthorUser || doc.Version != 3 || doc.Author != again.owner {
		t.Fatalf("%+v %v", doc, err)
	}
}

// TestCommentStoreEditDelete: a person edits and deletes a pending comment. An open comment
// changes no more.
func TestCommentStoreEditDelete(t *testing.T) {
	c := commentStore(t)
	ctx := context.Background()
	writeComment(t, c, review, "First")
	if _, err := c.Edit(ctx, "c1", "First, please move it."); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get(ctx, "c1"); got.Text != "First, please move it." || got.Revision != 2 {
		t.Fatalf("%+v", got)
	}
	writeComment(t, c, review, "Second")
	if err := c.Delete(ctx, "c2"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(ctx, "c2"); !server.NotFound.Of(err) {
		t.Fatalf("the deleted comment is still there: %v", err)
	}
	if _, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1}, human); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func() error{
		"edit":   func() error { _, err := c.Edit(ctx, "c1", "Late"); return err },
		"delete": func() error { return c.Delete(ctx, "c1") },
	} {
		if err := change(); !server.Conflict.Of(err) {
			t.Errorf("the %s of an open comment gave %v", name, err)
		}
	}
	if _, err := c.Edit(ctx, "c9", "x"); !server.NotFound.Of(err) {
		t.Errorf("an unknown comment gave %v", err)
	}
}

// TestCommentStoreSubmit: the pending comments of a version make one batch and become open. A
// comment of another version stays pending. With no pending comment, the submit is invalid.
func TestCommentStoreSubmit(t *testing.T) {
	c := commentStore(t)
	ctx := context.Background()
	writeComment(t, c, review, "One")
	writeComment(t, c, review, "Two")
	if _, err := c.New(ctx, review, artifacts.CommentNewArgs{Version: 2, Anchor: cta, Text: "Other version"}, human); err != nil {
		t.Fatal(err)
	}
	b, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1, Note: " Please look. "}, human)
	if err != nil || b.ID != "b1" || b.ArtifactID != review || b.Version != 1 || b.Note != "Please look." || b.Author != human.Name ||
		!reflect.DeepEqual(b.Comments, []string{"c1", "c2"}) {
		t.Fatalf("%+v %v", b, err)
	}
	for i, com := range listComments(t, c, review) {
		// The comment of v2 (the third) stays pending with no batch.
		want, rev, batch := artifacts.CommentOpen, int64(2), "b1"
		if i == 2 {
			want, rev, batch = artifacts.CommentPending, 1, ""
		}
		if com.State != want || com.Revision != rev || com.Batch != batch {
			t.Fatalf("%+v", com)
		}
	}
	if got, err := c.Batch(ctx, "b1"); err != nil || got.ID != "b1" || got.Note != b.Note || got.Author != b.Author || !reflect.DeepEqual(got.Comments, b.Comments) {
		t.Fatalf("batch %+v %v", got, err)
	}
	if _, err := c.Batch(ctx, "b9"); !server.NotFound.Of(err) {
		t.Errorf("an unknown batch gave %v", err)
	}
	if _, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1}, human); !server.Invalid.Of(err) || err.Error() != "No pending comments." {
		t.Fatalf("the second submit gave %v", err)
	}
	for name, in := range map[string]artifacts.CommentSubmitArgs{
		"no version": {Note: "x"},
		"long note":  {Version: 2, Note: strings.Repeat("é", MaxCommentText+1)},
	} {
		if _, err := c.Submit(ctx, review, in, human); !server.Invalid.Of(err) {
			t.Errorf("%s gave %v", name, err)
		}
	}
	// The comment of v2 makes the second batch.
	if b, err = c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 2}, human); err != nil || b.ID != "b2" || !reflect.DeepEqual(b.Comments, []string{"c3"}) {
		t.Fatalf("%+v %v", b, err)
	}
}

// TestClaimCompareAndSet: a claim moves the delivery only from a state that it names. A claim from a state that
// changed gives false and calls no onChange. A claim to delivered sets the time. An unknown batch is NotFound.
func TestClaimCompareAndSet(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 31, 5, 0, time.UTC)
	var changes []CommentChange
	c, err := OpenCommentStore(t.TempDir(), func() time.Time { return at }, func(ch CommentChange) { changes = append(changes, ch) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := context.Background()
	writeComment(t, c, review, "One")
	if _, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1}, human); err != nil {
		t.Fatal(err)
	}
	done := wire.ArtifactDelivery{State: wire.ArtifactDeliveryDone, Path: wire.ArtifactPathRuntime, Session: "pane-1"}
	sending := wire.ArtifactDelivery{State: wire.ArtifactDeliverySending, Path: wire.ArtifactPathRuntime, Session: "pane-1"}
	for _, tc := range []struct {
		name    string
		from    []string
		to      wire.ArtifactDelivery
		ok      bool
		changes int
	}{
		{"reserved has it", []string{wire.ArtifactDeliveryReserved}, done, false, 0},
		{"queued to sending", []string{wire.ArtifactDeliveryQueued, wire.ArtifactDeliveryReserved}, sending, true, 1},
		{"queued no more", []string{wire.ArtifactDeliveryQueued}, done, false, 0},
		{"sending to delivered", []string{wire.ArtifactDeliverySending}, done, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(changes)
			if ok, err := c.Claim(ctx, "b1", tc.from, tc.to); err != nil || ok != tc.ok || len(changes) != before+tc.changes {
				t.Fatalf("ok %v err %v changes %d, want ok %v changes %+d", ok, err, len(changes)-before, tc.ok, tc.changes)
			}
		})
	}
	if d, err := c.Delivery(ctx, "b1"); err != nil || d.State != wire.ArtifactDeliveryDone || d.Path != wire.ArtifactPathRuntime || d.Session != "pane-1" ||
		d.At == nil || !d.At.Equal(at) {
		t.Fatalf("delivery %+v %v", d, err)
	}
	if b, err := c.Batch(ctx, "b1"); err != nil || b.Delivery == nil || b.Delivery.State != artifacts.DeliveryDone || !reflect.DeepEqual(b.Comments, []string{"c1"}) {
		t.Fatalf("batch %+v %v", b, err)
	}
	ch := changes[len(changes)-1]
	if ch.Op != opDelivered || ch.Actor != (Actor{}) || ch.ArtifactID != review || ch.Batch == nil || ch.Batch.ID != "b1" ||
		ch.Delivery == nil || ch.Delivery.State != wire.ArtifactDeliveryDone || ch.Delivery.At == nil {
		t.Fatalf("the change of the delivery: %+v", ch)
	}
	// A reserved batch shows as sending to the tray, and keeps its state for the API.
	writeComment(t, c, review, "Two")
	if _, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1}, human); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Claim(ctx, "b2", []string{wire.ArtifactDeliveryQueued}, wire.ArtifactDelivery{State: wire.ArtifactDeliveryReserved}); err != nil || !ok {
		t.Fatalf("the reservation: %v %v", ok, err)
	}
	if b, _ := c.Batch(ctx, "b2"); b.Delivery == nil || b.Delivery.State != artifacts.DeliverySending {
		t.Fatalf("a reserved batch shows as %+v", b.Delivery)
	}
	if d, _ := c.Delivery(ctx, "b2"); d.State != wire.ArtifactDeliveryReserved || d.At != nil {
		t.Fatalf("the reservation is %+v", d)
	}
	// An unknown batch is NotFound for each read and for a claim.
	_, claimErr := c.Claim(ctx, "b9", []string{wire.ArtifactDeliveryQueued}, done)
	_, batchErr := c.Batch(ctx, "b9")
	_, deliveryErr := c.Delivery(ctx, "b9")
	for _, err := range []error{claimErr, batchErr, deliveryErr} {
		if !server.NotFound.Of(err) {
			t.Errorf("an unknown batch gave %v", err)
		}
	}
}

// TestStoreBatches: Batches filters by artifact, by state and by an open comment, oldest first, and each batch
// lists its comments.
func TestStoreBatches(t *testing.T) {
	c := commentStore(t)
	ctx := context.Background()
	writeComment(t, c, review, "One")
	if _, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1}, human); err != nil {
		t.Fatal(err)
	}
	writeComment(t, c, review, "Two")
	writeComment(t, c, "other-7k2q", "Other")
	if _, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1}, human); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Submit(ctx, "other-7k2q", artifacts.CommentSubmitArgs{Version: 1}, human); err != nil {
		t.Fatal(err)
	}
	ids := func(f BatchFilter) string {
		t.Helper()
		list, err := c.Batches(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(list))
		for _, b := range list {
			out = append(out, b.ID+":"+strings.Join(b.Comments, ","))
		}
		return strings.Join(out, " ")
	}
	if got := ids(BatchFilter{States: []string{wire.ArtifactDeliveryQueued}}); got != "b1:c1 b2:c2 b3:c3" {
		t.Fatalf("queued: %q", got)
	}
	if got := ids(BatchFilter{Artifact: review}); got != "b1:c1 b2:c2" {
		t.Fatalf("artifact: %q", got)
	}
	// A resolved thread takes its batch out of the open ones.
	if _, err := c.Resolve(ctx, "c1", human); err != nil {
		t.Fatal(err)
	}
	if got := ids(BatchFilter{Open: true}); got != "b2:c2 b3:c3" {
		t.Fatalf("open: %q", got)
	}
	if got := ids(BatchFilter{States: []string{wire.ArtifactDeliveryDone}}); got != "" {
		t.Fatalf("delivered: %q", got)
	}
}

// TestStoreAddsColumns: a file of the first store has no column of the delivery and no column of the crop. It
// opens, gets the columns, its batches are queued and its comments have no crop. A second open changes nothing.
func TestStoreAddsColumns(t *testing.T) {
	root := t.TempDir()
	old, err := sql.Open("sqlite", filepath.Join(root, "comments.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.Exec(`CREATE TABLE batches (id INTEGER PRIMARY KEY AUTOINCREMENT, artifact TEXT NOT NULL, version INTEGER NOT NULL,
		note TEXT NOT NULL, author TEXT NOT NULL, created_at INTEGER NOT NULL);
		INSERT INTO batches (artifact, version, note, author, created_at) VALUES ('ui-preview-7k2q', 1, '', 'you', 0);
		CREATE TABLE comments (id INTEGER PRIMARY KEY AUTOINCREMENT, artifact TEXT NOT NULL, version INTEGER NOT NULL,
			parent INTEGER NOT NULL DEFAULT 0, anchor TEXT NOT NULL, text TEXT NOT NULL, author_kind TEXT NOT NULL, author TEXT NOT NULL,
			state TEXT NOT NULL, batch INTEGER NOT NULL DEFAULT 0, addressed INTEGER NOT NULL DEFAULT 0, revision INTEGER NOT NULL,
			created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
		INSERT INTO comments (artifact, version, parent, anchor, text, author_kind, author, state, revision, created_at, updated_at)
		VALUES ('ui-preview-7k2q', 1, 0, '{"block":"intro"}', 'Old', 'user', 'you', 'open', 1, 0, 0)`)
	old.Close()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		c := openComments(t, root)
		b, err := c.Batch(context.Background(), "b1")
		if err != nil || b.ArtifactID != review || b.Delivery == nil || b.Delivery.State != artifacts.DeliveryQueued || b.Delivery.Label != "" {
			t.Fatalf("batch %+v %v", b, err)
		}
		if com, err := c.Get(context.Background(), "c1"); err != nil || com.Text != "Old" || com.Crop != nil {
			t.Fatalf("comment %+v %v", com, err)
		}
		c.Close()
	}
}

// TestCommentStoreReply: the answer of an agent is open, and it sets the root to addressed with
// the version it names. The answer of a person is pending; its submit sets an addressed root
// open again. A pending thread and a resolved thread take no reply.
func TestCommentStoreReply(t *testing.T) {
	c := commentStore(t)
	ctx := context.Background()
	writeComment(t, c, review, "Too close.")
	if _, err := c.Reply(ctx, "c1", "Done", 2, agent); !server.Conflict.Of(err) {
		t.Fatalf("a reply to a pending thread gave %v", err)
	}
	if _, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1}, human); err != nil {
		t.Fatal(err)
	}
	reply, err := c.Reply(ctx, "c1", "Moved it.", 2, agent)
	if err != nil || reply.ID != "c2" || reply.ParentID != "c1" || reply.Version != 1 || reply.State != artifacts.CommentOpen || reply.AuthorKind != artifacts.AuthorAgent ||
		reply.Author != agent.Name || reply.Addressed != 2 || reply.Anchor.Element == nil || reply.Anchor.Element.OID != "cta-start" {
		t.Fatalf("%+v %v", reply, err)
	}
	if got, _ := c.Get(ctx, "c1"); got.State != artifacts.CommentAddressed || got.Addressed != 2 || got.Revision != 3 {
		t.Fatalf("the root is not addressed: %+v", got)
	}
	late, err := c.Reply(ctx, "c1", "Thanks. One more thing.", 0, human)
	if err != nil || late.ID != "c3" || late.State != artifacts.CommentPending || late.AuthorKind != artifacts.AuthorUser || late.Addressed != 0 {
		t.Fatalf("%+v %v", late, err)
	}
	if _, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1}, human); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Get(ctx, "c1"); got.State != artifacts.CommentOpen || got.Revision != 4 || got.Addressed != 2 {
		t.Fatalf("the root is not open again: %+v", got)
	}
	if _, err := c.Reply(ctx, "c1", "  ", 0, agent); !server.Invalid.Of(err) {
		t.Errorf("an empty reply gave %v", err)
	}
	if _, err := c.Reply(ctx, "c9", "x", 0, agent); !server.NotFound.Of(err) {
		t.Errorf("an unknown comment gave %v", err)
	}
	if _, err := c.Resolve(ctx, "c1", human); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reply(ctx, "c1", "Late", 0, agent); !server.Conflict.Of(err) {
		t.Errorf("a reply to a resolved thread gave %v", err)
	}
}

// TestCommentStoreResolve: a root resolves once. A reply and a pending comment are refused.
func TestCommentStoreResolve(t *testing.T) {
	c := commentStore(t)
	ctx := context.Background()
	writeComment(t, c, review, "One")
	if _, err := c.Resolve(ctx, "c1", human); !server.Conflict.Of(err) {
		t.Fatalf("the resolve of a pending comment gave %v", err)
	}
	if _, err := c.Submit(ctx, review, artifacts.CommentSubmitArgs{Version: 1}, human); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reply(ctx, "c1", "Done", 0, agent); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Resolve(ctx, "c2", human); !server.Conflict.Of(err) {
		t.Fatalf("the resolve of a reply gave %v", err)
	}
	root, err := c.Resolve(ctx, "c1", human)
	if err != nil || root.ID != "c1" || root.State != artifacts.CommentResolved || root.Revision != 3 {
		t.Fatalf("%+v %v", root, err)
	}
	if _, err := c.Resolve(ctx, "c1", human); !server.Conflict.Of(err) {
		t.Errorf("the second resolve gave %v", err)
	}
	if _, err := c.Resolve(ctx, "c9", human); !server.NotFound.Of(err) {
		t.Errorf("an unknown comment gave %v", err)
	}
}

// TestCommentStoreLimits: a comment with no text, a text over the limit, a comment with no
// place and a place over the limit are invalid. So is the 101st pending comment. An open comment
// of an agent does not count.
func TestCommentStoreLimits(t *testing.T) {
	c := commentStore(t)
	ctx := context.Background()
	for name, in := range map[string]artifacts.CommentNewArgs{
		"empty text": {Version: 1, Anchor: cta, Text: " \n "},
		"long text":  {Version: 1, Anchor: cta, Text: strings.Repeat("é", MaxCommentText+1)},
		"no place":   {Version: 1, Text: "Where?"},
		"big place":  {Version: 1, Anchor: artifacts.Anchor{Block: strings.Repeat("a", MaxAnchorBytes+1)}, Text: "Here"},
	} {
		if _, err := c.New(ctx, review, in, human); !server.Invalid.Of(err) {
			t.Errorf("%s gave %v", name, err)
		}
	}
	if _, err := c.New(ctx, review, artifacts.CommentNewArgs{Version: 1, Anchor: cta, ParentID: "c7", Text: "A reply"}, human); !server.NotFound.Of(err) {
		t.Errorf("a reply to an unknown comment gave %v", err)
	}
	if _, err := c.New(ctx, review, artifacts.CommentNewArgs{Version: 1, Anchor: cta, Text: "A question"}, agent); err != nil {
		t.Fatal(err)
	}
	for range MaxPending {
		writeComment(t, c, review, "Pending")
	}
	if _, err := c.New(ctx, review, artifacts.CommentNewArgs{Version: 1, Anchor: cta, Text: "One more"}, human); !server.Invalid.Of(err) || !strings.Contains(err.Error(), "100") {
		t.Fatalf("the 101st pending comment gave %v", err)
	}
}

// TestCommentStoreImportJSON: the file of the old store moves into the store one time. Open and
// sent become open, and a reply points at the new id of its root. The file is renamed. A file
// that does not decode stays, and gives an error.
func TestCommentStoreImportJSON(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "comments.json")
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	com := func(id, state string) artifacts.Comment {
		return artifacts.Comment{ID: id, ArtifactID: review, Version: 1, Anchor: cta, AuthorKind: artifacts.AuthorUser, Author: "you", State: artifacts.CommentState(state), Revision: 1, CreatedAt: at, UpdatedAt: at}
	}
	c1, c2, c3 := com("c1", "open"), com("c2", "sent"), com("c3", "resolved")
	c1.Text, c2.Text, c3.Text = "First", "Second", "Third"
	c4 := com("c4", "open")
	c4.ParentID, c4.Text, c4.Anchor = "c3", "A reply", artifacts.Anchor{}
	other := com("c9", "open")
	other.ArtifactID, other.Text, other.Anchor = "aaa-1111", "Other artifact", artifacts.Anchor{}
	raw, err := json.Marshal(map[string][]artifacts.Comment{"aaa-1111": {other}, review: {c1, c2, c3, c4}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	c := openComments(t, root)
	if n, err := c.ImportJSON(path); err != nil || n != 5 {
		t.Fatalf("%d %v", n, err)
	}
	// The comments of aaa-1111 come first, so the ids of the review move by one.
	list := listComments(t, c, review)
	if len(list) != 4 || list[0].ID != "c2" || list[0].Text != "First" || list[0].State != artifacts.CommentOpen || !list[0].CreatedAt.Equal(at) ||
		list[0].Anchor.Element == nil || list[0].Anchor.Element.OID != "cta-start" || list[1].State != artifacts.CommentOpen ||
		list[2].ID != "c4" || list[2].State != artifacts.CommentResolved || list[3].ID != "c5" || list[3].ParentID != "c4" || c.Count(review) != 3 {
		t.Fatalf("%+v count %d", list, c.Count(review))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the old file stays: %v", err)
	}
	if _, err := os.Stat(path + ".imported"); err != nil {
		t.Errorf("the renamed file is not there: %v", err)
	}
	if n, err := c.ImportJSON(path); err != nil || n != 0 {
		t.Errorf("the second import gave %d %v", n, err)
	}
	// A file that does not decode stays, and gives an error. A missing file imports 0.
	bad := filepath.Join(t.TempDir(), "comments.json")
	if err := os.WriteFile(bad, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	other2 := openComments(t, t.TempDir())
	if n, err := other2.ImportJSON(bad); err == nil || n != 0 {
		t.Errorf("a bad file gave %d %v", n, err)
	}
	if _, err := os.Stat(bad); err != nil {
		t.Errorf("the bad file is gone: %v", err)
	}
	if n, err := other2.ImportJSON(filepath.Join(t.TempDir(), "comments.json")); err != nil || n != 0 {
		t.Errorf("a missing file gave %d %v", n, err)
	}
}

// elementWith gives the anchor of the button with the data-oid and the text.
func elementWith(oid, text string) artifacts.Anchor {
	return artifacts.Anchor{Element: &artifacts.ElementAnchor{OID: oid, Tag: "button", Text: text}}
}

// agentThread adds an open comment of an agent on version n of the artifact id, at the anchor a.
func agentThread(t *testing.T, c *CommentStore, id string, n int, a artifacts.Anchor) artifacts.Comment {
	t.Helper()
	com, err := c.New(context.Background(), id, artifacts.CommentNewArgs{Version: n, Anchor: a, Text: "A thread."}, agent)
	if err != nil {
		t.Fatal(err)
	}
	return com
}

// TestCommentStoreAnchored: a report of a page takes a pending row and a row of the source, and sets the check to
// layout. A report with no anchor keeps the anchor of the row unless its status is missing. A row of the layout
// stays. A report on a version at the origin, on a comment of another artifact, or with a status that is not valid
// is Invalid.
func TestCommentStoreAnchored(t *testing.T) {
	c := commentStore(t)
	ctx := context.Background()
	a := agentThread(t, c, review, 1, elementWith("a", "Alpha"))
	b := agentThread(t, c, review, 1, elementWith("b", "Alpha"))
	other := agentThread(t, c, "other-7k2q", 1, elementWith("a", "Alpha"))
	placed := artifacts.Anchor{Element: &artifacts.ElementAnchor{OID: "a", Path: "main > button", Tag: "button"}}
	for id, status := range map[string]artifacts.AnchorStatus{a.ID: artifacts.AnchorPending, b.ID: artifacts.AnchorSame} {
		m := artifacts.AnchorMatch{Version: 2, Status: status, Anchor: &placed, Check: artifacts.CheckSource}
		if wrote, err := c.SaveMatch(ctx, id, m); err != nil || !wrote {
			t.Fatalf("%s: wrote %v, %v", id, wrote, err)
		}
		// A row is written one time.
		if wrote, err := c.SaveMatch(ctx, id, m); err != nil || wrote {
			t.Fatalf("%s: wrote %v a second time, %v", id, wrote, err)
		}
	}
	moved := artifacts.Anchor{Element: &artifacts.ElementAnchor{OID: "b", Path: "section > button", Tag: "button"}}
	report := artifacts.CommentsAnchoredArgs{Version: 2, Reports: []artifacts.AnchorReport{
		{CommentID: a.ID, Status: artifacts.AnchorMissing},
		{CommentID: b.ID, Status: artifacts.AnchorChanged, Anchor: &moved, Changes: []string{"box"}},
	}}
	if n, err := c.Anchored(ctx, review, report); err != nil || n != 2 {
		t.Fatalf("changed %d, %v", n, err)
	}
	want := map[string]string{
		a.ID: `{"version":2,"status":"missing","check":"layout"}`,
		b.ID: `{"version":2,"status":"changed","anchor":{"element":{"oid":"b","path":"section \u003e button","tag":"button"}},"changes":["box"],"check":"layout"}`,
	}
	rows := func() map[string]map[int]artifacts.AnchorMatch {
		t.Helper()
		got, err := c.matches(ctx, review, 0)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for id, raw := range want {
		if got, _ := json.Marshal(rows()[id][2]); string(got) != raw {
			t.Errorf("%s: got %s, want %s", id, got, raw)
		}
	}
	// A row of the layout stays.
	if n, err := c.Anchored(ctx, review, report); err != nil || n != 0 {
		t.Fatalf("a second report changed %d rows, %v", n, err)
	}
	// A report on a version at the origin, on a comment of another artifact, an unknown comment, or with a status
	// that is not valid is Invalid. Each one changes nothing.
	for name, in := range map[string]artifacts.CommentsAnchoredArgs{
		"at the origin":    {Version: 1, Reports: []artifacts.AnchorReport{{CommentID: a.ID, Status: artifacts.AnchorSame}}},
		"another artifact": {Version: 2, Reports: []artifacts.AnchorReport{{CommentID: other.ID, Status: artifacts.AnchorSame}}},
		"unknown comment":  {Version: 2, Reports: []artifacts.AnchorReport{{CommentID: "c9", Status: artifacts.AnchorSame}}},
		"bad status":       {Version: 2, Reports: []artifacts.AnchorReport{{CommentID: a.ID, Status: "bogus"}}},
	} {
		if _, err := c.Anchored(ctx, review, in); !server.Invalid.Of(err) {
			t.Errorf("%s gave %v", name, err)
		}
	}
	for id, raw := range want {
		if got, _ := json.Marshal(rows()[id][2]); string(got) != raw {
			t.Errorf("%s after the refused reports: got %s, want %s", id, got, raw)
		}
	}
	if got := rows()[other.ID]; len(got) != 0 {
		t.Errorf("the comment of the other artifact got rows: %+v", got)
	}
}

// TestCommentsListAllVersions: all gives the threads of each version, newest first, with the match of each root in
// version in, and Orphaned when the anchor is missing there. A thread that starts at or after in has no match. A
// list by version keeps the order of the ids. The list of the bridge takes the version of the page.
func TestCommentsListAllVersions(t *testing.T) {
	n := 0
	c, err := OpenCommentStore(t.TempDir(), func() time.Time { n++; return time.Unix(int64(n), 0).UTC() }, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := context.Background()
	a := agentThread(t, c, review, 1, elementWith("a", "Alpha"))
	b := agentThread(t, c, review, 1, elementWith("b", "Alpha"))
	agentThread(t, c, review, 3, elementWith("a", "Alpha"))
	if _, err := c.Reply(ctx, a.ID, "Done.", 0, agent); err != nil {
		t.Fatal(err)
	}
	placed := artifacts.Anchor{Element: &artifacts.ElementAnchor{OID: "a", Path: "main > button", Tag: "button"}}
	for id, m := range map[string]artifacts.AnchorMatch{
		a.ID: {Version: 2, Status: artifacts.AnchorSame, Anchor: &placed, Check: artifacts.CheckSource},
		b.ID: {Version: 2, Status: artifacts.AnchorMissing, Check: artifacts.CheckSource},
	} {
		if wrote, err := c.SaveMatch(ctx, id, m); err != nil || !wrote {
			t.Fatalf("%s: wrote %v, %v", id, wrote, err)
		}
	}
	// c3 is the thread of v3, c2 is missing in v2, c1 is at the same place, and c4 is the reply of c1.
	list, err := c.listIn(ctx, review, 0, artifacts.CommentsListArgs{AllVersions: true}, 2)
	if err != nil || commentIDs(list) != "c3 c2 c1 c4" {
		t.Fatalf("%v %s", err, commentIDs(list))
	}
	if raw, _ := json.Marshal(list); !strings.Contains(string(raw), `"orphaned":true,"match":{"version":2,"status":"missing","check":"source"}`) ||
		!strings.Contains(string(raw), `"orphaned":false,"match":{"version":2,"status":"same","anchor":`) ||
		strings.Count(string(raw), `"match":`) != 2 {
		t.Fatalf("the list: %s", raw)
	}
	for _, com := range list {
		want := map[string]artifacts.AnchorStatus{"c1": artifacts.AnchorSame, "c2": artifacts.AnchorMissing}[com.ID]
		if (com.Match == nil) != (want == "") || (com.Match != nil && (com.Match.Status != want || com.Match.Version != 2)) ||
			com.Orphaned != (want == artifacts.AnchorMissing) {
			t.Errorf("%s: match %+v, want status %q", com.ID, com.Match, want)
		}
	}
	// In v3, the thread of v3 is at its own version: no match.
	if list, err = c.listIn(ctx, review, 0, artifacts.CommentsListArgs{AllVersions: true}, 3); err != nil || commentIDs(list) != "c3 c2 c1 c4" {
		t.Fatalf("%v %s", err, commentIDs(list))
	}
	for _, com := range list {
		if com.Match != nil {
			t.Errorf("%s has a match in v3: %+v", com.ID, com.Match)
		}
	}
	// The threads of v1 keep the order of their ids, with their match in v2.
	if list, err = c.listIn(ctx, review, 1, artifacts.CommentsListArgs{}, 2); err != nil || commentIDs(list) != "c1 c2 c4" {
		t.Fatalf("%v %s", err, commentIDs(list))
	}
	// The bridge gives the list of the page: version 2 holds the threads of v2, here none.
	if list, err = c.List(ctx, review, 2, artifacts.CommentsListArgs{}); err != nil || len(list) != 0 {
		t.Fatalf("%v %s", err, commentIDs(list))
	}
	if list, err = c.List(ctx, review, 2, artifacts.CommentsListArgs{AllVersions: true}); err != nil || commentIDs(list) != "c3 c2 c1 c4" || list[2].Match == nil {
		t.Fatalf("%v %s", err, commentIDs(list))
	}
}
