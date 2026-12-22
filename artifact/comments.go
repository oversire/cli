package artifact

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// The limits of the comments of an artifact.
const (
	// MaxCommentText is the length of the text of a comment, or of the note of a batch, at most.
	MaxCommentText = 4000
	// MaxPending is the number of pending comments of an artifact at most.
	MaxPending = 100
	// MaxAnchorBytes is the size of the JSON of an anchor at most.
	MaxAnchorBytes = 8 << 10
)

// CommentOp is what a change of the comment store did.
type CommentOp string

const (
	opAdded     CommentOp = "added"
	opEdited    CommentOp = "edited"
	opDeleted   CommentOp = "deleted"
	opSubmitted CommentOp = "submitted"
	opReplied   CommentOp = "replied"
	opResolved  CommentOp = "resolved"
)

// CommentChange is one change of the comment store after its commit: the comment that changed
// (the reply for a reply), the batch of a submit, and who did it.
type CommentChange struct {
	Op         CommentOp
	ArtifactID string
	Comment    artifacts.Comment
	Batch      *artifacts.Batch
	Actor      Actor
}

// BatchSink takes each batch that a submit makes.
type BatchSink interface {
	BatchSubmitted(ctx context.Context, b artifacts.Batch)
}

// CommentStore is the comments capability of the This Mac host: the comments and the batches of
// each artifact in one SQLite file. A comment id is c<n> and a batch id is b<n>. onChange gets
// each change after its commit.
type CommentStore struct {
	db       *sql.DB
	now      func() time.Time
	onChange func(CommentChange)
	// owner names the person of this Mac, who writes from the owner page and from a doc.
	owner string
}

// OpenCommentStore opens the comments under root: the file <root>/comments.db. It makes each one
// when it is missing. now is the clock; nil is time.Now.
func OpenCommentStore(root string, now func() time.Time, onChange func(CommentChange)) (*CommentStore, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, "comments.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS comments (id INTEGER PRIMARY KEY AUTOINCREMENT, artifact TEXT NOT NULL, version INTEGER NOT NULL,
			parent INTEGER NOT NULL DEFAULT 0, anchor TEXT NOT NULL, text TEXT NOT NULL, author_kind TEXT NOT NULL, author TEXT NOT NULL,
			state TEXT NOT NULL, batch INTEGER NOT NULL DEFAULT 0, addressed INTEGER NOT NULL DEFAULT 0, revision INTEGER NOT NULL,
			created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
		CREATE INDEX IF NOT EXISTS comments_artifact ON comments (artifact);
		CREATE TABLE IF NOT EXISTS batches (id INTEGER PRIMARY KEY AUTOINCREMENT, artifact TEXT NOT NULL, version INTEGER NOT NULL,
			note TEXT NOT NULL, author TEXT NOT NULL, created_at INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &CommentStore{db: db, now: now, onChange: onChange, owner: cmp.Or(OwnerName(), "you")}, nil
}

// Close closes the file of the comments.
func (c *CommentStore) Close() error { return c.db.Close() }

// List gives the comments of version n of the artifact id, pending ones too, in the order of
// their ids. n 0 is each version. A draft has no comments: they go on a saved version only.
func (c *CommentStore) List(ctx context.Context, id string, n int, args artifacts.CommentsListArgs) ([]artifacts.Comment, error) {
	if _, ok := draftID(id); ok {
		return nil, nil
	}
	where, q := "artifact = ?", []any{id}
	if n != 0 {
		where, q = where+" AND version = ?", append(q, n)
	}
	if args.State != "" {
		where, q = where+" AND state = ?", append(q, args.State)
	}
	return c.query(ctx, where, q...)
}

// Add keeps a pending comment of a person on version n of the artifact id: the add of a doc
// through the bridge. A draft refuses it: a comment goes on a saved version only.
func (c *CommentStore) Add(ctx context.Context, id string, n int, args artifacts.CommentsAddArgs) (artifacts.Comment, error) {
	if _, ok := draftID(id); ok {
		return artifacts.Comment{}, artifacts.ErrForbidden
	}
	return c.New(ctx, id, artifacts.CommentNewArgs{Version: n, Anchor: args.Anchor, Text: args.Text, ParentID: args.ParentID},
		Actor{Type: wire.ActorHuman, Name: c.owner, Via: "web"})
}

// New keeps a comment on the artifact id, or a reply when in.ParentID names a comment of it. A
// person writes a pending comment; an agent writes an open one. A reply takes the version and
// the anchor of the root of its thread.
// Errors: Invalid for an empty text, a text over MaxCommentText, an empty anchor on a top-level
// comment, an anchor over MaxAnchorBytes, and MaxPending pending comments; NotFound for an
// unknown parent; Conflict for a reply to a pending or resolved thread.
func (c *CommentStore) New(ctx context.Context, id string, in artifacts.CommentNewArgs, by Actor) (artifacts.Comment, error) {
	text, err := commentText(in.Text)
	if err != nil {
		return artifacts.Comment{}, err
	}
	now := c.now().UTC()
	com := artifacts.Comment{ArtifactID: id, Version: in.Version, Anchor: in.Anchor, Text: text, AuthorKind: artifacts.AuthorUser,
		Author: by.Name, State: artifacts.CommentPending, Revision: 1, CreatedAt: now, UpdatedAt: now}
	if by.Type == wire.ActorAgent {
		com.AuthorKind, com.State = artifacts.AuthorAgent, artifacts.CommentOpen
	}
	if in.ParentID != "" {
		_, root, err := c.thread(ctx, in.ParentID)
		if err != nil {
			return artifacts.Comment{}, err
		}
		if root.ArtifactID != id {
			return artifacts.Comment{}, server.Refuse(server.NotFound, "No comment %s of the artifact.", in.ParentID)
		}
		if err := openThread(root); err != nil {
			return artifacts.Comment{}, err
		}
		com.Version, com.Anchor, com.ParentID = root.Version, root.Anchor, root.ID
	} else if com.Anchor.Empty() {
		return artifacts.Comment{}, server.Refuse(server.Invalid, "Give the place of the comment: an element, a quote or a block.")
	}
	if com.State == artifacts.CommentPending {
		if err := c.room(ctx, id); err != nil {
			return artifacts.Comment{}, err
		}
	}
	if err := c.keep(ctx, &com); err != nil {
		return artifacts.Comment{}, err
	}
	c.changed(CommentChange{Op: opAdded, ArtifactID: id, Comment: com, Actor: by})
	return com, nil
}

// Edit changes the text of a pending comment.
// Errors: NotFound for an unknown comment; Conflict when it is not pending; Invalid for the text.
func (c *CommentStore) Edit(ctx context.Context, id, text string) (artifacts.Comment, error) {
	com, err := c.Get(ctx, id)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if err := pending(com); err != nil {
		return artifacts.Comment{}, err
	}
	if com.Text, err = commentText(text); err != nil {
		return artifacts.Comment{}, err
	}
	com.Revision, com.UpdatedAt = com.Revision+1, c.now().UTC()
	n, _ := numID('c', id)
	if _, err := c.db.ExecContext(ctx, `UPDATE comments SET text = ?, revision = ?, updated_at = ? WHERE id = ?`,
		com.Text, com.Revision, com.UpdatedAt.UnixMilli(), n); err != nil {
		return artifacts.Comment{}, err
	}
	c.changed(CommentChange{Op: opEdited, ArtifactID: com.ArtifactID, Comment: com})
	return com, nil
}

// Delete removes a pending comment. A thread that is pending takes no reply.
// Errors: NotFound for an unknown comment; Conflict when it is not pending.
func (c *CommentStore) Delete(ctx context.Context, id string) error {
	com, err := c.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := pending(com); err != nil {
		return err
	}
	n, _ := numID('c', id)
	if _, err := c.db.ExecContext(ctx, `DELETE FROM comments WHERE id = ?`, n); err != nil {
		return err
	}
	c.changed(CommentChange{Op: opDeleted, ArtifactID: com.ArtifactID, Comment: com})
	return nil
}

// Submit sends the pending comments of version in.Version of the artifact id as one batch: each
// one becomes open with the id of the batch, and an addressed root with a submitted reply is
// open again.
// Errors: Invalid for no version, a note over MaxCommentText, and when no comment of the version
// is pending.
func (c *CommentStore) Submit(ctx context.Context, id string, in artifacts.CommentSubmitArgs, by Actor) (artifacts.Batch, error) {
	switch {
	case in.Version == 0:
		return artifacts.Batch{}, server.Refuse(server.Invalid, "Give the version of the comments to submit.")
	case utf8.RuneCountInString(in.Note) > MaxCommentText:
		return artifacts.Batch{}, server.Refuse(server.Invalid, "The note of a batch is at most %d characters.", MaxCommentText)
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return artifacts.Batch{}, err
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction gives ErrTxDone
	where, q := "artifact = ? AND state = ? AND version = ?", []any{id, artifacts.CommentPending, in.Version}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM comments WHERE `+where+` ORDER BY id`, q...)
	if err != nil {
		return artifacts.Batch{}, err
	}
	var nums []int64
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return artifacts.Batch{}, err
		}
		nums = append(nums, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return artifacts.Batch{}, err
	}
	if len(nums) == 0 {
		return artifacts.Batch{}, server.Refuse(server.Invalid, "No pending comments.")
	}
	now := c.now().UTC()
	res, err := tx.ExecContext(ctx, `INSERT INTO batches (artifact, version, note, author, created_at) VALUES (?, ?, ?, ?, ?)`,
		id, in.Version, strings.TrimSpace(in.Note), by.Name, now.UnixMilli())
	if err != nil {
		return artifacts.Batch{}, err
	}
	num, err := res.LastInsertId()
	if err != nil {
		return artifacts.Batch{}, err
	}
	batch := "b" + strconv.FormatInt(num, 10)
	if _, err := tx.ExecContext(ctx, `UPDATE comments SET state = ?, batch = ?, revision = revision + 1, updated_at = ? WHERE `+where,
		append([]any{artifacts.CommentOpen, num, now.UnixMilli()}, q...)...); err != nil {
		return artifacts.Batch{}, err
	}
	// The root of an addressed thread with a reply in the batch is open again.
	if _, err := tx.ExecContext(ctx, `UPDATE comments SET state = ?, revision = revision + 1, updated_at = ?
		WHERE artifact = ? AND state = ? AND id IN (SELECT parent FROM comments WHERE batch = ? AND parent != 0)`,
		artifacts.CommentOpen, now.UnixMilli(), id, artifacts.CommentAddressed, num); err != nil {
		return artifacts.Batch{}, err
	}
	if err := tx.Commit(); err != nil {
		return artifacts.Batch{}, err
	}
	b := artifacts.Batch{ID: batch, ArtifactID: id, Version: in.Version, Note: strings.TrimSpace(in.Note), Author: by.Name, CreatedAt: now}
	for _, n := range nums {
		b.Comments = append(b.Comments, "c"+strconv.FormatInt(n, 10))
	}
	c.changed(CommentChange{Op: opSubmitted, ArtifactID: id, Batch: &b, Actor: by})
	return b, nil
}

// Reply keeps the answer of an agent to the thread of the comment id. The answer is open at once;
// addressed over 0 sets the root of the thread to addressed with that version. The reply of a
// person is a pending comment (New).
// Errors: NotFound for an unknown comment; Conflict for a pending or resolved root; Invalid for
// the text.
func (c *CommentStore) Reply(ctx context.Context, id, text string, addressed int, by Actor) (artifacts.Comment, error) {
	_, root, err := c.thread(ctx, id)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if by.Type != wire.ActorAgent {
		return c.New(ctx, root.ArtifactID, artifacts.CommentNewArgs{ParentID: root.ID, Text: text}, by)
	}
	if err := openThread(root); err != nil {
		return artifacts.Comment{}, err
	}
	if text, err = commentText(text); err != nil {
		return artifacts.Comment{}, err
	}
	now := c.now().UTC()
	reply := artifacts.Comment{ArtifactID: root.ArtifactID, Version: root.Version, ParentID: root.ID, Anchor: root.Anchor, Text: text,
		AuthorKind: artifacts.AuthorAgent, Author: by.Name, State: artifacts.CommentOpen, Addressed: addressed, Revision: 1, CreatedAt: now, UpdatedAt: now}
	if err := c.keep(ctx, &reply); err != nil {
		return artifacts.Comment{}, err
	}
	if addressed > 0 {
		root.State, root.Addressed, root.Revision, root.UpdatedAt = artifacts.CommentAddressed, addressed, root.Revision+1, now
		n, _ := numID('c', root.ID)
		if _, err := c.db.ExecContext(ctx, `UPDATE comments SET state = ?, addressed = ?, revision = ?, updated_at = ? WHERE id = ?`,
			root.State, root.Addressed, root.Revision, now.UnixMilli(), n); err != nil {
			return artifacts.Comment{}, err
		}
	}
	c.changed(CommentChange{Op: opReplied, ArtifactID: root.ArtifactID, Comment: reply, Actor: by})
	return reply, nil
}

// Resolve ends the thread of the comment id: the state of its root becomes resolved.
// Errors: NotFound for an unknown comment; Conflict for a reply, a pending comment or a resolved
// thread.
func (c *CommentStore) Resolve(ctx context.Context, id string, by Actor) (artifacts.Comment, error) {
	com, root, err := c.thread(ctx, id)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if com.ParentID != "" {
		return artifacts.Comment{}, server.Refuse(server.Conflict, "The reply %s is not the start of its thread. Resolve %s.", com.ID, root.ID)
	}
	switch root.State {
	case artifacts.CommentPending:
		return artifacts.Comment{}, server.Refuse(server.Conflict, "The comment %s is pending. Submit it first.", root.ID)
	case artifacts.CommentResolved:
		return artifacts.Comment{}, server.Refuse(server.Conflict, "The thread %s is resolved.", root.ID)
	}
	root.State, root.Revision, root.UpdatedAt = artifacts.CommentResolved, root.Revision+1, c.now().UTC()
	n, _ := numID('c', id)
	if _, err := c.db.ExecContext(ctx, `UPDATE comments SET state = ?, revision = ?, updated_at = ? WHERE id = ?`,
		root.State, root.Revision, root.UpdatedAt.UnixMilli(), n); err != nil {
		return artifacts.Comment{}, err
	}
	c.changed(CommentChange{Op: opResolved, ArtifactID: root.ArtifactID, Comment: root, Actor: by})
	return root, nil
}

// Get gives the comment id. Errors: NotFound.
func (c *CommentStore) Get(ctx context.Context, id string) (artifacts.Comment, error) {
	n, ok := numID('c', id)
	if !ok {
		return artifacts.Comment{}, server.Refuse(server.NotFound, "No comment %s.", id)
	}
	list, err := c.query(ctx, "id = ?", n)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if len(list) == 0 {
		return artifacts.Comment{}, server.Refuse(server.NotFound, "No comment %s.", id)
	}
	return list[0], nil
}

// Batch gives the batch id with the ids of its comments. Errors: NotFound.
func (c *CommentStore) Batch(ctx context.Context, id string) (artifacts.Batch, error) {
	n, ok := numID('b', id)
	if !ok {
		return artifacts.Batch{}, server.Refuse(server.NotFound, "No batch %s.", id)
	}
	var b artifacts.Batch
	var at int64
	err := c.db.QueryRowContext(ctx, `SELECT artifact, version, note, author, created_at FROM batches WHERE id = ?`, n).
		Scan(&b.ArtifactID, &b.Version, &b.Note, &b.Author, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return artifacts.Batch{}, server.Refuse(server.NotFound, "No batch %s.", id)
	}
	if err != nil {
		return artifacts.Batch{}, err
	}
	list, err := c.query(ctx, "batch = ?", n)
	if err != nil {
		return artifacts.Batch{}, err
	}
	for _, com := range list {
		b.Comments = append(b.Comments, com.ID)
	}
	b.ID, b.CreatedAt = id, time.UnixMilli(at).UTC()
	return b, nil
}

// Count gives the top-level comments of the artifact id that are not pending: the threads that a
// submit or an agent made.
func (c *CommentStore) Count(id string) int {
	var n int
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM comments WHERE artifact = ? AND parent = 0 AND state != ?`, id, artifacts.CommentPending).Scan(&n)
	return n
}

// ImportJSON moves the comments of the JSON file of the old store into the store, one time. Each
// comment keeps its artifact, version, anchor, text, author and times. Open and sent become
// open, and a parent id maps to the new id. Then the file is comments.json.imported. A second
// call imports 0. A file that does not decode stays, and gives an error.
func (c *CommentStore) ImportJSON(path string) (int, error) {
	var imported string
	if err := c.db.QueryRow(`SELECT value FROM meta WHERE key = 'imported'`).Scan(&imported); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if imported != "" {
		return 0, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var threads map[string][]artifacts.Comment
	if err := json.Unmarshal(raw, &threads); err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	tx, err := c.db.BeginTx(context.Background(), nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction gives ErrTxDone
	ids, count := map[string]string{}, 0
	for _, artifact := range slices.Sorted(maps.Keys(threads)) {
		for _, com := range threads[artifact] {
			parent, _ := numID('c', ids[com.ParentID])
			if com.State == artifacts.CommentSent {
				com.State = artifacts.CommentOpen
			}
			anchor, err := json.Marshal(com.Anchor)
			if err != nil {
				return 0, err
			}
			res, err := tx.ExecContext(context.Background(), `INSERT INTO comments (artifact, version, parent, anchor, text, author_kind, author, state, revision, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, com.ArtifactID, com.Version, parent, string(anchor), com.Text, com.AuthorKind, com.Author,
				com.State, com.Revision, com.CreatedAt.UnixMilli(), com.UpdatedAt.UnixMilli())
			if err != nil {
				return 0, err
			}
			newID, err := insertedID(res, 'c')
			if err != nil {
				return 0, err
			}
			ids[com.ID], count = newID, count+1
		}
	}
	if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('imported', '1')`); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, os.Rename(path, path+".imported")
}

// thread gives the comment id and the root of its thread. Errors: NotFound for an unknown id.
func (c *CommentStore) thread(ctx context.Context, id string) (com, root artifacts.Comment, err error) {
	if com, err = c.Get(ctx, id); err != nil || com.ParentID == "" {
		return com, com, err
	}
	if root, err = c.Get(ctx, com.ParentID); err != nil {
		return com, com, err
	}
	return com, root, nil
}

// keep writes one new comment and gives it its id.
func (c *CommentStore) keep(ctx context.Context, com *artifacts.Comment) error {
	anchor, err := json.Marshal(com.Anchor)
	if err != nil || len(anchor) > MaxAnchorBytes {
		return server.Refuse(server.Invalid, "The place of the comment is too large.")
	}
	parent, _ := numID('c', com.ParentID)
	res, err := c.db.ExecContext(ctx, `INSERT INTO comments (artifact, version, parent, anchor, text, author_kind, author, state, addressed, revision, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, com.ArtifactID, com.Version, parent, string(anchor), com.Text, com.AuthorKind, com.Author,
		com.State, com.Addressed, com.Revision, com.CreatedAt.UnixMilli(), com.UpdatedAt.UnixMilli())
	if err != nil {
		return err
	}
	com.ID, err = insertedID(res, 'c')
	return err
}

// room refuses a new pending comment of an artifact that has MaxPending of them.
func (c *CommentStore) room(ctx context.Context, id string) error {
	var n int
	if err := c.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM comments WHERE artifact = ? AND state = ?`, id, artifacts.CommentPending).Scan(&n); err != nil {
		return err
	}
	if n >= MaxPending {
		return server.Refuse(server.Invalid, "An artifact holds at most %d pending comments. Submit them first.", MaxPending)
	}
	return nil
}

// query gives the comments that pass where, in the order of their ids.
func (c *CommentStore) query(ctx context.Context, where string, args ...any) ([]artifacts.Comment, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id, artifact, version, parent, anchor, text, author_kind, author, state, batch, addressed, revision, created_at, updated_at
		FROM comments WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []artifacts.Comment{}
	for rows.Next() {
		var com artifacts.Comment
		var id, parent, batch, created, updated int64
		var anchor string
		if err := rows.Scan(&id, &com.ArtifactID, &com.Version, &parent, &anchor, &com.Text, &com.AuthorKind, &com.Author, &com.State, &batch,
			&com.Addressed, &com.Revision, &created, &updated); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(anchor), &com.Anchor); err != nil {
			return nil, fmt.Errorf("comment c%d: %w", id, err)
		}
		com.ID, com.CreatedAt, com.UpdatedAt = "c"+strconv.FormatInt(id, 10), time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
		if parent != 0 {
			com.ParentID = "c" + strconv.FormatInt(parent, 10)
		}
		if batch != 0 {
			com.Batch = "b" + strconv.FormatInt(batch, 10)
		}
		out = append(out, com)
	}
	return out, rows.Err()
}

// changed tells the change to the daemon.
func (c *CommentStore) changed(ch CommentChange) {
	if c.onChange != nil {
		c.onChange(ch)
	}
}

// commentText gives the text of a comment without the spaces at its ends. Errors: Invalid for an
// empty text and a text over MaxCommentText.
func commentText(text string) (string, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return "", server.Refuse(server.Invalid, "Give the text of the comment.")
	case utf8.RuneCountInString(text) > MaxCommentText:
		return "", server.Refuse(server.Invalid, "A comment is at most %d characters.", MaxCommentText)
	}
	return text, nil
}

// pending refuses a change of a comment that is not pending.
func pending(com artifacts.Comment) error {
	if com.State != artifacts.CommentPending {
		return server.Refuse(server.Conflict, "The comment %s is %s. Only a pending comment changes.", com.ID, com.State)
	}
	return nil
}

// openThread refuses a reply to a thread that takes none.
func openThread(root artifacts.Comment) error {
	if root.State == artifacts.CommentPending || root.State == artifacts.CommentResolved {
		return server.Refuse(server.Conflict, "The thread %s is %s.", root.ID, root.State)
	}
	return nil
}

// numID gives the number of an id of the store: c12 for a comment, b3 for a batch.
func numID(prefix byte, id string) (int64, bool) {
	digits, ok := strings.CutPrefix(id, string(prefix))
	n, err := strconv.ParseInt(digits, 10, 64)
	return n, ok && err == nil && n > 0 && strings.Trim(digits, "0123456789") == ""
}

// insertedID gives the id of a row that an insert made: the prefix and the number of the row.
func insertedID(res sql.Result, prefix byte) (string, error) {
	n, err := res.LastInsertId()
	return string(prefix) + strconv.FormatInt(n, 10), err
}
