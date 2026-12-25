package main

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/aijobs"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/launch"
	"github.com/oversire/cli/needs"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/server"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// needsServe is what Needs you reads (OVERSIRE-1304).
type needsServe struct {
	machine string
	acts    *action.Book
	runs    *runbook.Runs
	starts  *launch.Desk
	keyOf   func(wire.DaemonSession) string
	places  *events.Resolver
	status  *aijobs.Status
	board   *work.Board
	feed    *docs.Book
	plan    func() poll.Plan
	oplog   *homestore.OpLog
	device  func() string
	log     *slog.Logger
}

func (d needsServe) book() *needs.Book {
	return needs.NewBook(needs.Sources{Machine: d.machine,
		Questions: d.questions,
		Runbooks:  func(ctx context.Context) []wire.RunbookRun { return d.runs.All(ctx).Runs },
		Sessions:  d.sessions,
		KeyOf:     d.sessionKey,
		Statuses:  d.status.Records,
		Decided:   d.status.Decided,
		AIReads:   d.status.Active,
		Item: func(key string) (needs.Item, bool) {
			it, err := d.board.Item(key)
			if err != nil {
				return needs.Item{}, false
			}
			return needs.Item{Ref: it.Ref(), Title: it.Item.Title, Status: d.board.Category(it)}, true
		},
		Parents: d.parents,
		Repos:   d.repos,
		Ignored: d.ignored,
		User: func() string {
			c, _ := d.feed.Catalog()
			return c.Repos.User
		},
		Mentions: d.mentions,
		Snoozes:  homestore.NewCollection[wire.Snooze](d.oplog, "snoozes", d.device),
	}, time.Now)
}

// sessions gives the sessions of all machines.
func (d needsServe) sessions(ctx context.Context) (out []wire.DaemonSession) {
	for _, m := range d.starts.All(ctx) {
		out = append(out, m.Sessions...)
	}
	return out
}

func (d needsServe) sessionKey(s wire.DaemonSession) string {
	return cmp.Or(d.keyOf(s), d.places.Item(events.Hint{Branch: s.Branch}))
}

// ignored gives the failed runs that the user ignores.
func (d needsServe) ignored() map[string]wire.IgnoredFailure {
	all, err := homestore.NewCollection[wire.IgnoredFailure](d.oplog, wire.CollectionIgnored, d.device).All()
	if err != nil {
		d.log.Warn("needs: read the ignored runs", "err", err)
	}
	return all
}

// questionRows gives the open questions of all machines, as question.list does.
func (d needsServe) questionRows(ctx context.Context) []wire.QuestionRow {
	var list struct{ Questions []wire.QuestionRow }
	a, err := d.acts.Run(ctx, "question.list", action.Call{Door: action.DoorCLI})
	if err == nil {
		var raw []byte
		if raw, err = json.Marshal(a.Data); err == nil {
			err = json.Unmarshal(raw, &list)
		}
	}
	if err != nil {
		d.log.Warn("needs: read the questions", "err", err)
	}
	return list.Questions
}

func (d needsServe) questions(ctx context.Context) (out []needs.Question) {
	for _, q := range d.questionRows(ctx) {
		n := needs.Question{ID: q.ID, Permission: q.Via == wire.ViaPermission, At: q.AskedAt}
		if q.Key != nil {
			n.Key = *q.Key
		}
		if len(q.Items) > 0 {
			n.Text = q.Items[0].Text
		}
		if rest, ok := strings.CutPrefix(q.ID, "daemon:"); ok {
			n.Machine, _, _ = strings.Cut(rest, ":")
		}
		out = append(out, n)
	}
	return out
}

func (d needsServe) projects() []work.Snap {
	all, err := d.board.Projects()
	if err != nil {
		d.log.Warn("needs: read the projects", "err", err)
	}
	return all
}

func (d needsServe) parents() (out []needs.Parent) {
	for _, s := range d.projects() {
		below := s.OpenBelow()
		for _, i := range s.Items {
			if below[i.ID] && s.Closed(i.StatusOptionID) {
				out = append(out, needs.Parent{Key: i.Key, Title: i.Title, Open: len(s.OpenDescendants(i.ID)), At: i.ActivityAt})
			}
		}
	}
	return out
}

func (d needsServe) repos() (out []needs.Repo) {
	plan := d.plan()
	for _, repo := range plan.Repos {
		runs, _ := d.feed.Runs(repo.Path)
		prs, _ := d.feed.Changes(repo.Path)
		links := plan.Links
		links.Changes = map[string][]provider.ChangeRequest{repo.Path: prs}
		out = append(out, needs.Repo{Path: repo.Path, Runs: runs, PRs: prs,
			ItemOf: func(r wire.CIRun) string { return links.OfRun(repo.Path, r) }})
	}
	return out
}

func (d needsServe) mentions() (out []needs.Mention) {
	all, err := d.feed.Activity("", time.Time{})
	if err != nil {
		d.log.Warn("needs: read the activity", "err", err)
	}
	items := map[string]provider.Item{}
	for _, s := range d.projects() {
		for _, i := range s.Items {
			items[s.Summary.Ref.StoreKey()+"|"+i.ID] = i
		}
	}
	for _, e := range all {
		if i, ok := items[e.ProjectKey+"|"+e.ItemID]; ok && e.Change.Kind == "mention" {
			out = append(out, needs.Mention{Key: i.Key, Title: i.Title, At: e.At})
		}
	}
	return out
}

// onMember lets a call about a row of a different machine reach that machine with ?machine=.
func onMember(members server.Members, routes []server.Route, patterns ...string) []server.Route {
	for i, r := range routes {
		if slices.Contains(patterns, r.Pattern) {
			routes[i].Handle = server.OnMember(members, 30*time.Second, r.Handle)
		}
	}
	return routes
}
