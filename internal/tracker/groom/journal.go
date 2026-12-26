package groom

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
)

// Adopter gives the journal of the app to take when the app changed it (automation.Adopter).
type Adopter interface {
	Take(file string, take func(data []byte) error) error
}

// Journal keeps the old values of the last Groom of each project, on this machine only. A project has one file of
// JSON lines that only grows. Each line is on the disk before the next step.
type Journal struct {
	dir string
	app Adopter // the journal of the app, for the last Groom before an update
	now func() time.Time
	mu  sync.Mutex
}

// NewJournal makes a Journal. dir is <data>/groom.
func NewJournal(dir string, app Adopter, now func() time.Time) *Journal {
	return &Journal{dir: dir, app: app, now: now}
}

// line is one line of a journal file.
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
func (j *Journal) begin(p session.ProjectRef, review time.Time, fresh bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	old, err := j.load(p.Key)
	if err != nil {
		return err
	}
	if old != nil && (!fresh || !review.IsZero() && old.review.Equal(review)) {
		return nil
	}
	return j.save(p.Key, true, line{Type: "begin", At: j.now(), Project: &p, Review: review})
}

// add saves the old values of an item before a write.
func (j *Journal) add(project string, e entry) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.save(project, false, line{Type: "entry", At: j.now(), Entry: &e})
}

// written records that the write of an item is done.
func (j *Journal) written(project, key string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.save(project, false, line{Type: "written", At: j.now(), Key: key})
}

// read gives the journal of a project, or nil.
func (j *Journal) read(project string) (*record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.load(project)
}

// all gives the journals that have an item to undo.
func (j *Journal) all() ([]*record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.takeApp(); err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(j.dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	var out []*record
	for _, f := range files {
		r, err := j.parse(f)
		if err != nil {
			return nil, err
		}
		if r != nil && len(r.items) > 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

func (j *Journal) remove(project string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return os.Remove(j.path(project))
}

func (j *Journal) path(project string) string {
	return filepath.Join(j.dir, filepath.Base(project)+".jsonl")
}

func (j *Journal) load(project string) (*record, error) {
	if err := j.takeApp(); err != nil {
		return nil, err
	}
	return j.parse(j.path(project))
}

// parse joins the lines of a file. It ignores a half line. A file with no begin line gives nil.
func (j *Journal) parse(path string) (*record, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r *record
	for text := range bytes.Lines(data) {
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
	return r, nil
}

// save adds lines to the file of a project, or replaces the file. The lines are on the disk when it returns.
// A replace goes through a temporary file, so a full disk does not empty the journal.
func (j *Journal) save(project string, replace bool, lines ...line) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(j.dir, 0o700); err != nil {
		return err
	}
	path := j.path(project)
	out, flag := path, os.O_CREATE|os.O_RDWR|os.O_APPEND
	if replace {
		out, flag = path+".tmp", flag|os.O_TRUNC
	}
	f, err := os.OpenFile(out, flag, 0o600)
	if err != nil {
		return err
	}
	data := b.Bytes()
	st, err := f.Stat()
	if err == nil && st.Size() > 0 {
		// A half line of a stop stays alone on its line.
		last := []byte{0}
		if _, err = f.ReadAt(last, st.Size()-1); err == nil && last[0] != '\n' {
			data = append([]byte("\n"), data...)
		}
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil || !replace {
		return err
	}
	return os.Rename(out, path)
}

// takeApp takes the journal of the app when the app changed it.
func (j *Journal) takeApp() error { return j.app.Take("store/groom-journal.json", j.adopt) }

// adopt joins the journals of the app with those here: for each project the journal with the later start stays.
func (j *Journal) adopt(data []byte) error {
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
		here, err := j.parse(j.path(name))
		if err != nil {
			return err
		}
		if here != nil && !r.At.After(here.at) {
			continue
		}
		lines := []line{{Type: "begin", At: r.At, Project: &r.Project}}
		for _, e := range r.Entries {
			// The app does not undo an entry with no write.
			if e.WrittenAt.IsZero() {
				continue
			}
			if e.Parent != nil {
				e.entry.Parent = &e.Parent.ID
			}
			lines = append(lines, line{Type: "entry", At: e.WrittenAt, Entry: &e.entry}, line{Type: "written", At: e.WrittenAt, Key: e.Key})
		}
		if err := j.save(name, true, lines...); err != nil {
			return err
		}
	}
	return nil
}
