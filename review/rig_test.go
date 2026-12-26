package review

import (
	"context"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/wire"
)

// sendWait is how long the engine counts a session that got a prompt as working.
const sendWait = 2 * time.Minute

// rig is an engine with fakes around it.
type rig struct {
	*Engine
	*reviewtest.Fakes
	events []wire.ReviewEvent
	mu     sync.Mutex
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
func (r *rig) engine(roots ...string) *Engine {
	e := review.NewEngine(review.Deps{Store: review.NewStore(r.Store), Git: review.NewGit(r.Runner), Repos: reviewtest.Repos{Roots: roots},
		Sessions: r.Book, Sender: r.Sender, Launcher: r.Launch, Picker: reviewtest.Picker{}, Machine: r.Self, Order: review.Order{"oversire", "cli"},
		Notify: func(ev wire.ReviewEvent) { r.mu.Lock(); r.events = append(r.events, ev); r.mu.Unlock() }, Clock: r.Clock.Now, Events: r,
		Bindings: r.Bindings})
	e.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return e
}

// codeRig is a group app-1 with one commit that adds n.go, and a rig on its root.
func codeRig(t *testing.T) (*reviewtest.WS, *rig, string) {
	t.Helper()
	w, g := reviewtest.CodeWS(t)
	return w, newRig(t, w.Root), g
}

// mergedRig is a rig after the merge of the review APP-1, with the removal of its group.
func mergedRig(t *testing.T) (*reviewtest.WS, *rig) {
	t.Helper()
	w, _, _, _, _ := reviewtest.TwoCommitWS(t, false)
	r := newRig(t, w.Root)
	if res, err := r.Merge(context.Background(), "APP-1", wire.MergeRequest{RemoveGroup: true}); err != nil || !res.Merged || res.Error != "" {
		t.Fatalf("%v %+v", err, res)
	}
	return w, r
}

func prOf(folder, branch, head string, n int, state wire.PRState) wire.ReviewPR {
	return wire.ReviewPR{Repo: "acme/" + folder, Folder: folder, Number: n, URL: "https://github.com/acme/" + folder + "/pull/" + strconv.Itoa(n),
		Branch: branch, Base: "main", HeadSHA: head, State: state}
}
