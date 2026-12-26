package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/notify"
	sessionbook "github.com/oversire/cli/internal/session"
)

// reviewHumanUsage is the usage of the review commands of the user.
const reviewHumanUsage = `  oversire review show <KEY> [--kind code|plan] [--json] [--machine M]
  oversire review diff <KEY> [--repo R] [--path P] [--full] [--json] [--machine M]
  oversire review comment <KEY> --file F --line N --body-file F|- [--repo R] [--from N] [--side old|new] [--machine M]
  oversire review comment <KEY> --kind plan --block B --body-file F|- [--machine M]
  oversire review comment edit <KEY> <comment id> --body-file F|- [--machine M]
  oversire review comment rm <KEY> <comment id> [--kind code|plan] [--machine M]
  oversire review submit <KEY> --verdict approve|changes [--kind code|plan] [--body-file F|-] [--post-to-tracker] [--machine M]
  oversire review fix <KEY> [--machine M]
  oversire review unapprove <KEY> [--machine M]`

// reviewHumanHelp is the part of the main usage text for the review commands of the user.
const reviewHumanHelp = `  oversire review show <KEY> [--kind code|plan] [--json] [--machine M]
                                                       show the summary, the files, the comments and the rounds of a review
  oversire review diff <KEY> [--repo R] [--path P] [--full] [--json] [--machine M]
                                                       show the diff of the files of a code review
  oversire review comment <KEY> --file F --line N --body-file F|- [--repo R] [--from N] [--side old|new] [--machine M]
  oversire review comment <KEY> --kind plan --block B --body-file F|- [--machine M]
                                                       add a pending comment to the batch
  oversire review comment edit <KEY> <comment id> --body-file F|- [--machine M]
  oversire review comment rm <KEY> <comment id> [--kind code|plan] [--machine M]
                                                       change or delete a pending comment
  oversire review submit <KEY> --verdict approve|changes [--kind code|plan] [--body-file F|-] [--post-to-tracker] [--machine M]
                                                       send the batch as one round, or approve
  oversire review fix <KEY> [--machine M]              send the merge conflicts of a code review to its session
  oversire review unapprove <KEY> [--machine M]        withdraw the approval of a code review; the round stays
`

// reviewKeyArgs parses args with fs. The key is the first argument. Flags can come before and after it.
func reviewKeyArgs(fs *flag.FlagSet, args []string, extra int) (string, []string, error) {
	fail := func(err error) (string, []string, error) { return "", nil, &exitError{2, err} }
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return fail(err)
	}
	var pos []string
	for rest := fs.Args(); len(rest) > 0; rest = fs.Args() {
		pos = append(pos, rest[0])
		if err := fs.Parse(rest[1:]); err != nil {
			return fail(err)
		}
	}
	if len(pos) != 1+extra {
		return fail(errors.New("usage:\n" + reviewHumanUsage))
	}
	key, err := sessionbook.NormalKey(pos[0])
	if err != nil {
		return fail(err)
	}
	return key, pos[1:], nil
}

func reviewPath(key string, more ...string) string {
	return "/v1/reviews/" + url.PathEscape(key) + strings.Join(more, "")
}

// reviewQuery is the query of one review. Each value is optional.
func reviewQuery(kind, machine string) string {
	q := url.Values{}
	if kind != "" {
		q.Set("kind", kind)
	}
	if machine != "" {
		q.Set("machine", machine)
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func reviewMachineFlag(fs *flag.FlagSet) *string {
	return fs.String("machine", "", "the machine of the group that has the review; empty is this one")
}

// reviewClient is the daemon client of a review write. It names the agent of the session, so that a daemon
// refuses an agent that writes on a different machine.
func (c *cli) reviewClient(session string) (daemonClient, error) {
	d, err := c.daemonClient()
	d.agent = agentOf(c.env, c.agentSession().harness, session)
	return d, err
}

// whoami gives the machine of the daemon d, and whether that daemon writes to the tracker: it is the home,
// or it has no group. With no answer it counts as the home, and the next call gives the error.
func whoami(ctx context.Context, d daemonClient) (machine string, home bool) {
	var me notify.DaemonInfo
	_ = d.call(ctx, "GET", "/v1/whoami", nil, &me)
	return me.Machine, me.Home == "" || me.Home == me.Machine
}

// trackerWrites runs the writes of a submit or of a merge as the item commands do: each goes to the home.
func (c *cli) trackerWrites(ctx context.Context, command string, writes []review.Write) string {
	f := c.newAppFlags(command)
	return review.Apply(writes, func(w review.Write) error {
		res, err := c.callAction(ctx, f, w.Action, w.Args)
		if err == nil && res.Status != app.AppCallOK {
			err = errors.New(res.Summary)
		}
		return err
	})
}

func reviewKind(kind string) (review.ReviewKind, error) {
	k := review.ReviewKind(kind)
	if k != "" && k != review.ReviewCode && k != review.ReviewPlan {
		return "", &exitError{2, errors.New("--kind is code or plan")}
	}
	return k, nil
}

func reviewJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (c *cli) reviewShow(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review show", flag.ContinueOnError)
	kind := fs.String("kind", "", "code or plan; empty is the kind that the daemon finds")
	asJSON := fs.Bool("json", false, "print the review as JSON")
	machine := reviewMachineFlag(fs)
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	if _, err := reviewKind(*kind); err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var det review.ReviewDetail
	if err := d.call(ctx, "GET", reviewPath(key)+reviewQuery(*kind, *machine), nil, &det); err != nil {
		return err
	}
	if *asJSON {
		return reviewJSON(c.out, det)
	}
	c.printReviewHeader(det.Summary)
	c.printReviewTables(det)
	c.printReviewComments(det)
	return nil
}

func (c *cli) printReviewHeader(s review.ReviewSummary) {
	fmt.Fprintf(c.out, "%s  %s  %s  round %d  %d pending  %d unanswered  %s\n", s.Key, s.Kind, s.State, s.Round, s.Pending, s.Unanswered, s.Title)
	if s.Note != "" {
		fmt.Fprintf(c.out, "Note: %s\n", s.Note)
	}
	if a := s.Approval; a != nil {
		fmt.Fprintf(c.out, "Approved: round %d at %s\n", a.Round, a.At.Local().Format("2006-01-02 15:04"))
		switch a.StaleBy {
		case review.ApprovalStaleHeads:
			fmt.Fprintln(c.out, "Changed since approval: new commits")
		case review.ApprovalStaleWorked:
			fmt.Fprintln(c.out, "Changed since approval: the agent worked")
		}
	}
}

// printReviewTables prints the repos, the files and the plan blocks of a review.
func (c *cli) printReviewTables(det review.ReviewDetail) {
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	if len(det.Summary.Repos) > 0 {
		fmt.Fprintln(tw, "\nREPO\tBRANCH\tBASE\tAHEAD\tBEHIND\tCHANGES\tMERGE")
		for _, r := range det.Summary.Repos {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t+%d -%d\t%s\n", r.Name, r.Branch, r.Base, r.Ahead, r.Behind, r.Added, r.Removed, r.Merge)
		}
	}
	if len(det.Files) > 0 {
		fmt.Fprintln(tw, "\nFILE\tSTATUS\tCHANGES\tVIEWED")
		for _, f := range det.Files {
			viewed := "no"
			if f.Viewed {
				viewed = "yes"
			}
			fmt.Fprintf(tw, "%s/%s\t%s\t+%d -%d\t%s\n", f.Repo, f.Path, f.Status, f.Added, f.Removed, viewed)
		}
	}
	if det.Plan != nil {
		fmt.Fprintln(tw, "\nBLOCK\tHEADING")
		for _, b := range det.Plan.Blocks {
			fmt.Fprintf(tw, "%s\t%s\n", b.ID, b.Heading)
		}
	}
	tw.Flush()
}

// printReviewComments prints the comments and the rounds of a review.
func (c *cli) printReviewComments(det review.ReviewDetail) {
	for _, cm := range det.Comments {
		fmt.Fprintf(c.out, "\nComment %s  %s  %s\n  %s\n", cm.ID, cm.State, anchorText(cm.Anchor), strings.ReplaceAll(cm.Text, "\n", "\n  "))
		if cm.Reply != "" {
			fmt.Fprintf(c.out, "  Reply: %s\n", strings.ReplaceAll(cm.Reply, "\n", "\n  "))
		}
	}
	if len(det.Rounds) > 0 {
		fmt.Fprintln(c.out)
	}
	for _, r := range det.Rounds {
		fmt.Fprintf(c.out, "Round %d  %s  %d comments  %s", r.N, r.Verdict, r.Count, r.Delivery)
		if r.Error != "" {
			fmt.Fprintf(c.out, "  error: %s", r.Error)
		}
		fmt.Fprintln(c.out)
	}
}

func anchorText(a review.Anchor) string {
	switch {
	case a.IsPlan():
		return "block " + a.Block
	case a.From > 0 && a.From != a.Line:
		return fmt.Sprintf("%s/%s:%d-%d", a.Repo, a.Path, a.From, a.Line)
	}
	return fmt.Sprintf("%s/%s:%d", a.Repo, a.Path, a.Line)
}

func (c *cli) reviewDiff(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review diff", flag.ContinueOnError)
	repo := fs.String("repo", "", "only the files of this repo")
	path := fs.String("path", "", "only this file; with more than one repo, --repo is needed")
	full := fs.Bool("full", false, "show the whole file, not only the changed hunks")
	asJSON := fs.Bool("json", false, "print the diffs as JSON")
	machine := reviewMachineFlag(fs)
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var det review.ReviewDetail
	if err := d.call(ctx, "GET", reviewPath(key)+reviewQuery("code", *machine), nil, &det); err != nil {
		return err
	}
	files := reviewDiffFiles(det.Files, *repo, *path)
	if len(files) == 0 {
		if *asJSON {
			return reviewJSON(c.out, []review.FileDiff{})
		}
		fmt.Fprintf(c.out, "%s has no changed files here.\n", key)
		return nil
	}
	diffs := make([]review.FileDiff, 0, len(files))
	for _, f := range files {
		q := url.Values{"repo": {f.Repo}, "path": {f.Path}}
		if *full {
			q.Set("context", "full")
		}
		if *machine != "" {
			q.Set("machine", *machine)
		}
		var fd review.FileDiff
		if err := d.call(ctx, "GET", reviewPath(key, "/diff?", q.Encode()), nil, &fd); err != nil {
			return err
		}
		diffs = append(diffs, fd)
	}
	if *asJSON {
		return reviewJSON(c.out, diffs)
	}
	for _, fd := range diffs {
		printFileDiff(c.out, fd)
	}
	return nil
}

// reviewDiffFiles keeps the files of --repo and --path. An empty value keeps all.
func reviewDiffFiles(all []review.ReviewFile, repo, path string) (files []review.ReviewFile) {
	for _, f := range all {
		if (repo == "" || f.Repo == repo) && (path == "" || f.Path == path) {
			files = append(files, f)
		}
	}
	return files
}

func printFileDiff(w io.Writer, fd review.FileDiff) {
	old := fd.Path
	if fd.OldPath != "" {
		old = fd.OldPath
	}
	fmt.Fprintf(w, "--- a/%s/%s\n+++ b/%s/%s\n", fd.Repo, old, fd.Repo, fd.Path)
	if fd.Binary {
		fmt.Fprintln(w, "Binary file.")
		return
	}
	for _, h := range fd.Hunks {
		fmt.Fprintf(w, "@@ -%d,%d +%d,%d @@ %s\n", h.OldStart, h.OldLines, h.NewStart, h.NewLines, h.Header)
		for _, l := range h.Lines {
			mark := " "
			switch l.Kind {
			case review.DiffAdd:
				mark = "+"
			case review.DiffDel:
				mark = "-"
			}
			fmt.Fprintln(w, mark+l.Text)
		}
	}
	if fd.Truncated {
		fmt.Fprintln(w, "The diff is cut. Add --full for the whole file.")
	}
}

// reviewComment runs `review comment`: add, or the subcommands edit and rm.
func (c *cli) reviewComment(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "edit":
			return c.reviewCommentEdit(ctx, args[1:])
		case "rm":
			return c.reviewCommentRm(ctx, args[1:])
		}
	}
	fs := flag.NewFlagSet("review comment", flag.ContinueOnError)
	var v reviewCommentFlags
	kind := fs.String("kind", "", "code or plan; empty is code, or plan with --block")
	fs.StringVar(&v.repo, "repo", "", "the repo of the file; empty is the only repo of the review")
	fs.StringVar(&v.file, "file", "", "the path of the file, in the repo")
	fs.IntVar(&v.line, "line", 0, "the line of the comment")
	fs.IntVar(&v.from, "from", 0, "the first line of a comment on many lines")
	fs.StringVar(&v.side, "side", "", "old or new; empty is new")
	fs.StringVar(&v.block, "block", "", "the plan block id, for --kind plan")
	fs.StringVar(&v.bodyFile, "body-file", "", "the text of the comment: a file, or - for stdin")
	machine := reviewMachineFlag(fs)
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	k, err := reviewKind(*kind)
	if err != nil {
		return err
	}
	if k == "" && v.block != "" {
		k = review.ReviewPlan
	}
	plan := k == review.ReviewPlan
	if err := v.check(plan); err != nil {
		return &exitError{2, err}
	}
	text, err := c.readBody(v.bodyFile)
	if err != nil {
		return err
	}
	d, err := c.reviewClient("")
	if err != nil {
		return err
	}
	a := review.Anchor{Block: v.block}
	if !plan {
		a = review.Anchor{Repo: v.repo, Path: v.file, Line: v.line, From: v.from, Side: v.side}
		if a.Repo == "" {
			if a.Repo, err = onlyRepo(ctx, d, key, *machine); err != nil {
				return err
			}
		}
	}
	var cm review.ReviewComment
	if err := d.call(ctx, "POST", reviewPath(key, "/comments", reviewQuery("", *machine)), review.CommentDraft{Kind: k, Anchor: a, Text: text}, &cm); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Comment %s of %s: added to the pending batch.\n", cm.ID, key)
	return nil
}

// reviewCommentFlags are the flags of a new comment.
type reviewCommentFlags struct {
	repo, file, side, block, bodyFile string
	line, from                        int
}

// check checks the flags of a plan comment or of a code comment.
func (v reviewCommentFlags) check(plan bool) error {
	switch {
	case v.bodyFile == "":
		return errors.New("Give --body-file.")
	case plan && (v.block == "" || v.file != "" || v.line != 0):
		return errors.New("A plan comment needs --block and no --file or --line.")
	case !plan && (v.block != "" || v.file == "" || v.line <= 0):
		return errors.New("A code comment needs --file and --line.")
	case v.side != "" && v.side != "old" && v.side != "new":
		return errors.New("--side is old or new.")
	case v.from < 0 || v.from > v.line:
		return errors.New("--from is at most --line.")
	}
	return nil
}

// onlyRepo gives the name of the one repo of the code review of key.
func onlyRepo(ctx context.Context, d daemonClient, key, machine string) (string, error) {
	var det review.ReviewDetail
	if err := d.call(ctx, "GET", reviewPath(key)+reviewQuery("code", machine), nil, &det); err != nil {
		return "", err
	}
	if len(det.Summary.Repos) != 1 {
		return "", &exitError{2, fmt.Errorf("%s has %d repos. Give --repo.", key, len(det.Summary.Repos))}
	}
	return det.Summary.Repos[0].Name, nil
}

func (c *cli) reviewCommentEdit(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review comment edit", flag.ContinueOnError)
	bodyFile := fs.String("body-file", "", "the new text: a file, or - for stdin")
	machine := reviewMachineFlag(fs)
	key, pos, err := reviewKeyArgs(fs, args, 1)
	if err != nil {
		return err
	}
	if *bodyFile == "" {
		return &exitError{2, errors.New("Give --body-file.")}
	}
	text, err := c.readBody(*bodyFile)
	if err != nil {
		return err
	}
	d, err := c.reviewClient("")
	if err != nil {
		return err
	}
	var cm review.ReviewComment
	if err := d.call(ctx, "PATCH", reviewPath(key, "/comments/", url.PathEscape(pos[0]), reviewQuery("", *machine)), review.CommentEdit{Text: text}, &cm); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Comment %s of %s: changed.\n", cm.ID, key)
	return nil
}

func (c *cli) reviewCommentRm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review comment rm", flag.ContinueOnError)
	kind := fs.String("kind", "", "code or plan; empty is the kind that the daemon finds")
	machine := reviewMachineFlag(fs)
	key, pos, err := reviewKeyArgs(fs, args, 1)
	if err != nil {
		return err
	}
	if _, err := reviewKind(*kind); err != nil {
		return err
	}
	d, err := c.reviewClient("")
	if err != nil {
		return err
	}
	if err := d.call(ctx, "DELETE", reviewPath(key, "/comments/", url.PathEscape(pos[0]))+reviewQuery(*kind, *machine), nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Comment %s of %s: deleted.\n", pos[0], key)
	return nil
}

func (c *cli) reviewSubmit(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review submit", flag.ContinueOnError)
	verdict := fs.String("verdict", "", "approve or changes")
	kind := fs.String("kind", "", "code or plan; empty is the kind that the daemon finds")
	bodyFile := fs.String("body-file", "", "the summary of the round: a file, or - for stdin")
	post := fs.Bool("post-to-tracker", false, "post the round as a comment on the item")
	machine := reviewMachineFlag(fs)
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	k, err := reviewKind(*kind)
	if err != nil {
		return err
	}
	req := review.SubmitReview{Kind: k, PostToTracker: *post}
	switch *verdict {
	case "approve":
		req.Verdict = review.VerdictApprove
	case "changes":
		req.Verdict = review.VerdictRequestChanges
	default:
		return &exitError{2, errors.New("Give --verdict approve or --verdict changes.")}
	}
	if *bodyFile != "" {
		if req.Summary, err = c.readBody(*bodyFile); err != nil {
			return err
		}
	}
	d, err := c.reviewClient("")
	if err != nil {
		return err
	}
	_, home := whoami(ctx, d)
	req.WriteTracker = home
	var round review.ReviewRound
	// The home can pass the call to a different machine and then write to the tracker.
	if err := d.slow().call(ctx, "POST", reviewPath(key, "/submit", reviewQuery("", *machine)), req, &round); err != nil {
		if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusBadRequest && strings.Contains(de.Msg, `unknown field "writeTracker"`) {
			return errors.New("The daemon on this machine is older than this oversire. Run oversire update, then submit again.")
		}
		return err
	}
	if !home {
		var det review.ReviewDetail
		if err := d.call(ctx, "GET", reviewPath(key)+reviewQuery(string(k), *machine), nil, &det); err != nil {
			round.TrackerError = err.Error()
		} else {
			round.TrackerError = c.trackerWrites(ctx, "review submit", review.SubmitWrites(det, round, *post, det.Summary.Machine))
		}
	}
	c.printRound(key, round)
	return nil
}

func (c *cli) reviewFix(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review fix", flag.ContinueOnError)
	machine := reviewMachineFlag(fs)
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	d, err := c.reviewClient("")
	if err != nil {
		return err
	}
	var round review.ReviewRound
	if err := d.call(ctx, "POST", reviewPath(key, "/fix", reviewQuery("code", *machine)), nil, &round); err != nil {
		return err
	}
	c.printRound(key, round)
	return nil
}

func (c *cli) reviewUnapprove(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review unapprove", flag.ContinueOnError)
	machine := reviewMachineFlag(fs)
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	d, err := c.reviewClient("")
	if err != nil {
		return err
	}
	if err := d.call(ctx, "DELETE", reviewPath(key, "/approval", reviewQuery("", *machine)), nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Approval of %s withdrawn.\n", key)
	return nil
}

func (c *cli) printRound(key string, r review.ReviewRound) {
	fmt.Fprintf(c.out, "Round %d of %s: %s, %d comments, delivery %s.\n", r.N, key, r.Verdict, r.Count, r.Delivery)
	if r.Error != "" {
		fmt.Fprintf(c.out, "Delivery error: %s\n", r.Error)
	}
	if r.TrackerError != "" {
		fmt.Fprintf(c.out, "Tracker error: %s\n", r.TrackerError)
	}
}
