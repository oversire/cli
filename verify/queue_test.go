package verify

import (
	"context"
	"runtime"
	"testing"
)

// acquire starts Acquire and gives a channel for its release function.
func acquire(ctx context.Context, q *Queue) <-chan func() {
	ch := make(chan func(), 1)
	go func() {
		if rel, err := q.Acquire(ctx); err == nil {
			ch <- rel
		} else {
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
	r1, _ := q.Acquire(ctx)
	r2, _ := q.Acquire(ctx)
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
	first, _ := q.Acquire(ctx)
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
	first, _ := q.Acquire(context.Background())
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
	r, err := q.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r()
}

func TestQueueSetSlots(t *testing.T) {
	q := NewQueue(1)
	ctx := context.Background()
	r1, _ := q.Acquire(ctx)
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

func runtimeGosched() { runtime.Gosched() }
