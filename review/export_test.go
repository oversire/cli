package review

import (
	"context"
	"encoding/base64"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	peers "github.com/oversire/cli/group"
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
	w := newWS(t)
	for _, f := range folders {
		w.repo(f)
	}
	var out PRRig
	if len(folders) > 0 {
		branch := strings.ToLower(key)
		out.Group = w.group(branch, folders...)
		for n, f := range folders {
			head := w.commit(filepath.Join(out.Group, f), "Work", map[string]string{"n.go": "package lib\n"})
			pr := prOf(f, branch, head, n+2, wire.PROpen)
			pr.Repo = "fake/" + f
			out.PRs = append(out.PRs, pr)
		}
	}
	r := newRig(t, w.root)
	out.Engine = r.Engine
	out.Work = func(id string) {
		r.book.put(session(id, wire.PhaseWorking, r.clock.now(), filepath.Join(out.Group, folders[0])))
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
	w := foldWS(t, groups...)
	b := fakeBindings{key: bound(key, w.root, ".wt/"+groups[0])}
	for i, p := range parts {
		b[p] = child(p, key, w.root, ".wt/"+groups[i+1])
	}
	return boundRig(t, b, w.root).Engine
}

// myMachines is "My machines" as the machine self sees it, with mbp as the home.
func myMachines(t *testing.T, self string, others ...wire.GroupMember) *peers.Store {
	t.Helper()
	s := peers.NewStore(filepath.Join(t.TempDir(), "group.json"), memSecrets{}, peertest.Remote{}, time.Now, nil)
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
