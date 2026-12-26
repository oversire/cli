package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/fleet"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

const reviewUsage = `usage:
  oversire review ready [--key K] [--kind code|plan] [--note <text>] [--plan <file.md>] [--title T] [--body-file F]
  oversire review reply [--key K] <comment id> "<text>"
  oversire review ls [--kind code|plan] [--merged] [--all] [--json]
  oversire review backfill [--key K] [--dry-run] [--json]
  oversire review merge <KEY> [--sub-items] [--remove-group] [--ci-only] [--timeout 30m] [--session ID] [--set-done] [--machine M] [--json]
In pull request mode, ready pushes the branches and opens or updates the PRs. --title and --body-file set the title and the body of the PR.
In pull request mode, merge waits for CI on all PRs and then merges them. --ci-only stops after CI.
Exit codes of merge: 0 merged, 1 refused or failed, 2 usage, 3 no daemon or the daemon is not ready, 4 merge stopped or refused by GitHub, 5 CI failed, 6 CI pending at the timeout.`

// exitMergeStopped is the exit code of a merge that did not happen: a conflict, or a stop of the engine.
const exitMergeStopped = 4

// review is the hand-off of an agent to the review gate of the daemon, through the loopback API.
func (c *cli) review(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(reviewUsage + "\n" + reviewHumanUsage)}
	}
	switch args[0] {
	case "ready":
		return c.reviewReady(ctx, args[1:])
	case "reply":
		return c.reviewReply(ctx, args[1:])
	case "ls":
		return c.reviewList(ctx, args[1:])
	case "merge":
		return c.reviewMerge(ctx, args[1:])
	case "backfill":
		return c.reviewBackfill(ctx, args[1:])
	case "show":
		return c.reviewShow(ctx, args[1:])
	case "diff":
		return c.reviewDiff(ctx, args[1:])
	case "comment":
		return c.reviewComment(ctx, args[1:])
	case "submit":
		return c.reviewSubmit(ctx, args[1:])
	case "fix":
		return c.reviewFix(ctx, args[1:])
	case "unapprove":
		return c.reviewUnapprove(ctx, args[1:])
	}
	return &exitError{2, errors.New(reviewUsage + "\n" + reviewHumanUsage)}
}

// reviewReadyCall is the state of one `oversire review ready`.
type reviewReadyCall struct {
	kind                                 review.ReviewKind
	key, note, planFile, title, bodyFile string
	wd, root, name                       string // root and name are of the worktree group of wd
	inGroup, isBound                     bool
	bound                                binding.WorktreeBinding
}

func (c *cli) reviewReady(ctx context.Context, args []string) error {
	r, err := c.reviewReadyArgs(args)
	if err != nil {
		return err
	}
	if err := c.reviewReadyKey(ctx, r); err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	path := "/v1/reviews/" + url.PathEscape(r.key)
	rd := review.ReviewReady{Kind: r.kind, Note: r.note}
	if r.kind == review.ReviewPlan {
		if err := c.reviewPutPlan(ctx, d, path, r); err != nil {
			return err
		}
	} else {
		rd.Root = r.codeRoot()
	}
	if r.kind == review.ReviewCode {
		prs, err := c.prReady(ctx, r, rd.Root)
		if err != nil {
			return err
		}
		if len(prs) > 0 {
			rd.Mode, rd.PRs = review.ReviewModePR, prs
		}
	}
	s, err := c.reviewPostReady(ctx, d, path, rd)
	if err != nil {
		return err
	}
	c.printReady(r, rd)
	c.printReadyLinks(ctx, d, r)
	if s.Unanswered == 0 {
		return nil
	}
	return c.printUnanswered(ctx, d, path, r, s.Unanswered)
}

func (c *cli) reviewReadyArgs(args []string) (*reviewReadyCall, error) {
	fs := flag.NewFlagSet("review ready", flag.ContinueOnError)
	fs.SetOutput(c.out)
	r := &reviewReadyCall{}
	fs.StringVar(&r.key, "key", "", "the item key; empty is the group of the working folder")
	kind := fs.String("kind", "", "code or plan; empty is plan with --plan, else code")
	fs.StringVar(&r.note, "note", "", "one line for the user (300 characters at most)")
	fs.StringVar(&r.planFile, "plan", "", "the Markdown file of the plan, for --kind plan")
	fs.StringVar(&r.title, "title", "", "the title of the PR, in pull request mode")
	fs.StringVar(&r.bodyFile, "body-file", "", "the file with the body of the PR, in pull request mode")
	if err := fs.Parse(args); err != nil {
		return nil, &exitError{2, err}
	}
	r.kind = review.ReviewKind(*kind)
	if r.kind == "" {
		r.kind = review.ReviewCode
		if r.planFile != "" {
			r.kind = review.ReviewPlan
		}
	}
	if fs.NArg() > 0 || r.kind != review.ReviewCode && r.kind != review.ReviewPlan || (r.kind == review.ReviewPlan) != (r.planFile != "") {
		return nil, &exitError{2, errors.New(reviewUsage)}
	}
	if n := []rune(r.note); len(n) > review.MaxNote {
		r.note = string(n[:review.MaxNote])
	}
	return r, nil
}

// reviewReadyKey finds the item key from --key, the worktree group or the bound worktree.
func (c *cli) reviewReadyKey(ctx context.Context, r *reviewReadyCall) error {
	if err := c.refuseFolder(); err != nil {
		return err
	}
	wd, err := c.workdir()
	if err != nil {
		return err
	}
	r.wd = wd
	r.root, r.name, r.inGroup = sessionbook.GroupOf(wd)
	if r.key == "" && r.inGroup {
		r.key = r.name
	}
	if r.key == "" && r.kind == review.ReviewCode {
		if r.bound, r.isBound = c.boundKey(ctx, wd); r.isBound {
			r.key = r.bound.Key
		}
	}
	if r.key == "" {
		return &exitError{2, errors.New("Give the item key with --key, or run the command in a worktree group .wt/<key> or in the bound worktree of an item.")}
	}
	r.key = strings.ToUpper(r.key)
	return nil
}

func (c *cli) reviewPutPlan(ctx context.Context, d daemonClient, path string, r *reviewReadyCall) error {
	// The plan session works at the root: the folder of the group, else the working folder.
	root := r.root
	if !r.inGroup {
		root = r.wd
	}
	file := r.planFile
	if !filepath.IsAbs(file) {
		file = filepath.Join(r.wd, file)
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var p review.PlanDoc
	if err := d.call(ctx, "PUT", path+"/plan", parsePlan(r.key, root, string(text)), &p); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Plan of %s: version %d, %d blocks.\n", r.key, p.Version, len(p.Blocks))
	return nil
}

// codeRoot is the folder of the group that holds the code of the item, or "" when there is none.
func (r *reviewReadyCall) codeRoot() string {
	group := strings.ToLower(r.key)
	switch {
	case r.isBound && r.bound.Key == r.key:
		return r.bound.Root
	case r.inGroup && strings.EqualFold(r.name, r.key):
		return r.root
	case isDir(filepath.Join(r.wd, ".wt", group)):
		return r.wd
	case r.inGroup && isDir(filepath.Join(r.root, ".wt", group)):
		return r.root
	}
	return ""
}

func (c *cli) reviewPostReady(ctx context.Context, d daemonClient, path string, rd review.ReviewReady) (review.ReviewSummary, error) {
	var s review.ReviewSummary
	start := time.Now()
	err := d.call(ctx, "POST", path+"/ready", rd, &s)
	c.reportSpan(ctx, usage.SpanRemote, "review", "oversire review ready", "", start, time.Now())
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusBadRequest && rd.Mode != "" &&
		(strings.Contains(de.Msg, `unknown field "mode"`) || strings.Contains(de.Msg, `unknown field "prs"`)) {
		err = errors.New("The daemon on this machine is older than this oversire. Run oversire update, then run review ready again.")
	}
	return s, err
}

func (c *cli) printReady(r *reviewReadyCall, rd review.ReviewReady) {
	if rd.Mode == review.ReviewModePR {
		for _, p := range rd.PRs {
			if p.State == review.PRMerged {
				fmt.Fprintf(c.out, "PR #%d of %s is merged already.\n", p.Number, p.Repo)
				continue
			}
			fmt.Fprintf(c.out, "PR #%d is open: %s. Your team reviews it on GitHub.\n", p.Number, p.URL)
		}
		return
	}
	what := r.key
	if r.kind == review.ReviewPlan {
		what = "the plan of " + r.key
	}
	fmt.Fprintf(c.out, "Review of %s is ready. The user reviews it in OverSire. Do not merge.\n", what)
}

// printReadyLinks prints the links of the page where the user reviews.
func (c *cli) printReadyLinks(ctx context.Context, d daemonClient, r *reviewReadyCall) {
	if r.kind == review.ReviewPlan {
		c.printLinks(ctx, d, fleet.LinkPath{Route: "item/" + r.key + "/plan"})
		return
	}
	lp := fleet.LinkPath{Route: "item/" + r.key + "/changes"}
	if pb, ok := c.binding(ctx, d, r.key); ok && pb.Parent != "" {
		// The code of a sub-item folds into the review of its parent.
		lp = fleet.LinkPath{Route: "item/" + strings.ToUpper(pb.Parent) + "/changes", Focus: r.key}
	}
	c.printLinks(ctx, d, lp)
}

func (c *cli) printUnanswered(ctx context.Context, d daemonClient, path string, r *reviewReadyCall, unanswered int) error {
	var det review.ReviewDetail
	if err := d.call(ctx, "GET", path+"?kind="+string(r.kind), nil, &det); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "%d comments have no answer. Answer each one:\n", unanswered)
	for _, cm := range det.Comments {
		if cm.State == review.CommentSubmitted {
			fmt.Fprintf(c.out, "  %s %s \"<what you did>\"\n", review.ReplyCommand(r.key), cm.ID)
		}
	}
	return nil
}

func (c *cli) reviewReply(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review reply", flag.ContinueOnError)
	fs.SetOutput(c.out)
	key := fs.String("key", "", "the item key; empty is the group of the working folder, else the review with the comment")
	if err := fs.Parse(args); err != nil {
		return &exitError{2, err}
	}
	if fs.NArg() < 2 {
		return &exitError{2, errors.New(reviewUsage)}
	}
	id, text := fs.Arg(0), strings.Join(fs.Args()[1:], " ")
	if r := []rune(text); len(r) > review.MaxReply {
		text = string(r[:review.MaxReply])
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if *key == "" {
		if wd, err := c.workdir(); err == nil {
			if _, name, ok := sessionbook.GroupOf(wd); ok {
				*key = name
			} else if b, ok := c.boundKey(ctx, wd); ok {
				*key = b.Key
			}
		}
	}
	if *key == "" {
		if *key, err = findComment(ctx, d, id); err != nil {
			return err
		}
	}
	K := strings.ToUpper(*key)
	var cm review.ReviewComment
	path := "/v1/reviews/" + url.PathEscape(K) + "/comments/" + url.PathEscape(id) + "/reply"
	if err := d.call(ctx, "POST", path, review.CommentReply{Text: text}, &cm); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Comment %s of %s: answered.\n", cm.ID, K)
	return nil
}

// findComment gives the key of the review that has the comment id.
func findComment(ctx context.Context, d daemonClient, id string) (string, error) {
	var page review.ReviewsPage
	if err := d.call(ctx, "GET", "/v1/reviews", nil, &page); err != nil {
		return "", err
	}
	for _, s := range page.Reviews {
		var det review.ReviewDetail
		if err := d.call(ctx, "GET", "/v1/reviews/"+url.PathEscape(s.Key)+"?kind="+string(s.Kind), nil, &det); err != nil {
			continue
		}
		for _, cm := range det.Comments {
			if cm.ID == id {
				return s.Key, nil
			}
		}
	}
	return "", fmt.Errorf("No review has the comment %s. Give the key with --key.", id)
}

func (c *cli) reviewList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review ls", flag.ContinueOnError)
	fs.SetOutput(c.out)
	kind := fs.String("kind", "", "code or plan; empty is both")
	merged := fs.Bool("merged", false, "add the merged reviews")
	all := fs.Bool("all", false, "add the reviews of the other machines of the group")
	asJSON := fs.Bool("json", false, "print the page as JSON")
	if err := fs.Parse(args); err != nil {
		return &exitError{2, err}
	}
	if fs.NArg() > 0 {
		return &exitError{2, errors.New(reviewUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	query := url.Values{}
	if *kind != "" {
		query.Set("kind", *kind)
	}
	if *merged {
		query.Set("merged", "1")
	}
	if *all {
		query.Set("all", "1")
		d.maxBody = 8 << 20
	}
	path := "/v1/reviews"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var page review.ReviewsPage
	if err := d.call(ctx, "GET", path, nil, &page); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		return enc.Encode(page)
	}
	if len(page.Reviews) == 0 {
		fmt.Fprintln(c.out, "No reviews.")
	} else {
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		// The machine has a column only with --all.
		column := func(machine string) string {
			if *all {
				return machine + "\t"
			}
			return ""
		}
		fmt.Fprintln(tw, column("MACHINE")+"KEY\tKIND\tSTATE\tROUND\tPENDING\tOPEN\tTITLE")
		for _, s := range page.Reviews {
			fmt.Fprintf(tw, "%s%s\t%s\t%s\t%d\t%d\t%d\t%s\n", column(s.Machine), s.Key, s.Kind, s.State, s.Round, s.Pending, s.Unanswered, s.Title)
		}
		tw.Flush()
	}
	c.printReviewNotes(page)
	return nil
}

// printReviewNotes prints the bases with no push and the machines that gave no reviews.
func (c *cli) printReviewNotes(page review.ReviewsPage) {
	for _, np := range page.NotPushed {
		on := ""
		if np.Machine != "" {
			on = " on " + np.Machine
		}
		fmt.Fprintf(c.out, "Not pushed: %s/%s %s has %d commits%s.\n", np.Root, np.Repo, np.Base, np.Ahead, on)
	}
	for _, m := range page.Machines {
		if m.Error != "" {
			fmt.Fprintf(c.out, "No reviews of %s: %s\n", m.Machine, m.Error)
		}
	}
}

// reviewBackfill asks the daemon to find the landed range of its old merges.
func (c *cli) reviewBackfill(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review backfill", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	key := fs.String("key", "", "check this review again, even when it is done")
	dry := fs.Bool("dry-run", false, "show what the backfill finds and write nothing")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New(reviewUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var res review.BackfillResult
	if err := d.call(ctx, "POST", "/v1/reviews/backfill", review.BackfillRequest{Key: strings.ToUpper(*key), DryRun: *dry}, &res); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	short := func(s string) string { return s[:min(7, len(s))] }
	for _, r := range res.Rows {
		rng := "-"
		if r.From != "" {
			rng = short(r.From) + ".." + short(r.To)
		}
		line := fmt.Sprintf("%s  %s  %s  %s  %d", r.Key, cmp.Or(r.Repo, "-"), r.Source, rng, r.Commits)
		if r.Reason != "" {
			line += "  " + r.Reason
		}
		fmt.Fprintln(c.out, line)
	}
	note := ""
	if *dry {
		note = " Dry run: nothing is written."
	}
	fmt.Fprintf(c.out, "Checked %d, skipped %d.%s\n", res.Checked, res.Skipped, note)
	return nil
}

// reviewMergeCall is the state of one `oversire review merge`.
type reviewMergeCall struct {
	mergeOpts
	key, machine  string
	setDone, home bool
}

// reviewMerge merges the group of a key through the daemon, as the app does, for an agent session.
func (c *cli) reviewMerge(ctx context.Context, args []string) error {
	m, err := c.reviewMergeArgs(args)
	if err != nil {
		return err
	}
	d, err := c.reviewClient(m.session)
	if err != nil {
		return err
	}
	self, home := whoami(ctx, d)
	m.home = home
	if m.machine == self {
		m.machine = ""
	}
	// A pull request merges from the machine of its group, thus --machine is for a local merge.
	if m.machine == "" && c.mergesPR(ctx, d, m.key) {
		if m.setDone {
			return &exitError{2, errors.New("--set-done is for a local merge. This review is a pull request.")}
		}
		return c.reviewMergePR(ctx, d, m.key, m.mergeOpts)
	}
	if m.ciOnly {
		return &exitError{2, errors.New("--ci-only is for pull request mode. This review is local.")}
	}
	return c.reviewMergeLocal(ctx, d, m)
}

func (c *cli) reviewMergeArgs(args []string) (*reviewMergeCall, error) {
	fs := flag.NewFlagSet("review merge", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	m := &reviewMergeCall{}
	fs.BoolVar(&m.subItems, "sub-items", false, "merge the open sub-items too, all or none")
	fs.BoolVar(&m.removeGroup, "remove-group", false, "remove the worktree group after the merge")
	fs.StringVar(&m.session, "session", c.agentSession().id, "the harness session id of the caller")
	fs.BoolVar(&m.json, "json", false, "print the result as JSON")
	fs.BoolVar(&m.ciOnly, "ci-only", false, "in pull request mode, stop after CI passes")
	fs.DurationVar(&m.timeout, "timeout", defaultCITimeout, "in pull request mode, the longest wait for CI")
	fs.BoolVar(&m.setDone, "set-done", false, "after a local merge, comment on each merged item and set it to done")
	machine := reviewMachineFlag(fs)
	if err := fs.Parse(interleave(args)); err != nil || fs.NArg() != 1 || m.timeout <= 0 {
		return nil, &exitError{2, errors.New(reviewUsage)}
	}
	m.machine = *machine
	key, err := sessionbook.NormalKey(fs.Arg(0))
	if err != nil {
		return nil, &exitError{2, err}
	}
	m.key = key
	return m, nil
}

// reviewMergeLocal merges the group on the machine that has it.
func (c *cli) reviewMergeLocal(ctx context.Context, d daemonClient, m *reviewMergeCall) (err error) {
	req := review.MergeRequest{RemoveGroup: m.removeGroup, SetDone: m.setDone && m.home}
	// A member takes no session from a different machine. Its daemon refuses an agent by the header.
	if m.machine == "" {
		req.Caller = c.mergeCaller(m.session)
	}
	// Away from home this command writes to the tracker. It needs the parts and the bases from before the merge.
	writesHere := m.setDone && !m.home
	var before review.ReviewDetail
	if m.subItems || writesHere {
		if before, err = foldedReview(ctx, d, m.key, m.machine); err != nil {
			return err
		}
	}
	if m.subItems {
		req.Items = openParts(before)
	}
	res, err := c.reviewPostMerge(ctx, d, m, req)
	if err != nil {
		return err
	}
	if writesHere && res.Merged {
		res.TrackerError = c.trackerWrites(ctx, "review merge", review.MergeWrites(before, res, req.Items, before.Summary.Machine))
	}
	if m.json {
		if err := reviewJSON(c.out, res); err != nil {
			return err
		}
	} else {
		printMerge(c.out, m.key, res, m.setDone)
	}
	if !res.Merged {
		return &exitError{exitMergeStopped, errSilent}
	}
	return nil
}

func (c *cli) reviewPostMerge(ctx context.Context, d daemonClient, m *reviewMergeCall, req review.MergeRequest) (review.MergeResult, error) {
	// A merge on a different machine can take 10 minutes, and the tracker writes follow it.
	d.http = &http.Client{Timeout: 11 * time.Minute, Transport: d.http.Transport}
	var res review.MergeResult
	start := time.Now()
	err := d.call(ctx, "POST", reviewPath(m.key, "/merge", reviewQuery("", m.machine)), req, &res)
	c.reportSpan(ctx, usage.SpanRemote, "review", "oversire review merge", "", start, time.Now())
	var de *daemonError
	if errors.As(err, &de) && de.Status == http.StatusBadRequest &&
		(strings.Contains(de.Msg, `unknown field "caller"`) || strings.Contains(de.Msg, `unknown field "setDone"`)) {
		err = errors.New("The daemon on this machine is older than this oversire. Run oversire update, then merge again.")
	}
	return res, err
}

// mergeCaller names the session of the caller from its env. A human in a terminal has only a pane key;
// the daemon treats a pane key with no matching session as a human merge.
func (c *cli) mergeCaller(session string) *sessionbook.MergeCaller {
	m := sessionbook.MergeCaller{Session: c.env("OVERSIRE_SESSION"), PaneKey: c.orcaEnv("ORCA_PANE_KEY"), HarnessSession: session}
	if m.Empty() {
		return nil
	}
	return &m
}

// foldedReview reads the code review of key with the parts of its sub-items. An empty machine is this one.
func foldedReview(ctx context.Context, d daemonClient, key, machine string) (det review.ReviewDetail, err error) {
	q := url.Values{"kind": {"code"}, "fold": {"1"}}
	if machine != "" {
		q.Set("machine", machine)
	}
	err = d.call(ctx, "GET", reviewPath(key, "?", q.Encode()), nil, &det)
	return det, err
}

// openParts gives the keys of the parts of det that are not merged, the sub-items first.
// It gives nil when the review has no parts: the merge then takes the key only.
func openParts(det review.ReviewDetail) []string {
	var keys []string
	for _, p := range det.Summary.Parts {
		if p.State != review.ReviewMerged && p.MergedAt == nil {
			keys = append(keys, p.Key)
		}
	}
	return keys
}

func printMerge(w io.Writer, key string, res review.MergeResult, setDone bool) {
	if res.Merged {
		fmt.Fprintf(w, "%s is merged. Nothing is pushed.\n", key)
	} else {
		fmt.Fprintf(w, "%s is not merged: %s\n", key, res.Error)
	}
	for _, r := range res.Repos {
		name := r.Name
		if r.Item != "" {
			name = r.Item + "/" + name
		}
		detail := r.Head
		if len(r.ConflictFiles) > 0 {
			detail = strings.Join(r.ConflictFiles, ", ")
		}
		fmt.Fprintf(w, "  %s  %s  %s\n", name, r.Result, detail)
	}
	if res.Removed {
		fmt.Fprintln(w, "The group is removed.")
	}
	if res.Merged && res.Error != "" {
		fmt.Fprintln(w, res.Error)
	}
	for _, np := range res.NotPushed {
		fmt.Fprintf(w, "Not pushed: %s/%s %s has %d commits.\n", np.Root, np.Repo, np.Base, np.Ahead)
	}
	switch {
	case res.TrackerError != "":
		fmt.Fprintf(w, "Tracker error: %s\n", res.TrackerError)
	case res.Merged && !setDone:
		fmt.Fprintf(w, "OverSire does not set %s to Done after this merge. Set it with: oversire item done %s\n", key, key)
	}
}

// boundKey gives the binding whose folder holds dir, from the local daemon. ok is false on any failure.
func (c *cli) boundKey(ctx context.Context, dir string) (binding.WorktreeBinding, bool) {
	d, err := c.daemonClient()
	if err != nil {
		return binding.WorktreeBinding{}, false
	}
	var page binding.WorktreeBindingsPage
	if err := d.call(ctx, "GET", "/v1/worktree-bindings?dir="+url.QueryEscape(dir), nil, &page); err != nil || len(page.Bindings) == 0 {
		return binding.WorktreeBinding{}, false
	}
	return page.Bindings[0], true
}

// binding gives the binding of key from the daemon d.
func (c *cli) binding(ctx context.Context, d daemonClient, key string) (binding.WorktreeBinding, bool) {
	var page binding.WorktreeBindingsPage
	if err := d.call(ctx, "GET", "/v1/worktree-bindings?key="+url.QueryEscape(key), nil, &page); err != nil {
		return binding.WorktreeBinding{}, false
	}
	for _, b := range page.Bindings {
		if strings.EqualFold(b.Key, key) {
			return b, true
		}
	}
	return binding.WorktreeBinding{}, false
}

// workdir is the working folder of the command.
func (c *cli) workdir() (string, error) {
	if c.wd != "" {
		return c.wd, nil
	}
	return os.Getwd()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

var (
	slugDrop    = regexp.MustCompile(`[^a-z0-9]+`)
	subitemLine = regexp.MustCompile(`^\s*[-*]\s+(?:\[[ xX]\]\s+)?(.+)$`)
	subitemKey  = regexp.MustCompile(`^([A-Z][A-Z0-9]*-\d+)\s*[:\-–—]?\s+(.+)$`)
	subitemHead = regexp.MustCompile(`(?i)^sub-?\s?items?$`)
)

// parsePlan splits a Markdown plan at each ## heading. The # heading is the title. The text before the first ##
// heading is the block "Summary". Each list line of a block "Sub-items" is a sub-item, with an optional key.
func parsePlan(key, root, text string) review.PlanDoc {
	p := &planParser{doc: review.PlanDoc{Key: key, Version: 1, Root: root, Blocks: []review.PlanBlock{}}, seen: map[string]int{}}
	fence := false
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
		}
		switch {
		case !fence && strings.HasPrefix(l, "# ") && p.doc.Title == "" && p.heading == "" && len(p.doc.Blocks) == 0:
			p.doc.Title = strings.TrimSpace(l[2:])
		case !fence && strings.HasPrefix(l, "## "):
			p.flush()
			p.heading, p.body = strings.TrimSpace(l[3:]), nil
		default:
			p.body = append(p.body, l)
		}
	}
	p.flush()
	return p.doc
}

// planParser holds the block that parsePlan reads.
type planParser struct {
	doc     review.PlanDoc
	heading string
	body    []string
	seen    map[string]int // the number of blocks by id
}

// flush adds the block that is open.
func (p *planParser) flush() {
	md := strings.TrimSpace(strings.Join(p.body, "\n"))
	if p.heading == "" && md == "" {
		return
	}
	h := cmp.Or(p.heading, "Summary")
	id := cmp.Or(strings.Trim(slugDrop.ReplaceAllString(strings.ToLower(h), "-"), "-"), "block")
	if p.seen[id]++; p.seen[id] > 1 {
		id = fmt.Sprintf("%s-%d", id, p.seen[id])
	}
	p.doc.Blocks = append(p.doc.Blocks, review.PlanBlock{ID: id, Heading: h, Markdown: md})
	if subitemHead.MatchString(h) {
		p.subitems(md)
	}
}

func (p *planParser) subitems(md string) {
	for _, l := range strings.Split(md, "\n") {
		m := subitemLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		it := review.PlanSubitem{Title: strings.TrimSpace(m[1])}
		if km := subitemKey.FindStringSubmatch(it.Title); km != nil {
			it.Key, it.Title = km[1], strings.TrimSpace(km[2])
		}
		p.doc.Subitems = append(p.doc.Subitems, it)
	}
}

// reviewHelp is the part of the main usage text for review.
const reviewHelp = `  oversire review ready [--key K] [--kind code|plan] [--note <text>] [--plan <file.md>] [--title T] [--body-file F]
                                                       hand off a group or a plan for review; in PR mode it pushes and opens the PR (the agent runs it)
  oversire review reply [--key K] <comment id> "<text>"  answer a review comment (the agent runs it)
  oversire review ls [--kind code|plan] [--merged] [--all] [--json]
                                                       show the reviews of this machine; --merged adds the merged ones, --all the other machines
  oversire review backfill [--key K] [--dry-run] [--json]
                                                       find the landed range of old merges (the daemon does it at start; --dry-run writes nothing)
  oversire review merge <KEY> [--sub-items] [--remove-group] [--ci-only] [--timeout 30m] [--session ID] [--set-done] [--machine M] [--json]
                                                       merge the group locally, or the PRs after CI (the ship agent runs it; exit 4: stopped, 5: CI failed, 6: CI pending)
`
