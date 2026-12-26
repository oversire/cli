//go:build !windows

package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

// Two daemons in one process, with real git and a real command.
// A run of the member goes to the home ledger. A heavy run goes to the other machine and the result comes back.
func TestEndToEndTwoDaemons(t *testing.T) {
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	src := repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	ctx := context.Background()
	wait := func(n *node, id string) checks.VerifyRun {
		t.Helper()
		r, err := waitEnd(ctx, n.b, id, 30*time.Second)
		if err != nil || !r.State.Done() {
			t.Fatalf("%v %+v", err, r)
		}
		return r
	}

	// A normal run goes to the home ledger.
	a := member.request(t, src, false, "sh", "-c", "echo local")
	r := wait(member, a.Run.ID)
	if r.State != checks.VerifyPassed || r.Machine != "mba" {
		t.Fatalf("%+v", r)
	}
	var onHome checks.VerifyRun
	for range 500 {
		if onHome, _ = home.ledger.Get(ctx, a.Run.ID); onHome.State == checks.VerifyPassed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if onHome.State != checks.VerifyPassed || onHome.Machine != "mba" || onHome.Repo != "o/r" {
		t.Fatalf("home: %+v", onHome)
	}
	// The same input on home gives the cached run.
	if c := home.request(t, src, false, "sh", "-c", "echo local"); c.Answer != checks.VerifyCached || c.Run.ID != a.Run.ID {
		t.Fatalf("%+v", c)
	}

	// A heavy run with an edit that is not committed goes to home, the other machine. It keeps the item of its branch.
	git(t, src, "checkout", "-q", "-b", "demo-5/edit")
	write(t, src, "a.txt", "dirty\n")
	write(t, src, "new.txt", "fresh\n")
	h := member.request(t, src, true, "sh", "-c", `test "$(cat a.txt)" = dirty && test -f new.txt && echo remote-ok`)
	if h.Run.Machine != "mbp" || h.Run.Requester != "mba" || h.Run.Item != "DEMO-5" {
		t.Fatalf("placed on %q for %q", h.Run.Machine, h.Run.Requester)
	}
	r = wait(member, h.Run.ID)
	if r.State != checks.VerifyPassed || r.Machine != "mbp" || r.Requester != "mba" || r.Reason != "" {
		t.Fatalf("%+v", r)
	}
	log, err := member.b.ReadLog(ctx, h.Run.ID, 0, 0, 5*time.Second)
	if err != nil || !strings.Contains(log.Data, "remote-ok") {
		t.Fatalf("%v %+v", err, log)
	}
	// The ledger of home has the run once, as passed, on mbp.
	for range 500 {
		if onHome, _ = home.ledger.Get(ctx, h.Run.ID); onHome.State == checks.VerifyPassed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if onHome.State != checks.VerifyPassed || onHome.Machine != "mbp" || onHome.Requester != "mba" || onHome.Item != "DEMO-5" {
		t.Fatalf("home: %+v", onHome)
	}
	// The row of the end comes from the machine that ran the test.
	home.rows.mu.Lock()
	defer home.rows.mu.Unlock()
	if len(home.rows.runs) != 1 || home.rows.runs[0].ID != h.Run.ID || home.rows.runs[0].Requester != "mba" {
		t.Fatalf("home rows: %+v", home.rows.runs)
	}
	member.rows.mu.Lock()
	defer member.rows.mu.Unlock()
	for _, row := range member.rows.runs {
		if row.ID == h.Run.ID {
			t.Fatal("the requester wrote a row for a run it did not run")
		}
	}
}

// The place all sends a light run to the first machine of the order. The order with this machine first keeps it.
func TestPlaceAllSendsALightRun(t *testing.T) {
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	src := repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	ctx := context.Background()
	set := func(order ...string) {
		t.Helper()
		if _, err := home.ledger.SetPlacement(ctx, checks.VerifyPlacement{Order: order, Place: checks.VerifyPlaceAll}, "mbp", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	set("mbp", "mba")
	a := member.request(t, src, false, "sh", "-c", "echo light")
	if a.Run.Machine != "mbp" || a.Run.Requester != "mba" {
		t.Fatalf("placed on %q for %q", a.Run.Machine, a.Run.Requester)
	}
	r, err := waitEnd(ctx, member.b, a.Run.ID, 30*time.Second)
	if err != nil || r.State != checks.VerifyPassed || r.Machine != "mbp" || r.Reason != "" {
		t.Fatalf("%v %+v", err, r)
	}

	set("mba", "mbp")
	write(t, src, "b.txt", "other\n")
	a = member.request(t, src, false, "sh", "-c", "echo light again")
	if a.Run.Machine != "mba" || a.Run.Reason != "" {
		t.Fatalf("stays on mba: %q %q", a.Run.Machine, a.Run.Reason)
	}
	if r, err = waitEnd(ctx, member.b, a.Run.ID, 30*time.Second); err != nil || r.State != checks.VerifyPassed || r.Machine != "mba" {
		t.Fatalf("%v %+v", err, r)
	}
}

// A run whose repo links to sibling repos goes to the other machine with each link. A link that is not a repo keeps the run here.
func TestEndToEndLinkedRepos(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	ws, other := realTemp(t), realTemp(t)
	commit := func(dir, origin string) {
		t.Helper()
		if origin != "" {
			git(t, dir, "remote", "add", "origin", "https://github.com/"+origin+".git")
		}
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-q", "-m", "setup")
	}
	app := repoAt(t, filepath.Join(ws, "app"))
	write(t, app, "go.mod", "module app\nreplace lib => ../lib\nreplace g => ../g\n")
	commit(app, "o/app")
	lib := repoAt(t, filepath.Join(ws, "lib"))
	write(t, lib, "go.mod", "module lib\nreplace app => ../app\n")
	write(t, lib, "l.txt", "one\n")
	commit(lib, "o/lib")
	g := repoAt(t, filepath.Join(other, "g"))
	write(t, g, "g.txt", "gee\n")
	commit(g, "o/g")
	if err := os.Symlink(g, filepath.Join(ws, "g")); err != nil {
		t.Fatal(err)
	}
	write(t, app, "a.txt", "dirty\n")
	write(t, lib, "l.txt", "dirty\n")
	write(t, lib, "new.txt", "fresh\n")
	ctx := context.Background()

	h := member.request(t, app, true, "sh", "-c", `test "$(cat a.txt)" = dirty && test "$(cat ../lib/l.txt)" = dirty && test -f ../lib/new.txt && test -f ../g/g.txt && echo linked-ok`)
	if h.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", h.Run.Machine, h.Run.Reason)
	}
	r, err := waitEnd(ctx, member.b, h.Run.ID, 30*time.Second)
	if err != nil || r.State != checks.VerifyPassed || r.Machine != "mbp" || r.Reason != "" {
		t.Fatalf("%v %+v", err, r)
	}
	log, err := member.b.ReadLog(ctx, h.Run.ID, 0, 0, 5*time.Second)
	if err != nil || !strings.Contains(log.Data, "linked-ok") {
		t.Fatalf("%v %+v", err, log)
	}
	if !strings.HasSuffix(filepath.ToSlash(r.Dir), "slots/o/app/w1/app") {
		t.Fatalf("dir %s", r.Dir)
	}
	for _, m := range []string{"lib", "g"} {
		if _, err := os.Stat(filepath.Join(home.dir, "target", "repos", "o", m+".git")); err != nil {
			t.Fatalf("mirror %s: %v", m, err)
		}
	}
	var onHome checks.VerifyRun
	for range 500 {
		if onHome, _ = home.ledger.Get(ctx, h.Run.ID); onHome.State == checks.VerifyPassed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if onHome.State != checks.VerifyPassed || onHome.Machine != "mbp" {
		t.Fatalf("home: %+v", onHome)
	}

	write(t, app, "go.mod", "module app\nreplace lib => ../lib\nreplace g => ../g\nreplace plain => ../plain\n")
	write(t, filepath.Join(ws, "plain"), "p.txt", "p\n")
	git(t, app, "add", "go.mod")
	git(t, app, "commit", "-q", "-m", "plain")
	p := member.request(t, app, true, "sh", "-c", "true")
	if p.Run.Machine != "mba" {
		t.Fatalf("placed on %q", p.Run.Machine)
	}
	if r, err = waitEnd(ctx, member.b, p.Run.ID, 30*time.Second); err != nil || r.Machine != "mba" || r.Reason != "Ran here. No machine can take it. The link ../plain is not in a git repo." {
		t.Fatalf("%v %+v", err, r)
	}
}

// A link of the repo settings goes to the other machine like a declared link.
func TestEndToEndExtraLink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	ws := realTemp(t)
	app := repoAt(t, filepath.Join(ws, "app"))
	git(t, app, "remote", "add", "origin", "https://github.com/o/app.git")
	sib := repoAt(t, filepath.Join(ws, "sib"))
	write(t, sib, "f", "sibling\n")
	git(t, sib, "remote", "add", "origin", "https://github.com/o/sib.git")
	git(t, sib, "add", "-A")
	git(t, sib, "commit", "-q", "-m", "f")
	member.b.keyer.Settings = func(_ context.Context, repo string) checks.VerifyRepoSettings {
		if repo != "o/app" {
			return checks.VerifyRepoSettings{}
		}
		return checks.VerifyRepoSettings{Links: []string{"o/sib"}}
	}

	h := member.request(t, app, true, "sh", "-c", `test "$(cat ../sib/f)" = sibling && echo extra-ok`)
	if h.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", h.Run.Machine, h.Run.Reason)
	}
	r, err := waitEnd(context.Background(), member.b, h.Run.ID, 30*time.Second)
	if err != nil || r.State != checks.VerifyPassed || r.Machine != "mbp" {
		t.Fatalf("%v %+v", err, r)
	}
	log, err := member.b.ReadLog(context.Background(), h.Run.ID, 0, 0, 5*time.Second)
	if err != nil || !strings.Contains(log.Data, "extra-ok") {
		t.Fatalf("%v %+v", err, log)
	}
}
