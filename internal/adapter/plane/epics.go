package plane

import (
	"cmp"
	"context"
	"math"
	"net/url"
	"slices"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

var epicStates = map[string]source.EpicState{ //nolint:gochecknoglobals // a fixed table that no code changes
	"planned": source.EpicPlanned, "in-progress": source.EpicActive, "paused": source.EpicPaused,
	"completed": source.EpicDone, "cancelled": source.EpicCanceled,
}

// Epics are the Modules of Plane.
func (t *tracker) Epics(ctx context.Context, p vendors.ProjectRef) ([]source.Epic, error) {
	if err := t.requireModules(ctx, p); err != nil {
		return nil, err
	}
	out, err := t.readModules(ctx, p)
	return slices.Clone(out), err
}

func (t *tracker) requireModules(ctx context.Context, p vendors.ProjectRef) error {
	on, err := t.modulesEnabled(ctx, p)
	if err == nil && !on {
		return vendors.Unsupported(source.CapEpics)
	}
	return err
}

// modulesEnabled reads the Modules switch of the project. An unknown state counts as on.
func (t *tracker) modulesEnabled(ctx context.Context, p vendors.ProjectRef) (bool, error) {
	var kept cached[bool]
	t.with(p.ID, func(s *project) { kept = s.modulesOn })
	if t.fresh(kept.at, statusAge) {
		return kept.value, nil
	}
	r, err := t.projectRow(ctx, p)
	if err != nil && stops(ctx, err) {
		return false, err
	}
	on := err != nil || r.ModuleView == nil || *r.ModuleView
	t.with(p.ID, func(s *project) { s.modulesOn = cached[bool]{on, t.env.Now()} })
	return on, nil
}

type moduleRow struct {
	ID          ref      `json:"id"`
	Name        *string  `json:"name"`
	Description string   `json:"description"`
	Status      string   `json:"status"`
	SortOrder   *float64 `json:"sort_order"`
	StartDate   string   `json:"start_date"`
	TargetDate  string   `json:"target_date"`
	LeadID      ref      `json:"lead_id"`
	Lead        ref      `json:"lead"`
	ArchivedAt  string   `json:"archived_at"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

// epic gives false for a module that is archived or has no name.
func (t *tracker) epic(p vendors.ProjectRef, m moduleRow) (source.Epic, bool) {
	if m.Name == nil || m.ArchivedAt != "" {
		return source.Epic{}, false
	}
	return source.Epic{
		ID: string(m.ID), Title: *m.Name, Goal: m.Description,
		State: cmp.Or(epicStates[m.Status], source.EpicPlanned), NativeState: m.Status,
		Lead: string(cmp.Or(m.LeadID, m.Lead)), StartDate: parseDay(m.StartDate), TargetDate: parseDay(m.TargetDate),
		URL: t.api.projectWeb(p.ID) + "/modules/" + string(m.ID) + "/", Project: p,
		CreatedAt: parseTime(m.CreatedAt), UpdatedAt: parseTime(m.UpdatedAt),
	}, true
}

// readModules gives the modules that are not archived, in the order of the board.
func (t *tracker) readModules(ctx context.Context, p vendors.ProjectRef) ([]source.Epic, error) {
	list, err := t.api.listOffset(ctx, t.modulesPath(p), nil, 100, 1000)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[moduleRow](list)
	if err != nil {
		return nil, err
	}
	order := func(m moduleRow) float64 {
		if m.SortOrder == nil {
			return math.MaxFloat64
		}
		return *m.SortOrder
	}
	slices.SortStableFunc(found, func(a, b moduleRow) int {
		return cmp.Or(cmp.Compare(order(a), order(b)), parseTime(a.CreatedAt).Compare(parseTime(b.CreatedAt)))
	})
	out := []source.Epic{}
	for _, m := range found {
		if e, ok := t.epic(p, m); ok {
			out = append(out, e)
		}
	}
	t.with(p.ID, func(s *project) { s.modules = cached[[]source.Epic]{out, t.env.Now()} })
	return out, nil
}

func (t *tracker) modulesPath(p vendors.ProjectRef) string {
	return t.api.v2() + "/projects/" + p.ID + "/modules/"
}

// dropEpics follows each write of an epic.
func (t *tracker) dropEpics(projectID string) {
	t.dropIndex(projectID)
	t.with(projectID, func(s *project) { s.modules, s.items = cached[[]source.Epic]{}, nil })
}

func planeState(s source.EpicState) string {
	for native, state := range epicStates {
		if state == s {
			return native
		}
	}
	return "planned"
}

// day is the local day of the machine, the reverse of parseDay. The zero time clears.
func day(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.In(time.Local).Format(time.DateOnly)
}

func (t *tracker) madeEpic(p vendors.ProjectRef, m moduleRow) (source.Epic, error) {
	e, ok := t.epic(p, m)
	if !ok || e.ID == "" {
		return source.Epic{}, vendors.Decoding("Plane gave no module")
	}
	return e, nil
}

func (t *tracker) CreateEpic(ctx context.Context, p vendors.ProjectRef, d source.EpicDraft) (source.Epic, error) {
	if err := t.requireModules(ctx, p); err != nil {
		return source.Epic{}, err
	}
	body := map[string]any{"name": d.Title, "status": planeState(d.State)}
	if d.Goal != "" {
		body["description"] = d.Goal
	}
	if d.Lead != "" {
		body["lead_id"] = d.Lead
	}
	for key, at := range map[string]time.Time{"start_date": d.StartDate, "target_date": d.TargetDate} {
		if !at.IsZero() {
			body[key] = day(at)
		}
	}
	defer t.dropEpics(p.ID)
	var m moduleRow
	if err := t.post(ctx, t.modulesPath(p), body, &m); err != nil {
		return source.Epic{}, err
	}
	return t.madeEpic(p, m)
}

func (t *tracker) UpdateEpic(ctx context.Context, e source.Epic, patch source.EpicPatch) (source.Epic, error) {
	if err := t.requireModules(ctx, e.Project); err != nil {
		return source.Epic{}, err
	}
	body := map[string]any{}
	if patch.Title != nil {
		body["name"] = *patch.Title
	}
	if patch.Goal != nil {
		body["description"] = *patch.Goal
	}
	if patch.State != nil {
		body["status"] = planeState(*patch.State)
	}
	if patch.Lead != nil {
		body["lead_id"] = orNull(*patch.Lead)
	}
	for key, at := range map[string]*time.Time{"start_date": patch.StartDate, "target_date": patch.TargetDate} {
		if at != nil {
			body[key] = day(*at)
		}
	}
	path := t.modulesPath(e.Project) + e.ID + "/"
	if len(body) > 0 {
		defer t.dropEpics(e.Project.ID)
		if err := t.patch(ctx, path, body); err != nil {
			return source.Epic{}, err
		}
	}
	// The answer of a PATCH is not always the full module.
	var m moduleRow
	if err := t.get(ctx, path, nil, &m); err != nil {
		return source.Epic{}, err
	}
	return t.madeEpic(e.Project, m)
}

// SetEpic adds the item to the new module before it removes the others, so a failure never leaves it with no epic.
func (t *tracker) SetEpic(ctx context.Context, i vendors.ItemRef, epicID string) error {
	p := i.Project
	if err := t.requireModules(ctx, p); err != nil {
		return err
	}
	if epicID != "" {
		modules, err := t.readModules(ctx, p)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(modules, func(e source.Epic) bool { return e.ID == epicID }) {
			return vendors.Unsupported(source.CapEpics)
		}
	}
	var r struct {
		Modules []ref `json:"module_ids"`
	}
	item := t.api.v2() + "/projects/" + p.ID + "/work-items/" + i.ID + "/"
	if err := t.get(ctx, item, url.Values{"fields": {"module_ids"}}, &r); err != nil {
		return err
	}
	defer t.dropEpics(p.ID)
	manage := func(module, action string) error {
		return t.post(ctx, t.modulesPath(p)+module+"/work-items/", map[string][]string{action: {i.ID}}, nil)
	}
	if epicID != "" && !slices.Contains(r.Modules, ref(epicID)) {
		if err := manage(epicID, "add"); err != nil {
			return err
		}
	}
	for _, module := range r.Modules {
		if string(module) != epicID {
			if err := manage(string(module), "remove"); err != nil {
				return err
			}
		}
	}
	return nil
}
