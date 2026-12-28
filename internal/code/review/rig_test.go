package review

import (
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	coreapp "github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/code/review/reviewtest"
)

// rig is an engine with fakes around it.
type rig struct {
	*Engine
	*reviewtest.Fakes
	events []ReviewEvent
	// mergeRows gives the git.merge rows to the backfill. Set it before r.engine.
	mergeRows MergeRows
	mu        sync.Mutex
}

func newRig(t *testing.T, roots ...string) *rig {
	t.Helper()
	r := &rig{Fakes: reviewtest.NewFakes(t)}
	r.Engine = r.engine(roots...)
	return r
}

// engine makes an engine on the store and the fakes of r, as a daemon restart does.
func (r *rig) engine(roots ...string) *Engine {
	e := NewEngine(Deps{Store: NewStore(r.DB), Git: NewGit(r.Runner), Repos: reviewtest.Repos{Roots: roots}, Sessions: r.Book,
		Sender: r.Sender, Launcher: r.Launch, Picker: reviewtest.Picker{}, Machine: r.Self, Order: Order{"oversire", "cli"},
		Notify: func(ev ReviewEvent) { r.mu.Lock(); r.events = append(r.events, ev); r.mu.Unlock() }, Clock: r.Clock.Now, Events: r,
		Bindings: r.Bindings, MergeRows: r.mergeRows})
	e.Log = slog.New(slog.DiscardHandler)
	e.cache.readWait = time.Minute // git can be slow on a busy machine
	return e
}

func (r *rig) eventNames() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, ev := range r.events {
		out = append(out, ev.Event)
	}
	return out
}

func kindIs(err error, k coreapp.Kind) bool {
	var e *coreapp.Refusal
	return errors.As(err, &e) && e.Kind == k
}
