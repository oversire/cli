package tracker

// A move of the home takes the tickets as JSON lines: one line of versions, one line for each row, and one line of
// counts. The rows are those of the account of the built-in tracker.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

// exportFormat is the version of the lines. The schema count tells which columns they can have.
const exportFormat = 1

// Counts is the count of rows by table.
type Counts map[string]int

type table struct{ name, where string }

// exportTables gives the tables in the order of an insert. ?1 is the account. A delete goes in the reverse order.
func exportTables() []table {
	const (
		projects = "(SELECT id FROM projects WHERE account = ?1)"
		// The rows of an item, but not of an item of another account.
		ofItem = "item_id NOT IN (SELECT id FROM items WHERE project_id NOT IN " + projects + ")"
	)
	return []table{
		{"people", "?1 != ''"}, // a person has no account
		{"projects", "account = ?1"},
		{"statuses", "project_id IN " + projects},
		{"labels", "project_id IN " + projects},
		{"items", "project_id IN " + projects},
		{"item_labels", ofItem},
		{"item_people", ofItem},
		{"comments", ofItem},
		{"relations", ofItem},
		{"links", ofItem},
		{"epics", "project_id IN " + projects},
		{"epic_updates", "epic_id IN (SELECT id FROM epics WHERE project_id IN " + projects + ")"},
		{"epic_items", ofItem},
		{"files", ofItem},
		{"origins", ofItem},
		{"old_activity", ofItem},
		{"item_changes", ofItem},
	}
}

type exportLine struct {
	Format int            `json:"format,omitempty"`
	Schema int            `json:"schema,omitempty"`
	Table  string         `json:"table,omitempty"`
	Row    map[string]any `json:"row,omitempty"`
	Counts Counts         `json:"counts,omitempty"`
}

// Freeze stops each write of the store for at most d, or until Thaw. It returns after the writes that run now.
func (s *Store) Freeze(ctx context.Context, d time.Duration) error {
	s.db.until.Store(s.now().Add(d).UnixMilli())
	if err := s.db.DB.Tx(ctx, func(*store.Tx) error { return nil }); err != nil {
		s.Thaw()
		return fmt.Errorf("tracker: freeze: %w", err)
	}
	return nil
}

// Thaw ends a freeze.
func (s *Store) Thaw() { s.db.until.Store(0) }

// Export writes the rows of the account from one read transaction.
func (s *Store) Export(ctx context.Context, w io.Writer) (Counts, error) {
	tx, err := s.db.Read(ctx).BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("tracker: export: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // it only reads
	enc := json.NewEncoder(w)
	if err := enc.Encode(exportLine{Format: exportFormat, Schema: len(s.Module().Schema)}); err != nil {
		return nil, fmt.Errorf("tracker: export: %w", err)
	}
	counts := Counts{}
	for _, t := range exportTables() {
		err := each(ctx, tx, func(rows *sql.Rows) error {
			row, err := scanRow(rows)
			if err != nil {
				return err
			}
			if t.name == "items" {
				delete(row, "row") // the number of the row in the file of this machine
			}
			counts[t.name]++
			return enc.Encode(exportLine{Table: t.name, Row: row})
		}, "SELECT * FROM "+t.name+" WHERE "+t.where, account)
		if err != nil {
			return nil, fmt.Errorf("tracker: export %s: %w", t.name, err)
		}
	}
	if err := enc.Encode(exportLine{Counts: counts}); err != nil {
		return nil, fmt.Errorf("tracker: export: %w", err)
	}
	return counts, nil
}

func scanRow(rows *sql.Rows) (map[string]any, error) {
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := make([]any, len(columns))
	targets := make([]any, len(columns))
	for i := range values {
		targets[i] = &values[i]
	}
	if err := rows.Scan(targets...); err != nil {
		return nil, err
	}
	out := make(map[string]any, len(columns))
	for i, c := range columns {
		out[c] = values[i]
	}
	return out, nil
}

// Import replaces the rows of the account with those of an export, in one transaction. It writes no event. Wrong
// counts change nothing. It also ends a freeze of this store: the home comes back.
func (s *Store) Import(ctx context.Context, r io.Reader) (Counts, error) {
	rows, want, err := s.readExport(r)
	if err != nil {
		return nil, fmt.Errorf("tracker: import: %w", err)
	}
	if len(rows["items"]) == 0 {
		has, err := s.HasItems(ctx)
		if err != nil {
			return nil, err
		}
		if has {
			return nil, fmt.Errorf("tracker: import: %w: the old home has no tickets, and this machine has some. This "+
				"machine can hold the only copy, for example after a restore. Nothing changed", ErrState)
		}
	}
	got := Counts{}
	err = s.db.DB.Tx(ctx, func(tx *store.Tx) error {
		if err := removeAccount(tx); err != nil {
			return err
		}
		for _, t := range exportTables() {
			for _, row := range rows[t.name] {
				if err := insertRow(tx, t.name, row); err != nil {
					return err
				}
				got[t.name]++
			}
		}
		if !maps.Equal(got, want) {
			return fmt.Errorf("%w: the counts differ: %v rows, and the export has %v", ErrInvalid, got, want)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("tracker: import: %w", err)
	}
	s.Thaw()
	return got, nil
}

// readExport reads all lines before the write, so the writer does not wait for the network.
func (s *Store) readExport(r io.Reader) (rows map[string][]map[string]any, counts Counts, err error) {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	var head exportLine
	if err := dec.Decode(&head); err != nil {
		return nil, nil, err
	}
	if head.Format != exportFormat || head.Schema > len(s.Module().Schema) {
		return nil, nil, fmt.Errorf("%w: the old home runs a newer oversire. Update this machine", ErrInvalid)
	}
	rows = map[string][]map[string]any{}
	for {
		var line exportLine
		if err := dec.Decode(&line); err != nil {
			return nil, nil, fmt.Errorf("the export has no end: %w", err)
		}
		if line.Table == "" {
			if line.Counts == nil {
				return nil, nil, fmt.Errorf("%w: the export has no counts", ErrInvalid)
			}
			return rows, line.Counts, nil
		}
		if !slices.ContainsFunc(exportTables(), func(t table) bool { return t.name == line.Table }) {
			return nil, nil, fmt.Errorf("%w: the table %q is not known", ErrInvalid, line.Table)
		}
		rows[line.Table] = append(rows[line.Table], line.Row)
	}
}

func removeAccount(tx *store.Tx) error {
	// A person has no account and stays.
	for _, t := range slices.Backward(exportTables()[1:]) {
		if _, err := tx.ExecContext(tx.Context(), "DELETE FROM "+t.name+" WHERE "+t.where, account); err != nil {
			return fmt.Errorf("remove the rows of %s: %w", t.name, err)
		}
	}
	return nil
}

func insertRow(tx *store.Tx, table string, row map[string]any) error {
	columns := slices.Sorted(maps.Keys(row))
	args := make([]any, len(columns))
	for i, c := range columns {
		// A name of a column goes into the text of the query, so it must be a plain word.
		if c == "" || strings.Trim(c, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
			return fmt.Errorf("%w: the column %q is not known", ErrInvalid, c)
		}
		args[i] = row[c]
		if n, ok := row[c].(json.Number); ok {
			v, err := n.Int64()
			if err != nil {
				return fmt.Errorf("%w: %s.%s: %w", ErrInvalid, table, c, err)
			}
			args[i] = v
		}
	}
	insert := "INSERT INTO "
	if table == "people" { // this machine can have its own row of the user
		insert = "INSERT OR REPLACE INTO "
	}
	query := insert + table + " (" + strings.Join(columns, ", ") + ") VALUES (?" + strings.Repeat(", ?", len(columns)-1) + ")"
	if _, err := tx.ExecContext(tx.Context(), query, args...); err != nil {
		return fmt.Errorf("add a row of %s: %w", table, err)
	}
	return nil
}

// HasItems tells if the store has an item.
func (s *Store) HasItems(ctx context.Context) (bool, error) {
	var n int
	err := s.db.Read(ctx).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM items i JOIN projects p ON p.id = i.project_id
		WHERE p.account = ?)`, account).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("tracker: items: %w", err)
	}
	return n == 1, nil
}

// Hashes gives the hash of each file of the account.
func (s *Store) Hashes(ctx context.Context) ([]string, error) {
	var out []string
	err := each(ctx, s.db.Read(ctx), func(rows *sql.Rows) error {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return err
		}
		out = append(out, sha)
		return nil
	}, `SELECT DISTINCT sha256 FROM files WHERE item_id NOT IN (SELECT i.id FROM items i JOIN projects p ON p.id = i.project_id
		WHERE p.account != ?)`, account)
	if err != nil {
		return nil, fmt.Errorf("tracker: files: %w", err)
	}
	return out, nil
}

// OpenBytes opens the bytes of a file by its hash.
func (s *Store) OpenBytes(sha string) (io.ReadCloser, error) {
	if !hashPattern.MatchString(sha) {
		return nil, fmt.Errorf("%w: no file has this hash", ErrNotFound)
	}
	f, err := os.Open(s.Path(sha))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: no file has this hash", ErrNotFound)
	}
	return f, err
}

// ReadCopy counts the projects, items, comments, relations, epics and files of the database at path, and gives the
// hashes of the files. A backup compares a copy with these.
func ReadCopy(ctx context.Context, path string) (map[string]int, []string, error) {
	db, err := sql.Open("sqlite", store.URI(path)+"?mode=ro&immutable=1")
	if err != nil {
		return nil, nil, fmt.Errorf("tracker: copy: %w", err)
	}
	defer db.Close()
	counts := map[string]int{}
	for _, t := range []string{"projects", "items", "comments", "relations", "epics", "files"} {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+t).Scan(&n); err != nil {
			return nil, nil, fmt.Errorf("tracker: count %s: %w", t, err)
		}
		counts[t] = n
	}
	var hashes []string
	err = each(ctx, db, func(rows *sql.Rows) error {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return err
		}
		hashes = append(hashes, sha)
		return nil
	}, "SELECT DISTINCT sha256 FROM files")
	if err != nil {
		return nil, nil, fmt.Errorf("tracker: copy: files: %w", err)
	}
	return counts, hashes, nil
}
