package groom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
)

// Adopter gives the journal of the app to take when the app changed it (automation.Adopter).
type Adopter interface {
	Take(file string, take func(data []byte) error) error
}

// journalKind is the documents in core.db: the list of the lines of the last Groom of each project. The id is the
// project key.
const journalKind = "tracker.groom"

// Journal keeps the old values of the last Groom of each project, on this machine only. The list of a project only
// grows. Each line is on the disk before the next step.
type Journal struct {
	docs *store.Docs
	app  Adopter // the journal of the app, for the last Groom before an update
	now  func() time.Time
	mu   sync.Mutex // one read and write of a document at a time
}

// NewJournal makes a Journal in db.
func NewJournal(db *store.DB, app Adopter, now func() time.Time) *Journal {
	return &Journal{docs: db.Docs(journalKind), app: app, now: now}
}

// MoveState copies each journal of <data>/groom into core.db, one time. A line that is not JSON stays out: the
// journal ignored it.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	files, err := filepath.Glob(filepath.Join(data, "groom", "*.jsonl"))
	if err != nil {
		return err
	}
	docs := db.Docs(journalKind)
	for _, file := range files {
		name := filepath.Base(file)
		err := db.CopyOnce(ctx, data, "groom/"+name, func(tx *store.Tx, body []byte) error {
			lines := []json.RawMessage{}
			for text := range bytes.Lines(body) {
				if json.Valid(text) {
					lines = append(lines, text)
				}
			}
			return docs.PutTx(tx, strings.TrimSuffix(name, ".jsonl"), lines)
		})
		// A file that does not read is no journal. It does not stop the start.
		if _, unread := errors.AsType[*fs.PathError](err); unread {
			slog.WarnContext(ctx, "groom: copy of an old journal", "err", err)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// line is one line of a journal.
type line struct {
	Type    string              `json:"type"` // begin, entry, written
	At      time.Time           `json:"at"`
	Project *session.ProjectRef `json:"project,omitempty"` // begin
	Review  time.Time           `json:"review,omitzero"`   // begin
	Entry   *entry              `json:"entry,omitempty"`
	Key     string              `json:"key,omitempty"` // written
}

// entry is the old values of one item. A nil value did not change.
type entry struct {
	Key     string                `json:"key"`
	Ref     session.ItemRef       `json:"ref"`
	Status  *string               `json:"status,omitempty"`
	Body    *string               `json:"body,omitempty"`
	Parent  *string               `json:"parent,omitempty"` // "": the item had no parent
	Intake  *source.IntakeItem    `json:"intake,omitempty"` // the item is in the intake
	Triaged bool                  `json:"triaged,omitempty"`
	Added   []source.ItemRelation `json:"added,omitempty"`
}

// join adds the values of a later write. The first old value of each field stays.
func (e *entry) join(n entry) {
	if e.Status == nil {
		e.Status = n.Status
	}
	if e.Body == nil {
		e.Body = n.Body
	}
	if e.Parent == nil {
		e.Parent = n.Parent
	}
	if e.Intake == nil {
		e.Intake = n.Intake
	}
	e.Triaged = e.Triaged || n.Triaged
	for _, r := range n.Added {
		if !slices.Contains(e.Added, r) {
			e.Added = append(e.Added, r)
		}
	}
}

// record is the journal of one project.
type record struct {
	project    session.ProjectRef
	at, review time.Time
	items      []*journaled
}

type journaled struct {
	entry
	at    time.Time // of the last line of the item
	wrote bool      // false: no write of the item has a written line, so it can be absent
}

func (r *record) item(key string) *journaled {
	if n := slices.IndexFunc(r.items, func(i *journaled) bool { return i.Key == key }); n >= 0 {
		return r.items[n]
	}
	return nil
}

// begin starts a new journal of a project. With fresh false, or for the review of the journal, the journal stays.
func (j *Journal) begin(ctx context.Context, p session.ProjectRef, review time.Time, fresh bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	old, err := j.load(ctx, p.Key)
	if err != nil {
		return err
	}
	if old != nil && (!fresh || !review.IsZero() && old.review.Equal(review)) {
		return nil
	}
	return j.save(ctx, p.Key, true, line{Type: "begin", At: j.now(), Project: &p, Review: review})
}

// add saves the old values of an item before a write.
func (j *Journal) add(ctx context.Context, project string, e entry) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.save(ctx, project, false, line{Type: "entry", At: j.now(), Entry: &e})
}

// written records that the write of an item is done.
func (j *Journal) written(ctx context.Context, project, key string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.save(ctx, project, false, line{Type: "written", At: j.now(), Key: key})
}

// read gives the journal of a project, or nil.
func (j *Journal) read(ctx context.Context, project string) (*record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.load(ctx, project)
}

// all gives the journals that have an item to undo.
func (j *Journal) all(ctx context.Context) ([]*record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.takeApp(ctx); err != nil {
		return nil, err
	}
	docs, err := j.docs.All(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}
	var out []*record
	for _, d := range docs {
		var lines []json.RawMessage
		if err := json.Unmarshal(d.Body, &lines); err != nil {
			return nil, fmt.Errorf("groom: the journal of %s: %w", d.ID, err)
		}
		if r := parse(lines); r != nil && len(r.items) > 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

func (j *Journal) remove(ctx context.Context, project string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.docs.Delete(context.WithoutCancel(ctx), project)
}

func (j *Journal) load(ctx context.Context, project string) (*record, error) {
	if err := j.takeApp(ctx); err != nil {
		return nil, err
	}
	lines, err := j.lines(ctx, project)
	return parse(lines), err
}

// lines gives the lines of a project. A journal is read and saved also when the caller stops: Undo needs it.
func (j *Journal) lines(ctx context.Context, project string) (lines []json.RawMessage, err error) {
	_, err = j.docs.Get(context.WithoutCancel(ctx), project, &lines)
	return lines, err
}

// parse joins the lines of a journal. It ignores a line that does not decode. With no begin line it gives nil.
func parse(lines []json.RawMessage) *record {
	var r *record
	for _, text := range lines {
		var l line
		switch {
		case json.Unmarshal(text, &l) != nil:
		case l.Type == "begin" && l.Project != nil:
			r = &record{project: *l.Project, at: l.At, review: l.Review}
		case r == nil:
		case l.Type == "entry" && l.Entry != nil:
			i := r.item(l.Entry.Key)
			if i == nil {
				i = &journaled{entry: *l.Entry}
				r.items = append(r.items, i)
			} else {
				i.join(*l.Entry)
			}
			i.at = l.At
		case l.Type == "written":
			if i := r.item(l.Key); i != nil {
				i.at, i.wrote = l.At, true
			}
		}
	}
	return r
}

// save adds lines to the journal of a project, or replaces the journal. The lines are on the disk when it returns.
func (j *Journal) save(ctx context.Context, project string, replace bool, add ...line) (err error) {
	var lines []json.RawMessage
	if !replace {
		if lines, err = j.lines(ctx, project); err != nil {
			return err
		}
	}
	for _, l := range add {
		text, err := json.Marshal(l)
		if err != nil {
			return err
		}
		lines = append(lines, text)
	}
	return j.docs.Put(context.WithoutCancel(ctx), project, lines)
}

// takeApp takes the journal of the app when the app changed it.
func (j *Journal) takeApp(ctx context.Context) error {
	return j.app.Take("store/groom-journal.json", func(data []byte) error { return j.adopt(ctx, data) })
}

// adopt joins the journals of the app with those here: for each project the journal with the later start stays.
func (j *Journal) adopt(ctx context.Context, data []byte) error {
	var app map[string]struct {
		Project session.ProjectRef `json:"project"`
		At      time.Time          `json:"at"`
		Entries []struct {
			entry
			Parent *struct {
				ID string `json:"id"`
			} `json:"parent"`
			WrittenAt time.Time `json:"writtenAt"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(data, &app); err != nil {
		return err
	}
	for _, r := range app {
		name := strings.TrimSpace(r.Project.Key)
		if name == "" {
			continue
		}
		lines, err := j.lines(ctx, name)
		if err != nil {
			return err
		}
		if here := parse(lines); here != nil && !r.At.After(here.at) {
			continue
		}
		taken := []line{{Type: "begin", At: r.At, Project: &r.Project}}
		for _, e := range r.Entries {
			// The app does not undo an entry with no write.
			if e.WrittenAt.IsZero() {
				continue
			}
			if e.Parent != nil {
				e.entry.Parent = &e.Parent.ID
			}
			taken = append(taken, line{Type: "entry", At: e.WrittenAt, Entry: &e.entry}, line{Type: "written", At: e.WrittenAt, Key: e.Key})
		}
		if err := j.save(ctx, name, true, taken...); err != nil {
			return err
		}
	}
	return nil
}
