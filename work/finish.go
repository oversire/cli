package work

import (
	"context"
	"maps"
	"time"

	"github.com/oversire/cli/action"
)

// answerKept is how long the answer of a write waits for the repeat of a caller that left.
const answerKept = 10 * time.Minute

type flight struct {
	done    chan struct{} // closed when a and err are set
	waiting int           // the callers that wait
	kept    time.Time     // the end of a write that no caller saw
	a       action.Answer
	err     error
}

// Finish runs a write to its end: its context has the values of ctx and the end of the daemon, so a caller that leaves
// does not stop it. That caller gets the error of ctx. once names a write that must not run again on a repeat: a call with the once of a running
// write waits for it, and the first repeat after a write that no caller saw gets its answer. A failed write keeps
// nothing.
func (b *Board) Finish(ctx context.Context, once string, run func(context.Context) (action.Answer, error)) (action.Answer, error) {
	b.mu.Lock()
	now := b.o.Now()
	maps.DeleteFunc(b.flights, func(_ string, f *flight) bool { return !f.kept.IsZero() && now.Sub(f.kept) >= answerKept })
	f := b.flights[once]
	switch {
	case f != nil && !f.kept.IsZero():
		delete(b.flights, once)
		b.mu.Unlock()
		return f.a, f.err
	case f == nil:
		f = &flight{done: make(chan struct{})}
		if once != "" {
			b.flights[once] = f
		}
		go b.fly(context.WithoutCancel(ctx), once, f, run)
	}
	f.waiting++
	b.mu.Unlock()
	select {
	case <-f.done:
	case <-ctx.Done():
		b.mu.Lock()
		defer b.mu.Unlock()
		select {
		case <-f.done:
		default:
			f.waiting--
			return action.Answer{}, ctx.Err()
		}
	}
	return f.a, f.err
}

func (b *Board) fly(ctx context.Context, once string, f *flight, run func(context.Context) (action.Answer, error)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(b.o.Base, cancel)()
	a, err := run(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	f.a, f.err = a, err
	close(f.done)
	switch {
	case once == "":
	case f.waiting > 0 || err != nil:
		delete(b.flights, once)
	default:
		f.kept = b.o.Now()
	}
}
