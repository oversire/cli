package conduct

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/code/wtgroup"
)

// Kit does the git steps of a run on the machine of the conductor: the run worktree and the group of a worker.
// fetch runs the git calls that carry a token in their env: the copies of the branches between the daemons.
type Kit struct {
	run    wtgroup.Git // runs git and mise
	fetch  verify.Git
	groups *wtgroup.Maker
}

func NewKit(git wtgroup.Git, fetch verify.Git) *Kit {
	return &Kit{run: git, fetch: fetch, groups: wtgroup.New(git)}
}

// Fetch copies the branch of the repo dir of a run from the daemon at base: a git fetch of the git route of the
// daemons into the ref into. The token goes in the env, never in argv. It gives the fetched commit.
// Errors: the git failure text.
func (k *Kit) Fetch(ctx context.Context, dir, base, token, run, repo, branch, into string) (string, error) {
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Bearer " + token}
	if _, err := k.fetch.Run(ctx, dir, env, "fetch", "--no-tags", gitURL(base, run, repo), "+refs/heads/"+branch+":"+into); err != nil {
		return "", err
	}
	return k.fetch.Run(ctx, dir, nil, "rev-parse", "--verify", into)
}

// gitURL is the git URL of the repo of a run on the daemon at base (Remote.Routes).
func gitURL(base, run, repo string) string {
	return base + "/v1/conduct/git/" + run + "/" + repo + ".git"
}

// Mirror makes or moves the mirror run worktree <root>/.wt/<branch>/ on a machine that is not the machine of the
// run: each repo of refs is a worktree detached at its commit, and each other entry of the root is a link. The
// group of a worker links to it. A mirror that is there moves to the commits. A failure leaves no folder.
// Errors: the git failure text.
func (k *Kit) Mirror(ctx context.Context, root, branch string, refs map[string]string) error {
	dir := filepath.Join(root, ".wt", branch)
	if _, err := os.Stat(dir); err == nil {
		for repo, sha := range refs {
			if _, err := k.git(ctx, filepath.Join(dir, repo), "checkout", "--detach", "--force", "--quiet", sha); err != nil {
				return err
			}
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	skip := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(refs)) {
		skip[repo] = true
		// A folder that a user removed by hand stays registered until a prune.
		_, _, _ = k.run.Run(ctx, "git", []string{"-C", filepath.Join(root, repo), "worktree", "prune"}, nil)
		if _, err := k.git(ctx, filepath.Join(root, repo), "worktree", "add", "--detach", "--quiet", filepath.Join(dir, repo), refs[repo]); err != nil {
			for made := range skip {
				_, _, _ = k.run.Run(ctx, "git", []string{"-C", filepath.Join(root, made), "worktree", "remove", "--force", filepath.Join(dir, made)}, nil)
			}
			_ = os.Remove(dir)
			return err
		}
	}
	return wtgroup.Links(root, dir, skip, "")
}

// Repos gives the names of the git repos in root, in the order of the folder.
func (k *Kit) Repos(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if isDir(filepath.Join(root, e.Name())) && isDir(filepath.Join(root, e.Name(), ".git")) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Branch makes the run worktree <root>/.wt/<branch>/: a worktree of each repo of repos on branch from main, and a
// link to each other entry of the root. A run worktree that is there is used. It gives the commit of main at the
// fork of each repo, and trusts mise in each worktree that has a mise.toml.
func (k *Kit) Branch(ctx context.Context, root, branch string, repos []string) (map[string]string, error) {
	trees := map[string]string{}
	for _, repo := range repos {
		trees[repo] = "main"
		if _, err := k.git(ctx, filepath.Join(root, repo), "rev-parse", "--verify", "--quiet", "refs/heads/main"); err != nil {
			return nil, fmt.Errorf("The repo %s has no main branch.", repo) //nolint:staticcheck // a person reads the text
		}
	}
	dir := filepath.Join(root, ".wt", branch)
	if _, err := k.groups.EnsureMixed(ctx, root, dir, trees, branch, ""); err != nil {
		return nil, err
	}
	base := map[string]string{}
	for _, repo := range repos {
		sha, err := k.git(ctx, filepath.Join(root, repo), "merge-base", "main", branch)
		if err != nil {
			return nil, err
		}
		base[repo] = sha
	}
	k.trust(ctx, dir, repos)
	return base, nil
}

// Group makes the group of a worker: <root>/.wt/<key>/. Each repo of the ticket gets a worktree on the branch of
// the key from the run branch; each other entry of the run worktree is a link. Then it readies the group.
func (k *Kit) Group(ctx context.Context, run ConductRun, w ConductWorker) (string, error) {
	dir, repos := filepath.Join(run.Root, ".wt", GroupName(w.Key)), reposOf(&run, &w)
	trees := map[string]string{}
	for _, repo := range repos {
		trees[repo] = run.Branch
	}
	if _, err := k.groups.EnsureMixed(ctx, run.Root, dir, trees, GroupName(w.Key), run.Worktree); err != nil {
		return dir, err
	}
	k.ready(ctx, run.Root, dir, repos)
	return dir, nil
}

// Merge merges the branch of a worker into the run branch in the worktree of repo, with no fast forward.
// skipped is true when the run branch holds the branch already, so a command that runs again merges nothing.
// The exception is the merge commit of an earlier call that stopped before its record: Merge gives it.
// A worktree with changes refuses (an untracked node_modules link is fine). On a conflict the merge stays open
// and conflicts gives its files. A merge that stays open with no file in conflict is resolved: it gets its
// commit. Errors: the git failure text.
func (k *Kit) Merge(ctx context.Context, run ConductRun, repo, branch string) (sha string, skipped bool, conflicts []string, err error) {
	dir := filepath.Join(run.Worktree, repo)
	if open, done, files, err := k.conclude(ctx, dir); open {
		return done, false, files, err
	}
	if err := k.clean(ctx, dir, "worktree of "+repo); err != nil {
		return "", false, nil, err
	}
	if k.ancestor(ctx, dir, "HEAD", branch) {
		// The merge of an earlier call that stopped before its record: HEAD is its merge commit.
		if second, _ := k.git(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD^2"); second != "" {
			if tip, _ := k.git(ctx, dir, "rev-parse", branch); second == tip {
				sha, err = k.head(ctx, dir)
				return sha, false, nil, err
			}
		}
		return "", true, nil, nil
	}
	if _, err := k.git(ctx, dir, "merge", "--no-ff", "--no-edit", branch); err != nil {
		if files, cerr := k.unmerged(ctx, dir); cerr != nil || len(files) > 0 {
			return "", false, files, cerr
		}
		return "", false, nil, err
	}
	sha, err = k.head(ctx, dir)
	return sha, false, nil, err
}

// MergeMain merges main into the run branch in the worktree of repo when main moved since the fork. moved is
// false when the run branch holds main already. Main merges also when it holds the run branch (a merge to main
// that stopped after this repo): gate 3 must test the tree that goes to main. A conflict stays open, as in Merge.
func (k *Kit) MergeMain(ctx context.Context, run ConductRun, repo string) (sha string, moved bool, conflicts []string, err error) {
	dir := filepath.Join(run.Worktree, repo)
	if open, done, files, err := k.conclude(ctx, dir); open {
		return done, true, files, err
	}
	if err := k.clean(ctx, dir, "worktree of "+repo); err != nil {
		return "", false, nil, err
	}
	if k.ancestor(ctx, dir, "HEAD", "main") {
		return "", false, nil, nil
	}
	if _, err = k.git(ctx, dir, "merge", "--no-ff", "--no-edit", "main"); err != nil {
		if files, cerr := k.unmerged(ctx, dir); cerr != nil || len(files) > 0 {
			return "", false, files, cerr
		}
		return "", false, nil, err
	}
	sha, err = k.head(ctx, dir)
	return sha, true, nil, err
}

// ToMain merges the run branch into main in the primary checkout <Root>/<repo>, with no fast forward. The
// checkout must be on main and have no changes. It never pushes.
func (k *Kit) ToMain(ctx context.Context, run ConductRun, repo string) (sha string, err error) {
	dir := filepath.Join(run.Root, repo)
	branch, _ := k.git(ctx, dir, "branch", "--show-current")
	if branch != "main" {
		return "", fmt.Errorf("The checkout of %s is on %s, not on main.", repo, branch) //nolint:staticcheck // a person reads the text
	}
	if err := k.clean(ctx, dir, "checkout of "+repo); err != nil {
		return "", err
	}
	if _, err = k.git(ctx, dir, "merge", "--no-ff", "--no-edit", run.Branch); err != nil {
		if files, cerr := k.unmerged(ctx, dir); cerr == nil && len(files) > 0 {
			return "", fmt.Errorf("git merge: %s is in conflict in %s. The merge stays open.", strings.Join(files, ", "), repo) //nolint:staticcheck // a person reads the text
		}
		return "", err
	}
	return k.head(ctx, dir)
}

// RemoveGroup removes the group of a worker (wtgroup.Maker.RemoveMixed): its worktrees, its links, and its
// branch in each repo that the run branch holds. It gives the repos whose branch stays.
func (k *Kit) RemoveGroup(ctx context.Context, run ConductRun, w ConductWorker) ([]string, error) {
	return k.groups.RemoveMixed(ctx, run.Root, filepath.Join(run.Root, ".wt", GroupName(w.Key)), reposOf(&run, &w), GroupName(w.Key), run.Branch)
}

// Changed gives the files that differ between two commits of dir.
func (k *Kit) Changed(ctx context.Context, dir, from, to string) ([]string, error) {
	return k.lines(ctx, dir, "diff", "--name-only", from, to)
}

// Combined tells if the run branch of dir moved after the fork of branch: then the merge combines two trees.
// before is the commit of the run branch before the merge, or an expression that names it, as <merge>^1.
func (k *Kit) Combined(ctx context.Context, dir, branch, before string) (bool, error) {
	base, err := k.git(ctx, dir, "merge-base", branch, before)
	if err != nil {
		return false, err
	}
	old, err := k.git(ctx, dir, "rev-parse", before)
	return base != old, err
}

// head gives the commit of HEAD in dir.
func (k *Kit) head(ctx context.Context, dir string) (string, error) {
	return k.git(ctx, dir, "rev-parse", "HEAD")
}

// Tree gives the tree of HEAD in dir.
func (k *Kit) Tree(ctx context.Context, dir string) (string, error) {
	return k.git(ctx, dir, "rev-parse", "HEAD^{tree}")
}

// Trees gives the tree of HEAD of each repo of the run, in its run worktree.
func (k *Kit) Trees(ctx context.Context, run ConductRun, repos []string) (map[string]string, error) {
	trees := map[string]string{}
	for _, repo := range repos {
		sha, err := k.Tree(ctx, filepath.Join(run.Worktree, repo))
		if err != nil {
			return nil, err
		}
		trees[repo] = sha
	}
	return trees, nil
}

// conclude looks at a merge that stays open in dir from an earlier call. open is false when there is none.
// A merge in conflict gives its files. A merge with no file in conflict is resolved: it gets its commit.
func (k *Kit) conclude(ctx context.Context, dir string) (open bool, sha string, conflicts []string, err error) {
	if head, _ := k.git(ctx, dir, "rev-parse", "-q", "--verify", "MERGE_HEAD"); head == "" {
		return false, "", nil, nil
	}
	if conflicts, err = k.unmerged(ctx, dir); err != nil || len(conflicts) > 0 {
		return true, "", conflicts, err
	}
	if _, err = k.git(ctx, dir, "commit", "-q", "--no-edit"); err != nil {
		return true, "", nil, err
	}
	sha, err = k.head(ctx, dir)
	return true, sha, nil, err
}

// ancestor tells if commit is an ancestor of tip in dir: then tip holds commit.
func (k *Kit) ancestor(ctx context.Context, dir, tip, commit string) bool {
	_, _, err := k.run.Run(ctx, "git", []string{"-C", dir, "merge-base", "--is-ancestor", commit, tip}, nil)
	return err == nil
}

// unmerged gives the files in conflict of dir.
func (k *Kit) unmerged(ctx context.Context, dir string) ([]string, error) {
	return k.lines(ctx, dir, "diff", "--name-only", "--diff-filter=U")
}

// clean refuses a worktree of the run with changes. what names it in the error.
func (k *Kit) clean(ctx context.Context, dir, what string) error {
	out, err := k.git(ctx, dir, "status", "--porcelain")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" && line != "?? node_modules" && line != "?? node_modules/" {
			return fmt.Errorf("The %s has changes. Commit or stash them first.", what) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// lines runs git in dir and gives a line for each line of its output.
func (k *Kit) lines(ctx context.Context, dir string, args ...string) ([]string, error) {
	out, err := k.git(ctx, dir, args...)
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}

// ready trusts mise in each worktree of the group, and links the node_modules of cloud to the copy of the root.
func (k *Kit) ready(ctx context.Context, root, dir string, repos []string) {
	k.trust(ctx, dir, repos)
	k.linkModules(root, dir)
}

// trust trusts mise in each worktree of the group that has a mise.toml: a new path is not trusted yet. A mise that
// is not there, or that refuses, is no error: the tools then need a trust by hand.
func (k *Kit) trust(ctx context.Context, dir string, repos []string) {
	for _, repo := range repos {
		if toml := filepath.Join(dir, repo, "mise.toml"); isFile(toml) {
			_, _, _ = k.run.Run(ctx, "mise", []string{"trust", "-q", toml}, nil)
		}
	}
}

// linkModules links <group>/cloud/node_modules to the copy of the root, when the group has the worktree of cloud
// and the root has node_modules.
func (k *Kit) linkModules(root, dir string) {
	cloud := filepath.Join(dir, "cloud")
	if st, err := os.Lstat(cloud); err != nil || !st.IsDir() {
		return
	}
	modules, link := filepath.Join(root, "cloud", "node_modules"), filepath.Join(cloud, "node_modules")
	if !isDir(modules) {
		return
	}
	if _, err := os.Lstat(link); err == nil {
		return
	}
	target, err := filepath.Rel(cloud, modules)
	if err != nil {
		return
	}
	_ = os.Symlink(target, link)
}

// git runs git with the args in dir and gives its output. A failure gives the text of git.
func (k *Kit) git(ctx context.Context, dir string, args ...string) (string, error) {
	out, stderr, err := k.run.Run(ctx, "git", append([]string{"-C", dir}, args...), nil)
	if err != nil {
		if text := strings.TrimSpace(string(stderr)); text != "" {
			return "", fmt.Errorf("git %s: %s", args[0], text)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
