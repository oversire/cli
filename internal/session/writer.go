package session

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
)

const (
	queueSize = 4096
	batchMax  = 200
	lastMax   = 1000
)

// RowStore takes the rows (events.Store).
type RowStore interface {
	Append(ctx context.Context, drafts []event.Draft) ([]event.Record, error)
}

// RowPlaces gives the item of a row (events.Resolver).
type RowPlaces interface {
	Fill(ctx context.Context, item, parent *string, h event.Hint)
}

// RowSessions gives a session of the book (Book).
type RowSessions interface {
	Get(id string) (DaemonSession, bool)
}

// TokenFiller adds the token counts to a draft of a session (transcript.Capture).
type TokenFiller interface {
	Fill(ctx context.Context, d *event.Draft, s DaemonSession)
}

// Writer completes each draft and writes it to the store in batches. Add never blocks: a full queue drops the row.
type Writer struct {
	store    RowStore
	places   RowPlaces
	sessions RowSessions
	machine  string
	human    string
	log      *slog.Logger
	queue    chan queued
	tokens   TokenFiller

	mu   sync.Mutex
	last map[string]DaemonSession // the last copy of each session: the book drops a session before its end row
}

// queued is a draft, the place hint of its session and the session. The writer goroutine fills the item, off the locks of the callers.
type queued struct {
	d event.Draft
	h event.Hint
	s DaemonSession
}

// NewWriter makes a writer. human is the user of this machine (the git user.email), the actor of the human rows.
func NewWriter(store RowStore, places RowPlaces, sessions RowSessions, machine, human string, log *slog.Logger) *Writer {
	if log == nil {
		log = slog.Default()
	}
	// A row with no actor is not stored, and git and $USER can both be empty.
	human = cmp.Or(human, os.Getenv("USER"), "user")
	return &Writer{store: store, places: places, sessions: sessions, machine: machine, human: human, log: log,
		queue: make(chan queued, queueSize), last: map[string]DaemonSession{}}
}

// WithTokens sets the filler of the token counts. Call it before Run.
func (w *Writer) WithTokens(f TokenFiller) *Writer {
	w.tokens = f
	return w
}

// Human is the actor of the human rows.
func (w *Writer) Human() string {
	if w == nil {
		return ""
	}
	return w.human
}

// Add is AddSession for a row that no session made.
func (w *Writer) Add(ctx context.Context, d event.Draft) {
	w.AddSession(ctx, "", d)
}

// AddSession completes d from the session of the book with that id (it can be "") and queues it.
// Each empty field gets a value: session, repo, item, parent, machine, actor, on_behalf and the trace of ctx.
func (w *Writer) AddSession(ctx context.Context, id string, d event.Draft) {
	if w == nil {
		return
	}
	var s DaemonSession
	if id != "" && w.sessions != nil {
		var ok bool
		w.mu.Lock()
		if s, ok = w.sessions.Get(id); ok {
			if len(w.last) >= lastMax {
				clear(w.last)
			}
			w.last[id] = s
		} else {
			s = w.last[id]
		}
		w.mu.Unlock()
	}
	w.AddFor(ctx, s, d)
}

// AddFor is AddSession with the session in hand. It does not call the book.
func (w *Writer) AddFor(ctx context.Context, s DaemonSession, d event.Draft) {
	q := w.complete(ctx, s, d)
	select {
	case w.queue <- q:
	default:
		w.log.Warn("capture: the queue is full; a row is dropped", "kind", q.d.Kind) //nolint:sloglint // the line has no trace id, as before the move
	}
}

// Complete is AddFor for a caller that writes the row in its own transaction: it gives the row and does not queue it.
// false: there is no row to write.
func (w *Writer) Complete(ctx context.Context, s DaemonSession, d event.Draft) (event.Draft, bool) {
	if w == nil {
		return event.Draft{}, false
	}
	return w.finish(ctx, w.complete(ctx, s, d))
}

// complete gives each empty field of d a value.
func (w *Writer) complete(ctx context.Context, s DaemonSession, d event.Draft) queued {
	d.Trace = cmp.Or(d.Trace, obs.Trace(ctx))
	if d.Session == "" {
		d.Session = cmp.Or(s.Key, s.ID)
	}
	if d.Repo == "" {
		d.Repo = s.Repo
	}
	if d.Machine == "" {
		d.Machine = w.machine
	}
	if d.At.IsZero() {
		d.At = time.Now()
	}
	switch d.ActorType {
	case event.ActorHuman:
		if d.Actor == "" {
			d.Actor = w.human
		}
	case event.ActorAgent:
		if d.Actor == "" {
			d.Actor = AgentActor(s.Harness, s.Model)
		}
		if d.OnBehalf == "" {
			d.OnBehalf = w.human
		}
	case event.ActorSystem:
		d.Via = cmp.Or(d.Via, "daemon")
		if d.Actor == "" {
			d.Actor = "oversire"
		}
		if d.OnBehalf == "" {
			d.OnBehalf = w.human
		}
	}
	return queued{d, event.Hint{SessionKey: cmp.Or(s.Key, d.Session), Path: s.Cwd, Branch: s.Branch}, s}
}

// Run writes the queue in batches until ctx is done. Then it writes what is left.
func (w *Writer) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			w.flush(context.Background(), w.drain(nil))
			return nil
		case q := <-w.queue:
			w.flush(ctx, w.drain([]queued{q}))
		}
	}
}

// Flush writes the queue now, for tests.
func (w *Writer) Flush(ctx context.Context) { w.flush(ctx, w.drain(nil)) }

func (w *Writer) drain(batch []queued) []queued {
	for len(batch) < batchMax {
		select {
		case q := <-w.queue:
			batch = append(batch, q)
		default:
			return batch
		}
	}
	return batch
}

func (w *Writer) flush(ctx context.Context, batch []queued) {
	for len(batch) > 0 {
		good := make([]event.Draft, 0, len(batch))
		for _, q := range batch {
			if d, ok := w.finish(ctx, q); ok {
				good = append(good, d)
			}
		}
		if _, err := w.store.Append(ctx, good); err != nil {
			w.log.Warn("capture: write the rows", "err", err, "rows", len(good)) //nolint:sloglint // the line has no trace id, as before the move
		}
		batch = w.drain(nil)
	}
}

// finish fills the item and the tokens of a queued row and checks it. false: a bad row.
func (w *Writer) finish(ctx context.Context, q queued) (event.Draft, bool) {
	d := q.d
	if w.places != nil {
		w.places.Fill(ctx, &d.Item, &d.ParentItem, q.h)
	}
	if w.tokens != nil {
		w.tokens.Fill(ctx, &d, q.s)
	}
	if _, err := event.Normalize(d); err != nil {
		w.log.Warn("capture: a bad row", "kind", d.Kind, "err", err) //nolint:sloglint // the line has no trace id, as before the move
		return d, false
	}
	return d, true
}
