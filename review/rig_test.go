package review

import (
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// rig is an engine with fakes around it.
type rig struct {
	*Engine
	*reviewtest.Fakes
	events []wire.ReviewEvent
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
	e := NewEngine(Deps{Store: NewStore(r.Store), Git: NewGit(r.Runner), Repos: reviewtest.Repos{Roots: roots}, Sessions: r.Book,
		Sender: r.Sender, Launcher: r.Launch, Picker: reviewtest.Picker{}, Machine: r.Machine, Order: Order{"oversire", "cli"},
		Notify: func(ev wire.ReviewEvent) { r.mu.Lock(); r.events = append(r.events, ev); r.mu.Unlock() }, Clock: r.Clock.Now, Events: r,
		Bindings: r.Bindings, MergeRows: r.mergeRows})
	e.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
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

func kindIs(err error, k server.RefusalKind) bool {
	var e *server.Refusal
	return errors.As(err, &e) && e.Kind == k
}
