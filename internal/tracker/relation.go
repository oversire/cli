package tracker

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"
)

// The kinds of a relation, as the item that names it sees them.
const (
	BlockedBy = "blockedBy"
	Blocks    = "blocks"
	RelatesTo = "relatesTo"
	Duplicate = "duplicate"
)

// reverse is the kind that the other item sees.
func reverse(kind string) string {
	switch kind {
	case BlockedBy:
		return Blocks
	case Blocks:
		return BlockedBy
	}
	return kind
}

// Ref names an item. Account and URL are set only for an item of a linked tracker.
type Ref struct{ ID, Key, Project, Account, URL string }

type Relation struct {
	Kind   string
	Other  Ref
	Linked bool // the other item is of a linked tracker
}

// LinkedRelation is a relation as the linked item sees it. Item is the linked one, and Other is built-in.
type LinkedRelation struct {
	Item  Ref
	Kind  string
	Other Ref
}

// Relations gives the relations of each item by its id, from both sides. A deleted item is not in them.
func (s *Store) Relations(ctx context.Context, items []string) (map[string][]Relation, error) {
	out := map[string][]Relation{}
	in := list(items)
	err := each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var item string
		var rel Relation
		var reversed bool
		var n int64
		o := &rel.Other
		err := rows.Scan(&item, &rel.Kind, &reversed, &o.ID, &o.Key, &o.Project, &o.Account, &o.URL, &n)
		if reversed {
			rel.Kind = reverse(rel.Kind)
		}
		rel.Linked = o.Account != ""
		out[item] = append(out[item], rel)
		return err
	}, `SELECT r.item_id, r.kind, 0,
			CASE r.other_id WHEN '' THEN r.other_item ELSE r.other_id END,
			CASE r.other_id WHEN '' THEN r.other_key ELSE p.key || '-' || o.number END,
			CASE r.other_id WHEN '' THEN r.other_project ELSE o.project_id END,
			r.other_account, r.other_url, r.rowid AS n
		FROM relations r LEFT JOIN items o ON o.id = r.other_id LEFT JOIN projects p ON p.id = o.project_id
		WHERE r.item_id IN (SELECT value FROM json_each(?)) AND (r.other_id = '' OR o.deleted_at = 0)
		UNION ALL
		SELECT r.other_id, r.kind, 1, o.id, p.key || '-' || o.number, o.project_id, '', '', r.rowid
		FROM relations r JOIN items o ON o.id = r.item_id JOIN projects p ON p.id = o.project_id
		WHERE r.other_id IN (SELECT value FROM json_each(?)) AND o.deleted_at = 0
		ORDER BY n`, in, in)
	return out, err
}

// LinkedRelations gives each relation with a linked item.
func (s *Store) LinkedRelations(ctx context.Context) ([]LinkedRelation, error) {
	var out []LinkedRelation
	err := each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var l LinkedRelation
		err := rows.Scan(&l.Kind, &l.Item.ID, &l.Item.Key, &l.Item.Project, &l.Item.Account, &l.Item.URL,
			&l.Other.ID, &l.Other.Key, &l.Other.Project)
		l.Kind = reverse(l.Kind)
		out = append(out, l)
		return err
	}, `SELECT r.kind, r.other_item, r.other_key, r.other_project, r.other_account, r.other_url,
			o.id, p.key || '-' || o.number, o.project_id
		FROM relations r JOIN items o ON o.id = r.item_id JOIN projects p ON p.id = o.project_id
		WHERE r.other_id = '' AND o.deleted_at = 0 ORDER BY r.rowid`)
	return out, err
}

// Relate adds relations to the item, and then removes relations. A relation of a built-in item needs only Other.ID,
// which can be "@name". A linked one needs Other.Account and Other.ID. A removed relation with no kind removes each
// kind of the pair.
type Relate struct {
	Item        string
	Add, Remove []Relation
}

func (op Relate) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	changed := map[string]Item{} // the built-in items whose relations changed
	for _, rel := range op.Add {
		if err := r.relate(it, rel, changed); err != nil {
			return Result{}, err
		}
	}
	for _, rel := range op.Remove {
		if err := r.unrelate(it, rel, changed); err != nil {
			return Result{}, err
		}
	}
	if len(changed) == 0 {
		return result(it), nil
	}
	changed[it.ID] = it
	for _, x := range changed {
		if err := r.activity(x); err != nil {
			return Result{}, err
		}
	}
	if it.Triage != "" {
		_, err = r.event(it, IntakeUpdated{Intake: it.ID, Title: it.Title, Fields: []string{"relations"}}, it.Title)
	} else {
		_, err = r.event(it, ItemUpdated{Fields: []string{"relations"}}, "relations")
	}
	return result(it), err
}

// relate writes one relation. A relation that exists changes nothing.
func (r *run) relate(it Item, rel Relation, changed map[string]Item) error {
	switch rel.Kind {
	case BlockedBy, Blocks, RelatesTo, Duplicate:
	default:
		return fmt.Errorf("%w: no relation kind %q", ErrInvalid, rel.Kind)
	}
	if rel.Linked {
		o := rel.Other
		if o.Account == "" || o.ID == "" {
			return fmt.Errorf("%w: a linked item needs an account and an id", ErrInvalid)
		}
		n, err := r.exec(`INSERT OR IGNORE INTO relations (id, item_id, kind, other_account, other_project, other_item,
			other_key, other_url, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, uuid.NewString(), it.ID, rel.Kind, o.Account,
			o.Project, o.ID, o.Key, o.URL, millis(r.at))
		if n > 0 {
			changed[it.ID] = it
		}
		return err
	}
	other, err := r.item(rel.Other.ID)
	if err != nil {
		return err
	}
	if other.ID == it.ID {
		return fmt.Errorf("%w: %s cannot have a relation with itself", ErrCycle, it.Key)
	}
	from, kind, to := pair(it.ID, rel.Kind, other.ID)
	if kind == Blocks {
		if err := r.checkBlocker(from, to); err != nil {
			return fmt.Errorf("%w: %s and %s", err, it.Key, other.Key)
		}
	}
	n, err := r.exec("INSERT OR IGNORE INTO relations (id, item_id, kind, other_id, created_at) VALUES (?, ?, ?, ?, ?)",
		uuid.NewString(), from, kind, to, millis(r.at))
	if n > 0 {
		changed[other.ID] = other
	}
	return err
}

// pair gives the one row of a relation of two built-in items: "A blockedBy B" is "B blocks A", and a kind with no
// direction has the smaller id first.
func pair(item, kind, other string) (from, stored, to string) {
	switch {
	case kind == BlockedBy:
		return other, Blocks, item
	case kind == Blocks || item < other:
		return item, kind, other
	}
	return other, kind, item
}

// checkBlocker refuses a blocker that the blocked item blocks already, through any chain over all projects.
func (r *run) checkBlocker(blocker, blocked string) error {
	var cycle bool
	err := r.tx.QueryRowContext(r.tx.Context(), `WITH RECURSIVE up(id) AS (VALUES (?) UNION
		SELECT r.item_id FROM relations r JOIN up ON r.other_id = up.id WHERE r.kind = 'blocks' AND r.other_id != '')
		SELECT EXISTS(SELECT 1 FROM up WHERE id = ?)`, blocker, blocked).Scan(&cycle)
	switch {
	case err != nil:
		return fmt.Errorf("tracker: blockers: %w", err)
	case cycle:
		return ErrCycle
	}
	return nil
}

func (r *run) unrelate(it Item, rel Relation, changed map[string]Item) error {
	if rel.Linked {
		n, err := r.exec(`DELETE FROM relations WHERE item_id = ? AND other_id = '' AND other_account = ? AND other_item = ?
			AND ? IN ('', kind)`, it.ID, rel.Other.Account, rel.Other.ID, rel.Kind)
		if n > 0 {
			changed[it.ID] = it
		}
		return err
	}
	id, err := r.id(rel.Other.ID)
	if err != nil {
		return err
	}
	other, err := r.anyItem(id)
	if err != nil {
		return err
	}
	kinds := []string{rel.Kind}
	if rel.Kind == "" {
		kinds = []string{BlockedBy, Blocks, RelatesTo, Duplicate}
	}
	for _, k := range kinds {
		from, kind, to := pair(it.ID, k, id)
		n, err := r.exec("DELETE FROM relations WHERE item_id = ? AND kind = ? AND other_id = ?", from, kind, to)
		if err != nil {
			return err
		}
		if n > 0 {
			changed[id] = other
		}
	}
	return nil
}
