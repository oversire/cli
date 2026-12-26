package work

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

type intakeFound struct {
	s   Snap
	hit IntakeHit
}

func (r *Reads) intake(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project string `json:"project"`
		Status  string `json:"status"`
		ID      string `json:"id"`
		Detail  bool   `json:"detail"`
		Limit   *int   `json:"limit"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	statuses, err := intakeStatuses(in.Status, in.ID)
	if err != nil {
		return app.Answer{}, err
	}
	projects, err := r.withIntake(ctx, in.Project)
	if err != nil {
		return app.Answer{}, err
	}
	all, err := r.intakeIn(ctx, projects, in.ID, statuses)
	if err != nil {
		return app.Answer{}, err
	}
	if in.ID != "" && len(all) == 0 {
		return app.Answer{}, app.NotAllowed("No intake item %s in %s.", in.ID, cmp.Or(in.Project, "the loaded projects"))
	}
	slices.SortStableFunc(all, func(a, b intakeFound) int { return a.hit.Item.CreatedAt.Compare(b.hit.Item.CreatedAt) })
	shown := all[:min(len(all), LimitOf(in.Limit, 50))]
	var details map[string]source.IntakeDetail
	if in.Detail {
		details = r.details(ctx, shown)
	}
	rows := make([]twork.IntakeRow, len(shown))
	for n, f := range shown {
		rows[n] = r.intakeRow(ctx, f)
		if d, ok := details[f.hit.Item.WorkItemID]; ok {
			rows[n].Body, rows[n].Labels = &d.Body, append([]string{}, d.Labels...)
		}
	}
	if in.ID != "" && in.Detail {
		r.files(ctx, shown[0], &rows[0])
	}
	summary := fmt.Sprintf("%d intake items.", len(all))
	if len(all) == 1 {
		summary = "1 intake item."
	}
	return app.Answer{Summary: summary, Data: twork.IntakeList{Items: rows, Total: len(all)}}, nil
}

// intakeStatuses gives the statuses that the args of intake.list ask for.
func intakeStatuses(status, id string) ([]source.IntakeStatus, error) {
	both := []source.IntakeStatus{source.IntakePending, source.IntakeSnoozed}
	var out []source.IntakeStatus
	switch strings.ToLower(cmp.Or(status, "pending")) {
	case "pending":
		out = []source.IntakeStatus{source.IntakePending}
	case "snoozed":
		out = []source.IntakeStatus{source.IntakeSnoozed}
	case "all":
		out = both
	default:
		return nil, app.NotAllowed("No intake status %s. Use: pending, snoozed or all.", status)
	}
	// An id with no status searches both.
	if id != "" && status == "" {
		return both, nil
	}
	return out, nil
}

// intakeIn gives the intake items of the projects, or the first item of id. The error of the only project stays.
func (r *Reads) intakeIn(ctx context.Context, projects []Snap, id string, statuses []source.IntakeStatus) ([]intakeFound, error) {
	var all []intakeFound
	for _, s := range projects {
		found, err := r.intakeOf(ctx, s, id, statuses)
		if err != nil && len(projects) == 1 && !errors.Is(err, vendors.ErrNotFound) {
			return nil, err
		}
		all = append(all, found...)
		if id != "" && len(found) > 0 {
			break
		}
	}
	return all, nil
}

// intakeRow is the row of an item, with no details.
func (r *Reads) intakeRow(ctx context.Context, f intakeFound) twork.IntakeRow {
	i := f.hit.Item
	row := twork.IntakeRow{Project: f.s.Summary.Identifier, Tracker: r.b.o.Vendors.Name(f.s.Summary.Ref.Account.Provider),
		ID: i.ID, WorkItemID: i.WorkItemID, Title: i.Name, CreatedAt: Stamp(i.CreatedAt),
		Status: string(cmp.Or(i.Status, source.IntakePending)), Key: f.hit.Key, Priority: i.Priority, Author: i.Author,
		Source: i.Source, SnoozedUntil: Stamp(i.SnoozedUntil), Enhance: r.enhanceState(cmp.Or(f.hit.Key, i.ID)),
		Session: r.session(f.hit.Key)}
	if t, err := r.b.triager(ctx, f.s); err == nil {
		row.URL = t.IntakeURL(f.s.Summary.Ref)
	}
	return row
}

// withIntake gives the named project, or all projects whose tracker has an intake.
func (r *Reads) withIntake(ctx context.Context, name string) ([]Snap, error) {
	projects, err := r.projects(name)
	if err != nil {
		return nil, err
	}
	var out []Snap
	var names []string
	for _, s := range projects {
		_, err := r.b.triager(ctx, s)
		if err != nil && name != "" {
			return nil, err
		}
		if err == nil {
			out = append(out, s)
		}
		if n := r.b.o.Vendors.Name(s.Summary.Ref.Account.Provider); !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if len(out) == 0 {
		return nil, app.NotAllowed("%s has no intake.", cmp.Or(strings.Join(names, " or "), "your tracker"))
	}
	return out, nil
}

// intakeOf gives the intake items of a project with one of the statuses, or the one item of id.
func (r *Reads) intakeOf(ctx context.Context, s Snap, id string, statuses []source.IntakeStatus) ([]intakeFound, error) {
	wanted := func(i source.IntakeItem) bool {
		return slices.Contains(statuses, cmp.Or(i.Status, source.IntakePending))
	}
	if id != "" {
		hit, err := r.b.FindIntake(ctx, s, id)
		if err != nil || !wanted(hit.Item) {
			return nil, err
		}
		return []intakeFound{{s, hit}}, nil
	}
	t, err := r.b.triager(ctx, s)
	if err != nil {
		return nil, err
	}
	// The pending items are loaded.
	items := s.Intake
	if !slices.Equal(statuses, []source.IntakeStatus{source.IntakePending}) {
		if items, err = t.Intake(vendors.WithUser(ctx), s.Summary.Ref, statuses...); err != nil {
			return nil, err
		}
	} else if items == nil {
		return nil, vendors.Unsupported(source.CapIntake)
	}
	r.b.loadNumbers(ctx, t, s, items)
	out := make([]intakeFound, len(items))
	for n, i := range items {
		out[n] = intakeFound{s, IntakeHit{Item: i, Key: r.b.intakeKey(s, i.WorkItemID)}}
	}
	return out, nil
}

// details reads the bodies and labels by work item id. An item that the tracker cannot read is left out.
func (r *Reads) details(ctx context.Context, shown []intakeFound) map[string]source.IntakeDetail {
	ctx = vendors.WithUser(ctx)
	byProject := map[string][]intakeFound{}
	for _, f := range shown {
		key := f.s.Summary.Ref.StoreKey()
		byProject[key] = append(byProject[key], f)
	}
	out := map[string]source.IntakeDetail{}
	for _, found := range byProject {
		s := found[0].s
		t, err := r.b.triager(ctx, s)
		if err != nil {
			continue
		}
		// One listing gives most details. One item needs one call with no listing.
		if len(found) > 1 {
			if listed, err := t.IntakeDetails(ctx, s.Summary.Ref); err == nil {
				for id, d := range listed {
					out[id] = d
				}
			}
		}
		calls := 0
		for _, f := range found {
			if _, ok := out[f.hit.Item.WorkItemID]; ok || calls == detailCap {
				continue
			}
			calls++
			if d, err := t.IntakeDetail(ctx, s.Summary.Ref, f.hit.Item); err == nil {
				out[f.hit.Item.WorkItemID] = d
			}
		}
	}
	return out
}

// files adds the attachments and the pictures of the body of one item.
func (r *Reads) files(ctx context.Context, f intakeFound, row *twork.IntakeRow) {
	t, err := r.b.Tracker(ctx, f.s.Summary.Ref.Account)
	if err != nil {
		return
	}
	ref := session.ItemRef{Project: f.s.Summary.Ref, ID: f.hit.Item.WorkItemID, Key: f.hit.Key, URL: row.URL}
	if reader, ok := t.(source.AttachmentReader); ok {
		row.Attachments = attachments(vendors.WithUser(ctx), reader, ref, func(string) {})
	}
	if row.Body == nil {
		return
	}
	for _, id := range pictureIDs(t, *row.Body, nil) {
		if row.Images == nil {
			row.Images = map[string]string{}
		}
		row.Images[id] = imagePath + id + "?project=" + f.s.Summary.Identifier + "&intake=" + f.hit.Item.ID
	}
}

// enhanceState reads the state of the Enhance record of an item or of an intake item.
func (r *Reads) enhanceState(subject string) string {
	rec, ok, err := fleet.NewCollection[ai.AIOutput](r.b.o.Store, "ai-outputs", r.b.o.Machine).Get("enhance-review:" + subject)
	var body struct{ State string }
	if err != nil || !ok || json.Unmarshal(rec.Body, &body) != nil {
		return ""
	}
	return body.State
}

// session gives the live session that works on the item. An Enhance session does not.
func (r *Reads) session(key string) string {
	if r.b.o.Sessions == nil || key == "" {
		return ""
	}
	for _, s := range r.b.o.Sessions() {
		if session.Live(s) && !strings.HasPrefix(s.Key, "enhance:") && session.HasItem(s, strings.ToUpper(key)) {
			return s.ID
		}
	}
	return ""
}
