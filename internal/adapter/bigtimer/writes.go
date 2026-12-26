package bigtimer

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// The server refuses an unknown key, so each body has only its own keys. A nil value is null and clears.
type body map[string]any

// set adds a value that is not empty.
func (b body) set(key, value string) {
	if value != "" {
		b[key] = value
	}
}

// patch adds a value of a patch: nil stays, "" clears.
func (b body) patch(key string, value *string) {
	switch {
	case value == nil:
	case *value == "":
		b[key] = nil
	default:
		b[key] = *value
	}
}

func (t *tracker) post(ctx context.Context, path string, in, out any) error {
	return t.c.call(ctx, http.MethodPost, path, nil, in, out)
}

func (t *tracker) patch(ctx context.Context, id string, in body) error {
	return t.c.call(ctx, http.MethodPatch, issuePath(id), nil, in, nil)
}

// assign sets the one assignee. "" removes it.
func (t *tracker) assign(ctx context.Context, id, member string, out any) error {
	in := body{}
	in.patch("member", &member)
	return t.post(ctx, issuePath(id)+"/assign", in, out)
}

// AssignMe makes the user of the token the one assignee.
func (t *tracker) AssignMe(ctx context.Context, i vendors.ItemRef) error {
	me, err := t.Probe(ctx)
	if err != nil {
		return err
	}
	r, err := t.row(ctx, i.ID)
	if err != nil || r.Assignee == me.Person.ID {
		return err
	}
	return t.assign(ctx, i.ID, me.Person.ID, nil)
}

func size(estimate string) (string, error) {
	s := strings.ToUpper(strings.TrimSpace(estimate))
	if !slices.Contains([]string{"S", "M", "L", "XL"}, s) {
		return "", vendors.Vendor("validation", "Big Timer sizes: S, M, L, XL.")
	}
	return s, nil
}

func (t *tracker) Create(ctx context.Context, p vendors.ProjectRef, d source.ItemDraft) (vendors.ItemRef, error) {
	if d.Priority != "" {
		return vendors.ItemRef{}, vendors.Unsupported(source.CapPriority)
	}
	if len(d.Labels) > 0 {
		return vendors.ItemRef{}, vendors.Unsupported(source.CapLabels)
	}
	in := body{"project_uuid": p.ID, "title": d.Title}
	in.set("details", d.BodyMarkdown)
	in.set("status", d.Status)
	in.set("parent_uuid", d.Parent)
	in.set("start_date", d.StartDate)
	in.set("due_date", d.DueDate)
	if d.Estimate != "" {
		s, err := size(d.Estimate)
		if err != nil {
			return vendors.ItemRef{}, err
		}
		in["size"] = s
	}
	var r issue
	if err := t.post(ctx, "/v1/issues", in, &r); err != nil {
		return vendors.ItemRef{}, err
	}
	t.remember(r)
	return vendors.ItemRef{Project: p, ID: r.UUID, Key: r.Key, URL: itemURL(r.Key)}, nil
}

// Update sends the patch, then the assignee. The two writes are not atomic.
func (t *tracker) Update(ctx context.Context, i vendors.ItemRef, p source.ItemPatch) error {
	if p.Priority != nil {
		return vendors.Unsupported(source.CapPriority)
	}
	if p.Labels != nil {
		return vendors.Unsupported(source.CapLabels)
	}
	in := body{}
	if p.Title != nil {
		in["title"] = *p.Title
	}
	if p.Status != nil {
		in["status"] = *p.Status
	}
	if p.Parent != nil {
		in["parent_uuid"] = *p.Parent // "" removes the parent
	}
	in.patch("details", p.BodyMarkdown)
	in.patch("start_date", p.StartDate)
	in.patch("due_date", p.DueDate)
	if e := p.Estimate; e != nil {
		if *e != "" {
			s, err := size(*e)
			if err != nil {
				return err
			}
			e = &s
		}
		in.patch("size", e)
	}
	if len(in) > 0 {
		if err := t.patch(ctx, i.ID, in); err != nil {
			return err
		}
	}
	if p.Assignees == nil {
		return nil
	}
	var first string
	if len(p.Assignees) > 0 {
		first = p.Assignees[0]
	}
	return t.assign(ctx, i.ID, first, nil)
}

func (t *tracker) Comment(ctx context.Context, i vendors.ItemRef, markdown string) error {
	return t.post(ctx, issuePath(i.ID)+"/comments", body{"body": markdown}, nil)
}

var serverKinds = map[source.RelationKind]string{ //nolint:gochecknoglobals // a fixed table that no code changes
	source.RelBlockedBy: "blocked_by", source.RelBlocks: "blocks", source.RelRelatesTo: "relates", source.RelDuplicate: "duplicate_of",
}

// Relate adds first, then removes each link to the other item with a matching kind.
func (t *tracker) Relate(ctx context.Context, i vendors.ItemRef, p source.RelationPatch) error {
	for _, r := range slices.Concat(p.Add, p.Remove) {
		if serverKinds[r.Kind] == "" {
			return vendors.Unsupported(source.CapRelations)
		}
	}
	for _, r := range p.Add {
		if err := t.post(ctx, issuePath(i.ID)+"/relations", body{"kind": serverKinds[r.Kind], "issue": r.Item.ID}, nil); err != nil {
			return err
		}
	}
	if len(p.Remove) == 0 {
		return nil
	}
	links, err := t.linksOf(ctx, i.ID)
	if err != nil {
		return err
	}
	done := map[string]bool{}
	for _, r := range p.Remove {
		for _, l := range links {
			// A duplicate matches both directions.
			if l.Issue.UUID != r.Item.ID || relationKinds[l.Kind] != r.Kind || done[l.UUID] {
				continue
			}
			done[l.UUID] = true
			err := t.c.call(ctx, http.MethodDelete, issuePath(i.ID)+"/relations/"+l.UUID, nil, nil, nil)
			if err != nil && !errors.Is(err, vendors.ErrNotFound) {
				return err
			}
		}
	}
	return nil
}

var epicStatuses = map[source.EpicState]string{ //nolint:gochecknoglobals // a fixed table that no code changes
	source.EpicPlanned: "open", source.EpicActive: "in_progress", source.EpicPaused: "blocked",
	source.EpicDone: "done", source.EpicCanceled: "cancelled",
}

// date is the reverse of day: "" for a zero time.
func date(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.In(time.Local).Format(time.DateOnly)
}

func (t *tracker) CreateEpic(ctx context.Context, p vendors.ProjectRef, d source.EpicDraft) (source.Epic, error) {
	in := body{"project_uuid": p.ID, "title": d.Title, "kind": "epic", "status": epicStatuses[cmp.Or(d.State, source.EpicPlanned)]}
	in.set("details", d.Goal)
	in.set("start_date", date(d.StartDate))
	in.set("due_date", date(d.TargetDate))
	var r issue
	if err := t.post(ctx, "/v1/issues", in, &r); err != nil {
		return source.Epic{}, err
	}
	if d.Lead != "" {
		if err := t.assign(ctx, r.UUID, d.Lead, &r); err != nil {
			return source.Epic{}, err
		}
	}
	t.remember(r)
	return epic(r, p), nil
}

// UpdateEpic sends the patch, then the lead. The two writes are not atomic.
func (t *tracker) UpdateEpic(ctx context.Context, e source.Epic, p source.EpicPatch) (source.Epic, error) {
	in := body{}
	if p.Title != nil {
		in["title"] = *p.Title
	}
	in.patch("details", p.Goal)
	if p.State != nil {
		in["status"] = epicStatuses[*p.State]
	}
	for key, at := range map[string]*time.Time{"start_date": p.StartDate, "due_date": p.TargetDate} {
		if at != nil {
			s := date(*at)
			in.patch(key, &s)
		}
	}
	if len(in) > 0 {
		if err := t.patch(ctx, e.ID, in); err != nil {
			return source.Epic{}, err
		}
	}
	if p.Lead != nil {
		if err := t.assign(ctx, e.ID, *p.Lead, nil); err != nil {
			return source.Epic{}, err
		}
	}
	r, err := t.row(ctx, e.ID)
	if err != nil {
		return source.Epic{}, err
	}
	return epic(r, e.Project), nil
}

// SetEpic: the server refuses a sub-item, which has the epic of its parent.
func (t *tracker) SetEpic(ctx context.Context, i vendors.ItemRef, epicID string) error {
	in := body{}
	in.patch("epic_uuid", &epicID)
	return t.patch(ctx, i.ID, in)
}

func (t *tracker) PostEpicUpdate(ctx context.Context, e source.Epic, h source.EpicHealth, markdown string) error {
	in := body{"body": markdown}
	in.set("health", string(h))
	return t.post(ctx, issuePath(e.ID)+"/comments", in, nil)
}
