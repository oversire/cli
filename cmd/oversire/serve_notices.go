package main

import (
	"context"
	"net/http"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/agentaccount"
	"github.com/oversire/cli/automation"
	"github.com/oversire/cli/binding"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/handoff"
	"github.com/oversire/cli/launch"
	"github.com/oversire/cli/needs"
	"github.com/oversire/cli/notices"
	"github.com/oversire/cli/openin"
	"github.com/oversire/cli/pace"
	"github.com/oversire/cli/popover"
	"github.com/oversire/cli/problems"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/queue"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/snap"
	"github.com/oversire/cli/statuslight"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// noticesServe is what the notices, the status light and the popover read (OVERSIRE-1323).
type noticesServe struct {
	needsServe
	rows      *needs.Book
	srv       *server.Server
	store     *group.Store
	events    *events.Store
	settings  func() settings.Settings
	problems  *problems.Set
	state     func() wire.StateOwner
	joins     *group.Joins
	verify    *verify.Ledger
	repoRuns  func() map[string][]wire.CIRun
	flaky     *automation.Flaky
	queue     *queue.Queue
	accounts  *agentaccount.Ledger
	pace      *pace.Book
	bindings  *binding.Index
	snaps     *snap.Book
	artifacts string // the folder of the artifacts
	data      string
	run       openin.Runner
	wrap      func(http.HandlerFunc) http.HandlerFunc
}

// serveNotices adds the routes and gives the task of the notice desk.
func (d noticesServe) serveNotices() func(context.Context) error {
	needsNow := d.rows.List
	desk := notices.NewDesk(notices.Sources{
		Home:      func() bool { _, _, home := d.store.MirrorHome(); return home },
		Settings:  d.settings,
		Needs:     needsNow,
		Questions: d.questionRows,
		Item:      d.item,
		Problems:  d.problems.Open,
		Joins:     d.joins.Pending,
		Runs:      d.openVerifyRuns,
		State:     d.state,
		Flaky:     d.takesAgain,
	}, d.srv, time.Now)
	light := statuslight.NewLight(statuslight.Sources{
		Needs: needsNow, Runs: d.repoRuns, Ignored: d.ignored, Tests: d.openVerifyRuns, Limits: d.accounts.Page,
		Problem: func() int { return len(d.problems.Open()) },
		Unread: func() int {
			if !d.settings().Notices.UnreadDot {
				return 0
			}
			n, err := d.board.Unread()
			if err != nil {
				d.log.Warn("status light: read the unread items", "err", err)
			}
			return n
		},
		Shots: func() int {
			n, err := d.snaps.Waiting()
			if err != nil {
				d.log.Warn("status light: read the snap baskets", "err", err)
			}
			return n
		},
	}, d.srv, time.Now)
	d.snaps.OnChange(desk.Wake)
	desk.After(light.Update)
	d.srv.OnScreen(desk.Screen)
	d.srv.OnScreen(light.Screen)
	d.events.Subscribe(desk.Events)

	pop := popover.New(popover.Sources{
		Needs: needsNow, Runs: d.repoRuns, ItemOf: d.itemOfRun, Sessions: d.sessions, KeyOf: d.sessionKey,
		Projects: d.projects,
		Lanes: func() []wire.QueueLane {
			lanes, err := d.queue.Lanes()
			if err != nil {
				d.log.Warn("popover: read the queue", "err", err)
			}
			return lanes
		},
		Plans: func() int {
			n, err := d.queue.PlanLines()
			if err != nil {
				d.log.Warn("popover: read the plan suggestions", "err", err)
			}
			return n
		},
		Accounts: d.accounts.Page,
		Pace:     func() wire.PacePage { return d.pace.Page("") },
		Keep:     desk.Keep,
	}, time.Now)

	folders := openin.Folders{Machine: d.machine, GOOS: goruntime.GOOS, Run: d.run, Bindings: d.bindings.All,
		Session: func(ctx context.Context, id string) (wire.DaemonSession, bool) {
			all := d.sessions(ctx)
			i := slices.IndexFunc(all, func(s wire.DaemonSession) bool { return s.ID == id })
			if i < 0 {
				return wire.DaemonSession{}, false
			}
			return all[i], true
		},
		Drafts: filepath.Join(d.artifacts, "drafts"), Logs: filepath.Join(d.data, "logs")}

	d.srv.Handle(desk.Routes(d.wrap)...)
	d.srv.Handle(light.Routes(d.wrap)...)
	d.srv.Handle(pop.Routes(d.wrap)...)
	d.srv.Handle(handoff.New(time.Now).Routes()...)
	d.srv.Handle(folders.Routes()...)
	return desk.Run
}

// openVerifyRuns gives the tests that wait or run.
func (d noticesServe) openVerifyRuns(ctx context.Context) []wire.VerifyRun {
	runs, err := openVerifyRuns(ctx, d.verify)
	if err != nil {
		d.log.Warn("notices: read the tests", "err", err)
	}
	return runs
}

// takesAgain tells that the daemon runs a failed run again, so it needs no notice.
func (d noticesServe) takesAgain(repo, run string) bool {
	runs, _ := d.feed.Runs(repo)
	i := slices.IndexFunc(runs, func(r wire.CIRun) bool { return r.ID == run })
	return i >= 0 && d.flaky.Takes(repo, runs[i])
}

// itemOfRun gives the item key of a run, or "".
func (d noticesServe) itemOfRun(repo string, r wire.CIRun) string {
	links := d.plan().Links
	prs, _ := d.feed.Changes(repo)
	links.Changes = map[string][]provider.ChangeRequest{repo: prs}
	return links.OfRun(repo, r)
}

// item gives what a notice tells about an item.
func (d noticesServe) item(key string) (notices.Item, bool) {
	it, err := d.board.Item(key)
	if err != nil {
		return notices.Item{}, false
	}
	me := it.Project.Me
	_, unplanned := work.Snap{ProjectSnapshot: it.Project}.Unplanned(it.Item)
	links := d.plan().Links
	open := false
	for _, repo := range d.plan().Repos {
		prs, _ := d.feed.Changes(repo.Path)
		links.Changes = map[string][]provider.ChangeRequest{repo.Path: prs}
		open = open || slices.ContainsFunc(prs, func(c provider.ChangeRequest) bool {
			return strings.EqualFold(c.State, "open") && strings.EqualFold(links.OfChange(repo.Path, c), it.Item.Key)
		})
	}
	return notices.Item{
		Title: it.Item.Title, Project: it.Project.Summary.Title, Me: me, Mine: it.Item.Mine(me),
		Assigned:  me != "" && slices.ContainsFunc(it.Item.Assignees, func(a string) bool { return strings.EqualFold(a, me) }),
		Changes:   open,
		Startable: !unplanned && launch.SavedRoot(d.settings(), it.Project) != "",
		Done: func(status string) bool {
			i := slices.IndexFunc(it.Project.StatusOptions, func(o provider.StatusOption) bool { return strings.EqualFold(o.Name, status) })
			if i < 0 {
				return false
			}
			moved := it
			moved.Item.StatusOptionID = it.Project.StatusOptions[i].ID
			return d.board.Category(moved) == provider.StatusDone
		},
	}, true
}
