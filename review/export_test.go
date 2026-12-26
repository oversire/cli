package review

import (
	"context"
	"encoding/base64"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code/review/reviewtest"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/peertest"
	"github.com/oversire/cli/wire"
)

// PRRig is an engine on a workspace for the tests of the landing. With folders, the group of the key has a review in pull
// request mode: one repo fake/<folder> and one pull request from number 2 for each folder.
type PRRig struct {
	Engine *Engine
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

// ServeDeps is serveDeps for the tests of the package review_test.
var ServeDeps = serveDeps

// NewFoldRig is an engine on a workspace with a group of key and of each part. Each part is bound to key.
func NewFoldRig(t *testing.T, key string, parts ...string) *Engine {
	t.Helper()
	groups := []string{strings.ToLower(key)}
	for _, p := range parts {
		groups = append(groups, strings.ToLower(p))
	}
	w := reviewtest.FoldWS(t, groups...)
	b := reviewtest.Bindings{key: reviewtest.Bound(key, w.Root, ".wt/"+groups[0])}
	for i, p := range parts {
		b[p] = reviewtest.Child(p, key, w.Root, ".wt/"+groups[i+1])
	}
	return boundRig(t, b, w.Root).Engine
}

// myMachines is "My machines" as the machine self sees it, with mbp as the home.
func myMachines(t *testing.T, self string, others ...wire.GroupMember) *fleet.Roster {
	t.Helper()
	s := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), memSecrets{}, peertest.Remote{}, time.Now)
	s.Log = slog.New(slog.DiscardHandler)
	me := wire.GroupMember{Machine: self}
	if err := s.EnsureCreated(me); err != nil {
		t.Fatal(err)
	}
	if self != "mbp" {
		others = append(others, wire.GroupMember{Machine: "mbp"})
	}
	if len(others) == 0 {
		return s
	}
	if err := s.Adopt(wire.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: wire.Group{ID: "g1", Home: "mbp",
		Members: append([]wire.GroupMember{me}, others...),
		Devices: []wire.GroupDevice{{DeviceID: "d-" + self, Name: "oversire on " + self, Kind: wire.DeviceDaemon, Machine: self}}}}); err != nil {
		t.Fatal(err)
	}
	return s
}

type memSecrets map[string]string

func (s memSecrets) Set(_ context.Context, a, v string) error { s[a] = v; return nil }
func (s memSecrets) Get(_ context.Context, a string) (string, error) {
	return s[a], nil
}
func (s memSecrets) Delete(_ context.Context, a string) { delete(s, a) }
