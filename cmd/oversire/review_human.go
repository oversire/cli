package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

// reviewHumanUsage is the usage of the review commands of the user.
const reviewHumanUsage = `  oversire review show <KEY> [--kind code|plan] [--json]
  oversire review diff <KEY> [--repo R] [--path P] [--full] [--json]
  oversire review comment <KEY> --file F --line N --body-file F|- [--repo R] [--from N] [--side old|new]
  oversire review comment <KEY> --kind plan --block B --body-file F|-
  oversire review comment edit <KEY> <comment id> --body-file F|-
  oversire review comment rm <KEY> <comment id> [--kind code|plan]
  oversire review submit <KEY> --verdict approve|changes [--kind code|plan] [--body-file F|-] [--post-to-tracker]
  oversire review fix <KEY>
  oversire review unapprove <KEY>`

// reviewHumanHelp is the part of the main usage text for the review commands of the user.
const reviewHumanHelp = `  oversire review show <KEY> [--kind code|plan] [--json]
                                                       show the summary, the files, the comments and the rounds of a review
  oversire review diff <KEY> [--repo R] [--path P] [--full] [--json]
                                                       show the diff of the files of a code review
  oversire review comment <KEY> --file F --line N --body-file F|- [--repo R] [--from N] [--side old|new]
  oversire review comment <KEY> --kind plan --block B --body-file F|-
                                                       add a pending comment to the batch
  oversire review comment edit <KEY> <comment id> --body-file F|-
  oversire review comment rm <KEY> <comment id> [--kind code|plan]
                                                       change or delete a pending comment
  oversire review submit <KEY> --verdict approve|changes [--kind code|plan] [--body-file F|-] [--post-to-tracker]
                                                       send the batch as one round, or approve
  oversire review fix <KEY>                            send the merge conflicts of a code review to its session
  oversire review unapprove <KEY>                      withdraw the approval of a code review; the round stays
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
	key, err := ticket.NormalKey(pos[0])
	if err != nil {
		return fail(err)
	}
	return key, pos[1:], nil
}

func reviewPath(key string, more ...string) string {
	return "/v1/reviews/" + url.PathEscape(key) + strings.Join(more, "")
}

func reviewQuery(kind string) string {
	if kind == "" {
		return ""
	}
	return "?kind=" + url.QueryEscape(kind)
}

func reviewKind(kind string) (wire.ReviewKind, error) {
	k := wire.ReviewKind(kind)
	if k != "" && k != wire.ReviewCode && k != wire.ReviewPlan {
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
	var det wire.ReviewDetail
	if err := d.call(ctx, "GET", reviewPath(key)+reviewQuery(*kind), nil, &det); err != nil {
		return err
	}
	if *asJSON {
		return reviewJSON(c.out, det)
	}
	s := det.Summary
	fmt.Fprintf(c.out, "%s  %s  %s  round %d  %d pending  %d unanswered  %s\n", s.Key, s.Kind, s.State, s.Round, s.Pending, s.Unanswered, s.Title)
	if s.Note != "" {
		fmt.Fprintf(c.out, "Note: %s\n", s.Note)
	}
	if a := s.Approval; a != nil {
		fmt.Fprintf(c.out, "Approved: round %d at %s\n", a.Round, a.At.Local().Format("2006-01-02 15:04"))
		switch a.StaleBy {
		case wire.ApprovalStaleHeads:
			fmt.Fprintln(c.out, "Changed since approval: new commits")
		case wire.ApprovalStaleWorked:
			fmt.Fprintln(c.out, "Changed since approval: the agent worked")
		}
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	if len(s.Repos) > 0 {
		fmt.Fprintln(tw, "\nREPO\tBRANCH\tBASE\tAHEAD\tBEHIND\tCHANGES\tMERGE")
		for _, r := range s.Repos {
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
	return nil
}

func anchorText(a wire.Anchor) string {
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
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var det wire.ReviewDetail
	if err := d.call(ctx, "GET", reviewPath(key)+"?kind=code", nil, &det); err != nil {
		return err
	}
	var files []wire.ReviewFile
	for _, f := range det.Files {
		if (*repo == "" || f.Repo == *repo) && (*path == "" || f.Path == *path) {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		if *asJSON {
			return reviewJSON(c.out, []wire.FileDiff{})
		}
		fmt.Fprintf(c.out, "%s has no changed files here.\n", key)
		return nil
	}
	diffs := make([]wire.FileDiff, 0, len(files))
	for _, f := range files {
		q := url.Values{"repo": {f.Repo}, "path": {f.Path}}
		if *full {
			q.Set("context", "full")
		}
		var fd wire.FileDiff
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

func printFileDiff(w io.Writer, fd wire.FileDiff) {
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
			case wire.DiffAdd:
				mark = "+"
			case wire.DiffDel:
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
	kind := fs.String("kind", "", "code or plan; empty is code, or plan with --block")
	repo := fs.String("repo", "", "the repo of the file; empty is the only repo of the review")
	file := fs.String("file", "", "the path of the file, in the repo")
	line := fs.Int("line", 0, "the line of the comment")
	from := fs.Int("from", 0, "the first line of a comment on many lines")
	side := fs.String("side", "", "old or new; empty is new")
	block := fs.String("block", "", "the plan block id, for --kind plan")
	bodyFile := fs.String("body-file", "", "the text of the comment: a file, or - for stdin")
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	k, err := reviewKind(*kind)
	if err != nil {
		return err
	}
	if k == "" && *block != "" {
		k = wire.ReviewPlan
	}
	plan := k == wire.ReviewPlan
	switch {
	case *bodyFile == "":
		return &exitError{2, errors.New("Give --body-file.")}
	case plan && (*block == "" || *file != "" || *line != 0):
		return &exitError{2, errors.New("A plan comment needs --block and no --file or --line.")}
	case !plan && (*block != "" || *file == "" || *line <= 0):
		return &exitError{2, errors.New("A code comment needs --file and --line.")}
	case *side != "" && *side != "old" && *side != "new":
		return &exitError{2, errors.New("--side is old or new.")}
	case *from < 0 || *from > *line:
		return &exitError{2, errors.New("--from is at most --line.")}
	}
	text, err := c.readBody(*bodyFile)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	a := wire.Anchor{Block: *block}
	if !plan {
		a = wire.Anchor{Repo: *repo, Path: *file, Line: *line, From: *from, Side: *side}
		if a.Repo == "" {
			if a.Repo, err = c.onlyRepo(ctx, d, key); err != nil {
				return err
			}
		}
	}
	var cm wire.ReviewComment
	if err := d.call(ctx, "POST", reviewPath(key, "/comments"), wire.CommentDraft{Kind: k, Anchor: a, Text: text}, &cm); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Comment %s of %s: added to the pending batch.\n", cm.ID, key)
	return nil
}

// onlyRepo gives the name of the one repo of the code review of key.
func (c *cli) onlyRepo(ctx context.Context, d daemonClient, key string) (string, error) {
	var det wire.ReviewDetail
	if err := d.call(ctx, "GET", reviewPath(key)+"?kind=code", nil, &det); err != nil {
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
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var cm wire.ReviewComment
	if err := d.call(ctx, "PATCH", reviewPath(key, "/comments/", url.PathEscape(pos[0])), wire.CommentEdit{Text: text}, &cm); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Comment %s of %s: changed.\n", cm.ID, key)
	return nil
}

func (c *cli) reviewCommentRm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review comment rm", flag.ContinueOnError)
	kind := fs.String("kind", "", "code or plan; empty is the kind that the daemon finds")
	key, pos, err := reviewKeyArgs(fs, args, 1)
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
	if err := d.call(ctx, "DELETE", reviewPath(key, "/comments/", url.PathEscape(pos[0]))+reviewQuery(*kind), nil, nil); err != nil {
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
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	k, err := reviewKind(*kind)
	if err != nil {
		return err
	}
	req := wire.SubmitReview{Kind: k, PostToTracker: *post}
	switch *verdict {
	case "approve":
		req.Verdict = wire.VerdictApprove
	case "changes":
		req.Verdict = wire.VerdictRequestChanges
	default:
		return &exitError{2, errors.New("Give --verdict approve or --verdict changes.")}
	}
	if *bodyFile != "" {
		if req.Summary, err = c.readBody(*bodyFile); err != nil {
			return err
		}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var round wire.ReviewRound
	if err := d.call(ctx, "POST", reviewPath(key, "/submit"), req, &round); err != nil {
		return err
	}
	c.printRound(key, round)
	return nil
}

func (c *cli) reviewFix(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review fix", flag.ContinueOnError)
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var round wire.ReviewRound
	if err := d.call(ctx, "POST", reviewPath(key, "/fix?kind=code"), nil, &round); err != nil {
		return err
	}
	c.printRound(key, round)
	return nil
}

func (c *cli) reviewUnapprove(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("review unapprove", flag.ContinueOnError)
	key, _, err := reviewKeyArgs(fs, args, 0)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if err := d.call(ctx, "DELETE", reviewPath(key, "/approval"), nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Approval of %s withdrawn.\n", key)
	return nil
}

func (c *cli) printRound(key string, r wire.ReviewRound) {
	fmt.Fprintf(c.out, "Round %d of %s: %s, %d comments, delivery %s.\n", r.N, key, r.Verdict, r.Count, r.Delivery)
	if r.Error != "" {
		fmt.Fprintf(c.out, "Delivery error: %s\n", r.Error)
	}
}
