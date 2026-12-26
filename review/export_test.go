package review

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/wire"
)

// PRRig is an engine on a workspace for the tests of the landing. With folders, the group of the key has a review in pull
// request mode: one repo fake/<folder> and one pull request from number 2 for each folder.
type PRRig struct {
	Engine *review.Engine
	Group  string
	PRs    []wire.ReviewPR
	// Work puts a session that works into the group.
	Work func(id string)
}

func NewPRRig(t *testing.T, key string, folders ...string) PRRig {
	t.Helper()
	w := reviewtest.NewWS(t)
	for _, f := range folders {
		w.Repo(f)
	}
	var out PRRig
	if len(folders) > 0 {
		branch := strings.ToLower(key)
		out.Group = w.Group(branch, folders...)
		for n, f := range folders {
			head := w.Commit(filepath.Join(out.Group, f), "Work", map[string]string{"n.go": "package lib\n"})
			pr := prOf(f, branch, head, n+2, wire.PROpen)
			pr.Repo = "fake/" + f
			out.PRs = append(out.PRs, pr)
		}
	}
	r := newRig(t, w.Root)
	out.Engine = r.Engine
	out.Work = func(id string) {
		r.Book.Put(reviewtest.Session(id, wire.PhaseWorking, r.Clock.Now(), filepath.Join(out.Group, folders[0])))
	}
	if len(folders) > 0 {
		if _, err := r.Ready(context.Background(), key, wire.ReviewReady{Mode: wire.ReviewModePR, PRs: out.PRs}); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// NewFoldRig is an engine on a workspace with a group of key and of each part. Each part is bound to key.
func NewFoldRig(t *testing.T, key string, parts ...string) *review.Engine {
	t.Helper()
	w, b := reviewtest.PartsWS(t, key, parts...)
	return boundRig(t, b, w.Root).Engine
}
