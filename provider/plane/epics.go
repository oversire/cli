package plane

import (
	"cmp"
	"context"
	"math"
	"slices"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

var epicStates = map[string]provider.EpicState{
	"in-progress": provider.EpicActive, "paused": provider.EpicPaused,
	"completed": provider.EpicDone, "cancelled": provider.EpicCanceled,
}

// Epics are the Modules of Plane.
func (t *tracker) Epics(ctx context.Context, p wire.ProjectRef) ([]provider.Epic, error) {
	on, err := t.modulesEnabled(ctx, p)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, provider.Unsupported(provider.CapEpics)
	}
	out, err := t.readModules(ctx, p)
	return slices.Clone(out), err
}

// modulesEnabled reads the Modules switch of the project. An unknown state counts as on.
func (t *tracker) modulesEnabled(ctx context.Context, p wire.ProjectRef) (bool, error) {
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

// readModules gives the modules that are not archived, in the order of the board.
func (t *tracker) readModules(ctx context.Context, p wire.ProjectRef) ([]provider.Epic, error) {
	list, err := t.api.listOffset(ctx, t.api.v2()+"/projects/"+p.ID+"/modules/", nil, 100, 1000)
	if err != nil {
		return nil, err
	}
	type module struct {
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
	found, err := decodeRows[module](list)
	if err != nil {
		return nil, err
	}
	order := func(m module) float64 {
		if m.SortOrder == nil {
			return math.MaxFloat64
		}
		return *m.SortOrder
	}
	slices.SortStableFunc(found, func(a, b module) int {
		return cmp.Or(cmp.Compare(order(a), order(b)), parseTime(a.CreatedAt).Compare(parseTime(b.CreatedAt)))
	})
	out := []provider.Epic{}
	for _, m := range found {
		if m.Name == nil || m.ArchivedAt != "" {
			continue
		}
		out = append(out, provider.Epic{
			ID: string(m.ID), Title: *m.Name, Goal: m.Description,
			State: cmp.Or(epicStates[m.Status], provider.EpicPlanned), NativeState: m.Status,
			Lead: string(cmp.Or(m.LeadID, m.Lead)), StartDate: parseDay(m.StartDate), TargetDate: parseDay(m.TargetDate),
			URL: t.api.projectWeb(p.ID) + "/modules/" + string(m.ID) + "/", Project: p,
			CreatedAt: parseTime(m.CreatedAt), UpdatedAt: parseTime(m.UpdatedAt),
		})
	}
	t.with(p.ID, func(s *project) { s.modules = cached[[]provider.Epic]{out, t.env.Now()} })
	return out, nil
}
