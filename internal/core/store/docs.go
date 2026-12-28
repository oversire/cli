package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// ownSteps are the tables of this package in each file. copies names the old files of the data folder whose content
// is in this file.
func ownSteps() []Step {
	return []Step{{Name: "docs", SQL: `
		CREATE TABLE docs (kind TEXT NOT NULL, id TEXT NOT NULL, body TEXT NOT NULL, PRIMARY KEY (kind, id)) WITHOUT ROWID;
		CREATE TABLE copies (name TEXT PRIMARY KEY, at INTEGER NOT NULL) WITHOUT ROWID;`}}
}

// Docs holds the JSON documents of one kind: small state that its owner reads by id or in full.
type Docs struct {
	db   *DB
	kind string
}

// Doc is one document.
type Doc struct {
	ID   string
	Body json.RawMessage
}

// Docs gives the documents of kind. A kind has one owner: "<module>.<thing>".
func (db *DB) Docs(kind string) *Docs { return &Docs{db, kind} }

func (d *Docs) wrap(call, id string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("store: %s %s %s: %w", call, d.kind, id, err)
}

// Put writes v as the document id.
func (d *Docs) Put(ctx context.Context, id string, v any) error {
	return d.db.Tx(ctx, func(tx *Tx) error { return d.PutTx(tx, id, v) })
}

// PutTx writes v as the document id in tx.
func (d *Docs) PutTx(tx *Tx, id string, v any) error {
	body, err := json.Marshal(v)
	if err == nil {
		_, err = tx.ExecContext(tx.Context(), `INSERT INTO docs (kind, id, body) VALUES (?, ?, ?)
			ON CONFLICT (kind, id) DO UPDATE SET body = excluded.body`, d.kind, id, string(body))
	}
	return d.wrap("put", id, err)
}

// Get reads the document id into v. found is false when there is no such document.
func (d *Docs) Get(ctx context.Context, id string, v any) (found bool, err error) {
	var body string
	err = d.db.read.QueryRowContext(ctx, "SELECT body FROM docs WHERE kind = ? AND id = ?", d.kind, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(body), v)
	}
	return err == nil, d.wrap("get", id, err)
}

// All gives the documents in the order of their ids.
func (d *Docs) All(ctx context.Context) ([]Doc, error) { return d.Prefix(ctx, "") }

// Prefix gives the documents whose id starts with prefix, in the order of their ids.
func (d *Docs) Prefix(ctx context.Context, prefix string) (list []Doc, err error) {
	defer func() { err = d.wrap("read", prefix, err) }()
	rows, err := d.db.read.QueryContext(ctx, "SELECT id, body FROM docs WHERE kind = ? AND id >= ? AND id < ? ORDER BY id",
		d.kind, prefix, prefix+"\U0010FFFF")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, body string
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		list = append(list, Doc{id, json.RawMessage(body)})
	}
	return list, rows.Err()
}

// SetTx writes body as the document id in tx, with its bytes as they are. A nil body removes the document. changed is
// false when the document had this body, or was not there to remove.
func (d *Docs) SetTx(tx *Tx, id string, body json.RawMessage) (changed bool, err error) {
	q, args := "DELETE FROM docs WHERE kind = ? AND id = ?", []any{d.kind, id}
	if body != nil {
		q = `INSERT INTO docs (kind, id, body) VALUES (?, ?, ?)
			ON CONFLICT (kind, id) DO UPDATE SET body = excluded.body WHERE docs.body IS NOT excluded.body`
		args = append(args, string(body))
	}
	res, err := tx.ExecContext(tx.Context(), q, args...)
	var n int64
	if err == nil {
		n, err = res.RowsAffected()
	}
	return n > 0, d.wrap("set", id, err)
}

// Delete removes the document id, when it is there.
func (d *Docs) Delete(ctx context.Context, id string) error {
	return d.db.Tx(ctx, func(tx *Tx) error { return d.DeleteTx(tx, id) })
}

// DeleteTx removes the document id in tx.
func (d *Docs) DeleteTx(tx *Tx, id string) error {
	_, err := tx.ExecContext(tx.Context(), "DELETE FROM docs WHERE kind = ? AND id = ?", d.kind, id)
	return d.wrap("delete", id, err)
}

// Copy makes a document from each old file in the folder data that matches pattern, one time for each file. The body
// is the content of the file with no change, so its owner finds a damaged one at the read. A document that is there
// stays. id makes the id from the name of the file in data; nil takes the base name without its extension.
func (d *Docs) Copy(ctx context.Context, data, pattern string, id func(name string) string) error {
	files, err := filepath.Glob(filepath.Join(data, filepath.FromSlash(pattern)))
	if err != nil {
		return d.wrap("copy", pattern, err)
	}
	if id == nil {
		id = func(name string) string { return strings.TrimSuffix(path.Base(name), path.Ext(name)) }
	}
	for _, file := range files {
		rel, err := filepath.Rel(data, file)
		if err != nil {
			return d.wrap("copy", file, err)
		}
		name := filepath.ToSlash(rel)
		if err := d.db.CopyOnce(ctx, data, name, func(tx *Tx, body []byte) error {
			_, err := tx.ExecContext(tx.Context(), "INSERT INTO docs (kind, id, body) VALUES (?, ?, ?) ON CONFLICT DO NOTHING",
				d.kind, id(name), string(body))
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// CopyOnce gives fn the content of the old file name of the folder data, one time. The mark of the copy is in the
// transaction of fn. With no file it does nothing. It does not change the old file: OldFiles moves it later.
func (db *DB) CopyOnce(ctx context.Context, data, name string, fn func(tx *Tx, body []byte) error) error {
	return db.once(ctx, data, name, func(file string) error {
		body, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		return db.Tx(ctx, func(tx *Tx) error { return errors.Join(fn(tx, body), tx.mark(name)) })
	})
}

// ImportOnce is CopyOnce for an old SQLite file. fn finds it as the schema old and must not write to it.
func (db *DB) ImportOnce(ctx context.Context, data, name string, fn func(tx *Tx) error) error {
	return db.once(ctx, data, name, func(file string) error {
		return db.Import(ctx, file, func(tx *Tx) error { return errors.Join(fn(tx), tx.mark(name)) })
	})
}

// CopyTable adds the rows of the table old.from to the table to, in the transaction of ImportOnce. A column that
// old.from does not have gets the default of to. A table that the old file does not have gives no rows.
func (tx *Tx) CopyTable(to, from string) error { return tx.copyTable("INSERT", to, from) }

// MergeTable is CopyTable for a table that can have rows already: a row that is there stays.
func (tx *Tx) MergeTable(to, from string) error { return tx.copyTable("INSERT OR IGNORE", to, from) }

func (tx *Tx) copyTable(insert, to, from string) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("store: copy the table %s: %w", from, err)
		}
	}()
	rows, err := tx.QueryContext(tx.Context(), "SELECT name FROM pragma_table_info(?, 'old')", from)
	if err != nil {
		return err
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		columns = append(columns, `"`+name+`"`)
	}
	if err := rows.Err(); err != nil || len(columns) == 0 {
		return err
	}
	list := strings.Join(columns, ", ")
	_, err = tx.ExecContext(tx.Context(), insert+" INTO "+to+" ("+list+") SELECT "+list+" FROM old."+from)
	return err
}

func (db *DB) once(ctx context.Context, data, name string, run func(file string) error) error {
	file := filepath.Join(data, filepath.FromSlash(name))
	_, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var done bool
	if err == nil {
		err = db.read.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM copies WHERE name = ?)", name).Scan(&done)
	}
	if err == nil && !done {
		err = run(file)
	}
	if err != nil {
		return fmt.Errorf("store: copy %s: %w", name, err)
	}
	return nil
}

func (tx *Tx) mark(name string) error {
	_, err := tx.ExecContext(tx.Context(), "INSERT INTO copies (name, at) VALUES (?, ?)", name, time.Now().UnixMilli())
	return err
}
