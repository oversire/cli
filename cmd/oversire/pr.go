package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"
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
- reads the text from stdin. The app on this Mac runs each command.
An agent needs a right in Settings › Agents › Pull requests for each write. A merge also needs Ship merges in the project.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or no app.`

// prActions maps a command to its app action.
var prActions = map[string]string{
	"ls": "pr.list", "show": "pr.get", "approve": "pr.approve", "request-changes": "pr.requestChanges",
	"comment": "pr.comment", "merge": "pr.merge", "close": "pr.close", "delete-branch": "pr.deleteBranch",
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
	repo := f.fs.String("repo", "", "owner/name")
	var bodyFile, method, state *string
	var mine *bool
	var limit *int
	switch sub {
	case "ls":
		state = f.fs.String("state", "", "open, merged or closed")
		mine = f.fs.Bool("mine", false, "only your PRs")
		limit = f.fs.Int("limit", 0, "the most PRs (default 50, at most 200)")
	case "approve", "request-changes", "comment":
		bodyFile = f.fs.String("body-file", "", "the Markdown text: a file, or - for stdin")
	case "merge":
		method = f.fs.String("method", "", "squash (default), merge or rebase")
	}
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(prUsage, err)
	}
	want := 1
	if sub == "ls" {
		want = 0
	}
	if len(pos) != want {
		return f.usage(prUsage, nil)
	}
	a := map[string]any{}
	if sub != "ls" {
		n, err := strconv.Atoi(strings.TrimPrefix(pos[0], "#"))
		if err != nil || n < 1 {
			return f.usage(prUsage, fmt.Errorf("%q is not a PR number", pos[0]))
		}
		a["number"] = n
	}
	switch sub {
	case "ls":
		if *state != "" {
			if *state != "open" && *state != "merged" && *state != "closed" {
				return f.usage(prUsage, errors.New("--state is open, merged or closed"))
			}
			a["state"] = *state
		}
		if *mine {
			a["mine"] = true
		}
		if *limit < 0 {
			return f.usage(prUsage, errors.New("--limit must be 1 or more"))
		}
		if *limit > 0 {
			a["limit"] = *limit
		}
	case "merge":
		if *method != "" {
			if *method != "squash" && *method != "merge" && *method != "rebase" {
				return f.usage(prUsage, errors.New("--method is squash, merge or rebase"))
			}
			a["method"] = *method
		}
	case "approve", "request-changes", "comment":
		if *bodyFile == "" && sub != "approve" {
			return f.usage(prUsage, errors.New("give --body-file"))
		}
		if *bodyFile != "" {
			body, err := c.readBody(*bodyFile)
			if err != nil {
				return err
			}
			if strings.TrimSpace(body) == "" && sub != "approve" {
				return f.usage(prUsage, errors.New("the text is empty"))
			}
			if strings.TrimSpace(body) != "" {
				a["body"] = body
			}
		}
	}
	r, err := c.ciRepo(ctx, *repo)
	if err != nil {
		if sub != "ls" || *repo != "" {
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
	var show func(json.RawMessage) error
	switch sub {
	case "ls":
		show = c.printPRList
	case "show":
		show = c.printPR
	}
	return c.runApp(ctx, f, action, a, show)
}

func (c *cli) printPRList(data json.RawMessage) error {
	var d struct {
		PRs []struct {
			Repo   string  `json:"repo"`
			Number int     `json:"number"`
			Title  string  `json:"title"`
			State  string  `json:"state"`
			Review string  `json:"review"`
			Draft  bool    `json:"draft"`
			Author string  `json:"author"`
			Key    *string `json:"key"`
		} `json:"prs"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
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
		key := ""
		if p.Key != nil {
			key = *p.Key
		}
		fmt.Fprintf(tw, "%s\t#%d\t%s\t%s\t%s\t%s\t%s\n", p.Repo, p.Number, state, dash(strings.ToLower(p.Review)), dash(key), p.Author, p.Title)
	}
	return tw.Flush()
}

func (c *cli) printPR(data json.RawMessage) error {
	var p struct {
		URL       string  `json:"url"`
		Head      string  `json:"head"`
		Base      string  `json:"base"`
		Review    string  `json:"review"`
		Author    string  `json:"author"`
		Key       *string `json:"key"`
		Additions int     `json:"additions"`
		Deletions int     `json:"deletions"`
		Labels    []string
		Body      string
		Runs      []struct {
			Workflow   string `json:"workflow"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		}
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	key := ""
	if p.Key != nil {
		key = *p.Key
	}
	fmt.Fprintf(c.out, "%s\nAuthor: %s. Item: %s. Review: %s.\nBranch: %s into %s. Size: +%d -%d.\n",
		p.URL, p.Author, dash(key), dash(strings.ToLower(p.Review)), p.Head, p.Base, p.Additions, p.Deletions)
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

func init() {
	addFamily(family{name: "pr", order: 350, usage: prHelp, run: (*cli).pr})
}
