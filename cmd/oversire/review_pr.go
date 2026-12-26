package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/settings"
)

// The pull request mode of the review gate (OVERSIRE-615).

const (
	exitMergeCIFailed  = 5 // CI failed or was cancelled
	exitMergeCIPending = 6 // CI was not done at the timeout

	reviewLocalNote = "OverSire did not answer. This review is local. Nothing is pushed."
	maxPRSubjects   = 20
)

// prSettle is how long review merge waits for the first CI run of a PR.
var prSettle = time.Minute

// prFetchLimit is the longest time of one git fetch of a PR hand-off or of a base sync.
const prFetchLimit = 30 * time.Second

// reviewMode asks the app for the review mode of the folder wd. Any failure gives effective unknown.
func (c *cli) reviewMode(ctx context.Context, f *appFlags, key, wd string) settings.ProjectReview {
	dirs := []string{wd}
	if main, ok := review.MainCheckout(wd); ok {
		dirs = append(dirs, main)
	}
	args := map[string]any{"dirs": dirs}
	if key != "" {
		args["key"] = key
	}
	unknown := settings.ProjectReview{Effective: "unknown"}
	res, err := c.callAction(ctx, f, "project.review", args)
	if err != nil || res.Status != app.AppCallOK {
		return unknown
	}
	var pr settings.ProjectReview
	if json.Unmarshal(res.Data, &pr) != nil || pr.Effective != "pr" && pr.Effective != "local" {
		return unknown
	}
	return pr
}

// gitRun runs git in a folder. c.git is the seam of the tests.
func (c *cli) gitRun() func(ctx context.Context, dir string, args ...string) (string, error) {
	if c.git != nil {
		return c.git
	}
	return runGit
}

// exitStatus is the error of a child process that ended with no success (exec.ExitError).
type exitStatus interface {
	error
	ExitCode() int
}

// gitFailure gives the text of a failed git command: its stderr, which proc.Output puts after the exit status.
func gitFailure(err error) string {
	if ee, ok := errors.AsType[exitStatus](err); ok {
		return strings.TrimPrefix(err.Error(), ee.Error()+": ")
	}
	return err.Error()
}

// prHandoff pushes the branches of a group and opens or updates one PR for each repo.
type prHandoff struct {
	c            *cli
	f            *appFlags
	key          string
	mode         settings.ProjectReview
	note, title  string
	body         string
	bodyFromFile bool
}

// run does the hand-off of the folders in dir: the group folder, or one bound worktree.
func (h prHandoff) run(ctx context.Context, dir string) ([]review.ReviewPR, error) {
	folders := prFolders(dir)
	if len(folders) == 0 {
		return nil, &exitError{1, fmt.Errorf("No git worktree in %s.", dir)}
	}
	title := h.title
	if title == "" {
		title = h.itemTitle(ctx)
	}
	var out []review.ReviewPR
	for _, folder := range folders {
		pr, err := h.one(ctx, folder, title)
		if err != nil {
			return nil, err
		}
		out = append(out, pr)
	}
	return out, nil
}

func (h prHandoff) one(ctx context.Context, folder, title string) (review.ReviewPR, error) {
	run := h.c.gitRun()
	name := repoFolderName(folder)
	branch, err := run(ctx, folder, "branch", "--show-current")
	if err != nil || branch == "" {
		return review.ReviewPR{}, &exitError{1, fmt.Errorf("The worktree %s has no branch.", folder)}
	}
	remote, err := run(ctx, folder, "remote", "get-url", "origin")
	if err != nil || remote == "" {
		return review.ReviewPR{}, &exitError{1, fmt.Errorf("The repo %s has no origin remote.", name)}
	}
	if _, err := run(ctx, folder, "push", "-u", "origin", branch); err != nil {
		return review.ReviewPR{}, &exitError{1, fmt.Errorf("Cannot push %s of %s: %s", branch, name, gitFailure(err))}
	}
	head, err := run(ctx, folder, "rev-parse", "HEAD")
	if err != nil || head == "" {
		return review.ReviewPR{}, &exitError{1, fmt.Errorf("Cannot read HEAD of %s.", name)}
	}
	base := h.base(name)
	args := map[string]any{"key": h.key, "remote": remote, "folder": name, "branch": branch,
		"title": title, "body": h.bodyOf(ctx, folder, base), "headSha": head}
	if base != "" {
		args["base"] = base
	}
	res, err := h.c.callAction(ctx, h.f, "review.openPR", args)
	if err != nil {
		return review.ReviewPR{}, err
	}
	if res.Status != app.AppCallOK {
		return review.ReviewPR{}, &exitError{1, errors.New(res.Summary)}
	}
	var pr review.ReviewPR
	if err := json.Unmarshal(res.Data, &pr); err != nil || pr.Number == 0 {
		return review.ReviewPR{}, &exitError{1, fmt.Errorf("The daemon gave no pull request for %s.", name)}
	}
	if pr.Folder == "" {
		pr.Folder = name
	}
	if err := h.fetchBase(ctx, folder, pr.Base); err != nil {
		fmt.Fprintf(h.c.stderr(), "Cannot fetch origin/%s of %s: %s. The review can count old commits.\n", pr.Base, name, err)
	}
	return pr, nil
}

// fetchBase updates origin/<base> of the repo in folder, so that the review compares with the remote base.
func (h prHandoff) fetchBase(ctx context.Context, folder, base string) error {
	if base == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, prFetchLimit)
	defer cancel()
	if _, err := h.c.gitRun()(ctx, folder, "fetch", "--quiet", "origin", base); err != nil {
		return errors.New(strings.Join(strings.Fields(gitFailure(err)), " "))
	}
	return nil
}

// base gives the base branch of the setting for the repo folder. Empty: the app uses the GitHub default.
func (h prHandoff) base(folder string) string {
	for _, r := range h.mode.Repos {
		if r.Folder == folder {
			return r.Base
		}
	}
	return ""
}

// bodyOf gives the body of the PR: the file of --body-file, else the note, the commit subjects and the item trailer.
func (h prHandoff) bodyOf(ctx context.Context, folder, base string) string {
	if h.bodyFromFile {
		return h.body
	}
	var b strings.Builder
	if h.note != "" {
		b.WriteString(h.note + "\n\n")
	}
	if base != "" {
		if log, err := h.c.gitRun()(ctx, folder, "log", "--format=- %s", "-n", strconv.Itoa(maxPRSubjects), "origin/"+base+"..HEAD"); err == nil && log != "" {
			b.WriteString(log + "\n\n")
		}
	}
	b.WriteString("Item: " + h.key)
	return b.String()
}

// itemTitle gives the title of the item from the app. A failure gives the key.
func (h prHandoff) itemTitle(ctx context.Context) string {
	res, err := h.c.callAction(ctx, h.f, "item.get", map[string]any{"key": h.key})
	if err != nil || res.Status != app.AppCallOK {
		return h.key
	}
	var it struct{ Title string }
	if json.Unmarshal(res.Data, &it) != nil || strings.TrimSpace(it.Title) == "" {
		return h.key
	}
	return strings.TrimSpace(it.Title)
}

// prFolders gives the git worktrees of dir: dir itself when it is one, else its sub-folders that are.
func prFolders(dir string) []string {
	if isWorktree(dir) {
		return []string{dir}
	}
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		if p := filepath.Join(dir, e.Name()); e.IsDir() && isWorktree(p) {
			out = append(out, p)
		}
	}
	return out
}

func isWorktree(dir string) bool {
	st, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil && st.Mode().IsRegular()
}

// repoFolderName gives the folder name of the repo of a worktree. A worktree in a group has the name of its folder.
// A single bound worktree has the name of its main checkout.
func repoFolderName(wt string) string {
	if filepath.Base(filepath.Dir(filepath.Dir(wt))) != ".wt" {
		if primary, ok := review.MainCheckout(wt); ok {
			return filepath.Base(primary)
		}
	}
	return filepath.Base(wt)
}

// mergeOpts are the parsed flags of review merge.
type mergeOpts struct {
	subItems, removeGroup, ciOnly, json bool
	timeout                             time.Duration
	session                             string
}

// recordMode gives the stored mode of the review of key. A missing review, or an old daemon, gives "".
func recordMode(ctx context.Context, d daemonClient, key string) review.ReviewMode {
	var det review.ReviewDetail
	if err := d.call(ctx, "GET", "/v1/reviews/"+url.PathEscape(key)+"?kind=code", nil, &det); err != nil {
		return ""
	}
	return det.Summary.Mode
}

type prJob struct {
	key, root string
	pr        review.ReviewPR
}

// baseSync is the result of the fast-forward of one local base after a merge. Result is updated, current or skipped.
type baseSync struct {
	Repo   string `json:"repo"`
	Base   string `json:"base"`
	Result string `json:"result"`
	Head   string `json:"head,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// prMergeResult is the --json answer of the merge of a PR mode review.
type prMergeResult struct {
	Key     string        `json:"key"`
	Merged  bool          `json:"merged"`
	PRs     []prMergeLine `json:"prs"`
	Removed bool          `json:"removed,omitempty"`
	Kept    string        `json:"kept,omitempty"`
	Bases   []baseSync    `json:"bases,omitempty"`
	Error   string        `json:"error,omitempty"`
}

type prMergeLine struct {
	Item   string `json:"item"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"`
}

// reviewMergePR waits for CI on all PRs of the review, then merges them one after another in the merge order.
func (c *cli) reviewMergePR(ctx context.Context, d daemonClient, key string, o mergeOpts) error {
	f := c.newAppFlags("review merge")
	*f.session = o.session
	keys := []string{key}
	if o.subItems {
		det, err := foldedReview(ctx, d, key, "")
		if err != nil {
			return err
		}
		if parts := openParts(det); len(parts) > 0 {
			keys = parts
		}
	}
	jobs, err := c.openPRsOf(ctx, d, keys)
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		return &exitError{1, fmt.Errorf("Every pull request of %s is merged already.", key)}
	}
	deadline := time.Now().Add(o.timeout)
	for _, j := range jobs {
		if err := c.prCI(ctx, d, j, o, deadline); err != nil {
			return err
		}
	}
	if o.ciOnly {
		fmt.Fprintf(c.out, "CI passed. A person merges %s on GitHub.\n", prList(jobs))
		return nil
	}
	res := prMergeResult{Key: key}
	for _, j := range jobs {
		res.PRs = append(res.PRs, prMergeLine{j.key, j.pr.Repo, j.pr.Number, j.pr.URL, string(review.PROpen)})
	}
	for i, j := range jobs {
		if err := c.mergeOnePR(ctx, f, j, o); err != nil {
			res.Error = err.Error()
			c.printMergePR(res, o.json)
			return err
		}
		res.PRs[i].State = string(review.PRMerged)
		jobs[i].pr.State = review.PRMerged
	}
	res.Merged = true
	c.finishPRs(ctx, d, jobs, o, &res)
	res.Bases = c.syncBases(ctx, jobs)
	c.printMergePR(res, o.json)
	return nil
}

// openPRsOf gives the open PRs of the reviews of keys: the keys in order, the repos of each key in merge order.
func (c *cli) openPRsOf(ctx context.Context, d daemonClient, keys []string) ([]prJob, error) {
	var jobs []prJob
	for _, k := range keys {
		var det review.ReviewDetail
		if err := d.call(ctx, "GET", "/v1/reviews/"+url.PathEscape(k)+"?kind=code", nil, &det); err != nil {
			return nil, err
		}
		prs := slices.Clone(det.Summary.PRs)
		if len(prs) == 0 {
			return nil, &exitError{1, fmt.Errorf("%s has no pull request. Run oversire review ready --key %s first.", k, k)}
		}
		c.sortPRs(prs)
		for _, p := range prs {
			switch p.State {
			case review.PRClosed:
				return nil, &exitError{1, fmt.Errorf("PR #%d of %s is closed. Run oversire review ready --key %s again.", p.Number, p.Repo, k)}
			case review.PRMerged:
			default:
				jobs = append(jobs, prJob{key: k, root: det.Summary.Root, pr: p})
			}
		}
	}
	return jobs, nil
}

// sortPRs sorts PRs in the merge order of the daemon config. Other repos follow in alphabetic order.
func (c *cli) sortPRs(prs []review.ReviewPR) {
	var order review.Order
	if cfg, ok, err := c.paths.LoadConfig(); err == nil && ok && cfg.Review != nil {
		order = cfg.Review.Order
	}
	name := func(p review.ReviewPR) string {
		if p.Folder != "" {
			return p.Folder
		}
		_, n, _ := strings.Cut(p.Repo, "/")
		return n
	}
	names := make([]string, len(prs))
	for i, p := range prs {
		names[i] = name(p)
	}
	rank := map[string]int{}
	for i, n := range order.Sort(names) {
		if _, ok := rank[n]; !ok {
			rank[n] = i
		}
	}
	sort.SliceStable(prs, func(i, j int) bool { return rank[name(prs[i])] < rank[name(prs[j])] })
}

// prCI waits until CI of the PR passes. No CI run after the settle time counts as a pass.
// When the daemon does not know the PR yet, it waits on the head commit of the PR.
// With --json, the CI text goes to stderr, so that stdout holds the JSON only.
func (c *cli) prCI(ctx context.Context, d daemonClient, j prJob, o mergeOpts, deadline time.Time) error {
	if o.json {
		quiet := *c
		quiet.out = c.stderr()
		c = &quiet
	}
	waiter := func(ref string) *ciWaiter {
		return &ciWaiter{cl: newCIClient(d), c: c, repo: j.pr.Repo, ref: ref, timeout: max(time.Until(deadline), time.Second),
			settle: prSettle, until: checks.CIUntilJob, logLines: defaultCILogs, pr: c.ciPrinter()}
	}
	what := fmt.Sprintf("PR #%d", j.pr.Number)
	w := waiter("#" + strconv.Itoa(j.pr.Number))
	fmt.Fprintf(c.out, "Wait for CI of PR #%d of %s.\n", j.pr.Number, j.pr.Repo)
	err := w.run(ctx)
	if noPR(err) {
		ref := cmp.Or(j.pr.HeadSHA, j.pr.Branch)
		what = "commit " + ref[:min(len(ref), 7)]
		fmt.Fprintf(c.out, "OverSire has no PR #%d of %s yet. Wait for CI of its head commit %s.\n", j.pr.Number, j.pr.Repo, ref[:min(len(ref), 7)])
		w = waiter(ref)
		err = w.run(ctx)
	}
	if err == nil {
		return nil
	}
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && strings.Contains(de.Msg, "does not track") {
		return &exitError{1, fmt.Errorf("OverSire does not track %s. Track %s in Settings › Projects and repos › Repos.", j.pr.Repo, j.pr.Repo)}
	}
	e, ok := errors.AsType[*exitError](err)
	if !ok {
		return err
	}
	switch {
	case e.code == exitCINoRuns:
		fmt.Fprintf(c.out, "No CI run for %s. It counts as passed.\n", what)
		return nil
	case e.code == exitCIFailed && errors.Is(err, errSilent):
		fmt.Fprintf(c.out, "CI of PR #%d of %s failed. Nothing is merged.\n", j.pr.Number, j.pr.Repo)
		c.printCIHint(w, j.pr.Repo)
		return &exitError{exitMergeCIFailed, errSilent}
	case e.code == exitCITimeout:
		return &exitError{exitMergeCIPending, fmt.Errorf("CI of PR #%d of %s is not done after %s. Nothing is merged.", j.pr.Number, j.pr.Repo, o.timeout)}
	}
	return err
}

// printCIHint names the command that finds the cause of the first failed run.
func (c *cli) printCIHint(w *ciWaiter, repo string) {
	if w.prev == nil {
		return
	}
	for _, r := range w.prev.Runs {
		if !ciRunFailed(r) {
			continue
		}
		if jobs := r.FailedJobs(); r.Conclusion == "" {
			fmt.Fprintf(c.out, "Find the cause: oversire ci logs %s --repo %s\n", jobs[0].ID, repo)
		} else {
			fmt.Fprintf(c.out, "Find the cause: oversire ci why %s --repo %s\n", r.ID, repo)
		}
		break
	}
}

// noPR tells if the daemon answered that it does not know the PR yet.
func noPR(err error) bool {
	de, ok := errors.AsType[*daemonError](err)
	return ok && de.Status == http.StatusNotFound && strings.HasPrefix(de.Msg, "OverSire has no PR #")
}

// mergeOnePR asks the app to merge one PR. "Refused: " in the summary is a refusal of GitHub (exit 4).
func (c *cli) mergeOnePR(ctx context.Context, f *appFlags, j prJob, o mergeOpts) error {
	args := map[string]any{"key": j.key, "repo": j.pr.Repo, "number": j.pr.Number, "headSha": j.pr.HeadSHA}
	if caller := c.mergeCaller(o.session); caller != nil {
		args["caller"] = caller
	}
	res, err := c.callAction(ctx, f, "review.mergePR", args)
	if err != nil {
		return err
	}
	if res.Status == app.AppCallOK {
		return nil
	}
	code := 1
	if strings.HasPrefix(res.Summary, "Refused: ") {
		code = exitMergeStopped
	}
	return &exitError{code, fmt.Errorf("PR #%d of %s is not merged. %s", j.pr.Number, j.pr.Repo, res.Summary)}
}

// finishPRs tells the daemon of the merged PRs. With --remove-group it asks for the removal of the group.
// A failure here does not undo the merge: it only shows in res.
func (c *cli) finishPRs(ctx context.Context, d daemonClient, jobs []prJob, o mergeOpts, res *prMergeResult) {
	if !o.removeGroup {
		return
	}
	byKey := map[string][]review.ReviewPR{}
	var keys []string
	for _, j := range jobs {
		if _, ok := byKey[j.key]; !ok {
			keys = append(keys, j.key)
		}
		byKey[j.key] = append(byKey[j.key], j.pr)
	}
	res.Removed = true
	for _, k := range keys {
		var r review.PRUpdateResult
		u := review.PRUpdate{PRs: byKey[k], Cleanup: true, Caller: c.mergeCaller(o.session)}
		if err := d.call(ctx, "PUT", "/v1/reviews/"+url.PathEscape(k)+"/prs", u, &r); err != nil {
			res.Removed, res.Kept = false, "The daemon did not remove the group of "+k+": "+err.Error()
			return
		}
		if !r.Removed {
			res.Removed = false
			if r.Kept != "" && res.Kept == "" {
				res.Kept = k + ": " + r.Kept
			}
		}
	}
}

// syncBases fast-forwards the local base of each repo of the merged PRs, one time for each repo and base.
func (c *cli) syncBases(ctx context.Context, jobs []prJob) []baseSync {
	var out []baseSync
	seen := map[string]bool{}
	for _, j := range jobs {
		repo := j.pr.Folder
		if j.root == "" || repo == "" {
			out = append(out, baseSync{Repo: cmp.Or(repo, j.pr.Repo), Base: j.pr.Base, Result: "skipped", Reason: "the review has no root folder"})
			continue
		}
		primary := filepath.Join(j.root, repo)
		if k := primary + "\x00" + j.pr.Base; !seen[k] {
			seen[k] = true
			out = append(out, c.syncBase(ctx, repo, primary, j.pr.Base))
		}
	}
	return out
}

// syncBase fetches the base and fast-forwards the local base of the primary checkout. It never stashes, resets,
// rebases or pulls. A skip holds its reason.
func (c *cli) syncBase(ctx context.Context, repo, primary, base string) baseSync {
	ctx, cancel := context.WithTimeout(ctx, prFetchLimit)
	defer cancel()
	run := c.gitRun()
	res := baseSync{Repo: repo, Base: base, Result: "skipped"}
	skip := func(reason string) baseSync { res.Reason = reason; return res }
	text := func(err error) string {
		return strings.TrimRight(strings.Join(strings.Fields(gitFailure(err)), " "), ".")
	}
	remote := "origin/" + base
	if _, err := run(ctx, primary, "fetch", "--quiet", "origin", base); err != nil {
		return skip("the fetch failed: " + text(err))
	}
	local, err := run(ctx, primary, "rev-parse", "--verify", "--quiet", "refs/heads/"+base)
	if err != nil || local == "" {
		return skip("there is no local " + base)
	}
	head, err := run(ctx, primary, "rev-parse", "--verify", "--quiet", "refs/remotes/"+remote)
	if err != nil || head == "" {
		return skip("there is no " + remote)
	}
	if local == head {
		res.Result = "current"
		return res
	}
	if _, err := run(ctx, primary, "merge-base", "--is-ancestor", "refs/heads/"+base, "refs/remotes/"+remote); err != nil {
		if ee, ok := errors.AsType[exitStatus](err); ok && ee.ExitCode() == 1 {
			return skip("it has commits that " + remote + " does not have")
		}
		return skip(text(err))
	}
	list, err := run(ctx, primary, "worktree", "list", "--porcelain")
	if err != nil {
		return skip(text(err))
	}
	if wt := checkedOutAt(list, base); wt == "" {
		if _, err := run(ctx, primary, "fetch", "--quiet", "origin", base+":"+base); err != nil {
			return skip(text(err))
		}
	} else if _, err := run(ctx, wt, "merge", "--ff-only", "--quiet", remote); err != nil {
		return skip("git stopped the fast-forward in " + wt + ": " + text(err))
	}
	res.Result = "updated"
	res.Head, _ = run(ctx, primary, "rev-parse", "--short", "refs/heads/"+base)
	return res
}

// checkedOutAt gives the path of the worktree that has the branch base, from git worktree list --porcelain.
// It gives "" when no worktree has it. A detached or bare worktree does not count.
func checkedOutAt(porcelain, base string) string {
	var path string
	for _, l := range append(strings.Split(porcelain, "\n"), "") {
		l = strings.TrimRight(l, "\r")
		switch {
		case l == "":
			path = ""
		case strings.HasPrefix(l, "worktree "):
			path = strings.TrimPrefix(l, "worktree ")
		case l == "branch refs/heads/"+base && path != "":
			return path
		}
	}
	return ""
}

func prList(jobs []prJob) string {
	nums := make([]string, len(jobs))
	for i, j := range jobs {
		nums[i] = "#" + strconv.Itoa(j.pr.Number)
	}
	if len(nums) == 1 {
		return "PR " + nums[0]
	}
	return "PRs " + strings.Join(nums, ", ")
}

func (c *cli) printMergePR(res prMergeResult, asJSON bool) {
	if asJSON {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return
	}
	if res.Merged {
		fmt.Fprintf(c.out, "%s is merged on GitHub.\n", res.Key)
	} else {
		fmt.Fprintf(c.out, "%s is not merged.\n", res.Key)
	}
	for _, p := range res.PRs {
		fmt.Fprintf(c.out, "  %s/%s  PR #%d  %s  %s\n", p.Item, p.Repo, p.Number, p.State, p.URL)
	}
	switch {
	case res.Removed:
		fmt.Fprintln(c.out, "The group is removed.")
	case res.Kept != "":
		fmt.Fprintln(c.out, "The group stays. "+res.Kept)
	}
	for _, b := range res.Bases {
		switch b.Result {
		case "updated":
			fmt.Fprintf(c.out, "Local %s of %s is now at %s (fast-forward).\n", b.Base, b.Repo, b.Head)
		case "current":
			fmt.Fprintf(c.out, "Local %s of %s is up to date.\n", b.Base, b.Repo)
		default:
			fmt.Fprintf(c.out, "Local %s of %s did not change: %s.\n", b.Base, b.Repo, b.Reason)
		}
	}
	if res.Merged {
		fmt.Fprintf(c.out, "OverSire sets %s to Done.\n", res.Key)
	}
}

// prReady does the hand-off of a code review in pull request mode. It gives no PRs when the review is local.
// root is the folder of the group.
func (c *cli) prReady(ctx context.Context, r *reviewReadyCall, root string) ([]review.ReviewPR, error) {
	f := c.newAppFlags("review ready")
	key := r.key
	mode := c.reviewMode(ctx, f, key, r.wd)
	switch mode.Effective {
	case "pr":
	case "unknown":
		fmt.Fprintln(c.stderr(), reviewLocalNote)
		return nil, nil
	default:
		return nil, nil
	}
	dir := ""
	switch {
	case r.isBound && r.bound.Key == key:
		dir = r.bound.Dir()
	case root != "":
		dir = filepath.Join(root, ".wt", strings.ToLower(key))
	}
	if dir == "" || !isDir(dir) {
		return nil, &exitError{1, fmt.Errorf("Pull request mode needs the worktree group of %s. Run the command in .wt/%s or in the bound worktree.", key, strings.ToLower(key))}
	}
	h := prHandoff{c: c, f: f, key: key, mode: mode, note: r.note, title: r.title}
	if r.bodyFile != "" {
		file := r.bodyFile
		if !filepath.IsAbs(file) {
			file = filepath.Join(r.wd, file)
		}
		text, err := os.ReadFile(file)
		if err != nil {
			return nil, &exitError{2, err}
		}
		h.body, h.bodyFromFile = strings.TrimSpace(string(text)), true
	}
	return h.run(ctx, dir)
}

// mergesPR tells if the review of key is a pull request review: the stored mode, else the mode of the app.
func (c *cli) mergesPR(ctx context.Context, d daemonClient, key string) bool {
	if recordMode(ctx, d, key) == review.ReviewModePR {
		return true
	}
	wd, err := c.workdir()
	if err != nil {
		return false
	}
	return c.reviewMode(ctx, c.newAppFlags("review merge"), key, wd).Effective == "pr"
}
