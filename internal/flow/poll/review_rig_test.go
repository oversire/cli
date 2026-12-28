package poll_test

import (
	"io"
	"log/slog"
	"strconv"
	"testing"

	codereview "github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/wire"
)

// reviewRig is an engine with fakes around it.
type reviewRig struct {
	*codereview.Engine
	*reviewtest.Fakes
}

func newReviewRig(t *testing.T, roots ...string) *reviewRig {
	t.Helper()
	r := &reviewRig{Fakes: reviewtest.NewFakes(t)}
	r.Engine = r.engine(roots...)
	return r
}

// boundReviewRig gives a rig whose engine has the bindings.
func boundReviewRig(t *testing.T, bs reviewtest.Bindings, roots ...string) *reviewRig {
	t.Helper()
	r := newReviewRig(t, roots...)
	r.Bindings = bs
	r.Engine = r.engine(roots...)
	return r
}

// engine makes an engine on the store and the fakes of r, as a daemon restart does.
func (r *reviewRig) engine(roots ...string) *codereview.Engine {
	e := codereview.NewEngine(codereview.Deps{Store: codereview.NewStore(r.DB), Git: codereview.NewGit(r.Runner), Repos: reviewtest.Repos{Roots: roots},
		Sessions: r.Book, Sender: r.Sender, Launcher: r.Launch, Picker: reviewtest.Picker{}, Machine: r.Self, Order: codereview.Order{"oversire", "cli"},
		Clock: r.Clock.Now, Events: r, Bindings: r.Bindings})
	e.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return e
}

func prOf(folder, branch, head string, n int, state wire.PRState) wire.ReviewPR {
	return wire.ReviewPR{Repo: "acme/" + folder, Folder: folder, Number: n, URL: "https://github.com/acme/" + folder + "/pull/" + strconv.Itoa(n),
		Branch: branch, Base: "main", HeadSHA: head, State: state}
}
