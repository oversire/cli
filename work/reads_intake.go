package work

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

type intakeFound struct {
	s   Snap
	hit IntakeHit
}

func (r *Reads) intake(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project string `json:"project"`
		Status  string `json:"status"`
		ID      string `json:"id"`
		Detail  bool   `json:"detail"`
		Limit   *int   `json:"limit"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	var statuses []provider.IntakeStatus
	switch strings.ToLower(cmp.Or(in.Status, "pending")) {
	case "pending":
		statuses = []provider.IntakeStatus{provider.IntakePending}
	case "snoozed":
		statuses = []provider.IntakeStatus{provider.IntakeSnoozed}
	case "all":
		statuses = []provider.IntakeStatus{provider.IntakePending, provider.IntakeSnoozed}
	default:
		return action.Answer{}, action.NotAllowed("No intake status %s. Use: pending, snoozed or all.", in.Status)
	}
	// An id with no status searches both.
	if in.ID != "" && in.Status == "" {
		statuses = []provider.IntakeStatus{provider.IntakePending, provider.IntakeSnoozed}
	}
	projects, err := r.withIntake(ctx, in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	var all []intakeFound
	for _, s := range projects {
		found, err := r.intakeOf(ctx, s, in.ID, statuses)
		if err != nil && len(projects) == 1 && !errors.Is(err, provider.ErrNotFound) {
			return action.Answer{}, err
		}
		all = append(all, found...)
		if in.ID != "" && len(found) > 0 {
			break
		}
	}
	if in.ID != "" && len(all) == 0 {
		return action.Answer{}, action.NotAllowed("No intake item %s in %s.", in.ID, cmp.Or(in.Project, "the loaded projects"))
	}
	slices.SortStableFunc(all, func(a, b intakeFound) int { return a.hit.Item.CreatedAt.Compare(b.hit.Item.CreatedAt) })
	shown := all[:min(len(all), limitOf(in.Limit, 50))]
	var details map[string]provider.IntakeDetail
	if in.Detail {
		details = r.details(ctx, shown)
	}
	rows := make([]wire.IntakeRow, len(shown))
	for n, f := range shown {
		i := f.hit.Item
		rows[n] = wire.IntakeRow{Project: f.s.Summary.Identifier, Tracker: r.b.o.Vendors.Name(f.s.Summary.Ref.Account.Provider),
			ID: i.ID, WorkItemID: i.WorkItemID, Title: i.Name, CreatedAt: stamp(i.CreatedAt),
			Status: string(cmp.Or(i.Status, provider.IntakePending)), Key: f.hit.Key, Priority: i.Priority, Author: i.Author,
			Source: i.Source, SnoozedUntil: stamp(i.SnoozedUntil), Enhance: r.enhanceState(cmp.Or(f.hit.Key, i.ID)),
			Session: r.session(f.hit.Key)}
		if t, err := r.b.triager(ctx, f.s); err == nil {
			rows[n].URL = t.IntakeURL(f.s.Summary.Ref)
		}
		if d, ok := details[i.WorkItemID]; ok {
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
	return action.Answer{Summary: summary, Data: wire.IntakeList{Items: rows, Total: len(all)}}, nil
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
		return nil, action.NotAllowed("%s has no intake.", cmp.Or(strings.Join(names, " or "), "your tracker"))
	}
	return out, nil
}

// intakeOf gives the intake items of a project with one of the statuses, or the one item of id.
func (r *Reads) intakeOf(ctx context.Context, s Snap, id string, statuses []provider.IntakeStatus) ([]intakeFound, error) {
	wanted := func(i provider.IntakeItem) bool {
		return slices.Contains(statuses, cmp.Or(i.Status, provider.IntakePending))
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
	if !slices.Equal(statuses, []provider.IntakeStatus{provider.IntakePending}) {
		if items, err = t.Intake(provider.WithUser(ctx), s.Summary.Ref, statuses...); err != nil {
			return nil, err
		}
	} else if items == nil {
		return nil, provider.Unsupported(provider.CapIntake)
	}
	r.b.loadNumbers(ctx, t, s, items)
	out := make([]intakeFound, len(items))
	for n, i := range items {
		out[n] = intakeFound{s, IntakeHit{Item: i, Key: r.b.intakeKey(s, i.WorkItemID)}}
	}
	return out, nil
}

// details reads the bodies and labels by work item id. An item that the tracker cannot read is left out.
func (r *Reads) details(ctx context.Context, shown []intakeFound) map[string]provider.IntakeDetail {
	ctx = provider.WithUser(ctx)
	byProject := map[string][]intakeFound{}
	for _, f := range shown {
		key := f.s.Summary.Ref.StoreKey()
		byProject[key] = append(byProject[key], f)
	}
	out := map[string]provider.IntakeDetail{}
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
func (r *Reads) files(ctx context.Context, f intakeFound, row *wire.IntakeRow) {
	t, err := r.b.Tracker(ctx, f.s.Summary.Ref.Account)
	if err != nil {
		return
	}
	ref := wire.ItemRef{Project: f.s.Summary.Ref, ID: f.hit.Item.WorkItemID, Key: f.hit.Key, URL: row.URL}
	if reader, ok := t.(provider.AttachmentReader); ok {
		row.Attachments = attachments(provider.WithUser(ctx), reader, ref, func(string) {})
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
	rec, ok, err := fleet.NewCollection[wire.AIOutput](r.b.o.Store, "ai-outputs", r.b.o.Machine).Get("enhance-review:" + subject)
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
		if ticket.Live(s) && !strings.HasPrefix(s.Key, "enhance:") && ticket.HasItem(s, strings.ToUpper(key)) {
			return s.ID
		}
	}
	return ""
}
