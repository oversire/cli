package plane

import (
	"cmp"
	"context"
	"maps"
	"net/url"
	"slices"
	"strconv"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const refProbes = 8 // GETs in other projects for one call

type relationKind struct {
	plane string
	kind  source.RelationKind
}

// relationKinds is sorted by both names. Plane also has start and finish kinds; OverSire drops them.
var relationKinds = []relationKind{ //nolint:gochecknoglobals // a fixed table that no code changes
	{"blocked_by", source.RelBlockedBy}, {"blocking", source.RelBlocks},
	{"duplicate", source.RelDuplicate}, {"relates_to", source.RelRelatesTo},
}

func (t *tracker) Relations(ctx context.Context, i vendors.ItemRef) ([]source.ItemRelation, error) {
	var found map[string][]ref
	if err := t.get(ctx, t.projectPath(i.Project)+"work-items/"+i.ID+"/relations/", nil, &found); err != nil {
		return nil, err
	}
	out := []source.ItemRelation{}
	probes := refProbes
	for _, k := range relationKinds {
		for _, id := range found[k.plane] {
			other, ok, err := t.find(ctx, string(id), i.Project, &probes)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, source.ItemRelation{Kind: k.kind, Item: other})
			}
		}
	}
	return out, nil
}

// Relate adds before it removes. Plane removes by the other item only, so a remove takes each kind between the two.
func (t *tracker) Relate(ctx context.Context, i vendors.ItemRef, p source.RelationPatch) error {
	added := map[source.RelationKind][]string{}
	for _, r := range p.Add {
		if !slices.ContainsFunc(relationKinds, func(k relationKind) bool { return k.kind == r.Kind }) {
			return vendors.Unsupported(source.CapRelations)
		}
		added[r.Kind] = append(added[r.Kind], r.Item.ID)
	}
	removed := []string{}
	for _, r := range p.Remove {
		removed = append(removed, r.Item.ID)
	}
	slices.Sort(removed)
	if len(added) == 0 && len(removed) == 0 {
		return nil
	}
	defer t.dropIndex(i.Project.ID)
	path := t.projectPath(i.Project) + "work-items/" + i.ID + "/relations/"
	for _, k := range relationKinds {
		if ids := added[k.kind]; len(ids) > 0 {
			if err := t.post(ctx, path, map[string]any{"relation_type": k.plane, "issues": ids}, nil); err != nil {
				return err
			}
		}
	}
	for _, other := range slices.Compact(removed) {
		if err := t.post(ctx, path+"remove/", map[string]string{"related_issue": other}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (t *tracker) newRef(p vendors.ProjectRef, id, key string) vendors.ItemRef {
	return vendors.ItemRef{Project: p, ID: id, Key: key, URL: t.api.itemURL(key)}
}

// keptRef finds an item in the kept refs, items and indexes.
func (t *tracker) keptRef(match func(id, key string) bool) (vendors.ItemRef, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, r := range t.refs {
		if match(id, r.Key) {
			return r, true
		}
	}
	for pid, s := range t.projects {
		p := vendors.ProjectRef{Account: t.account, ID: pid, Key: s.identifier}
		for id, i := range s.items {
			if match(id, i.Key) {
				return t.newRef(p, id, i.Key), true
			}
		}
		for _, stub := range s.index.value {
			if stub.Key != "" && match(stub.ID, stub.Key) {
				return t.newRef(p, stub.ID, stub.Key), true
			}
		}
	}
	return vendors.ItemRef{}, false
}

func (t *tracker) keepRef(r vendors.ItemRef) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refs[r.ID] = r
	delete(t.misses, r.ID)
}

// probe asks one project for an item. An item that Plane has no page for gives false.
func (t *tracker) probe(ctx context.Context, p vendors.ProjectRef, id string) (vendors.ItemRef, bool, error) {
	var r struct {
		Sequence int `json:"sequence_id"`
	}
	err := t.get(ctx, t.projectPath(p)+"work-items/"+id+"/", url.Values{"fields": {"id,sequence_id"}}, &r)
	switch {
	case gone(err):
		return vendors.ItemRef{}, false, nil
	case err != nil:
		return vendors.ItemRef{}, false, err
	case r.Sequence == 0:
		return vendors.ItemRef{}, false, nil
	}
	identifier, err := t.identifier(ctx, p)
	if err != nil {
		return vendors.ItemRef{}, false, err
	}
	p.Key = identifier
	out := t.newRef(p, id, identifier+"-"+strconv.Itoa(r.Sequence))
	t.keepRef(out)
	return out, true, nil
}

// find gives the ref of a related item: kept, else from the project near, else from the other projects.
func (t *tracker) find(ctx context.Context, id string, near vendors.ProjectRef, probes *int) (vendors.ItemRef, bool, error) {
	if r, ok := t.keptRef(func(other, _ string) bool { return other == id }); ok {
		if r.Project.ID == near.ID {
			r.Project = near
		}
		return r, true, nil
	}
	t.mu.Lock()
	missed := t.misses[id]
	t.mu.Unlock()
	if t.fresh(missed, missAge) {
		return vendors.ItemRef{}, false, nil
	}
	if r, ok, err := t.probe(ctx, near, id); ok || err != nil {
		return r, ok, err
	}
	others, all, err := t.otherProjects(ctx, near.ID)
	if err != nil {
		return vendors.ItemRef{}, false, err
	}
	for _, p := range others {
		if *probes == 0 {
			return vendors.ItemRef{}, false, nil
		}
		*probes--
		if r, ok, err := t.probe(ctx, p, id); ok || err != nil {
			return r, ok, err
		}
	}
	if all {
		t.mu.Lock()
		t.misses[id] = t.env.Now()
		t.mu.Unlock()
	}
	return vendors.ItemRef{}, false, nil
}

// listProjects reads the projects one time. It tells if the list is there. Only a rate limit fails.
func (t *tracker) listProjects(ctx context.Context) (bool, error) {
	t.mu.Lock()
	listed := t.listed
	t.mu.Unlock()
	if listed {
		return true, nil
	}
	_, err := t.Projects(ctx)
	if err != nil && stops(ctx, err) {
		return false, err
	}
	return err == nil, nil
}

// otherProjects gives the projects but skip, those with no index first.
func (t *tracker) otherProjects(ctx context.Context, skip string) ([]vendors.ProjectRef, bool, error) {
	all, err := t.listProjects(ctx)
	if err != nil {
		return nil, false, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	indexed := func(id string) int {
		if t.projects[id].index.at.IsZero() {
			return 0
		}
		return 1
	}
	ids := slices.SortedFunc(maps.Keys(t.projects), func(a, b string) int {
		return cmp.Or(cmp.Compare(indexed(a), indexed(b)), cmp.Compare(t.projects[a].identifier, t.projects[b].identifier))
	})
	out := []vendors.ProjectRef{}
	for _, pid := range ids {
		if pid != skip && t.projects[pid].identifier != "" {
			out = append(out, vendors.ProjectRef{Account: t.account, ID: pid, Key: t.projects[pid].identifier})
		}
	}
	return out, all, nil
}
