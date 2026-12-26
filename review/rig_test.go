package review

import (
	"io"
	"log/slog"
	"strconv"
	"testing"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/wire"
)

// rig is an engine with fakes around it.
type rig struct {
	*review.Engine
	*reviewtest.Fakes
}

func newRig(t *testing.T, roots ...string) *rig {
	t.Helper()
	r := &rig{Fakes: reviewtest.NewFakes(t)}
	r.Engine = r.engine(roots...)
	return r
}

// boundRig gives a rig whose engine has the bindings.
func boundRig(t *testing.T, bs reviewtest.Bindings, roots ...string) *rig {
	t.Helper()
	r := newRig(t, roots...)
	r.Bindings = bs
	r.Engine = r.engine(roots...)
	return r
}

// engine makes an engine on the store and the fakes of r, as a daemon restart does.
func (r *rig) engine(roots ...string) *review.Engine {
	e := review.NewEngine(review.Deps{Store: review.NewStore(r.Store), Git: review.NewGit(r.Runner), Repos: reviewtest.Repos{Roots: roots},
		Sessions: r.Book, Sender: r.Sender, Launcher: r.Launch, Picker: reviewtest.Picker{}, Machine: r.Self, Order: review.Order{"oversire", "cli"},
		Clock: r.Clock.Now, Events: r, Bindings: r.Bindings})
	e.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return e
}

func prOf(folder, branch, head string, n int, state wire.PRState) wire.ReviewPR {
	return wire.ReviewPR{Repo: "acme/" + folder, Folder: folder, Number: n, URL: "https://github.com/acme/" + folder + "/pull/" + strconv.Itoa(n),
		Branch: branch, Base: "main", HeadSHA: head, State: state}
}
