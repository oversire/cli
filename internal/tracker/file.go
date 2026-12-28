package tracker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/oversire/cli/internal/core/store"
)

const (
	// maxFile is the largest file.
	maxFile = 100 << 20
	// orphanAge is the age of bytes with no row before the clean removes them.
	orphanAge = 24 * time.Hour
	tempName  = "put-"
)

var hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type File struct {
	ID, Item, Name, Mime string
	Size                 int64
	SHA256               string
	Inline               bool // a picture of a body or a comment
	CreatedAt            time.Time
}

// Path is the place of the bytes of a hash.
func (s *Store) Path(sha string) string { return filepath.Join(s.dir, sha[:2], sha) }

// PutBytes keeps the bytes under their hash. AddFile then names them. Bytes that no file names go after 24 hours.
func (s *Store) PutBytes(ctx context.Context, r io.Reader) (sha string, size int64, err error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", 0, fmt.Errorf("tracker: files: %w", err)
	}
	tmp, err := os.CreateTemp(s.dir, tempName)
	if err != nil {
		return "", 0, fmt.Errorf("tracker: files: %w", err)
	}
	defer func() {
		tmp.Close()
		os.Remove(tmp.Name()) // it is gone after the rename
	}()
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, maxFile+1))
	switch {
	case err != nil:
		return "", 0, fmt.Errorf("tracker: write a file: %w", err)
	case size > maxFile:
		return "", 0, fmt.Errorf("%w: the limit is 100 MB", ErrTooLarge)
	}
	sha = hex.EncodeToString(h.Sum(nil))
	// The rename also over the same bytes gives them a new time, so the clean does not take them before AddFile.
	err = errors.Join(tmp.Sync(), tmp.Close())
	if err == nil {
		err = os.MkdirAll(filepath.Dir(s.Path(sha)), 0o700)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.Path(sha))
	}
	if err != nil {
		return "", 0, fmt.Errorf("tracker: keep a file: %w", err)
	}
	return sha, size, nil
}

// HasBytes tells that the bytes of the hash are here. It gives them a new time, so the clean keeps them for the AddFile
// that comes next.
func (s *Store) HasBytes(ctx context.Context, sha string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !hashPattern.MatchString(sha) {
		return false, fmt.Errorf("%w: %q is not a hash", ErrInvalid, sha)
	}
	now := s.now()
	err := os.Chtimes(s.Path(sha), now, now)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("tracker: bytes of a file: %w", err)
	}
	return true, nil
}

// Files gives the files of each item by its id.
func (s *Store) Files(ctx context.Context, items []string) (map[string][]File, error) {
	out := map[string][]File{}
	err := s.files(ctx, "item_id IN (SELECT value FROM json_each(?))", list(items), func(f File) {
		out[f.Item] = append(out[f.Item], f)
	})
	return out, err
}

func (s *Store) files(ctx context.Context, where, arg string, keep func(File)) error {
	return each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var f File
		var created int64
		err := rows.Scan(&f.ID, &f.Item, &f.Name, &f.Mime, &f.Size, &f.SHA256, &f.Inline, &created)
		f.CreatedAt = moment(created)
		keep(f)
		return err
	}, `SELECT id, item_id, name, mime, size, sha256, inline, created_at FROM files
		WHERE deleted_at = 0 AND `+where+` ORDER BY created_at, rowid`, arg)
}

// OpenFile gives the bytes of a file. The caller closes them.
func (s *Store) OpenFile(ctx context.Context, id string) (io.ReadCloser, File, error) {
	var f File
	if err := s.files(ctx, "id = ?", id, func(found File) { f = found }); err != nil {
		return nil, File{}, err
	}
	if f.ID == "" {
		return nil, File{}, fmt.Errorf("%w: file %s", ErrNotFound, id)
	}
	b, err := os.Open(s.Path(f.SHA256))
	if err != nil {
		return nil, File{}, fmt.Errorf("tracker: file %s: %w", id, err)
	}
	return b, f, nil
}

// AddFile names bytes that PutBytes kept as a file of the item.
type AddFile struct {
	Item, Name, Mime, SHA256 string
	Inline                   bool
}

func (op AddFile) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	name := strings.TrimSpace(op.Name)
	if name == "" || !hashPattern.MatchString(op.SHA256) {
		return Result{}, fmt.Errorf("%w: a file needs a name and a hash", ErrInvalid)
	}
	info, err := os.Stat(r.s.Path(op.SHA256))
	if err != nil {
		return Result{}, fmt.Errorf("%w: the bytes of %s: %w", ErrNotFound, name, err)
	}
	id := uuid.NewString()
	_, err = r.exec("INSERT INTO files (id, item_id, name, mime, size, sha256, inline, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		id, it.ID, name, op.Mime, info.Size(), op.SHA256, op.Inline, millis(r.at))
	if err != nil {
		return Result{}, err
	}
	k := ItemAttachmentAdded{Attachment: id, Name: name, Size: info.Size(), MimeType: op.Mime}
	if _, err := r.event(it, k, name); err != nil {
		return Result{}, err
	}
	return part(it, id), r.activity(it)
}

// RemoveFile takes a file off its item.
type RemoveFile struct{ ID string }

func (op RemoveFile) apply(r *run) (Result, error) {
	var item string
	err := r.tx.QueryRowContext(r.tx.Context(), "SELECT item_id FROM files WHERE id = ? AND deleted_at = 0", op.ID).Scan(&item)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Result{}, fmt.Errorf("%w: file %s", ErrNotFound, op.ID)
	case err != nil:
		return Result{}, fmt.Errorf("tracker: file: %w", err)
	}
	it, err := r.item(item)
	if err != nil {
		return Result{}, err
	}
	if _, err := r.exec("UPDATE files SET deleted_at = ? WHERE id = ?", millis(r.at), op.ID); err != nil {
		return Result{}, err
	}
	if _, err := r.event(it, ItemUpdated{Fields: []string{"attachments"}}, "attachments"); err != nil {
		return Result{}, err
	}
	return part(it, op.ID), r.activity(it)
}

// clean removes the old receipts, the items and the file rows that were deleted 30 days ago, and then the bytes that
// no row names and that Held does not give.
func (s *Store) clean(ctx context.Context) error {
	if err := s.purge(ctx, millis(s.now().Add(-Retention))); err != nil {
		return err
	}
	err := s.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), "DELETE FROM batches WHERE created_at < ?", millis(s.now().Add(-receiptAge)))
		return err
	})
	if err != nil {
		return fmt.Errorf("tracker: clean the receipts: %w", err)
	}
	named := map[string]bool{}
	err = each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var sha string
		err := rows.Scan(&sha)
		named[sha] = true
		return err
	}, "SELECT DISTINCT sha256 FROM files")
	if err != nil {
		return err
	}
	if s.Held != nil {
		for _, sha := range s.Held() {
			named[sha] = true
		}
	}
	old := s.now().Add(-orphanAge)
	err = filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !hashPattern.MatchString(d.Name()) && !strings.HasPrefix(d.Name(), tempName) || named[d.Name()] {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().After(old) {
			return err
		}
		return os.Remove(path)
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("tracker: clean the files: %w", err)
	}
	return nil
}

// purge removes the rows of the items that were deleted before the time.
func (s *Store) purge(ctx context.Context, before int64) error {
	return s.db.Tx(ctx, func(tx *store.Tx) error {
		const gone = "(SELECT id FROM items WHERE deleted_at != 0 AND deleted_at < ?1)"
		for _, q := range []string{
			"DELETE FROM item_labels WHERE item_id IN " + gone,
			"DELETE FROM item_people WHERE item_id IN " + gone,
			"DELETE FROM comments WHERE item_id IN " + gone,
			"DELETE FROM relations WHERE item_id IN " + gone + " OR other_id IN " + gone,
			"DELETE FROM links WHERE item_id IN " + gone,
			"DELETE FROM files WHERE item_id IN " + gone + " OR (deleted_at != 0 AND deleted_at < ?1)",
			"DELETE FROM epic_items WHERE item_id IN " + gone,
			"DELETE FROM item_changes WHERE item_id IN " + gone,
			"DELETE FROM old_activity WHERE item_id IN " + gone,
			"DELETE FROM origins WHERE item_id IN " + gone,
			"UPDATE items SET duplicate_of = '' WHERE duplicate_of IN " + gone,
			"UPDATE items SET parent_id = '' WHERE parent_id IN " + gone,
			"DELETE FROM items WHERE deleted_at != 0 AND deleted_at < ?1",
		} {
			if _, err := tx.ExecContext(tx.Context(), q, before); err != nil {
				return fmt.Errorf("tracker: clean: %w", err)
			}
		}
		return nil
	})
}
