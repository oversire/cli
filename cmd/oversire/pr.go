package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/code/review"
)

const prUsage = `usage:
  oversire pr ls [--repo R] [--state open|merged|closed] [--mine] [--limit N] [--json]
  oversire pr show N [--repo R] [--json]
  oversire pr approve N [--repo R] [--body-file F|-]
  oversire pr request-changes N [--repo R] --body-file F|-
  oversire pr comment N [--repo R] --body-file F|-
  oversire pr merge N [--repo R] [--method squash|merge|rebase]
  oversire pr close N [--repo R]
  oversire pr delete-branch N [--repo R]
Each command takes --json, --harness H and --session ID. N is a PR number. R is owner/name.
Without --repo, a command uses the origin remote of the git folder. ls lists all repos when the folder has no origin.
- reads the text from stdin. The home daemon runs each command.
An agent needs a right in Settings › Agents › Pull requests for each write. A merge also needs Ship merges in the project.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

// prActions maps a command to its action.
//
//nolint:gochecknoglobals // a constant table
var prActions = map[string]string{
	"ls": "pr.list", "show": "pr.get", "approve": "pr.approve", "request-changes": "pr.requestChanges",
	"comment": "pr.comment", "merge": "pr.merge", "close": "pr.close", "delete-branch": "pr.deleteBranch",
}

// prFlags are the flags of one `pr` command. A flag that the command does not have stays empty.
type prFlags struct {
	repo, bodyFile, method, state string
	mine                          bool
	limit                         int
}

// pr runs `oversire pr <command>`.
func (c *cli) pr(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(prUsage)}
	}
	sub := args[0]
	action, ok := prActions[sub]
	if !ok {
		return &exitError{2, fmt.Errorf("unknown pr command %q\n%s", sub, prUsage)}
	}
	f := c.newAppFlags("pr " + sub)
	p := &prFlags{}
	p.register(f, sub)
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(prUsage, err)
	}
	a := map[string]any{}
	if err := prWords(f, sub, pos, a); err != nil {
		return err
	}
	switch sub {
	case "ls":
		err = p.list(f, a)
	case "merge":
		err = p.merge(f, a)
	case "approve", "request-changes", "comment":
		err = c.prBody(f, sub, p.bodyFile, a)
	}
	if err != nil {
		return err
	}
	if err := c.prRepo(ctx, sub, p.repo, a); err != nil {
		return err
	}
	var show func(json.RawMessage) error
	switch sub {
	case "ls":
		show = c.printPRList
	case "show":
		show = c.printPR
	}
	return c.runAction(ctx, f, action, a, show)
}

func (p *prFlags) register(f *appFlags, sub string) {
	f.fs.StringVar(&p.repo, "repo", "", "owner/name")
	switch sub {
	case "ls":
		f.fs.StringVar(&p.state, "state", "", "open, merged or closed")
		f.fs.BoolVar(&p.mine, "mine", false, "only your PRs")
		f.fs.IntVar(&p.limit, "limit", 0, "the most PRs (default 50, at most 200)")
	case "approve", "request-changes", "comment":
		f.fs.StringVar(&p.bodyFile, "body-file", "", "the Markdown text: a file, or - for stdin")
	case "merge":
		f.fs.StringVar(&p.method, "method", "", "squash (default), merge or rebase")
	}
}

// prWords checks the words of a `pr` command and puts the PR number in a.
func prWords(f *appFlags, sub string, pos []string, a map[string]any) error {
	want := 1
	if sub == "ls" {
		want = 0
	}
	if len(pos) != want {
		return f.usage(prUsage, nil)
	}
	if sub == "ls" {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(pos[0], "#"))
	if err != nil || n < 1 {
		return f.usage(prUsage, fmt.Errorf("%q is not a PR number", pos[0]))
	}
	a["number"] = n
	return nil
}

// list adds the filters of `pr ls` to a.
func (p *prFlags) list(f *appFlags, a map[string]any) error {
	if p.state != "" {
		if p.state != "open" && p.state != "merged" && p.state != "closed" {
			return f.usage(prUsage, errors.New("--state is open, merged or closed"))
		}
		a["state"] = p.state
	}
	if p.mine {
		a["mine"] = true
	}
	if p.limit < 0 {
		return f.usage(prUsage, errors.New("--limit must be 1 or more"))
	}
	if p.limit > 0 {
		a["limit"] = p.limit
	}
	return nil
}

// merge adds the method of `pr merge` to a.
func (p *prFlags) merge(f *appFlags, a map[string]any) error {
	if p.method == "" {
		return nil
	}
	if p.method != "squash" && p.method != "merge" && p.method != "rebase" {
		return f.usage(prUsage, errors.New("--method is squash, merge or rebase"))
	}
	a["method"] = p.method
	return nil
}

// prBody reads the text of --body-file into a. Only approve takes no text.
func (c *cli) prBody(f *appFlags, sub, bodyFile string, a map[string]any) error {
	if bodyFile == "" {
		if sub != "approve" {
			return f.usage(prUsage, errors.New("give --body-file"))
		}
		return nil
	}
	body, err := c.readBody(bodyFile)
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) != "" {
		a["body"] = body
	} else if sub != "approve" {
		return f.usage(prUsage, errors.New("the text is empty"))
	}
	return nil
}

// prRepo puts the repository in a. Only `pr ls` with no --repo runs with no repository.
func (c *cli) prRepo(ctx context.Context, sub, flagRepo string, a map[string]any) error {
	r, err := c.ciRepo(ctx, flagRepo)
	if err != nil {
		if sub != "ls" || flagRepo != "" {
			if _, ok := errors.AsType[*exitError](err); !ok {
				err = &exitError{2, err}
			}
			return err
		}
		r = ""
	}
	if r != "" {
		a["repo"] = r
	}
	return nil
}

func (c *cli) printPRList(data json.RawMessage) error {
	var d struct {
		PRs []review.PullRow `json:"prs"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(d.PRs) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tPR\tSTATE\tREVIEW\tITEM\tAUTHOR\tTITLE")
	for _, p := range d.PRs {
		state := strings.ToLower(p.State)
		if p.Draft {
			state += " draft"
		}
		fmt.Fprintf(tw, "%s\t#%d\t%s\t%s\t%s\t%s\t%s\n", p.Repo, p.Number, state, dash(strings.ToLower(p.Review)), dash(p.Item), p.Author, p.Title)
	}
	return tw.Flush()
}

func (c *cli) printPR(data json.RawMessage) error {
	var p struct {
		review.PullRow
		Runs []struct {
			Workflow   string `json:"workflow"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		}
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	fmt.Fprintf(c.out, "%s\nAuthor: %s. Item: %s. Review: %s.\nBranch: %s into %s. Size: +%d -%d.\n",
		p.URL, p.Author, dash(p.Item), dash(strings.ToLower(p.Review)), p.Head, p.Base, p.Additions, p.Deletions)
	if len(p.Labels) > 0 {
		fmt.Fprintf(c.out, "Labels: %s\n", strings.Join(p.Labels, ", "))
	}
	if len(p.Runs) > 0 {
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "\nWORKFLOW\tSTATUS")
		for _, r := range p.Runs {
			result := r.Conclusion
			if result == "" {
				result = r.Status
			}
			fmt.Fprintf(tw, "%s\t%s\n", r.Workflow, dash(result))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if strings.TrimSpace(p.Body) != "" {
		fmt.Fprintf(c.out, "\n%s\n", strings.TrimSpace(p.Body))
	}
	return nil
}

const prHelp = `  oversire pr ls [--repo R] [--state S] [--mine] [--limit N]  list the loaded pull requests
  oversire pr show N [--repo R]                        show a pull request: branches, review, size and runs
  oversire pr approve N [--repo R] [--body-file F|-]   approve a pull request (an agent needs the review right)
  oversire pr request-changes N [--repo R] --body-file F|-
                                                       ask for changes (an agent needs the review right)
  oversire pr comment N [--repo R] --body-file F|-     add a comment (an agent needs the comment right)
  oversire pr merge N [--repo R] [--method squash|merge|rebase]
                                                       merge a pull request (an agent needs the merge right)
  oversire pr close N [--repo R]                       close a pull request (an agent needs the close right)
  oversire pr delete-branch N [--repo R]               delete the head branch of a merged or closed PR
`
