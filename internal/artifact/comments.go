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

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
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

// CommentOp is what a change of the comment store did. delivered says that the delivery of a batch changed: then
// only ArtifactID, Batch and Delivery are set.
type CommentOp string

const (
	OpAdded     CommentOp = "added"
	OpEdited    CommentOp = "edited"
	OpDeleted   CommentOp = "deleted"
	OpSubmitted CommentOp = "submitted"
	OpReplied   CommentOp = "replied"
	OpResolved  CommentOp = "resolved"
	OpDelivered CommentOp = "delivered"
)

// CommentChange is one change of the comment store after its commit: the comment that changed
// (the reply for a reply), the snapshot of the DOM that came with an add, the batch of a submit,
// who did it, and the new delivery of a batch.
type CommentChange struct {
	Op         CommentOp
	ArtifactID string
	Comment    artifacts.Comment
	Snapshot   *artifacts.DOMSnapshot
	Batch      *artifacts.Batch
	Actor      event.Actor
	Delivery   *ArtifactDelivery
}

// CommentStore is the comments capability of the This Mac host: the comments and the batches of
// each artifact in one SQLite file. A comment id is c<n> and a batch id is b<n>. onChange gets
// each change after its commit.
type CommentStore struct {
	db       *sql.DB
	now      func() time.Time
	onChange func(CommentChange)
	// Label gives the line of the tray for the delivery of a batch of an artifact. NewService sets it: the label
	// reads the link of the artifact.
	Label func(artifact string, d ArtifactDelivery) string
	// Doc tells if an artifact is a doc. NewService sets it: a doc comment gets no crop.
	Doc func(artifact string) bool
	// owner names the person of this Mac, who writes from the owner page and from a doc.
	owner string
}

// deliveryColumns are the columns of the delivery of a batch. They came after the first store, so each open adds the
// ones that a file does not have.
const deliveryColumns = `delivery_state TEXT NOT NULL DEFAULT 'queued', delivery_path TEXT NOT NULL DEFAULT '', delivery_session TEXT NOT NULL DEFAULT '', delivery_error TEXT NOT NULL DEFAULT '', delivered_at INTEGER`

// cropColumns are the columns of the crop of a comment: its state (queued, ready, none), the reason of no crop, and
// the size of the picture. They came after the first store too.
const cropColumns = `crop_state TEXT NOT NULL DEFAULT '', crop_reason TEXT NOT NULL DEFAULT '', crop_w INTEGER NOT NULL DEFAULT 0, crop_h INTEGER NOT NULL DEFAULT 0`

// OpenCommentStore opens the comments under root: the file <root>/comments.db. It makes the file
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
			created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, ` + cropColumns + `);
		CREATE INDEX IF NOT EXISTS comments_artifact ON comments (artifact);
		CREATE TABLE IF NOT EXISTS batches (id INTEGER PRIMARY KEY AUTOINCREMENT, artifact TEXT NOT NULL, version INTEGER NOT NULL,
			note TEXT NOT NULL, author TEXT NOT NULL, created_at INTEGER NOT NULL, ` + deliveryColumns + `);
		CREATE TABLE IF NOT EXISTS comment_anchors (comment INTEGER, version INTEGER, status TEXT, check_by TEXT, anchor TEXT,
			changes TEXT, at INTEGER, PRIMARY KEY(comment, version));
		CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`)
	for _, late := range [][2]string{{"batches", deliveryColumns}, {"comments", cropColumns}} {
		if err == nil {
			err = addColumns(db, late[0], late[1])
		}
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &CommentStore{db: db, now: now, onChange: onChange, owner: cmp.Or(OwnerName(), "you")}, nil
}

// addColumns adds the columns to the table of a file that does not have them.
func addColumns(db *sql.DB, table, columns string) error {
	for _, col := range strings.Split(columns, ", ") {
		name, _, _ := strings.Cut(col, " ")
		var n int
		err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('`+table+`') WHERE name = ?`, name).Scan(&n)
		switch {
		case err != nil:
			return err
		case n == 0:
			if _, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + col); err != nil {
				return err
			}
		}
	}
	return nil
}

// Close closes the file of the comments.
func (c *CommentStore) Close() error { return c.db.Close() }

// Owner is the name of the person of this Mac.
func (c *CommentStore) Owner() string { return c.owner }

// List is the comments capability of the bridge of a doc: n is the version of the page, so each root gets its match
// in that version.
func (c *CommentStore) List(ctx context.Context, id string, n int, args artifacts.CommentsListArgs) ([]artifacts.Comment, error) {
	return c.ListIn(ctx, id, n, args, n)
}

// ListIn gives the comments of version n of the artifact id, pending ones too, in the order of their ids. n 0 is each
// version. With AllVersions, it gives the threads of each version, newest first. Each root gets its match in version
// in (0 is none): the stored row of its anchor, and Orphaned when the anchor is missing there. A thread that starts
// after in gets no match. A draft has no comments: they go on a saved version only.
func (c *CommentStore) ListIn(ctx context.Context, id string, n int, args artifacts.CommentsListArgs, in int) ([]artifacts.Comment, error) {
	if _, ok := DraftID(id); ok {
		return nil, nil
	}
	where, q := "artifact = ?", []any{id}
	if n != 0 && !args.AllVersions {
		where, q = where+" AND version = ?", append(q, n)
	}
	if args.State != "" {
		where, q = where+" AND state = ?", append(q, args.State)
	}
	list, err := c.query(ctx, where, q...)
	if err != nil || (!args.AllVersions && in == 0) {
		return list, err
	}
	if args.AllVersions {
		newestFirst(list)
	}
	if in == 0 {
		return list, nil
	}
	rows, err := c.Matches(ctx, id, in)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if m, ok := rows[list[i].ID][in]; ok {
			list[i].Match, list[i].Orphaned = &m, m.Status == artifacts.AnchorMissing
		}
	}
	return list, nil
}

// newestFirst orders the comments by their threads: the newest thread comes first. Each reply stays under its root,
// in the order of the ids.
func newestFirst(list []artifacts.Comment) {
	created := map[string]time.Time{}
	for _, com := range list {
		if com.ParentID == "" {
			created[com.ID] = com.CreatedAt
		}
	}
	thread := func(com artifacts.Comment) (time.Time, string) {
		if com.ParentID != "" {
			com.ID = com.ParentID
		}
		return created[com.ID], com.ID
	}
	slices.SortStableFunc(list, func(a, b artifacts.Comment) int {
		x, xi := thread(a)
		y, yi := thread(b)
		if !x.Equal(y) {
			return y.Compare(x)
		}
		return cmp.Compare(xi, yi)
	})
}

// Matches gives each stored match of the comments of the artifact id: by comment id, then by version. n 0 gives each
// version.
func (c *CommentStore) Matches(ctx context.Context, artifactID string, n int) (map[string]map[int]artifacts.AnchorMatch, error) {
	where, q := "c.artifact = ?", []any{artifactID}
	if n != 0 {
		where, q = where+" AND a.version = ?", append(q, n)
	}
	rows, err := c.db.QueryContext(ctx, `SELECT a.comment, a.version, a.status, a.check_by, a.anchor, a.changes FROM comment_anchors a
		JOIN comments c ON c.id = a.comment WHERE `+where, q...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[int]artifacts.AnchorMatch{}
	for rows.Next() {
		var id int64
		var m artifacts.AnchorMatch
		var status, check string
		var anchor, changes sql.NullString
		if err := rows.Scan(&id, &m.Version, &status, &check, &anchor, &changes); err != nil {
			return nil, err
		}
		m.Status, m.Check = artifacts.AnchorStatus(status), artifacts.AnchorCheck(check)
		if anchor.Valid {
			if err := json.Unmarshal([]byte(anchor.String), &m.Anchor); err != nil {
				return nil, fmt.Errorf("comment c%d v%d: %w", id, m.Version, err)
			}
		}
		if changes.Valid {
			if err := json.Unmarshal([]byte(changes.String), &m.Changes); err != nil {
				return nil, fmt.Errorf("comment c%d v%d: %w", id, m.Version, err)
			}
		}
		key := "c" + strconv.FormatInt(id, 10)
		if out[key] == nil {
			out[key] = map[int]artifacts.AnchorMatch{}
		}
		out[key][m.Version] = m
	}
	return out, rows.Err()
}

// SaveMatch keeps the match m of the comment id in the version of m, one time: a row that is there stays. It gives
// whether it wrote the row. Errors: the SQLite error.
func (c *CommentStore) SaveMatch(ctx context.Context, comment string, m artifacts.AnchorMatch) (bool, error) {
	n, _ := numID('c', comment)
	res, err := c.db.ExecContext(ctx, `INSERT OR IGNORE INTO comment_anchors (comment, version, status, check_by, anchor, changes, at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, n, m.Version, m.Status, cmp.Or(string(m.Check), string(artifacts.CheckSource)),
		matchJSON(m.Anchor), matchJSON(m.Changes), c.now().UTC().UnixMilli())
	if err != nil {
		return false, err
	}
	k, err := res.RowsAffected()
	return k == 1, err
}

// Anchored keeps the reports of a page on version args.Version for the comments of the artifact id. A row that is
// pending, or that the source found, takes its first report and becomes a row of the layout. A row of the layout does
// not change. A report with no anchor keeps the anchor of the row, unless its status is missing. It gives the number of
// rows that changed. Errors: Refuse Invalid for a report on a comment that is not a thread of the artifact, a status
// that is not valid, or a version at or before the origin of its comment.
func (c *CommentStore) Anchored(ctx context.Context, id string, args artifacts.CommentsAnchoredArgs) (int, error) {
	changed := 0
	for _, rep := range args.Reports {
		n, _ := numID('c', rep.CommentID)
		list, err := c.query(ctx, "id = ?", n)
		if err != nil {
			return changed, err
		}
		switch {
		case len(list) == 0 || list[0].ArtifactID != id:
			return changed, app.Refuse(app.Invalid, "The comment %s is not a thread of %s.", rep.CommentID, id)
		case !rep.Status.Valid():
			return changed, app.Refuse(app.Invalid, "The status %q is not one of same, changed, missing or pending.", rep.Status)
		case args.Version <= list[0].Version:
			return changed, app.Refuse(app.Invalid, "Version %d is not after v%d, where %s starts.", args.Version, list[0].Version, rep.CommentID)
		}
		res, err := c.db.ExecContext(ctx, `UPDATE comment_anchors SET status = ?, check_by = ?, at = ?,
			anchor = COALESCE(?, CASE WHEN ? = ? THEN NULL ELSE anchor END), changes = ?
			WHERE comment = ? AND version = ? AND (status = ? OR check_by = ?)`,
			rep.Status, artifacts.CheckLayout, c.now().UTC().UnixMilli(), matchJSON(rep.Anchor), rep.Status, artifacts.AnchorMissing,
			matchJSON(rep.Changes), n, args.Version, artifacts.AnchorPending, artifacts.CheckSource)
		if err != nil {
			return changed, err
		}
		if k, err := res.RowsAffected(); err != nil {
			return changed, err
		} else {
			changed += int(k)
		}
	}
	return changed, nil
}

// matchJSON gives the text of a column of a row of a match: the JSON of v, or nil (NULL) when v holds no value. The
// JSON of an anchor or of the changes does not fail.
func matchJSON(v any) any {
	raw, _ := json.Marshal(v)
	if s := string(raw); s != "null" && s != "[]" {
		return s
	}
	return nil
}

// Add keeps a pending comment of a person on version n of the artifact id: the add of a doc
// through the bridge. A draft refuses it: a comment goes on a saved version only.
func (c *CommentStore) Add(ctx context.Context, id string, n int, args artifacts.CommentsAddArgs) (artifacts.Comment, error) {
	if _, ok := DraftID(id); ok {
		return artifacts.Comment{}, artifacts.ErrForbidden
	}
	return c.New(ctx, id, artifacts.CommentNewArgs{Version: n, Anchor: args.Anchor, Text: args.Text, ParentID: args.ParentID},
		event.Actor{Type: event.ActorHuman, Name: c.owner, Via: "web"})
}

// New keeps a comment on the artifact id, or a reply when in.ParentID names a comment of it. A
// person writes a pending comment; an agent writes an open one. A reply takes the version and
// the anchor of the root of its thread. A new comment that gets a crop is queued for it from the
// start.
// Errors: Invalid for an empty text, a text over MaxCommentText, an empty anchor on a top-level
// comment, an anchor that does not check, a snapshot over 2 MiB, an anchor over MaxAnchorBytes,
// and MaxPending pending comments; NotFound for an unknown parent; Conflict for a reply to a
// pending or resolved thread.
func (c *CommentStore) New(ctx context.Context, id string, in artifacts.CommentNewArgs, by event.Actor) (artifacts.Comment, error) {
	text, err := commentText(in.Text)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if err := checkArgs(in); err != nil {
		return artifacts.Comment{}, err
	}
	now := c.now().UTC()
	com := artifacts.Comment{ArtifactID: id, Version: in.Version, Anchor: in.Anchor, Text: text, AuthorKind: artifacts.AuthorUser,
		Author: by.Name, State: artifacts.CommentPending, Revision: 1, CreatedAt: now, UpdatedAt: now}
	if by.Type == event.ActorAgent {
		com.AuthorKind, com.State = artifacts.AuthorAgent, artifacts.CommentOpen
	}
	if in.ParentID != "" {
		_, root, err := c.thread(ctx, in.ParentID)
		if err != nil {
			return artifacts.Comment{}, err
		}
		if root.ArtifactID != id {
			return artifacts.Comment{}, app.Refuse(app.NotFound, "No comment %s of the artifact.", in.ParentID)
		}
		if err := openThread(root); err != nil {
			return artifacts.Comment{}, err
		}
		com.Version, com.Anchor, com.ParentID = root.Version, root.Anchor, root.ID
	} else if com.Anchor.Empty() {
		return artifacts.Comment{}, app.Refuse(app.Invalid, "Give the place of the comment: an element, a quote or a block.")
	} else {
		com.Crop = c.cropOf(id, com.Anchor)
	}
	if com.State == artifacts.CommentPending {
		if err := c.room(ctx, id); err != nil {
			return artifacts.Comment{}, err
		}
	}
	if err := c.keep(ctx, &com); err != nil {
		return artifacts.Comment{}, err
	}
	c.changed(CommentChange{Op: OpAdded, ArtifactID: id, Comment: com, Snapshot: in.Snapshot, Actor: by})
	return com, nil
}

// checkArgs refuses the args of a new comment that do not check: a bad anchor, a snapshot on a
// reply, or a snapshot over 2 MiB.
func checkArgs(in artifacts.CommentNewArgs) error {
	var invalid *artifacts.InvalidError
	switch err := in.Check(); {
	case err == nil:
		return nil
	case errors.As(err, &invalid):
		return app.Refuse(app.Invalid, "%s", strings.TrimPrefix(err.Error(), "invalid artifact: "))
	default:
		return app.Refuse(app.Invalid, "The snapshot is over 2 MiB.")
	}
}

// cropOf gives the crop of a new comment from the start: queued, or none for a place that has no crop.
func (c *CommentStore) cropOf(id string, a artifacts.Anchor) *artifacts.CommentCrop {
	switch {
	case a.Kind() == artifacts.AnchorCanvas:
		return &artifacts.CommentCrop{State: artifacts.CropNone, Reason: "A canvas position has no crop."}
	case c.Doc != nil && c.Doc(id):
		return &artifacts.CommentCrop{State: artifacts.CropNone, Reason: "A doc comment has no crop yet."}
	}
	return &artifacts.CommentCrop{State: artifacts.CropQueued}
}

// SetCrop keeps the crop of the comment id: ready with its size, or none with the reason. It
// calls onChange with the op edited, so the tray reads the list again. Errors: NotFound for an
// unknown comment.
func (c *CommentStore) SetCrop(ctx context.Context, id string, crop artifacts.CommentCrop) error {
	com, err := c.Get(ctx, id)
	if err != nil {
		return err
	}
	n, _ := numID('c', id)
	if _, err := c.db.ExecContext(ctx, `UPDATE comments SET crop_state = ?, crop_reason = ?, crop_w = ?, crop_h = ? WHERE id = ?`,
		crop.State, crop.Reason, crop.W, crop.H, n); err != nil {
		return err
	}
	com.Crop = &crop
	c.changed(CommentChange{Op: OpEdited, ArtifactID: com.ArtifactID, Comment: com})
	return nil
}

// Queued gives the comments whose crop still waits for a render.
func (c *CommentStore) Queued(ctx context.Context) ([]artifacts.Comment, error) {
	return c.query(ctx, "crop_state = ?", artifacts.CropQueued)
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
	c.changed(CommentChange{Op: OpEdited, ArtifactID: com.ArtifactID, Comment: com})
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
	if _, err := c.db.ExecContext(ctx, `DELETE FROM comment_anchors WHERE comment = ?`, n); err != nil {
		return err
	}
	if _, err := c.db.ExecContext(ctx, `DELETE FROM comments WHERE id = ?`, n); err != nil {
		return err
	}
	c.changed(CommentChange{Op: OpDeleted, ArtifactID: com.ArtifactID, Comment: com})
	return nil
}

// Submit sends all pending comments of the artifact id as one batch: each one becomes open with
// the id of the batch, and an addressed root with a submitted reply is open again. in.Version is
// the version that the page shows. A reply has the version of its root, which can be older.
// Errors: Invalid for no version, a note over MaxCommentText, and when no comment is pending.
func (c *CommentStore) Submit(ctx context.Context, id string, in artifacts.CommentSubmitArgs, by event.Actor) (artifacts.Batch, error) {
	switch {
	case in.Version == 0:
		return artifacts.Batch{}, app.Refuse(app.Invalid, "Give the version of the comments to submit.")
	case utf8.RuneCountInString(in.Note) > MaxCommentText:
		return artifacts.Batch{}, app.Refuse(app.Invalid, "The note of a batch is at most %d characters.", MaxCommentText)
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return artifacts.Batch{}, err
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction gives ErrTxDone
	where, q := "artifact = ? AND state = ?", []any{id, artifacts.CommentPending}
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
		return artifacts.Batch{}, app.Refuse(app.Invalid, "No pending comments.")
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
	c.changed(CommentChange{Op: OpSubmitted, ArtifactID: id, Batch: &b, Actor: by})
	return b, nil
}

// Reply keeps the answer of an agent to the thread of the comment id. The answer is open at once;
// addressed over 0 sets the root of the thread to addressed with that version. The reply of a
// person is a pending comment (New).
// Errors: NotFound for an unknown comment; Conflict for a pending or resolved root; Invalid for
// the text.
func (c *CommentStore) Reply(ctx context.Context, id, text string, addressed int, by event.Actor) (artifacts.Comment, error) {
	_, root, err := c.thread(ctx, id)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if by.Type != event.ActorAgent {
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
	c.changed(CommentChange{Op: OpReplied, ArtifactID: root.ArtifactID, Comment: reply, Actor: by})
	return reply, nil
}

// Resolve ends the thread of the comment id: the state of its root becomes resolved.
// Errors: NotFound for an unknown comment; Conflict for a reply, a pending comment or a resolved
// thread.
func (c *CommentStore) Resolve(ctx context.Context, id string, by event.Actor) (artifacts.Comment, error) {
	com, root, err := c.thread(ctx, id)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if com.ParentID != "" {
		return artifacts.Comment{}, app.Refuse(app.Conflict, "The reply %s is not the start of its thread. Resolve %s.", com.ID, root.ID)
	}
	switch root.State {
	case artifacts.CommentPending:
		return artifacts.Comment{}, app.Refuse(app.Conflict, "The comment %s is pending. Submit it first.", root.ID)
	case artifacts.CommentResolved:
		return artifacts.Comment{}, app.Refuse(app.Conflict, "The thread %s is resolved.", root.ID)
	}
	root.State, root.Revision, root.UpdatedAt = artifacts.CommentResolved, root.Revision+1, c.now().UTC()
	n, _ := numID('c', id)
	if _, err := c.db.ExecContext(ctx, `UPDATE comments SET state = ?, revision = ?, updated_at = ? WHERE id = ?`,
		root.State, root.Revision, root.UpdatedAt.UnixMilli(), n); err != nil {
		return artifacts.Comment{}, err
	}
	c.changed(CommentChange{Op: OpResolved, ArtifactID: root.ArtifactID, Comment: root, Actor: by})
	return root, nil
}

// Get gives the comment id. Errors: NotFound.
func (c *CommentStore) Get(ctx context.Context, id string) (artifacts.Comment, error) {
	n, ok := numID('c', id)
	if !ok {
		return artifacts.Comment{}, app.Refuse(app.NotFound, "No comment %s.", id)
	}
	list, err := c.query(ctx, "id = ?", n)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if len(list) == 0 {
		return artifacts.Comment{}, app.Refuse(app.NotFound, "No comment %s.", id)
	}
	return list[0], nil
}

// Batch gives the batch id with the ids of its comments and its delivery. Errors: NotFound.
func (c *CommentStore) Batch(ctx context.Context, id string) (artifacts.Batch, error) {
	n, ok := numID('b', id)
	if !ok {
		return artifacts.Batch{}, noBatch(id)
	}
	b, _, err := c.batchRow(ctx, n)
	if err != nil {
		return artifacts.Batch{}, err
	}
	one := []artifacts.Batch{b}
	return one[0], c.fill(ctx, one)
}

// BatchComments gives the comments of the batch id, in the order of their ids. An unknown number gives none.
func (c *CommentStore) BatchComments(ctx context.Context, id string) ([]artifacts.Comment, error) {
	n, _ := numID('b', id)
	return c.query(ctx, "batch = ?", n)
}

// Delivery gives the delivery of the batch id as the API shows it. Errors: NotFound.
func (c *CommentStore) Delivery(ctx context.Context, id string) (ArtifactDelivery, error) {
	n, ok := numID('b', id)
	if !ok {
		return ArtifactDelivery{}, noBatch(id)
	}
	_, d, err := c.batchRow(ctx, n)
	return d, err
}

// Claim moves the delivery of the batch id from one of the states in from to d, in one compare-and-set. It gives
// false when the delivery is in none of these states: another path has the batch. The clock of the store sets At
// when the batch is delivered. After a change it calls onChange with the op delivered. This is the only write of
// the delivery. Errors: NotFound for an unknown batch.
func (c *CommentStore) Claim(ctx context.Context, id string, from []string, d ArtifactDelivery) (bool, error) {
	n, ok := numID('b', id)
	if !ok {
		return false, noBatch(id)
	}
	if _, _, err := c.batchRow(ctx, n); err != nil {
		return false, err
	}
	var at any
	if d.State == ArtifactDeliveryDone {
		now := c.now().UTC()
		at, d.At = now.UnixMilli(), &now
	}
	args := []any{d.State, d.Path, d.Session, d.Error, at, n}
	for _, s := range from {
		args = append(args, s)
	}
	res, err := c.db.ExecContext(ctx, `UPDATE batches SET delivery_state = ?, delivery_path = ?, delivery_session = ?, delivery_error = ?, delivered_at = ?
		WHERE id = ? AND delivery_state IN (`+marks(len(from))+`)`, args...)
	if err != nil {
		return false, err
	}
	if k, err := res.RowsAffected(); err != nil || k == 0 {
		return false, err
	}
	b, err := c.Batch(ctx, id)
	if err != nil {
		return false, err
	}
	c.changed(CommentChange{Op: OpDelivered, ArtifactID: b.ArtifactID, Batch: &b, Delivery: &d})
	return true, nil
}

// BatchFilter selects the batches of Batches.
type BatchFilter struct {
	Artifact string
	States   []string
	// Open keeps the batches that have one or more comments in the state open.
	Open bool
}

// Batches gives the batches that pass the filter, oldest first: of one artifact, in one of the states, and with
// an open comment when Open is set. Each batch lists the ids of its comments and its delivery.
func (c *CommentStore) Batches(ctx context.Context, f BatchFilter) ([]artifacts.Batch, error) {
	where, args := "1 = 1", []any{}
	if f.Artifact != "" {
		where, args = where+" AND artifact = ?", append(args, f.Artifact)
	}
	if len(f.States) > 0 {
		where += " AND delivery_state IN (" + marks(len(f.States)) + ")"
		for _, s := range f.States {
			args = append(args, s)
		}
	}
	if f.Open {
		where, args = where+` AND EXISTS (SELECT 1 FROM comments WHERE batch = batches.id AND state = ?)`, append(args, artifacts.CommentOpen)
	}
	rows, err := c.db.QueryContext(ctx, `SELECT id, `+batchColumns+` FROM batches WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []artifacts.Batch{}
	for rows.Next() {
		b, _, err := c.batchOf(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, c.fill(ctx, out)
}

// batchColumns are the columns of a batch after its id, in the order of batchOf.
const batchColumns = `artifact, version, note, author, created_at, delivery_state, delivery_path, delivery_session, delivery_error, delivered_at`

// batchOf reads a row of the batches table: the batch for the tray, and its delivery for the API. The tray knows
// three states, so a reserved batch shows as sending.
func (c *CommentStore) batchOf(sc scanner) (artifacts.Batch, ArtifactDelivery, error) {
	var b artifacts.Batch
	var d ArtifactDelivery
	var n, created int64
	var at sql.NullInt64
	if err := sc.Scan(&n, &b.ArtifactID, &b.Version, &b.Note, &b.Author, &created, &d.State, &d.Path, &d.Session, &d.Error, &at); err != nil {
		return b, d, err
	}
	b.ID, b.CreatedAt = "b"+strconv.FormatInt(n, 10), time.UnixMilli(created).UTC()
	if at.Valid {
		t := time.UnixMilli(at.Int64).UTC()
		d.At = &t
	}
	shown := artifacts.DeliveryState(d.State)
	if shown == ArtifactDeliveryReserved {
		shown = artifacts.DeliverySending
	}
	b.Delivery = &artifacts.BatchDelivery{State: shown, At: d.At}
	if c.Label != nil {
		b.Delivery.Label = c.Label(b.ArtifactID, d)
	}
	return b, d, nil
}

// batchRow reads the batch number n with its delivery. Errors: NotFound.
func (c *CommentStore) batchRow(ctx context.Context, n int64) (artifacts.Batch, ArtifactDelivery, error) {
	b, d, err := c.batchOf(c.db.QueryRowContext(ctx, `SELECT id, `+batchColumns+` FROM batches WHERE id = ?`, n))
	if errors.Is(err, sql.ErrNoRows) {
		return b, d, noBatch("b" + strconv.FormatInt(n, 10))
	}
	return b, d, err
}

// fill gives each batch of the list the ids of its comments, in the order of the ids.
func (c *CommentStore) fill(ctx context.Context, list []artifacts.Batch) error {
	if len(list) == 0 {
		return nil
	}
	nums, at := make([]any, 0, len(list)), map[int64]int{}
	for i, b := range list {
		n, _ := numID('b', b.ID)
		nums, at[n] = append(nums, n), i
	}
	rows, err := c.db.QueryContext(ctx, `SELECT batch, id FROM comments WHERE batch IN (`+marks(len(nums))+`) ORDER BY id`, nums...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n, id int64
		if err := rows.Scan(&n, &id); err != nil {
			return err
		}
		list[at[n]].Comments = append(list[at[n]].Comments, "c"+strconv.FormatInt(id, 10))
	}
	return rows.Err()
}

// noBatch is the error of an unknown batch.
func noBatch(id string) error {
	return app.Refuse(app.NotFound, "No batch %s.", id)
}

// scanner reads one row of a query.
type scanner interface{ Scan(dest ...any) error }

// marks gives the placeholders of a list of n values.
func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?, ", n), ", ") }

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
	count, err := insertThreads(tx, threads)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('imported', '1')`); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, os.Rename(path, path+".imported")
}

// insertThreads writes the comments of the old store in tx, and gives their number. A parent id maps to the new id.
func insertThreads(tx *sql.Tx, threads map[string][]artifacts.Comment) (int, error) {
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
	return count, nil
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
		return app.Refuse(app.Invalid, "The place of the comment is too large.")
	}
	parent, _ := numID('c', com.ParentID)
	var crop artifacts.CommentCrop
	if com.Crop != nil {
		crop = *com.Crop
	}
	res, err := c.db.ExecContext(ctx, `INSERT INTO comments (artifact, version, parent, anchor, text, author_kind, author, state, addressed, revision, created_at, updated_at,
		crop_state, crop_reason, crop_w, crop_h)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, com.ArtifactID, com.Version, parent, string(anchor), com.Text, com.AuthorKind, com.Author,
		com.State, com.Addressed, com.Revision, com.CreatedAt.UnixMilli(), com.UpdatedAt.UnixMilli(), crop.State, crop.Reason, crop.W, crop.H)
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
		return app.Refuse(app.Invalid, "An artifact holds at most %d pending comments. Submit them first.", MaxPending)
	}
	return nil
}

// OpenThreads gives the first comment of each thread of the artifact id that is not resolved.
func (c *CommentStore) OpenThreads(ctx context.Context, id string) ([]artifacts.Comment, error) {
	return c.query(ctx, "artifact = ? AND parent = 0 AND state != ?", id, artifacts.CommentResolved)
}

// query gives the comments that pass where, in the order of their ids.
func (c *CommentStore) query(ctx context.Context, where string, args ...any) ([]artifacts.Comment, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id, artifact, version, parent, anchor, text, author_kind, author, state, batch, addressed, revision, created_at, updated_at,
		crop_state, crop_reason, crop_w, crop_h
		FROM comments WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []artifacts.Comment{}
	for rows.Next() {
		var com artifacts.Comment
		var id, parent, batch, created, updated int64
		var anchor, cropState, cropReason string
		var cropW, cropH int
		if err := rows.Scan(&id, &com.ArtifactID, &com.Version, &parent, &anchor, &com.Text, &com.AuthorKind, &com.Author, &com.State, &batch,
			&com.Addressed, &com.Revision, &created, &updated, &cropState, &cropReason, &cropW, &cropH); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(anchor), &com.Anchor); err != nil {
			return nil, fmt.Errorf("comment c%d: %w", id, err)
		}
		if cropState != "" {
			com.Crop = &artifacts.CommentCrop{State: artifacts.CropState(cropState), Reason: cropReason, W: cropW, H: cropH}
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
		return "", app.Refuse(app.Invalid, "Give the text of the comment.")
	case utf8.RuneCountInString(text) > MaxCommentText:
		return "", app.Refuse(app.Invalid, "A comment is at most %d characters.", MaxCommentText)
	}
	return text, nil
}

// pending refuses a change of a comment that is not pending.
func pending(com artifacts.Comment) error {
	if com.State != artifacts.CommentPending {
		return app.Refuse(app.Conflict, "The comment %s is %s. Only a pending comment changes.", com.ID, com.State)
	}
	return nil
}

// openThread refuses a reply to a thread that takes none.
func openThread(root artifacts.Comment) error {
	if root.State == artifacts.CommentPending || root.State == artifacts.CommentResolved {
		return app.Refuse(app.Conflict, "The thread %s is %s.", root.ID, root.State)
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
