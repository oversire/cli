package conduct

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/wtgroup"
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
			return nil, fmt.Errorf("The repo %s has no main branch.", repo)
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
func (k *Kit) Group(ctx context.Context, run wire.ConductRun, w wire.ConductWorker) (string, error) {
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
