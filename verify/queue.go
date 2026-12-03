package verify

import (
	"container/list"
	"context"
	"sync"
)

// Queue holds the heavy slots of this machine. It serves the waiters in order.
type Queue struct {
	mu      sync.Mutex
	slots   int
	running int
	waiting *list.List // of *waiter
}

type waiter struct {
	ready   chan struct{}
	granted bool
}

// NewQueue makes a queue. Less than one slot is one.
func NewQueue(slots int) *Queue { return &Queue{slots: max(1, slots), waiting: list.New()} }

// Acquire waits for a slot. release gives it back; call it once or more, only the first call counts.
// It gives ctx.Err() when the waiter leaves before it gets a slot.
func (q *Queue) Acquire(ctx context.Context) (release func(), err error) {
	q.mu.Lock()
	if q.running < q.slots && q.waiting.Len() == 0 {
		q.running++
		q.mu.Unlock()
		return q.releaser(), nil
	}
	w := &waiter{ready: make(chan struct{})}
	el := q.waiting.PushBack(w)
	q.mu.Unlock()
	select {
	case <-w.ready:
		return q.releaser(), nil
	case <-ctx.Done():
		q.mu.Lock()
		defer q.mu.Unlock()
		if w.granted {
			q.running--
			q.dispatch()
		} else {
			q.waiting.Remove(el)
		}
		return nil, ctx.Err()
	}
}

// TryAcquire takes a slot at once, or gives ok false when no slot is free or someone waits.
func (q *Queue) TryAcquire() (release func(), ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.running >= q.slots || q.waiting.Len() > 0 {
		return nil, false
	}
	q.running++
	return q.releaser(), true
}

func (q *Queue) releaser() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			q.running--
			q.dispatch()
		})
	}
}

// dispatch gives free slots to the first waiters. The caller holds the lock.
func (q *Queue) dispatch() {
	for q.running < q.slots && q.waiting.Len() > 0 {
		w := q.waiting.Remove(q.waiting.Front()).(*waiter)
		w.granted = true
		q.running++
		close(w.ready)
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
	return q.slots, q.running, q.waiting.Len()
}
