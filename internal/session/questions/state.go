package questions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
)

// The documents of core.db.
const (
	questionKind  = "session.questions" // the open question of each session
	dismissedKind = "session.dismissed" // one for each hidden question, by question id
)

// keptQuestion is the document of an open question.
type keptQuestion struct {
	Question   session.DaemonQuestion `json:"question"`
	Session    session.DaemonSession  `json:"session"`
	Key        string                 `json:"key,omitempty"`
	Transcript string                 `json:"transcript,omitempty"`
}

type document struct{ kind, id string }

// Keep loads the open and the hidden questions of db, and Run saves each change there.
// Call it before Run and before the first hook.
func (c *Channel) Keep(ctx context.Context, db *store.DB) error {
	open, openErr := db.Docs(questionKind).All(ctx)
	hidden, hiddenErr := db.Docs(dismissedKind).All(ctx)
	errs := []error{openErr, hiddenErr}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.db = db
	for _, d := range open {
		var k keptQuestion
		if err := json.Unmarshal(d.Body, &k); err != nil {
			errs = append(errs, err)
			continue
		}
		c.open[d.ID] = &record{q: k.Question, s: k.Session, key: k.Key}
		c.fitted[d.ID] = k.Transcript
	}
	for _, d := range hidden {
		c.dismissed[d.ID] = true
	}
	return errors.Join(errs...)
}

// reconcile closes each question whose session ended or went on while the daemon was off, and checks the others.
func (c *Channel) reconcile(ctx context.Context) {
	for _, q := range c.Open() {
		r := c.current(q.Session)
		if r == nil {
			continue
		}
		s, _ := c.book.Get(q.Session)
		// A new turn can end with the same text.
		if c.book.Ended(q.Session) || r.q.Via == session.ViaTurn && s.StateSince.After(r.s.StateSince) {
			c.set(r.s, nil, "")
		}
		c.check(ctx, q.Session)
	}
}

// changed marks a document for the next save of Run. c.mu is held.
func (c *Channel) changed(kind, id string) {
	c.unsaved[document{kind, id}] = true
	select {
	case c.saves <- struct{}{}:
	default:
	}
}

// save writes the changed documents. Only Run calls it: a hook call does not wait for the disk.
func (c *Channel) save(ctx context.Context) {
	c.mu.Lock()
	db, changed := c.db, c.unsaved
	c.unsaved = map[document]bool{}
	c.mu.Unlock()
	if db == nil || len(changed) == 0 {
		return
	}
	err := db.Tx(ctx, func(tx *store.Tx) error {
		for d := range changed {
			body, err := c.body(d)
			if err == nil {
				_, err = db.Docs(d.kind).SetTx(tx, d.id, body)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.WarnContext(ctx, "questions: save", "err", err)
		c.mu.Lock()
		maps.Copy(c.unsaved, changed) // the next change tries again
		c.mu.Unlock()
	}
}

// body gives the document as it is now, or nil to remove it. A question of an ended session is not kept.
func (c *Channel) body(d document) (json.RawMessage, error) {
	ended := d.kind == questionKind && c.book.Ended(d.id)
	var v any
	c.mu.Lock()
	r := c.open[d.id]
	switch {
	case d.kind == dismissedKind:
		if c.dismissed[d.id] {
			v = true
		}
	case r != nil && !ended:
		v = keptQuestion{Question: r.q, Session: r.s, Key: r.key, Transcript: cmp.Or(c.fitted[d.id], c.hooked[d.id])}
	}
	c.mu.Unlock()
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}
