package needs

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

// actions runs an action of the daemon. question.list gives the open questions of all machines.
type actions interface {
	Run(ctx context.Context, id string, c app.Call) (app.Answer, error)
}

// runbooks reads the runbook runs of all machines.
type runbooks interface {
	All(ctx context.Context) runbook.GroupRuns
}

// desk reads the sessions of all machines.
type desk interface {
	All(ctx context.Context) []launch.MachineSessions
}

// places gives the item of a place in a repository, or "".
type places interface{ Item(h event.Hint) string }

// status reads the records of the status job.
type status interface {
	Records() []aijobs.Record
	Decided(ctx context.Context, r aijobs.Record) bool
	Active() bool
}

// board reads the loaded items.
type board interface {
	Item(key string) (work.Item, error)
	Category(i work.Item) source.StatusCategory
	Projects() ([]work.Snap, error)
}

// feed reads the loaded CI runs, pull requests and activity.
type feed interface {
	Catalog() (poll.Catalog, bool)
	Runs(repo string) ([]checks.CIRun, bool)
	Changes(repo string) ([]code.ChangeRequest, bool)
	Activity(prefix string, since time.Time) ([]source.ActivityEntry, error)
}

// Reads are the parts of the daemon that the rows come from.
type Reads struct {
	Machine  string // this machine
	Actions  actions
	Runbooks runbooks
	Desk     desk
	KeyOf    func(session.DaemonSession) string // the key of the session book, or ""
	Places   places
	Status   status
	Board    board
	Feed     feed
	Plan     func() poll.Plan
	Records  *fleet.Records
	Device   func() string
	Log      *slog.Logger
}

// Book gives the list of these parts.
func (r *Reads) Book() *Book {
	return NewBook(Sources{Machine: r.Machine,
		Questions: r.questions,
		Runbooks:  func(ctx context.Context) []runbook.RunbookRun { return r.Runbooks.All(ctx).Runs },
		Sessions:  r.Sessions,
		KeyOf:     r.SessionKey,
		Statuses:  r.Status.Records,
		Decided:   r.Status.Decided,
		AIReads:   r.Status.Active,
		Item: func(key string) (Item, bool) {
			it, err := r.Board.Item(key)
			if err != nil {
				return Item{}, false
			}
			return Item{Ref: it.Ref(), Title: it.Item.Title, Status: r.Board.Category(it)}, true
		},
		Parents: r.parents,
		Repos:   r.repos,
		Ignored: r.Ignored,
		User: func() string {
			c, _ := r.Feed.Catalog()
			return c.Repos.User
		},
		Mentions: r.mentions,
		Snoozes:  fleet.NewCollection[work.Snooze](r.Records, "snoozes", r.Device),
	}, time.Now)
}

// Sessions gives the sessions of all machines.
func (r *Reads) Sessions(ctx context.Context) (out []session.DaemonSession) {
	for _, m := range r.Desk.All(ctx) {
		out = append(out, m.Sessions...)
	}
	return out
}

// SessionKey gives the item key of a session, or "".
func (r *Reads) SessionKey(s session.DaemonSession) string {
	return cmp.Or(r.KeyOf(s), r.Places.Item(event.Hint{Branch: s.Branch}))
}

// Ignored gives the failed runs that the user ignores.
func (r *Reads) Ignored() map[string]checks.IgnoredFailure {
	all, err := fleet.NewCollection[checks.IgnoredFailure](r.Records, checks.CollectionIgnored, r.Device).All()
	if err != nil {
		r.Log.Warn("needs: read the ignored runs", "err", err)
	}
	return all
}

// QuestionRows gives the open questions of all machines, as question.list does.
func (r *Reads) QuestionRows(ctx context.Context) []session.QuestionRow {
	var list struct{ Questions []session.QuestionRow }
	a, err := r.Actions.Run(ctx, "question.list", app.Call{})
	if err == nil {
		var raw []byte
		if raw, err = json.Marshal(a.Data); err == nil {
			err = json.Unmarshal(raw, &list)
		}
	}
	if err != nil {
		r.Log.Warn("needs: read the questions", "err", err) //nolint:sloglint // the line stays as it was
	}
	return list.Questions
}

func (r *Reads) questions(ctx context.Context) (out []Question) {
	for _, q := range r.QuestionRows(ctx) {
		n := Question{ID: q.ID, Permission: q.Via == session.ViaPermission, At: q.AskedAt}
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

// Projects gives the loaded projects.
func (r *Reads) Projects() []work.Snap {
	all, err := r.Board.Projects()
	if err != nil {
		r.Log.Warn("needs: read the projects", "err", err)
	}
	return all
}

func (r *Reads) parents() (out []Parent) {
	for _, s := range r.Projects() {
		below := s.OpenBelow()
		for _, i := range s.Items {
			if below[i.ID] && s.Closed(i.StatusOptionID) {
				out = append(out, Parent{Key: i.Key, Title: i.Title, Open: len(s.OpenDescendants(i.ID)), At: i.ActivityAt})
			}
		}
	}
	return out
}

func (r *Reads) repos() (out []Repo) {
	plan := r.Plan()
	for _, repo := range plan.Repos {
		runs, _ := r.Feed.Runs(repo.Path)
		prs, _ := r.Feed.Changes(repo.Path)
		links := plan.Links
		links.Changes = map[string][]code.ChangeRequest{repo.Path: prs}
		out = append(out, Repo{Path: repo.Path, Runs: runs, PRs: prs,
			ItemOf: func(run checks.CIRun) string { return links.OfRun(repo.Path, run.Linked()) }})
	}
	return out
}

func (r *Reads) mentions() (out []Mention) {
	all, err := r.Feed.Activity("", time.Time{})
	if err != nil {
		r.Log.Warn("needs: read the activity", "err", err)
	}
	items := map[string]source.Item{}
	for _, s := range r.Projects() {
		for _, i := range s.Items {
			items[s.Summary.Ref.StoreKey()+"|"+i.ID] = i
		}
	}
	for _, e := range all {
		if i, ok := items[e.ProjectKey+"|"+e.ItemID]; ok && e.Change.Kind == "mention" {
			out = append(out, Mention{Key: i.Key, Title: i.Title, At: e.At})
		}
	}
	return out
}
