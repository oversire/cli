package artifact

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/core/store"
)

// The documents of the artifacts in core.db.
const (
	recordsKind = "artifact.records" // one document for each artifact
	sharesKind  = "artifact.shares"  // one document for each share
	targetsKind = "artifact.targets" // the one document targetsID
	targetsID   = "targets"
)

// schema holds the tables of the comments and of the page data.
const schema = `
	CREATE TABLE artifact_comments (id INTEGER PRIMARY KEY AUTOINCREMENT, artifact TEXT NOT NULL, version INTEGER NOT NULL,
		parent INTEGER NOT NULL DEFAULT 0, anchor TEXT NOT NULL, text TEXT NOT NULL, author_kind TEXT NOT NULL, author TEXT NOT NULL,
		state TEXT NOT NULL, batch INTEGER NOT NULL DEFAULT 0, addressed INTEGER NOT NULL DEFAULT 0, revision INTEGER NOT NULL,
		created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, crop_state TEXT NOT NULL DEFAULT '',
		crop_reason TEXT NOT NULL DEFAULT '', crop_w INTEGER NOT NULL DEFAULT 0, crop_h INTEGER NOT NULL DEFAULT 0);
	CREATE INDEX artifact_comments_artifact ON artifact_comments (artifact);
	CREATE TABLE artifact_batches (id INTEGER PRIMARY KEY AUTOINCREMENT, artifact TEXT NOT NULL, version INTEGER NOT NULL,
		note TEXT NOT NULL, author TEXT NOT NULL, created_at INTEGER NOT NULL, delivery_state TEXT NOT NULL DEFAULT 'queued',
		delivery_path TEXT NOT NULL DEFAULT '', delivery_session TEXT NOT NULL DEFAULT '', delivery_error TEXT NOT NULL DEFAULT '',
		delivered_at INTEGER);
	CREATE TABLE artifact_comment_anchors (comment INTEGER, version INTEGER, status TEXT, check_by TEXT, anchor TEXT,
		changes TEXT, at INTEGER, PRIMARY KEY (comment, version));
	CREATE TABLE artifact_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
	CREATE TABLE artifact_docs (artifact TEXT NOT NULL, collection TEXT NOT NULL, viewer TEXT NOT NULL, key TEXT NOT NULL,
		doc BLOB NOT NULL, revision INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY (artifact, collection, viewer, key));
	CREATE TABLE artifact_usage (artifact TEXT PRIMARY KEY, docs INTEGER NOT NULL, bytes INTEGER NOT NULL);`

// MoveState makes the tables of the artifacts in db and copies the old files of <data>/artifacts, one time each.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	if err := db.Migrate(ctx, "artifact", []store.Step{{Name: "tables", SQL: schema}}); err != nil {
		return err
	}
	root := filepath.Join(data, "artifacts")
	// The records come first: the conversion of a v1 book gives comments.json the new ids.
	if err := db.CopyOnce(ctx, data, "artifacts/records.json", func(tx *store.Tx, body []byte) error {
		records, err := readRecords(root, body)
		if err != nil {
			return err
		}
		docs := db.Docs(recordsKind)
		for id, rec := range records {
			if err := docs.PutTx(tx, id, rec); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := db.CopyOnce(ctx, data, "artifacts/targets.json", func(tx *store.Tx, body []byte) error {
		return copyTargets(tx, db.Docs(targetsKind), filepath.Join(root, "targets.json"), body)
	}); err != nil {
		return err
	}
	if err := db.CopyOnce(ctx, data, "artifacts/shares.json", func(tx *store.Tx, body []byte) error {
		return copyShares(tx, db.Docs(sharesKind), filepath.Join(root, "shares.json"), body)
	}); err != nil {
		return err
	}
	if err := db.ImportOnce(ctx, data, "artifacts/comments.db", copyComments); err != nil {
		return err
	}
	// A comments.json that does not decode stays, and the daemon starts.
	if err := db.CopyOnce(ctx, data, "artifacts/comments.json", copyThreads); err != nil {
		log.Printf("artifact: the comments file %s stays: %v", filepath.Join(root, "comments.json"), err)
	}
	return db.ImportOnce(ctx, data, "artifacts/pagedata.db", copyPageData)
}

// copyTargets copies the project targets. A damaged file does not stop the daemon: it moves to <path>.bad, and the
// daemon starts with no targets. The home sends the targets again.
func copyTargets(tx *store.Tx, docs *store.Docs, path string, body []byte) error {
	var targets ArtifactTargets
	if err := json.Unmarshal(body, &targets); err != nil {
		slog.WarnContext(tx.Context(), "artifact: the targets file is damaged, the daemon starts with no targets", "path", path, "err", err)
		if err := os.Rename(path, path+".bad"); err != nil {
			slog.WarnContext(tx.Context(), "artifact: cannot keep the damaged targets file", "err", err)
		}
		return nil
	}
	return docs.PutTx(tx, targetsID, targets)
}

func copyShares(tx *store.Tx, docs *store.Docs, path string, body []byte) error {
	var file shareFile
	if err := json.Unmarshal(body, &file); err != nil {
		return fmt.Errorf("the share book %s is not valid: %w", path, err)
	}
	for _, share := range file.Shares {
		if err := docs.PutTx(tx, share.ID, share); err != nil {
			return err
		}
	}
	return nil
}

// copyComments copies the tables of comments.db. An old file does not have each table and column: a column that is
// not there gets its default.
func copyComments(tx *store.Tx) error {
	// Only a downgrade makes an old file after core.db got its first rows. core.db keeps its rows.
	if used, err := hasRows(tx, "SELECT 1 FROM artifact_comments UNION ALL SELECT 1 FROM artifact_batches"); err != nil || used {
		return err
	}
	for _, table := range [][2]string{{"artifact_comments", "comments"}, {"artifact_batches", "batches"},
		{"artifact_comment_anchors", "comment_anchors"}, {"artifact_meta", "meta"}} {
		if err := tx.CopyTable(table[0], table[1]); err != nil {
			return err
		}
	}
	// The counters of the ids come too, so the id of a deleted comment does not come again.
	if counted, err := hasRows(tx, "SELECT 1 FROM old.sqlite_master WHERE name = 'sqlite_sequence'"); err != nil || !counted {
		return err
	}
	_, err := tx.ExecContext(tx.Context(), `DELETE FROM sqlite_sequence WHERE name IN ('artifact_comments', 'artifact_batches');
		INSERT INTO sqlite_sequence (name, seq) SELECT 'artifact_' || name, seq FROM old.sqlite_sequence
		WHERE name IN ('comments', 'batches')`)
	return err
}

// copyThreads adds the comments of comments.json, the store of the first daemons, when comments.db did not import
// them. Each comment keeps its artifact, version, anchor, text, author and times.
func copyThreads(tx *store.Tx, body []byte) error {
	if done, err := hasRows(tx, "SELECT 1 FROM artifact_meta WHERE key = 'imported'"); err != nil || done {
		return err
	}
	var threads map[string][]artifacts.Comment
	if err := json.Unmarshal(body, &threads); err != nil {
		return err
	}
	count, err := insertThreads(tx, threads)
	if count > 0 && err == nil {
		log.Printf("artifact: moved %d comments of comments.json to core.db", count)
	}
	return err
}

func copyPageData(tx *store.Tx) error {
	if used, err := hasRows(tx, "SELECT 1 FROM artifact_usage"); err != nil || used {
		return err
	}
	if err := tx.CopyTable("artifact_docs", "docs"); err != nil {
		return err
	}
	return tx.CopyTable("artifact_usage", "usage")
}

// hasRows tells if query gives one row or more.
func hasRows(tx *store.Tx, query string) (found bool, err error) {
	err = tx.QueryRowContext(tx.Context(), "SELECT EXISTS ("+query+")").Scan(&found)
	return found, err
}

// putChanged writes v as the document id of docs. It writes nothing when the document has these bytes. A caller can
// not stop the write: the memory has the change already.
func putChanged(db *store.DB, docs *store.Docs, id string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := docs.SetTx(tx, id, body)
		return err
	})
}
