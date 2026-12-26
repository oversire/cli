package verify

import (
	"context"
	"runtime"
	"testing"
)

// acquire joins the queue and gives a channel for the release function.
func acquire(ctx context.Context, q *Queue) <-chan func() {
	ch := make(chan func(), 1)
	t := q.Join(false)
	go func() {
		select {
		case <-t.Ready():
			ch <- t.Release
		case <-ctx.Done():
			t.Release()
			close(ch)
		}
	}()
	return ch
}

// waitQueued blocks until n waiters are in the queue.
func waitQueued(t *testing.T, q *Queue, n int) {
	t.Helper()
	for i := 0; i < 1_000_000; i++ {
		if _, _, queued := q.Load(); queued == n {
			return
		}
		runtimeGosched()
	}
	t.Fatalf("the queue did not reach %d waiters", n)
}

func TestQueueSlots(t *testing.T) {
	q := NewQueue(2)
	ctx := context.Background()
	r1 := <-acquire(ctx, q)
	r2 := <-acquire(ctx, q)
	third := acquire(ctx, q)
	waitQueued(t, q, 1)
	if s, r, w := q.Load(); s != 2 || r != 2 || w != 1 {
		t.Fatalf("load %d %d %d", s, r, w)
	}
	r1()
	r1() // a second release does nothing
	rel := <-third
	if rel == nil {
		t.Fatal("the third did not get a slot")
	}
	if _, r, w := q.Load(); r != 2 || w != 0 {
		t.Fatalf("running %d queued %d", r, w)
	}
	r2()
	rel()
	if _, r, _ := q.Load(); r != 0 {
		t.Fatalf("running %d", r)
	}
}

func TestQueueFIFO(t *testing.T) {
	q := NewQueue(1)
	ctx := context.Background()
	first := <-acquire(ctx, q)
	a := acquire(ctx, q)
	waitQueued(t, q, 1)
	b := acquire(ctx, q)
	waitQueued(t, q, 2)
	first()
	ra := <-a
	select {
	case <-b:
		t.Fatal("b got the slot before a released")
	default:
	}
	ra()
	(<-b)()
}

func TestQueueLeave(t *testing.T) {
	q := NewQueue(1)
	first := <-acquire(context.Background(), q)
	ctx, cancel := context.WithCancel(context.Background())
	gone := acquire(ctx, q)
	waitQueued(t, q, 1)
	cancel()
	if rel, ok := <-gone; ok || rel != nil {
		t.Fatal("a waiter that left got a slot")
	}
	if _, _, w := q.Load(); w != 0 {
		t.Fatalf("queued %d", w)
	}
	first()
	(<-acquire(context.Background(), q))()
}

func TestQueueSetSlots(t *testing.T) {
	q := NewQueue(1)
	ctx := context.Background()
	r1 := <-acquire(ctx, q)
	next := acquire(ctx, q)
	waitQueued(t, q, 1)
	q.SetSlots(2)
	rel := <-next
	if s, r, w := q.Load(); s != 2 || r != 2 || w != 0 {
		t.Fatalf("load %d %d %d", s, r, w)
	}
	q.SetSlots(0)
	if s, _, _ := q.Load(); s != 1 {
		t.Fatalf("slots %d", s)
	}
	r1()
	rel()
}

func TestQueueHold(t *testing.T) {
	granted := func(k *Ticket) bool {
		select {
		case <-k.Ready():
			return true
		default:
			return false
		}
	}
	// Each case starts with one slot, taken by busy. Then held and next wait.
	for _, c := range []struct {
		name string
		run  func(t *testing.T, q *Queue, busy, held, next *Ticket)
	}{
		{"a held waiter gets no slot and the next one does", func(t *testing.T, q *Queue, busy, held, next *Ticket) {
			held.Hold()
			busy.Release()
			if granted(held) || !granted(next) {
				t.Fatal("wrong waiter")
			}
		}},
		{"unhold gives the old place back", func(t *testing.T, q *Queue, busy, held, next *Ticket) {
			held.Hold()
			held.Unhold()
			busy.Release()
			if !granted(held) || granted(next) {
				t.Fatal("wrong waiter")
			}
		}},
		{"unhold with a free slot grants at once", func(t *testing.T, q *Queue, busy, held, next *Ticket) {
			held.Hold()
			next.Release()
			busy.Release()
			held.Unhold()
			if !granted(held) {
				t.Fatal("no slot")
			}
		}},
		{"hold after a grant gives false", func(t *testing.T, q *Queue, busy, held, next *Ticket) {
			busy.Release()
			if held.Hold() {
				t.Fatal("held")
			}
		}},
		{"release of a held ticket leaves the queue", func(t *testing.T, q *Queue, busy, held, next *Ticket) {
			held.Hold()
			held.Release()
			held.Release()
			busy.Release()
			next.Release()
			if _, running, queued := q.Load(); running != 0 || queued != 0 || q.waiting.Len() != 0 {
				t.Fatalf("running %d queued %d", running, queued)
			}
		}},
		{"TryAcquire and Load ignore a held ticket", func(t *testing.T, q *Queue, busy, held, next *Ticket) {
			held.Hold()
			next.Release()
			if _, _, queued := q.Load(); queued != 0 {
				t.Fatalf("queued %d", queued)
			}
			busy.Release()
			release, ok := q.TryAcquire()
			if !ok {
				t.Fatal("no slot")
			}
			release()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := NewQueue(1)
			c.run(t, q, q.Join(false), q.Join(false), q.Join(false))
		})
	}
}

func runtimeGosched() { runtime.Gosched() }
