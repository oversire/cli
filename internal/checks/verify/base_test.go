//go:build !windows

package verify

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

// branchApp makes a repo on a feature branch. main has a commit that the feature branch does not have.
func branchApp(t *testing.T, dir, origin string) (mainTip string) {
	t.Helper()
	repoAt(t, dir)
	git(t, dir, "remote", "add", "origin", "https://github.com/"+origin+".git")
	git(t, dir, "checkout", "-q", "-b", "feature")
	write(t, dir, "f.txt", "feature\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "feature")
	git(t, dir, "checkout", "-q", "main")
	write(t, dir, "m.txt", "main\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "main moves")
	mainTip = git(t, dir, "rev-parse", "main")
	git(t, dir, "checkout", "-q", "feature")
	return mainTip
}

func waitPassed(t *testing.T, n *node, id string) (checks.VerifyRun, string) {
	t.Helper()
	r, err := waitEnd(context.Background(), n.b, id, 30*time.Second)
	if err != nil || r.State != checks.VerifyPassed || r.Reason != "" {
		t.Fatalf("%v %+v", err, r)
	}
	log, err := n.b.ReadLog(context.Background(), id, 0, 0, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return r, log.Data
}

// The member has main at the commit of the requester, and origin/main too. The tip of main is not in the history of HEAD.
func TestRemoteSendsTheBaseBranch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	app := realTemp(t)
	mainTip := branchApp(t, app, "o/app")
	ancestor := git(t, app, "merge-base", "HEAD", "main")

	cmd := `test "$(git merge-base HEAD main)" = ` + ancestor + ` && test "$(git rev-parse main)" = ` + mainTip + ` && test "$(git rev-parse origin/main)" = ` + mainTip + ` && echo base-ok`
	h := member.request(t, app, true, "sh", "-c", cmd)
	if h.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", h.Run.Machine, h.Run.Reason)
	}
	if _, log := waitPassed(t, member, h.Run.ID); !strings.Contains(log, "base-ok") {
		t.Fatal(log)
	}
	mirror := filepath.Join(home.dir, "target", "repos", "o", "app.git")
	if got := git(t, mirror, "rev-parse", "refs/heads/main"); got != mainTip {
		t.Fatalf("main %s", got)
	}

	// The last run wins: main moves and the next run sees the new tip.
	git(t, app, "checkout", "-q", "main")
	write(t, app, "m.txt", "main again\n")
	git(t, app, "commit", "-q", "-am", "main again")
	newTip := git(t, app, "rev-parse", "main")
	git(t, app, "checkout", "-q", "feature")
	write(t, app, "dirty.txt", "x\n")
	h = member.request(t, app, true, "sh", "-c", `test "$(git rev-parse main)" = `+newTip+` && echo moved-ok`)
	if _, log := waitPassed(t, member, h.Run.ID); !strings.Contains(log, "moved-ok") {
		t.Fatal(log)
	}
}

// Each link has its own default branch. A link on master with no main gets master.
func TestRemoteBaseOfALink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	ws := realTemp(t)
	app := repoAt(t, filepath.Join(ws, "app"))
	git(t, app, "remote", "add", "origin", "https://github.com/o/app.git")
	sib := filepath.Join(ws, "sib")
	branchApp(t, sib, "o/sib")
	git(t, sib, "branch", "-m", "main", "master")
	sibTip := git(t, sib, "rev-parse", "master")
	member.b.keyer.Settings = func(_ context.Context, repo string) checks.VerifyRepoSettings {
		if repo != "o/app" {
			return checks.VerifyRepoSettings{}
		}
		return checks.VerifyRepoSettings{Links: []string{"o/sib"}}
	}

	h := member.request(t, app, true, "sh", "-c", `cd ../sib && test "$(git rev-parse master)" = `+sibTip+` && test -n "$(git merge-base HEAD master)" && cd ../app && git merge-base HEAD main && echo link-ok`)
	if h.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", h.Run.Machine, h.Run.Reason)
	}
	if _, log := waitPassed(t, member, h.Run.ID); !strings.Contains(log, "link-ok") {
		t.Fatal(log)
	}
	mirror := filepath.Join(home.dir, "target", "repos", "o", "sib.git")
	if got := git(t, mirror, "rev-parse", "refs/remotes/origin/master"); got != sibTip {
		t.Fatalf("origin/master %s", got)
	}
}

// git describe gives the version tag of the requester, in the repo and in a link.
func TestRemoteSendsTheVersionTag(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	ws := realTemp(t)
	app, sib := filepath.Join(ws, "app"), filepath.Join(ws, "sib")
	branchApp(t, app, "o/app")
	branchApp(t, sib, "o/sib")
	git(t, app, "tag", "v1.0.0", "HEAD~1")
	git(t, app, "tag", "other")
	git(t, sib, "tag", "-a", "-m", "release", "v2.3.4")
	member.b.keyer.Settings = func(_ context.Context, repo string) checks.VerifyRepoSettings {
		if repo != "o/app" {
			return checks.VerifyRepoSettings{}
		}
		return checks.VerifyRepoSettings{Links: []string{"o/sib"}}
	}

	h := member.request(t, app, true, "sh", "-c", `echo "app $(git describe --tags --abbrev=0) sib $(git -C ../sib describe)"`)
	if h.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", h.Run.Machine, h.Run.Reason)
	}
	if _, log := waitPassed(t, member, h.Run.ID); !strings.Contains(log, "app v1.0.0 sib v2.3.4") {
		t.Fatal(log)
	}
}

// A repo with no main and no master sends no base. The run still goes.
func TestRemoteWithoutDefaultBranch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, member := pair(t, proc.Tree{})
	home.take.Store(true)
	app := repo(t)
	git(t, app, "remote", "add", "origin", "https://github.com/o/app.git")
	git(t, app, "branch", "-m", "main", "trunk")

	h := member.request(t, app, true, "sh", "-c", "echo no-base-ok")
	if h.Run.Machine != "mbp" {
		t.Fatalf("placed on %q: %s", h.Run.Machine, h.Run.Reason)
	}
	if _, log := waitPassed(t, member, h.Run.ID); !strings.Contains(log, "no-base-ok") {
		t.Fatal(log)
	}
	mirror := filepath.Join(home.dir, "target", "repos", "o", "app.git")
	if refs := git(t, mirror, "for-each-ref", "--format=%(refname)"); strings.Contains(refs, "-base") || strings.Contains(refs, "refs/heads") || strings.Contains(refs, "refs/remotes") {
		t.Fatalf("refs:\n%s", refs)
	}
}

// The branch of origin/HEAD wins over main. Then main, then master. A local branch wins over the branch of origin.
func TestBaseBranchOrder(t *testing.T) {
	_, member := pair(t, proc.Tree{})
	app := repo(t)
	git(t, app, "remote", "add", "origin", "https://github.com/o/app.git")
	ctx := context.Background()
	get := func() string {
		name, tip := member.b.baseBranch(ctx, app)
		if (name == "") != (tip == "") {
			t.Fatalf("name %q tip %q", name, tip)
		}
		return name
	}
	if got := get(); got != "main" {
		t.Fatalf("main: %q", got)
	}
	git(t, app, "branch", "develop")
	git(t, app, "update-ref", "refs/remotes/origin/develop", "refs/heads/develop")
	git(t, app, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/develop")
	if got := get(); got != "develop" {
		t.Fatalf("origin/HEAD: %q", got)
	}
	git(t, app, "branch", "-D", "develop")
	git(t, app, "update-ref", "-d", "refs/remotes/origin/develop")
	git(t, app, "branch", "-m", "main", "master")
	if got := get(); got != "master" {
		t.Fatalf("master: %q", got)
	}
	git(t, app, "branch", "-m", "master", "trunk")
	if got := get(); got != "" {
		t.Fatalf("none: %q", got)
	}
	git(t, app, "update-ref", "refs/remotes/origin/main", "refs/heads/trunk")
	if got := get(); got != "main" {
		t.Fatalf("origin/main: %q", got)
	}
}

// The target refuses a base that is not valid or that is not on its hidden ref.
func TestTargetChecksTheBase(t *testing.T) {
	r := newTargetRig(t)
	ctx := context.Background()
	if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":"+hiddenPrefix+testKey+"-base"); err != nil {
		t.Fatal(err)
	}
	ref := hiddenPrefix + testKey
	mirror := r.bare()
	tg := r.n.target
	for name, c := range map[string]struct {
		base, head string
		ok         bool
	}{
		"none":         {"", "", true},
		"valid":        {"main", r.head, true},
		"slash":        {"release/1.x", r.head, true},
		"no head":      {"main", "", false},
		"no name":      {"", r.head, false},
		"dots":         {"a..b", r.head, false},
		"space":        {"a b", r.head, false},
		"lock":         {"a.lock", r.head, false},
		"other commit": {"main", strings.Repeat("a", 40), false},
	} {
		if got := tg.hasBase(ctx, mirror, ref, c.base, c.head); got != c.ok {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

// The update hook takes the base refs, and the hourly prune drops them with the run ref. The base branch of the mirror stays.
func TestTargetPrunesTheBaseRefs(t *testing.T) {
	r := newTargetRig(t)
	ref := hiddenPrefix + testKey
	if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":"+ref+"-base"); err != nil {
		t.Fatal(err)
	}
	rem := checks.VerifyRemote{Run: checks.VerifyRun{ID: "vr_b1", Key: testKey, Repo: "o/r", Dir: ".", Tool: "sh", QueuedAt: time.Now()}, Argv: []string{"sh", "-c", "true"},
		Head: r.head, Base: "main", BaseHead: r.head}
	if err := rawPush(t, r.src, r.url(), "tok-mba", r.head+":"+ref); err != nil {
		t.Fatal(err)
	}
	if code := call(t, "POST", r.n.srv.URL+"/v1/verify/remote", "tok-mba", rem, nil); code != 202 {
		t.Fatalf("%d", code)
	}
	r.finish(t, "vr_b1")
	if err := r.n.target.Prune(context.Background(), time.Now().Add(refKeep+time.Hour)); err != nil {
		t.Fatal(err)
	}
	refs := git(t, r.bare(), "for-each-ref", "--format=%(refname)")
	if strings.Contains(refs, hiddenPrefix) || !strings.Contains(refs, "refs/heads/main") {
		t.Fatalf("refs:\n%s", refs)
	}
}
