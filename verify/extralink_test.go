package verify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func withLinks(k *Keyer, links ...string) *Keyer {
	k.Settings = func(context.Context, string) wire.VerifyRepoSettings { return wire.VerifyRepoSettings{Links: links} }
	return k
}

// extraRig makes ws/app (origin o/app) and ws/oversire (origin o/oversire).
func extraRig(t *testing.T) (ws, app, sib string) {
	t.Helper()
	ws = realTemp(t)
	app = repoAt(t, filepath.Join(ws, "app"))
	git(t, app, "remote", "add", "origin", "https://github.com/o/app.git")
	sib = repoAt(t, filepath.Join(ws, "oversire"))
	git(t, sib, "remote", "add", "origin", "https://github.com/o/oversire.git")
	return ws, app, sib
}

func TestExtraLinkByName(t *testing.T) {
	ws, app, sib := extraRig(t)
	k := withLinks(keyer(t), "O/oversire")
	in := input(t, k, app, nil)
	l := linkedByPath(in)[filepath.Join(ws, "oversire")]
	if len(in.Linked) != 1 || l.State != LinkRepo || l.Repo != "o/oversire" || !samePath(l.Root, sib) {
		t.Fatalf("linked %+v", in.Linked)
	}
	if in.Links["o/oversire"] != git(t, sib, "rev-parse", "HEAD^{tree}") {
		t.Fatalf("links %v", in.Links)
	}
	// Two folders up.
	deep := repoAt(t, filepath.Join(ws, "grp", "svc"))
	git(t, deep, "remote", "add", "origin", "https://github.com/o/svc.git")
	nested := repoAt(t, filepath.Join(ws, "grp", "deep", "x"))
	git(t, nested, "remote", "add", "origin", "https://github.com/o/y.git")
	in = input(t, withLinks(keyer(t), "o/svc"), nested, nil)
	if len(in.Linked) != 1 || in.Linked[0].State != LinkRepo || in.Linked[0].Path != deep {
		t.Fatalf("linked %+v", in.Linked)
	}
}

func TestExtraLinkByPath(t *testing.T) {
	ws, app, _ := extraRig(t)
	in := input(t, withLinks(keyer(t), "../oversire"), app, nil)
	if len(in.Linked) != 1 || in.Linked[0].Path != filepath.Join(ws, "oversire") || in.Linked[0].State != LinkRepo {
		t.Fatalf("linked %+v", in.Linked)
	}
	in = input(t, withLinks(keyer(t), "../nothing"), app, nil)
	if len(in.Linked) != 1 || in.Linked[0].State != LinkMissing {
		t.Fatalf("linked %+v", in.Linked)
	}
}

func TestExtraLinkMissingKeepsTheRunHere(t *testing.T) {
	ws, app, _ := extraRig(t)
	in := input(t, withLinks(keyer(t), "o/absent"), app, nil)
	if len(in.Linked) != 1 || in.Linked[0].State != LinkMissing || in.Linked[0].Path != filepath.Join(ws, "absent") {
		t.Fatalf("linked %+v", in.Linked)
	}
	// A folder with that name and another origin is not the repo.
	other := repoAt(t, filepath.Join(ws, "absent"))
	git(t, other, "remote", "add", "origin", "https://github.com/x/absent.git")
	in = input(t, withLinks(keyer(t), "o/absent"), app, nil)
	if len(in.Linked) != 1 || in.Linked[0].State != LinkMissing {
		t.Fatalf("linked %+v", in.Linked)
	}
	if _, err := slotLayout(in.Root, in.Linked); err == nil || err.Error() != "The link ../absent does not exist." {
		t.Fatalf("layout error %v", err)
	}
}

func TestExtraLinkChangesTheKey(t *testing.T) {
	_, app, sib := extraRig(t)
	plain := input(t, keyer(t), app, nil).Key()
	with := input(t, withLinks(keyer(t), "../oversire"), app, nil)
	if with.Key() == plain {
		t.Fatal("the link is not in the key")
	}
	write(t, sib, "a.txt", "edited\n")
	if input(t, withLinks(keyer(t), "../oversire"), app, nil).Key() == with.Key() {
		t.Fatal("an edit of the link does not change the key")
	}
}

func TestExtraLinkThatIsDeclaredGoesOnce(t *testing.T) {
	_, app, _ := extraRig(t)
	write(t, app, "go.mod", "module app\nreplace o => ../oversire\n")
	git(t, app, "add", "-A")
	git(t, app, "commit", "-q", "-m", "link")
	in := input(t, withLinks(keyer(t), "o/oversire", "../oversire"), app, nil)
	if len(in.Linked) != 1 || len(in.Links) != 1 {
		t.Fatalf("linked %+v links %v", in.Linked, in.Links)
	}
}

func TestSettingsCacheAndHomeError(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	var mu sync.Mutex
	links := []string{"o/a"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(wire.VerifyRepoSettings{Repo: r.URL.Query().Get("repo"), Links: links})
	}))
	t.Cleanup(srv.Close)
	now := time.Now()
	clock := func() time.Time { return now }
	c := NewSettingsCache(NewHomeClient(&fakeGroup{self: "a", home: "a"}, srv.URL, http.DefaultClient), clock)
	ctx := context.Background()

	if got := c.Get(ctx, "o/r").Links; len(got) != 1 || got[0] != "o/a" {
		t.Fatalf("first %v", got)
	}
	mu.Lock()
	links = []string{"o/b"}
	mu.Unlock()
	now = now.Add(29 * time.Second)
	if got := c.Get(ctx, "o/r").Links; got[0] != "o/a" || calls.Load() != 1 {
		t.Fatalf("cached %v %d", got, calls.Load())
	}
	// A home error after 30 s gives the last good answer, and keeps the error time.
	fail.Store(true)
	now = now.Add(2 * time.Second)
	if got := c.Get(ctx, "o/r").Links; len(got) != 1 || got[0] != "o/a" || calls.Load() != 2 {
		t.Fatalf("error %v %d", got, calls.Load())
	}
	now = now.Add(20 * time.Second)
	c.Get(ctx, "o/r")
	if calls.Load() != 2 {
		t.Fatalf("a call went out %d s after the error", 20)
	}
	fail.Store(false)
	now = now.Add(11 * time.Second)
	if got := c.Get(ctx, "o/r").Links; got[0] != "o/b" || calls.Load() != 3 {
		t.Fatalf("recovered %v %d", got, calls.Load())
	}

	// No good answer: the zero value, and no second call in 30 s.
	fail.Store(true)
	if got := c.Get(ctx, "o/new"); got.Links != nil || got.Repo != "" || calls.Load() != 4 {
		t.Fatalf("no answer %+v %d", got, calls.Load())
	}
	now = now.Add(10 * time.Second)
	c.Get(ctx, "o/new")
	if calls.Load() != 4 {
		t.Fatalf("calls %d", calls.Load())
	}

	// A repo with no "/" makes no call.
	if got := c.Get(ctx, "app"); got.Links != nil || calls.Load() != 4 {
		t.Fatalf("no slash %+v %d", got, calls.Load())
	}
}
