// Package tracker is the built-in ticket store: projects, items, relations, epics, the intake and files.
// All changes go through Apply, and each change writes its event in the same transaction.
package tracker

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

const (
	// accountID is the account of the built-in tracker. account is the value of projects.account.
	accountID = "home"
	provider  = "oversire"
	account   = provider + ":" + accountID
	// signals is more than the number of projects that a reader can wait for.
	signals = 64
)

//go:embed schema.sql
var schema string

var (
	ErrNotFound     = errors.New("tracker: not found")
	ErrInvalid      = errors.New("tracker: the input is not valid")
	ErrState        = errors.New("tracker: the state does not permit this")
	ErrStale        = errors.New("tracker: the item changed after you read it")
	ErrCycle        = errors.New("tracker: the chain closes a cycle")
	ErrOtherProject = errors.New("tracker: it is of another project")
	ErrKeyTaken     = errors.New("tracker: the key is taken")
	ErrTooLarge     = errors.New("tracker: the file is too large")
	ErrOtherBatch   = errors.New("tracker: the id is that of a batch with other calls")
	// ErrFrozen refuses a write while a new home copies the tickets. A person reads the text as it is.
	ErrFrozen = errors.New("The home moves now. Try again in a minute.") //nolint:staticcheck // a person reads the text
)

// StaleError refuses a write of a title or a body that names an old revision.
type StaleError struct {
	Key string
	Now int64 // the revision of the item
	By  string
	At  time.Time
}

func (e *StaleError) Error() string {
	return fmt.Sprintf("%s changed after you read it: %s changed the description at %s. Read it again (revision %d), then edit.",
		e.Key, e.By, e.At.Local().Format("15:04"), e.Now)
}

func (e *StaleError) Is(target error) bool { return target == ErrStale }

// Change says that a project changed. Item is the changed item when the commit changed only one. Seq grows with each
// commit, so it is a cursor for ChangedSince.
type Change struct {
	Project, Item string
	Seq           int64
}

// querier is the read pool or one transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// gate is the database of the store. A freeze stops each write of the store.
type gate struct {
	*store.DB
	now   func() time.Time
	until atomic.Int64 // Unix milliseconds
}

func (g *gate) Tx(ctx context.Context, fn func(tx *store.Tx) error) error {
	return g.DB.Tx(ctx, func(tx *store.Tx) error {
		if g.now().UnixMilli() < g.until.Load() {
			return ErrFrozen
		}
		return fn(tx)
	})
}

// Store holds the tickets in the main database, and the bytes of the files in dir.
type Store struct {
	db  *gate
	log *event.Log
	dir string
	now func() time.Time
	// reads gives the querier of one read. A test counts the queries with it.
	reads func(ctx context.Context) querier
	// Held gives the hashes of bytes with no row that the clean keeps. nil: it keeps none.
	Held func() []string

	mu   sync.Mutex
	subs map[chan Change]struct{}
}

// New makes the store. dir is the folder of the files. The tables come with Module.
func New(db *store.DB, log *event.Log, dir string, now func() time.Time) *Store {
	s := &Store{db: &gate{DB: db, now: now}, log: log, dir: dir, now: now, subs: map[chan Change]struct{}{}}
	s.reads = func(ctx context.Context) querier { return db.Read(ctx) }
	return s
}

func (s *Store) Module() app.Module {
	return app.Module{
		Name:   "tracker",
		Schema: []store.Step{{Name: "tables", SQL: schema}, {Name: "batches", SQL: receiptSchema}},
		Jobs:   []app.Job{{Name: "clean", Every: 24 * time.Hour, Run: s.clean}},
	}
}

// Changes gives a signal for each changed project after each commit. A slow reader gets only the newest signal of each
// project. The channel closes when ctx ends.
func (s *Store) Changes(ctx context.Context) <-chan Change {
	ch := make(chan Change, signals)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	context.AfterFunc(ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.subs, ch)
		close(ch)
	})
	return ch
}

// publish sends without a wait: it takes the older signal of the same project out of the buffer first.
func (s *Store) publish(changes []Change) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		var kept []Change
		for len(ch) > 0 {
			select {
			case old := <-ch:
				kept = append(kept, old)
			default: // the reader took it
			}
		}
		for _, c := range changes {
			kept = slices.DeleteFunc(kept, func(old Change) bool { return old.Project == c.Project })
			kept = append(kept, c)
		}
		for _, c := range kept[max(0, len(kept)-signals):] {
			ch <- c // only publish sends, so there is room
		}
	}
}

// ChangedSince gives the projects that changed after seq, and the newest seq. A seq above head is from another file.
func (s *Store) ChangedSince(ctx context.Context, seq int64) (changes []Change, head int64, err error) {
	err = each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var c Change
		if err := rows.Scan(&c.Project, &c.Seq); err != nil {
			return err
		}
		head = max(head, c.Seq)
		if c.Seq > seq {
			changes = append(changes, c)
		}
		return nil
	}, "SELECT id, change_seq FROM projects WHERE account = ? ORDER BY change_seq", account)
	return changes, head, err
}

// each runs a query and calls scan for each row.
func each(ctx context.Context, q querier, scan func(*sql.Rows) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("tracker: read: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("tracker: read: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("tracker: read: %w", err)
	}
	return nil
}

// list is a JSON list for json_each, so there is no limit on the number of ids.
func list(ids []string) string {
	if len(ids) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(ids) // strings always marshal
	return string(b)
}

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func moment(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// The event kinds. An existing kind keeps the payload keys of the rows of the linked trackers.

type ItemCreated struct {
	Title string `json:"title"`
	State string `json:"state,omitempty"`
}

type ItemStateChanged struct {
	From   string `json:"from,omitempty"`
	To     string `json:"to"`
	Group  string `json:"group,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type ItemUpdated struct {
	Fields []string `json:"fields"`
}

type ItemLinkAdded struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

type ItemAttachmentAdded struct {
	Attachment string `json:"attachment"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	MimeType   string `json:"mimeType"`
}

type ItemArchived struct {
	Title    string `json:"title"`
	Archived bool   `json:"archived"`
}

type ItemDeleted struct {
	Title string `json:"title"`
}

type ItemRestored struct {
	Title string `json:"title"`
}

type CommentCreated struct {
	Comment string `json:"comment"`
}

type CommentUpdated struct {
	Comment string `json:"comment"`
}

type CommentDeleted struct {
	Comment string `json:"comment"`
}

type EpicCreated struct {
	Epic       string `json:"epic"`
	Title      string `json:"title"`
	TargetDate string `json:"targetDate,omitempty"` // RFC 3339
}

type EpicUpdated struct {
	Epic   string   `json:"epic"`
	Title  string   `json:"title"`
	Fields []string `json:"fields"`
	State  string   `json:"state,omitempty"`
	Health string   `json:"health,omitempty"`
	Reason string   `json:"reason,omitempty"`
}

type EpicClosed struct {
	Epic   string `json:"epic"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Open   int    `json:"open"`
	Reason string `json:"reason,omitempty"`
}

type EpicItemAdded struct {
	Epic  string `json:"epic"`
	Title string `json:"title"`
	From  string `json:"from,omitempty"`
}

type EpicItemRemoved struct {
	Epic  string `json:"epic"`
	Title string `json:"title"`
	To    string `json:"to,omitempty"`
}

type IntakeCreated struct {
	Intake string `json:"intake"`
	Title  string `json:"title"`
}

type IntakeUpdated struct {
	Intake string   `json:"intake"`
	Title  string   `json:"title"`
	Fields []string `json:"fields"`
}

type IntakeAccepted struct {
	Intake    string `json:"intake"`
	Title     string `json:"title"`
	Commented bool   `json:"commented"`
}

type IntakeDeclined struct {
	Intake    string `json:"intake"`
	Title     string `json:"title"`
	Commented bool   `json:"commented"`
}

type IntakeSnoozed struct {
	Intake string `json:"intake"`
	Title  string `json:"title"`
	Until  string `json:"until"` // RFC 3339
}

type IntakeDuplicated struct {
	Intake string `json:"intake"`
	Title  string `json:"title"`
	Of     string `json:"of"` // the item id
}

type IntakeDeleted struct {
	Intake string `json:"intake"`
	Title  string `json:"title"`
}

type ProjectCreated struct {
	Project string `json:"project"`
	Name    string `json:"name"`
}

type ProjectArchived struct {
	Project  string `json:"project"`
	Name     string `json:"name"`
	Archived bool   `json:"archived"`
}

func (ItemCreated) Kind() string         { return "item.created" }
func (ItemStateChanged) Kind() string    { return "item.state_changed" }
func (ItemUpdated) Kind() string         { return "item.updated" }
func (ItemLinkAdded) Kind() string       { return "item.link_added" }
func (ItemAttachmentAdded) Kind() string { return "item.attachment_added" }
func (ItemArchived) Kind() string        { return "item.archived" }
func (ItemDeleted) Kind() string         { return "item.deleted" }
func (ItemRestored) Kind() string        { return "item.restored" }
func (CommentCreated) Kind() string      { return "comment.created" }
func (CommentUpdated) Kind() string      { return "comment.updated" }
func (CommentDeleted) Kind() string      { return "comment.deleted" }
func (EpicCreated) Kind() string         { return "epic.created" }
func (EpicUpdated) Kind() string         { return "epic.updated" }
func (EpicClosed) Kind() string          { return "epic.closed" }
func (EpicItemAdded) Kind() string       { return "epic.item_added" }
func (EpicItemRemoved) Kind() string     { return "epic.item_removed" }
func (IntakeCreated) Kind() string       { return "intake.created" }
func (IntakeUpdated) Kind() string       { return "intake.updated" }
func (IntakeAccepted) Kind() string      { return "intake.accepted" }
func (IntakeDeclined) Kind() string      { return "intake.declined" }
func (IntakeSnoozed) Kind() string       { return "intake.snoozed" }
func (IntakeDuplicated) Kind() string    { return "intake.duplicated" }
func (IntakeDeleted) Kind() string       { return "intake.deleted" }
func (ProjectCreated) Kind() string      { return "project.created" }
func (ProjectArchived) Kind() string     { return "project.archived" }

// Kinds are the kinds of each event row that the store writes.
func Kinds() []string {
	var out []string
	for _, k := range []event.Kind{ItemCreated{}, ItemStateChanged{}, ItemUpdated{}, ItemLinkAdded{}, ItemAttachmentAdded{},
		ItemArchived{}, ItemDeleted{}, ItemRestored{}, CommentCreated{}, CommentUpdated{}, CommentDeleted{}, EpicCreated{},
		EpicUpdated{}, EpicClosed{}, EpicItemAdded{}, EpicItemRemoved{}, IntakeCreated{}, IntakeUpdated{}, IntakeAccepted{},
		IntakeDeclined{}, IntakeSnoozed{}, IntakeDuplicated{}, IntakeDeleted{}, ProjectCreated{}, ProjectArchived{}} {
		out = append(out, k.Kind())
	}
	return out
}
