package testmap

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// Events writes event rows. session.Writer implements it.
type Events interface {
	AddFor(ctx context.Context, s session.DaemonSession, d event.Draft)
}

// Journal writes the event rows of the changes of the maps and of the Verify settings.
type Journal struct {
	book     *Book
	events   Events
	onChange func()
	clock    func() time.Time
}

// NewJournal makes the journal of book. events and changed can be nil.
func NewJournal(book *Book, events Events, changed func(), clock func() time.Time) *Journal {
	return &Journal{book: book, events: events, onChange: changed, clock: clock}
}

// Tell tells a change that gives no row.
func (j *Journal) Tell() {
	if j.onChange != nil {
		j.onChange()
	}
}

// MapChanged writes the verify.map.changed row and tells the change.
func (j *Journal) MapChanged(ctx context.Context, m checks.TestMap, by Actor, action checks.TestMapAction, source checks.TestMapSource, ch Change, newRev bool) {
	if j.events != nil {
		id := fmt.Sprintf("testmap:%s:%d", m.Repo, m.Revision)
		if !newRev {
			id = fmt.Sprintf("testmap:%s:%s:%d", m.Repo, action, j.clock().UnixMilli())
		}
		graphs, _ := j.book.Graphs(m.Repo) // with no graphs, the count has only the units of the map
		payload, _ := json.Marshal(map[string]any{
			"repo": m.Repo, "revision": m.Revision, "action": action, "source": source,
			"suites": len(m.Suites), "units": unitCount(m, graphs), "added": nonNil(ch.Added()), "removed": nonNil(ch.Removed()),
		})
		summary := fmt.Sprintf("Test map of %s: %s", m.Repo, actionText(action, ch))
		if newRev {
			summary += fmt.Sprintf(" (rev %d)", m.Revision)
		}
		j.events.AddFor(ctx, session.DaemonSession{}, event.Draft{
			ID: id, At: j.clock(), Kind: checks.KindVerifyMapChanged, Project: by.Project, Repo: m.Repo,
			ActorType: by.Type, Actor: by.Name, Via: "verify", Summary: summary, Payload: payload,
		})
	}
	j.Tell()
}

// SettingsChanged writes a project.settings_changed row for the fields that differ. With no project, it writes no row.
func (j *Journal) SettingsChanged(ctx context.Context, project string, old, next checks.VerifyRepoSettings) {
	fields := settingsFields(old, next)
	if j.events == nil || project == "" || len(fields) == 0 {
		return
	}
	payload, _ := json.Marshal(map[string]any{"project": project, "fields": fields, "label": "Verify of " + next.Repo})
	j.events.AddFor(ctx, session.DaemonSession{}, event.Draft{
		ID: fmt.Sprintf("verifysettings:%s:%d", next.Repo, j.clock().UnixMilli()), At: j.clock(), Kind: "project.settings_changed",
		Project: project, Repo: next.Repo, ActorType: event.ActorHuman, Via: "verify",
		Summary: fmt.Sprintf("Verify settings of %s changed: %s", next.Repo, strings.Join(fields, ", ")), Payload: payload,
	})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func actionText(a checks.TestMapAction, ch Change) string {
	switch a {
	case checks.MapCreated:
		return "made"
	case checks.MapProposed:
		return "AI draft waits"
	case checks.MapRejected:
		return "AI draft rejected"
	case checks.MapApproved:
		return "AI draft approved, " + ch.Summary()
	case checks.MapRestored:
		return "restored, " + ch.Summary()
	}
	return ch.Summary()
}

func settingsFields(a, b checks.VerifyRepoSettings) []string {
	var out []string
	eq := func(x, y any) bool {
		xa, _ := json.Marshal(x)
		ya, _ := json.Marshal(y)
		return string(xa) == string(ya)
	}
	for _, f := range []struct {
		name string
		x, y any
	}{{"verify.pushCheck", a.PushCheck, b.PushCheck}, {"verify.jobs", a.Jobs, b.Jobs}, {"verify.env", a.Env, b.Env},
		{"verify.links", a.Links, b.Links}, {"verify.runOn", a.RunOn, b.RunOn}, {"verify.prepare", a.Prepare, b.Prepare},
		{"verify.pins", a.Pins, b.Pins}, {"verify.wrappers", a.Wrappers, b.Wrappers}, {"verify.os", a.OS, b.OS}} {
		if !eq(f.x, f.y) {
			out = append(out, f.name)
		}
	}
	return slices.Clip(out)
}
