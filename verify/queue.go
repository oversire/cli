package verify

import (
	"container/list"
	"sync"
)

// Queue holds the heavy slots of this machine. It serves the waiters in order.
type Queue struct {
	mu      sync.Mutex
	slots   int
	running int
	waiting *list.List // of *Ticket
}

// Ticket is one place in the queue. A held ticket keeps its place and gets no slot.
type Ticket struct {
	q       *Queue
	el      *list.Element // nil: not in the queue
	ready   chan struct{}
	held    bool
	granted bool
	done    bool
}

// NewQueue makes a queue. Less than one slot is one.
func NewQueue(slots int) *Queue { return &Queue{slots: max(1, slots), waiting: list.New()} }

// Join adds a waiter at the end of the queue.
func (q *Queue) Join(held bool) *Ticket {
	q.mu.Lock()
	defer q.mu.Unlock()
	t := &Ticket{q: q, ready: make(chan struct{}), held: held}
	t.el = q.waiting.PushBack(t)
	q.dispatch()
	return t
}

// Ready closes when the ticket has a slot.
func (t *Ticket) Ready() <-chan struct{} { return t.ready }

// Hold stops the grant. It gives false when the ticket already has a slot.
func (t *Ticket) Hold() bool {
	t.q.mu.Lock()
	defer t.q.mu.Unlock()
	if t.granted {
		return false
	}
	t.held = true
	return true
}

// Unhold lets the ticket get a slot again, at its old place.
func (t *Ticket) Unhold() {
	t.q.mu.Lock()
	defer t.q.mu.Unlock()
	t.held = false
	t.q.dispatch()
}

// Release gives the slot back, or leaves the queue. Only the first call counts.
func (t *Ticket) Release() {
	t.q.mu.Lock()
	defer t.q.mu.Unlock()
	if t.done {
		return
	}
	t.done = true
	if t.granted {
		t.q.running--
	} else {
		t.q.waiting.Remove(t.el)
	}
	t.q.dispatch()
}

// TryAcquire takes a slot at once, or gives ok false when no slot is free or someone waits.
func (q *Queue) TryAcquire() (release func(), ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.running >= q.slots || q.queued() > 0 {
		return nil, false
	}
	q.running++
	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			q.running--
			q.dispatch()
		})
	}, true
}

// queued counts the waiters that are not held. The caller holds the lock.
func (q *Queue) queued() (n int) {
	for el := q.waiting.Front(); el != nil; el = el.Next() {
		if !el.Value.(*Ticket).held {
			n++
		}
	}
	return n
}

// dispatch gives free slots to the first waiters that are not held. The caller holds the lock.
func (q *Queue) dispatch() {
	for el := q.waiting.Front(); el != nil && q.running < q.slots; {
		t, next := el.Value.(*Ticket), el.Next()
		if !t.held {
			q.waiting.Remove(el)
			t.granted = true
			q.running++
			close(t.ready)
		}
		el = next
	}
}

// SetSlots changes the number of slots. A running command keeps its slot.
func (q *Queue) SetSlots(n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.slots = max(1, n)
	q.dispatch()
}

// Load gives the slots, the commands that run and the waiters.
func (q *Queue) Load() (slots, running, queued int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.slots, q.running, q.queued()
}
