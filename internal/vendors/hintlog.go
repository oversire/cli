package vendors

import (
	"context"
	"log/slog"
	"sync"

	"github.com/oversire/cli/internal/core/app"
)

// The hint ring keeps the last ProviderEvents of the daemon in memory, for GET /v1/events. With a HintKeeper, the ring
// also writes each event to disk and reads the end again at the start (OVERSIRE-379). Without one, the ring starts
// again at seq 1 after a restart. A client then sees head < its cursor and reads from the start.

const DefaultHintCapacity = 2000

// hintQueue is the capacity of the queue of hints that wait for the keeper.
const hintQueue = 4096

type hintEntry struct {
	seq int64
	e   ProviderEvent
}

// Hint is one kept event.
type Hint struct {
	Seq   int64
	Event ProviderEvent
}

// HintKeeper writes the hints to disk (events.Store).
type HintKeeper interface {
	SaveHint(ctx context.Context, seq int64, e ProviderEvent) error
	Hints(ctx context.Context, limit int) ([]Hint, error)
}

// Hints is a ring of events with a seq that increases.
type Hints struct {
	mu     sync.Mutex
	ring   []hintEntry
	start  int // index of the oldest entry when the ring is full
	head   int64
	epoch  string
	cap    int
	keeper HintKeeper
	keep   chan Hint // hints that wait for the keeper
}

func NewHints(capacity int) *Hints {
	if capacity <= 0 {
		capacity = DefaultHintCapacity
	}
	return &Hints{cap: capacity, epoch: app.RandomHex(8), keep: make(chan Hint, hintQueue)}
}

// Keep reads the last hints of k into the ring and writes each new event to k.
func (l *Hints) Keep(ctx context.Context, k HintKeeper) error {
	hints, err := k.Hints(ctx, l.cap)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keeper = k
	for _, h := range hints {
		l.addLocked(hintEntry{seq: h.Seq, e: h.Event})
	}
	return nil
}

// Epoch is a random id of this ring. It changes at each start.
func (l *Hints) Epoch() string { return l.epoch }

func (l *Hints) Head() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.head
}

// Append adds the event and pokes each subscriber. A slow subscriber misses pokes, not events.
// With a keeper, it queues the hint for Run. A full queue drops the hint.
func (l *Hints) Append(e ProviderEvent) {
	l.mu.Lock()
	en := hintEntry{seq: l.head + 1, e: e}
	l.addLocked(en)
	if l.keeper != nil {
		select {
		case l.keep <- Hint{Seq: en.seq, Event: e}:
		default:
			slog.Warn("eventlog: the hint queue is full; a hint is dropped", "seq", en.seq)
		}
	}
	l.mu.Unlock()
}

// Run writes the queued hints to the keeper until ctx ends. Then it writes the rest of the queue and returns nil.
func (l *Hints) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			l.Flush(context.Background())
			return nil
		case h := <-l.keep:
			l.save(context.Background(), h) // a hint in flight survives the stop
		}
	}
}

// Flush writes the hints that are in the queue now.
func (l *Hints) Flush(ctx context.Context) {
	for {
		select {
		case h := <-l.keep:
			l.save(ctx, h)
		default:
			return
		}
	}
}

// save writes one hint with no lock held.
func (l *Hints) save(ctx context.Context, h Hint) {
	l.mu.Lock()
	k := l.keeper
	l.mu.Unlock()
	if err := k.SaveHint(ctx, h.Seq, h.Event); err != nil {
		slog.WarnContext(ctx, "eventlog: keep the hint", "err", err)
	}
}

// Page gives at most limit events after the seq `after`, the same shape as the cloud.
func (l *Hints) Page(after, limit int) EventsPage {
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit <= 0 {
		limit = 500
	}
	p := EventsPage{Events: []ProviderEvent{}, Head: l.head, Next: l.head}
	if len(l.ring) == 0 {
		return p
	}
	oldest := l.at(0).seq
	a := int64(after)
	p.Truncated = a < oldest-1
	for i := range l.ring {
		en := l.at(i)
		if en.seq <= a {
			continue
		}
		if len(p.Events) == limit {
			p.More = true
			break
		}
		p.Events = append(p.Events, en.e)
		p.Next = en.seq
	}
	if !p.More {
		p.Next = l.head
	}
	return p
}

func (l *Hints) addLocked(en hintEntry) {
	l.head = en.seq
	if len(l.ring) < l.cap {
		l.ring = append(l.ring, en)
	} else {
		l.ring[l.start] = en
		l.start = (l.start + 1) % l.cap
	}
}

func (l *Hints) at(i int) hintEntry { return l.ring[(l.start+i)%len(l.ring)] }
