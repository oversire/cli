package tracker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os/user"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

// maxOps is the most operations of one batch.
const maxOps = 500

var errDryRun = errors.New("tracker: dry run")

// Op is one change. An id of an item or an epic in an operation can be "@name": the As of an earlier operation.
type Op interface {
	apply(r *run) (Result, error)
}

type Batch struct {
	Ops    []Op
	Calls  []int  // for each operation, the call of the writer that gave it. nil: none
	Agent  string // the agent that writes. "": the user
	DryRun bool   // do all, then roll back

	// Caller and ID name the receipt that keeps the results. An empty ID keeps none. Hash is of the calls. A batch with
	// an ID and no Ops changes nothing: it gives the results of the receipt, or none.
	Caller, ID, Hash string
}

// Result names what an operation changed. ID is the item, epic, project, comment, link, label or file of the operation.
// Key is the key of its item, project or epic. Revision is that of the item. Epic is the id of a made or edited epic.
type Result struct {
	ID, Key, Project, Epic string
	Revision               int64
	Call                   int  // of Batch.Calls
	Replayed               bool // it is from a receipt: this batch changed nothing
}

// OpError is the error of the operation at Index.
type OpError struct {
	Index int
	Err   error
}

func (e *OpError) Error() string { return fmt.Sprintf("operation %d: %v", e.Index+1, e.Err) }

func (e *OpError) Unwrap() error { return e.Err }

// run is the state of one batch in its transaction.
type run struct {
	s     *Store
	tx    *store.Tx
	at    time.Time
	agent string
	batch string // the ID of the batch: the corr of its rows

	user      Person
	names     map[string]Result // by As
	changes   []Change          // one for each changed project
	commented map[string]bool   // the items with a new comment in this batch
}

// Apply runs the operations in order in one transaction, and gives one result for each. An error rolls back all of them.
// A second batch with the Caller and the ID of a receipt changes nothing and gives the stored results. Another Hash
// gives ErrOtherBatch. A dry run uses no receipt.
func (s *Store) Apply(ctx context.Context, b Batch) ([]Result, error) {
	if len(b.Ops) > maxOps {
		return nil, fmt.Errorf("%w: %d operations, and the limit is %d", ErrInvalid, len(b.Ops), maxOps)
	}
	out := make([]Result, 0, len(b.Ops))
	keep := b.ID != "" && !b.DryRun
	err := s.db.Tx(ctx, func(tx *store.Tx) error {
		if keep {
			old, err := replay(tx, b)
			if old != nil || err != nil {
				out = old
				return err
			}
		}
		r := &run{s: s, tx: tx, at: s.now(), agent: b.Agent, batch: b.ID, names: map[string]Result{}, commented: map[string]bool{}}
		for i, op := range b.Ops {
			res, err := op.apply(r)
			if err != nil {
				return &OpError{Index: i, Err: err}
			}
			if b.Calls != nil {
				res.Call = b.Calls[i]
			}
			out = append(out, res)
		}
		if b.DryRun {
			return errDryRun
		}
		if keep && len(out) > 0 {
			body, _ := json.Marshal(out) // results always marshal
			if err := saveReceipt(tx, Receipt{Caller: b.Caller, ID: b.ID, Hash: b.Hash, Body: body}, r.at); err != nil {
				return err
			}
		}
		return r.signal()
	})
	if err != nil && !errors.Is(err, errDryRun) {
		return nil, err
	}
	return out, nil
}

// replay gives the results of the receipt of the batch, or nil when there is no receipt.
func replay(tx *store.Tx, b Batch) ([]Result, error) {
	old, err := receipt(tx.Context(), tx, b.Caller, b.ID)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	case old.Hash != b.Hash:
		return nil, ErrOtherBatch
	}
	var out []Result
	if err := json.Unmarshal(old.Body, &out); err != nil {
		return nil, fmt.Errorf("tracker: receipt: %w", err)
	}
	for i := range out {
		out[i].Replayed = true
	}
	return out, nil
}

// signal numbers each changed project and sends its Change after the commit.
func (r *run) signal() error {
	if len(r.changes) == 0 {
		return nil
	}
	for i := range r.changes {
		err := r.tx.QueryRowContext(r.tx.Context(), `UPDATE projects SET change_seq = (SELECT MAX(change_seq) + 1 FROM projects)
			WHERE id = ? RETURNING change_seq`, r.changes[i].Project).Scan(&r.changes[i].Seq)
		if err != nil {
			return fmt.Errorf("tracker: change of a project: %w", err)
		}
	}
	changes := r.changes
	r.tx.OnCommit(func() { r.s.publish(changes) })
	return nil
}

// touch records a change of a project. item "" is a change of no single item.
func (r *run) touch(project, item string) {
	i := slices.IndexFunc(r.changes, func(c Change) bool { return c.Project == project })
	switch {
	case i < 0:
		r.changes = append(r.changes, Change{Project: project, Item: item})
	case r.changes[i].Item != item:
		r.changes[i].Item = ""
	}
}

func (r *run) exec(query string, args ...any) (int64, error) {
	res, err := r.tx.ExecContext(r.tx.Context(), query, args...)
	if err != nil {
		return 0, fmt.Errorf("tracker: write: %w", err)
	}
	return res.RowsAffected()
}

// id gives the id of a reference: itself, or the result of the operation with that name.
func (r *run) id(ref string) (string, error) {
	name, ok := strings.CutPrefix(ref, "@")
	if !ok {
		return ref, nil
	}
	res, ok := r.names[name]
	if !ok {
		return "", fmt.Errorf("%w: no earlier operation has the name %q", ErrNotFound, name)
	}
	return res.ID, nil
}

// ids is id of each reference. nil stays nil.
func (r *run) ids(refs []string) ([]string, error) {
	out := slices.Clone(refs)
	for i, ref := range refs {
		var err error
		if out[i], err = r.id(ref); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// name keeps the result of an operation for the operations after it.
func (r *run) name(as string, res Result) error {
	if as == "" {
		return nil
	}
	if _, ok := r.names[as]; ok {
		return fmt.Errorf("%w: the name %q is used two times", ErrInvalid, as)
	}
	r.names[as] = res
	return nil
}

// me gives the user of the store. It makes the user with the name of the OS when there is none.
func (r *run) me() (Person, error) {
	if r.user.ID != "" {
		return r.user, nil
	}
	var err error
	r.user, err = ensureUser(r.tx, "")
	return r.user, err
}

// by is the name of the writer: the agent, else the user.
func (r *run) by() (string, error) {
	if r.agent != "" {
		return r.agent, nil
	}
	me, err := r.me()
	return me.Name, err
}

// ensureUser makes the user with name when there is none. "" takes the name of the OS.
func ensureUser(tx *store.Tx, name string) (Person, error) {
	if name == "" {
		name = "me"
		if u, err := user.Current(); err == nil {
			name = u.Username
		}
	}
	p := Person{User: true}
	err := tx.QueryRowContext(tx.Context(), "SELECT id, name FROM people WHERE user = 1").Scan(&p.ID, &p.Name)
	if errors.Is(err, sql.ErrNoRows) {
		p.ID, p.Name = uuid.NewString(), name
		_, err = tx.ExecContext(tx.Context(), "INSERT INTO people (id, name, user) VALUES (?, ?, 1)", p.ID, p.Name)
	}
	if err != nil {
		return Person{}, fmt.Errorf("tracker: user: %w", err)
	}
	return p, nil
}

// columns are the new values of one row.
type columns struct {
	names []string
	args  []any
}

func (c *columns) set(name string, value any) {
	c.names, c.args = append(c.names, name+" = ?"), append(c.args, value)
}

// update writes the columns of one row. The names of the table and of the columns are constants of this package.
func (r *run) update(table, id string, c columns) error {
	_, err := r.exec("UPDATE "+table+" SET "+strings.Join(c.names, ", ")+" WHERE id = ?", append(c.args, id)...)
	return err
}

// known checks that each id is in the table.
func (r *run) known(table string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	var missing sql.NullString
	err := r.tx.QueryRowContext(r.tx.Context(), "SELECT MIN(value) FROM json_each(?) WHERE value NOT IN (SELECT id FROM "+
		table+")", list(ids)).Scan(&missing)
	switch {
	case err != nil:
		return fmt.Errorf("tracker: %s: %w", table, err)
	case missing.Valid:
		return fmt.Errorf("%w: %s %s", ErrNotFound, table, missing.String)
	}
	return nil
}

// owned checks that each id of the table is of the project.
func (r *run) owned(table, project string, ids []string) error {
	if err := r.known(table, ids); err != nil || len(ids) == 0 {
		return err
	}
	var other sql.NullString
	err := r.tx.QueryRowContext(r.tx.Context(), "SELECT MIN(id) FROM "+table+
		" WHERE id IN (SELECT value FROM json_each(?)) AND project_id != ?", list(ids), project).Scan(&other)
	switch {
	case err != nil:
		return fmt.Errorf("tracker: %s: %w", table, err)
	case other.Valid:
		return fmt.Errorf("%w: %s %s", ErrOtherProject, table, other.String)
	}
	return nil
}

// emit writes one event row of the project with the key. An empty sub.ID gets a new one.
func (r *run) emit(projectKey string, k event.Kind, sub event.Subject) (id string, err error) {
	if sub.ID == "" {
		sub.ID = provider + ":" + uuid.NewString()
	}
	sub.Project, sub.Provider, sub.At, sub.Corr = strings.ToLower(projectKey), provider, r.at, r.batch
	if err := event.Emit(r.tx, k, sub); err != nil {
		return "", fmt.Errorf("tracker: %s: %w", k.Kind(), err)
	}
	return sub.ID, nil
}
