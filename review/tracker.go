package review

// The tracker writes of a submit and of a merge (OVERSIRE-1199). The daemon of home runs them for a request that asks
// for them. A command on a member runs the same writes after its result.

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/wire"
)

// Write is one tracker write: an action of the book and its arguments.
type Write struct {
	Action string
	Args   map[string]any
}

// Apply runs each write with run. A failure does not stop the others. It gives the failures as one text, or "".
func Apply(writes []Write, run func(Write) error) string {
	var failed []string
	for _, w := range writes {
		if err := run(w); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", w.Args["key"], err))
		}
	}
	return strings.Join(failed, " ")
}

// SubmitWrites are the writes after a round: the comment with post, and todo on a plan approval. d is the review
// after the submit, and machine is its machine.
func SubmitWrites(d wire.ReviewDetail, round wire.ReviewRound, post bool, machine string) []Write {
	key, plan := d.Summary.Key, d.Summary.Kind == wire.ReviewPlan
	var out []Write
	if post {
		out = append(out, Write{"item.comment", map[string]any{"key": key, "body": roundComment(d, round, machine)}})
	}
	if plan && round.Verdict == wire.VerdictApprove {
		out = append(out, Write{"item.setStatus", map[string]any{"key": key, "status": "todo", "force": true, "subItems": true}})
	}
	return out
}

func roundComment(d wire.ReviewDetail, round wire.ReviewRound, machine string) string {
	what, verdict := "Code review", "Request changes"
	if d.Summary.Kind == wire.ReviewPlan {
		what = "Plan review"
	}
	if round.Verdict == wire.VerdictApprove {
		verdict = "Approve"
	}
	lines := []string{fmt.Sprintf("**%s round %d · %s**", what, round.N, verdict)}
	if round.Summary != "" {
		lines = append(lines, "", round.Summary)
	}
	gap := true
	for _, c := range d.Comments {
		if c.Round != round.N {
			continue
		}
		if gap {
			lines, gap = append(lines, ""), false
		}
		lines = append(lines, "- `"+place(d, c)+"`: "+strings.ReplaceAll(c.Text, "\n", " "))
	}
	return strings.Join(append(lines, "", "_OverSire review, sent by the daemon on "+machine+"._"), "\n")
}

// place names where a comment is: the plan section, or the file and its lines.
func place(d wire.ReviewDetail, c wire.ReviewComment) string {
	a := c.Anchor
	if a.IsPlan() {
		name := ""
		if d.Plan != nil {
			if i := slices.IndexFunc(d.Plan.Blocks, func(b wire.PlanBlock) bool { return b.ID == a.Block }); i >= 0 {
				name = d.Plan.Blocks[i].Heading
			}
		}
		if name == "" {
			name = c.Excerpt
		}
		if name == "" {
			name = a.Block
		}
		return "Plan section \"" + name + "\""
	}
	lines := strconv.Itoa(a.Line)
	if a.From != 0 && a.From != a.Line {
		lines = strconv.Itoa(a.From) + "-" + lines
	}
	return a.Repo + "/" + a.Path + ":" + lines
}

// MergeWrites are the writes of a merge with setDone: a comment and done for each merged group, the sub-items first.
// The parent gets done only when all its groups are merged. d is the folded review from before the merge, and items
// are the items of the request.
func MergeWrites(d wire.ReviewDetail, res wire.MergeResult, items []string, machine string) []Write {
	if !res.Merged {
		return nil
	}
	key := d.Summary.Key
	merged := []string{key}
	if len(items) > 0 {
		merged = nil
		for _, k := range items {
			merged = append(merged, strings.ToUpper(k))
		}
		slices.SortFunc(merged, keyCompare)
	}
	var out []Write
	comment := func(k string) {
		out = append(out, Write{"item.comment", map[string]any{"key": k, "body": mergeComment(d, res, k, len(items) > 0, machine)}})
	}
	done := func(k string, subItems bool) {
		out = append(out, Write{"item.setStatus", map[string]any{"key": k, "status": "done", "force": true, "subItems": subItems}})
	}
	for _, k := range merged {
		if k != key {
			comment(k)
			done(k, false)
		}
	}
	if slices.Contains(merged, key) {
		comment(key)
	}
	open := func(p wire.ReviewPart) bool { return p.MergedAt == nil && !slices.Contains(merged, p.Key) }
	if !slices.ContainsFunc(d.Summary.Parts, open) {
		done(key, true)
	}
	return out
}

// mergeComment names the repos of the group item that the merge put into their bases.
func mergeComment(d wire.ReviewDetail, res wire.MergeResult, item string, many bool, machine string) string {
	lines := []string{"**Merged locally** on " + machine + ". Not pushed."}
	for _, m := range res.Repos {
		if m.Result != wire.MergeMerged && m.Result != wire.MergeRebased || many && m.Item != item {
			continue
		}
		base := "base"
		for _, r := range d.Summary.Repos {
			if r.Name == m.Name && (r.Item == item || r.Item == "") {
				base = r.Base
				break
			}
		}
		line := "- `" + m.Name + "` into `" + base + "`"
		if m.Head != "" {
			line += " at `" + m.Head + "`"
		}
		if m.Result == wire.MergeRebased {
			line += ", after a rebase"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
