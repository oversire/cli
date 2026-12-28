package poll_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	codereview "github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/internal/session"
)

// prRig is an engine on a workspace for the tests of the landing. With folders, the group of the key has a review in pull
// request mode: one repo fake/<folder> and one pull request from number 2 for each folder.
type prRig struct {
	Engine *codereview.Engine
	Group  string
	PRs    []codereview.ReviewPR
	// Work puts a session that works into the group.
	Work func(id string)
}

func newPRRig(t *testing.T, key string, folders ...string) prRig {
	t.Helper()
	w := reviewtest.NewWS(t)
	for _, f := range folders {
		w.Repo(f)
	}
	var out prRig
	if len(folders) > 0 {
		branch := strings.ToLower(key)
		out.Group = w.Group(branch, folders...)
		for n, f := range folders {
			head := w.Commit(filepath.Join(out.Group, f), "Work", map[string]string{"n.go": "package lib\n"})
			pr := prOf(f, branch, head, n+2, codereview.PROpen)
			pr.Repo = "fake/" + f
			out.PRs = append(out.PRs, pr)
		}
	}
	r := newReviewRig(t, w.Root)
	out.Engine = r.Engine
	out.Work = func(id string) {
		r.Book.Put(reviewtest.Session(id, session.PhaseWorking, r.Clock.Now(), filepath.Join(out.Group, folders[0])))
	}
	if len(folders) > 0 {
		if _, err := r.Ready(context.Background(), key, codereview.ReviewReady{Mode: codereview.ReviewModePR, PRs: out.PRs}); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// newFoldRig is an engine on a workspace with a group of key and of each part. Each part is bound to key.
func newFoldRig(t *testing.T, key string, parts ...string) *codereview.Engine {
	t.Helper()
	w, b := reviewtest.PartsWS(t, key, parts...)
	return boundReviewRig(t, b, w.Root).Engine
}
