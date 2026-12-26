package code

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

// The rows of the pull requests. The ids are those of ProviderEvents.swift, so a webhook, the app and the daemon
// give the same id for the same change.

func short(sha string, n int) string { return sha[:min(len(sha), n)] }

// ChangeRows gives the rows of the pull requests of one repo. old and new are the open lists. ended holds the
// pull requests that left the open list, with their end state.
func ChangeRows(c vendors.RowContext, host, repo string, old, new, ended []ChangeRequest, item func(ChangeRequest) string) []event.Draft {
	source := host + "-pr"
	if host == "github" {
		source = "gh-pr"
	}
	var out []event.Draft
	add := func(r ChangeRequest, verb, kind, at, summary string) *event.Draft {
		p := map[string]any{"number": r.Number, "title": r.Title, "url": r.URL}
		for k, v := range map[string]string{"branch": r.HeadRefName, "base": r.BaseRefName, "headSha": short(r.HeadSHA, 12), "mergeSha": short(r.MergeSHA, 12)} {
			if v != "" {
				p[k] = v
			}
		}
		// The catalog has no provider actor for these rows. A host can leave the author out.
		actorType, actor := event.ActorHuman, cmp.Or(r.Author.Login, host)
		when, _ := time.Parse(time.RFC3339, at) // no time: the time of the read
		d := c.Draft(fmt.Sprintf("%s:%s#%d:%s", source, repo, r.Number, verb), when, kind, actorType, actor, summary, p)
		d.Item, d.Repo, d.Provider = item(r), repo, host
		out = append(out, d)
		return &out[len(out)-1]
	}
	before := map[int]ChangeRequest{}
	for _, r := range old {
		before[r.Number] = r
	}
	for _, r := range new {
		prev, seen := before[r.Number]
		switch {
		case !seen:
			add(r, "opened", "pr.opened", r.CreatedAt, fmt.Sprintf("#%d %s", r.Number, r.Title))
		case r.HeadSHA != "" && prev.HeadSHA != "" && r.HeadSHA != prev.HeadSHA:
			add(r, "updated:"+r.HeadSHA, "pr.updated", r.UpdatedAt, fmt.Sprintf("#%d new head %s", r.Number, short(r.HeadSHA, 7)))
		}
	}
	for _, r := range ended {
		switch strings.ToUpper(r.State) {
		case "MERGED":
			summary := fmt.Sprintf("#%d merged", r.Number)
			if r.MergeSHA != "" {
				summary += " as " + short(r.MergeSHA, 7)
			}
			d := add(r, "merged", "pr.merged", r.UpdatedAt, summary)
			d.ActorType, d.Actor = event.ActorProvider, host
		case "CLOSED":
			add(r, "closed", "pr.closed", r.UpdatedAt, fmt.Sprintf("#%d closed", r.Number))
		}
	}
	return out
}
