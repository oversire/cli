package plane

import (
	"cmp"
	"context"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const (
	maxIndex  = 5000
	maxTree   = 2000
	singles   = 3  // up to this many changed items load one by one
	listExtra = 10 // rows below the last wanted position
)

type itemRow struct {
	ID              ref      `json:"id"`
	Name            *string  `json:"name"`
	SequenceID      int      `json:"sequence_id"`
	ArchivedAt      string   `json:"archived_at"`
	State           ref      `json:"state"`
	Priority        string   `json:"priority"`
	TargetDate      string   `json:"target_date"`
	StartDate       string   `json:"start_date"`
	Assignees       []person `json:"assignees"`
	Labels          []label  `json:"labels"`
	DescriptionHTML string   `json:"description_html"`
	CreatedBy       person   `json:"created_by"`
	UpdatedBy       person   `json:"updated_by"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
	LastActivityAt  string   `json:"last_activity_at"`
	Parent          ref      `json:"parent"`
}

// itemReader makes items of one project from its rows.
type itemReader struct {
	t          *tracker
	identifier string
	names      map[string]string
}

func (t *tracker) reader(ctx context.Context, p vendors.ProjectRef) (itemReader, error) {
	d, err := t.directory(ctx)
	if err != nil {
		return itemReader{}, err
	}
	identifier, err := t.identifier(ctx, p)
	return itemReader{t, identifier, d.names}, err
}

func (r itemReader) name(id string) string { return r.names[id] }

func (r itemReader) person(p person) string {
	return cmp.Or(p.DisplayName, r.names[string(p.ID)], string(p.ID))
}

// item gives false for a row with no id or no name.
func (r itemReader) item(row itemRow) (source.Item, bool) {
	if row.ID == "" || row.Name == nil {
		return source.Item{}, false
	}
	key := r.identifier + "-" + strconv.Itoa(row.SequenceID)
	fields := map[string]string{}
	for k, v := range map[string]string{
		source.FieldPriority: priority(row.Priority), source.FieldDue: row.TargetDate, source.FieldStart: row.StartDate,
	} {
		if v != "" {
			fields[k] = v
		}
	}
	assignees := []string{}
	for _, a := range row.Assignees {
		if name := r.person(a); name != "" {
			assignees = append(assignees, name)
		}
	}
	updated := parseTime(cmp.Or(row.UpdatedAt, row.LastActivityAt))
	if updated.IsZero() {
		updated = r.t.env.Now()
	}
	activity := parseTime(row.LastActivityAt)
	if activity.IsZero() {
		activity = updated
	}
	return source.Item{
		ID: string(row.ID), Key: key, Title: *row.Name, URL: r.t.api.itemURL(key), StatusOptionID: string(row.State),
		Fields: fields, Assignees: assignees, Labels: labelNames(row.Labels),
		Author: r.person(row.CreatedBy), UpdatedBy: r.person(row.UpdatedBy),
		UpdatedAt: updated, ActivityAt: activity, CreatedAt: parseTime(row.CreatedAt),
		Body: markdown(row.DescriptionHTML, r.name), ParentID: string(row.Parent),
	}, true
}

// listed gives the items of rows of a list. Archived items are not in a list.
func (r itemReader) listed(list []row) ([]source.Item, error) {
	found, err := decodeRows[itemRow](list)
	if err != nil {
		return nil, err
	}
	out := []source.Item{}
	for _, row := range found {
		if item, ok := r.item(row); ok && row.ArchivedAt == "" {
			out = append(out, item)
		}
	}
	return out, nil
}

var expand = url.Values{"expand": {"assignees,labels"}} //nolint:gochecknoglobals // a fixed table that no code changes

// newestFirst: Plane ignores order_by=-last_activity_at and sorts by creation. It obeys -updated_at.
var newestFirst = url.Values{"expand": {"assignees,labels"}, "order_by": {"-updated_at"}} //nolint:gochecknoglobals // a fixed table that no code changes

func (t *tracker) Item(ctx context.Context, i vendors.ItemRef) (source.Item, error) {
	r, err := t.reader(ctx, i.Project)
	if err != nil {
		return source.Item{}, err
	}
	var row itemRow
	if err := t.get(ctx, t.itemPath(i), expand, &row); err != nil {
		return source.Item{}, err
	}
	item, ok := r.item(row)
	if !ok {
		return source.Item{}, vendors.Decoding("Plane gave no work item")
	}
	return item, nil
}

// itemBody is the body of a new item. It leaves out each empty value.
func itemBody(d source.ItemDraft) map[string]any {
	body := map[string]any{}
	for key, value := range map[string]string{"name": d.Title, "state": d.Status, "priority": d.Priority,
		"parent": d.Parent, "start_date": d.StartDate, "target_date": d.DueDate} {
		if value != "" {
			body[key] = value
		}
	}
	if d.BodyMarkdown != "" {
		body["description_html"] = html(d.BodyMarkdown)
	}
	if len(d.Labels) > 0 {
		body["labels"] = d.Labels
	}
	return body
}

// patchBody leaves out each nil field. An empty parent or date clears, and so does an empty list.
func patchBody(p source.ItemPatch) map[string]any {
	body := map[string]any{}
	for key, value := range map[string]*string{"name": p.Title, "state": p.Status, "priority": p.Priority} {
		if value != nil {
			body[key] = *value
		}
	}
	for key, value := range map[string]*string{"parent": p.Parent, "start_date": p.StartDate, "target_date": p.DueDate} {
		if value != nil {
			body[key] = orNull(*value)
		}
	}
	if p.BodyMarkdown != nil {
		body["description_html"] = html(*p.BodyMarkdown)
	}
	for key, value := range map[string][]string{"assignees": p.Assignees, "labels": p.Labels} {
		if value != nil {
			body[key] = value
		}
	}
	return body
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (t *tracker) Create(ctx context.Context, p vendors.ProjectRef, d source.ItemDraft) (vendors.ItemRef, error) {
	if d.Estimate != "" {
		return vendors.ItemRef{}, vendors.Unsupported(source.CapEstimate)
	}
	defer t.dropIndex(p.ID)
	var r struct {
		ID       ref `json:"id"`
		Sequence int `json:"sequence_id"`
	}
	if err := t.post(ctx, t.projectPath(p)+"issues/", itemBody(d), &r); err != nil {
		return vendors.ItemRef{}, err
	}
	if r.ID == "" {
		return vendors.ItemRef{}, vendors.Decoding("Plane gave no id for the new item")
	}
	return t.madeRef(ctx, p, string(r.ID), r.Sequence)
}

// madeRef is the ref of a new item.
func (t *tracker) madeRef(ctx context.Context, p vendors.ProjectRef, id string, sequence int) (vendors.ItemRef, error) {
	identifier, err := t.identifier(ctx, p)
	if err != nil {
		return vendors.ItemRef{}, err
	}
	return t.newRef(p, id, identifier+"-"+strconv.Itoa(sequence)), nil
}

func (t *tracker) Update(ctx context.Context, i vendors.ItemRef, patch source.ItemPatch) error {
	if patch.Estimate != nil {
		return vendors.Unsupported(source.CapEstimate)
	}
	body := patchBody(patch)
	if len(body) == 0 {
		return nil
	}
	defer t.dropIndex(i.Project.ID)
	return t.patch(ctx, t.itemPath(i), body)
}

// AssignMe reads the assignee ids first: a write of the list replaces them all.
func (t *tracker) AssignMe(ctx context.Context, i vendors.ItemRef) error {
	me, err := t.Probe(ctx)
	if err != nil {
		return err
	}
	var r struct {
		ID        ref      `json:"id"`
		Assignees []person `json:"assignees"`
	}
	if err := t.get(ctx, t.itemPath(i), nil, &r); err != nil {
		return err
	}
	if r.ID == "" {
		return vendors.Decoding("Plane gave no work item")
	}
	ids := []string{}
	for _, a := range r.Assignees {
		ids = append(ids, string(a.ID))
	}
	if slices.Contains(ids, me.Person.ID) {
		return nil
	}
	return t.Update(ctx, i, source.ItemPatch{Assignees: append(ids, me.Person.ID)})
}

func (t *tracker) Comment(ctx context.Context, i vendors.ItemRef, markdown string) error {
	defer t.dropIndex(i.Project.ID)
	return t.post(ctx, t.itemPath(i)+"comments/", map[string]string{"comment_html": html(markdown)}, nil)
}

// Comments gives the comments oldest first.
func (t *tracker) Comments(ctx context.Context, i vendors.ItemRef) ([]source.Comment, error) {
	d, err := t.directory(ctx)
	if err != nil {
		return nil, err
	}
	list, err := t.api.list(ctx, t.itemPath(i)+"comments/", nil, 500, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[struct {
		ID        ref    `json:"id"`
		Actor     ref    `json:"actor"`
		CreatedBy ref    `json:"created_by"`
		CreatedAt string `json:"created_at"`
		HTML      string `json:"comment_html"`
	}](list)
	if err != nil {
		return nil, err
	}
	out := []source.Comment{}
	for _, c := range found {
		who := string(cmp.Or(c.Actor, c.CreatedBy))
		at := parseTime(c.CreatedAt)
		if at.IsZero() {
			at = t.env.Now()
		}
		out = append(out, source.Comment{ID: string(c.ID), Author: cmp.Or(d.names[who], who), CreatedAt: at, URL: i.URL,
			Body: markdown(c.HTML, func(id string) string { return d.names[id] })})
	}
	slices.SortStableFunc(out, func(a, b source.Comment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

// Index gives all items of a project with only the fields for the tree. It is kept for 10 s.
func (t *tracker) Index(ctx context.Context, p vendors.ProjectRef) ([]source.ItemStub, error) {
	var kept cached[[]source.ItemStub]
	var stale bool
	t.with(p.ID, func(s *project) { kept, stale = s.index, s.stale })
	if !stale && t.fresh(kept.at, indexAge) {
		return slices.Clone(kept.value), nil
	}
	return t.readIndex(ctx, p)
}

// readIndex reads the v1 list, which has last_activity_at. Only v2 has module_ids, so a second read gets them.
func (t *tracker) readIndex(ctx context.Context, p vendors.ProjectRef) ([]source.ItemStub, error) {
	var writes int
	t.with(p.ID, func(s *project) { writes = s.writes })
	query := url.Values{"fields": {"id,parent,state,last_activity_at,sequence_id"}}
	list, err := t.api.list(ctx, t.projectPath(p)+"issues/", query, maxIndex, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[itemRow](list)
	if err != nil {
		return nil, err
	}
	members, err := t.epicMembers(ctx, p)
	if err != nil {
		return nil, err
	}
	identifier, err := t.identifier(ctx, p)
	if err != nil {
		return nil, err
	}
	out := []source.ItemStub{}
	for _, r := range found {
		s := source.ItemStub{ID: string(r.ID), ParentID: string(r.Parent), StateID: string(r.State),
			ActivityAt: parseTime(r.LastActivityAt)}
		if m := members[s.ID]; len(m) > 0 {
			s.EpicID = m[0]
		}
		if r.SequenceID != 0 {
			s.Key = identifier + "-" + strconv.Itoa(r.SequenceID)
		}
		out = append(out, s)
	}
	t.with(p.ID, func(s *project) {
		if s.writes == writes {
			s.index, s.stale = cached[[]source.ItemStub]{out, t.env.Now()}, false
		}
	})
	return slices.Clone(out), nil
}

// epicMembers gives item id → its modules, the epic first. It is empty when Modules are off or never loaded.
func (t *tracker) epicMembers(ctx context.Context, p vendors.ProjectRef) (map[string][]string, error) {
	var on cached[bool]
	var old map[string][]string
	t.with(p.ID, func(s *project) { on, old = s.modulesOn, s.members })
	if t.fresh(on.at, statusAge) && !on.value {
		t.with(p.ID, func(s *project) { s.members = nil })
		return nil, nil
	}
	query := url.Values{"fields": {"id,module_ids"}, "module_id__isnull": {"false"}}
	list, err := t.api.listOffset(ctx, t.api.v2()+"/projects/"+p.ID+"/work-items/", query, 200, maxIndex)
	var found []struct {
		ID      ref   `json:"id"`
		Modules []ref `json:"module_ids"`
	}
	if err == nil {
		found, err = decodeRows[struct {
			ID      ref   `json:"id"`
			Modules []ref `json:"module_ids"`
		}](list)
	}
	switch {
	case err == nil:
	case stops(ctx, err):
		return nil, err
	case old == nil:
		return nil, nil
	default:
		t.with(p.ID, func(s *project) { s.modulesOn = cached[bool]{} })
		if _, switchErr := t.modulesEnabled(ctx, p); switchErr != nil {
			return nil, switchErr
		}
		return nil, err
	}
	out := map[string][]string{}
	several := false
	for _, r := range found {
		for _, m := range r.Modules {
			out[string(r.ID)] = append(out[string(r.ID)], string(m))
		}
		several = several || len(r.Modules) > 1
	}
	if several {
		if err := t.orderByModules(ctx, p, out); err != nil {
			return nil, err
		}
	}
	t.with(p.ID, func(s *project) { s.members = out })
	return out, nil
}

// orderByModules puts the modules of each item in the order of the module list.
func (t *tracker) orderByModules(ctx context.Context, p vendors.ProjectRef, members map[string][]string) error {
	var kept cached[[]source.Epic]
	t.with(p.ID, func(s *project) { kept = s.modules })
	modules := kept.value
	if !t.fresh(kept.at, modulesAge) {
		var err error
		if modules, err = t.readModules(ctx, p); err != nil {
			if stops(ctx, err) {
				return err
			}
			return nil // the order of Plane stays
		}
	}
	order := map[string]int{}
	for i, m := range modules {
		order[m.ID] = i + 1
	}
	last := func(id string) int { return cmp.Or(order[id], len(modules)+1) }
	for _, ids := range members {
		slices.SortStableFunc(ids, func(a, b string) int { return cmp.Compare(last(a), last(b)) })
	}
	return nil
}

// wanted gives the limit stubs with the newest activity, plus each open stub, newest first.
// A state that is not in closed counts as open. With a nil closed, only the limit counts.
func wanted(index []source.ItemStub, closed map[string]bool, since time.Time, limit int) []source.ItemStub {
	sorted := slices.Clone(index)
	slices.SortStableFunc(sorted, func(a, b source.ItemStub) int { return b.ActivityAt.Compare(a.ActivityAt) })
	out := []source.ItemStub{}
	for n, s := range sorted {
		open := closed != nil && !closed[s.StateID]
		recent := since.IsZero() || s.ActivityAt.IsZero() || !s.ActivityAt.Before(since)
		if (n < limit || open) && recent {
			out = append(out, s)
		}
	}
	return out
}

// tree is the index of one project by id and by parent.
type tree struct {
	byID map[string]source.ItemStub
	kids map[string][]string
}

func newTree(index []source.ItemStub) tree {
	t := tree{map[string]source.ItemStub{}, map[string][]string{}}
	for _, s := range index {
		t.byID[s.ID] = s
		if s.ParentID != "" {
			t.kids[s.ParentID] = append(t.kids[s.ParentID], s.ID)
		}
	}
	return t
}

// complete gives the ids, their parents, and the sub-items of each.
func (t tree) complete(ids map[string]bool) map[string]bool {
	out := maps.Clone(ids)
	for id := range ids {
		for parent := t.byID[id].ParentID; parent != "" && !out[parent]; parent = t.byID[parent].ParentID {
			out[parent] = true
		}
	}
	queue := slices.Collect(maps.Keys(out))
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, kid := range t.kids[id] {
			if !out[kid] {
				out[kid] = true
				queue = append(queue, kid)
			}
		}
	}
	return out
}

func rowIDs(list []row) map[string]bool {
	out := map[string]bool{}
	for _, r := range list {
		out[string(r.id)] = true
	}
	return out
}

func contains(have, want map[string]bool) bool {
	for id := range want {
		if !have[id] {
			return false
		}
	}
	return true
}

// Items gives the newest items up to limit, each open item, and the items that complete each tree.
// Between full lists, the index tells which items changed. Only those load again.
func (t *tracker) Items(ctx context.Context, p vendors.ProjectRef, since time.Time, limit int) ([]source.Item, error) {
	r, err := t.reader(ctx, p)
	if err != nil {
		return nil, err
	}
	var previous map[string]source.Item
	var fullAt, indexedAt time.Time
	t.with(p.ID, func(s *project) { previous, fullAt, indexedAt = s.items, s.fullAt, s.index.at })
	index, err := t.readIndex(ctx, p)
	if err != nil {
		if !indexedAt.IsZero() || stops(ctx, err) {
			return nil, err
		}
		return t.newestItems(ctx, r, p, since, limit)
	}

	closed, err := t.closedStates(ctx, p)
	if err != nil {
		return nil, err
	}
	want := wanted(index, closed, since, limit)
	nodes := newTree(index)
	l := loader{t: t, r: r, project: p, previous: previous, pending: t.pending(p.ID)}
	loaded := map[string]bool{}
	for _, s := range want {
		loaded[s.ID] = true
	}

	full := len(previous) == 0 || !t.fresh(fullAt, fullEvery)
	if full {
		loaded, err = l.loadAll(ctx, nodes, loaded, max(len(index), limit))
	} else {
		err = l.loadChanged(ctx, want)
	}
	if err != nil {
		return nil, err
	}
	if err := l.loadTree(ctx, nodes, loaded); err != nil {
		return nil, err
	}

	out := newestByID(l.items)
	t.setEpics(p.ID, out)
	t.keepItems(p.ID, out, full)
	return out, nil
}

// closedStates tells for each state if it is closed. nil: the states are not known.
func (t *tracker) closedStates(ctx context.Context, p vendors.ProjectRef) (map[string]bool, error) {
	states, err := t.Statuses(ctx, p)
	if err != nil && stops(ctx, err) {
		return nil, err
	}
	if len(states) == 0 {
		return nil, nil
	}
	closed := map[string]bool{}
	for _, s := range states {
		closed[s.ID] = s.Group == "completed" || s.Group == "cancelled"
	}
	return closed, nil
}

func (t *tracker) setEpics(projectID string, items []source.Item) {
	var members map[string][]string
	t.with(projectID, func(s *project) { members = s.members })
	for i := range items {
		items[i].EpicID, items[i].OtherEpicIDs = "", nil
		if m := members[items[i].ID]; len(m) > 0 {
			items[i].EpicID = m[0]
			if len(m) > 1 {
				items[i].OtherEpicIDs = slices.Clone(m[1:])
			}
		}
	}
}

// newestItems is the read with no index. It gives no epics.
func (t *tracker) newestItems(ctx context.Context, r itemReader, p vendors.ProjectRef, since time.Time, limit int) ([]source.Item, error) {
	list, err := t.api.list(ctx, t.projectPath(p)+"issues/", newestFirst, limit, nil)
	if err != nil {
		return nil, err
	}
	items, err := r.listed(list)
	if err != nil {
		return nil, err
	}
	out := newestByID(slices.DeleteFunc(items, func(i source.Item) bool { return i.ActivityAt.Before(since) }))
	t.keepItems(p.ID, out, true)
	return out, nil
}

func (t *tracker) keepItems(projectID string, items []source.Item, full bool) {
	byID := map[string]source.Item{}
	for _, i := range items {
		byID[i.ID] = i
	}
	t.with(projectID, func(s *project) {
		s.items = byID
		if full {
			s.fullAt = t.env.Now()
		}
	})
}

// newestByID gives each id one time, newest activity first, then by id.
func newestByID(items []source.Item) []source.Item {
	slices.SortStableFunc(items, func(a, b source.Item) int {
		return cmp.Or(b.ActivityAt.Compare(a.ActivityAt), cmp.Compare(a.ID, b.ID))
	})
	seen := map[string]bool{}
	out := []source.Item{}
	for _, i := range items {
		if !seen[i.ID] {
			seen[i.ID] = true
			out = append(out, i)
		}
	}
	return out
}

// loader collects the items of one Items call.
type loader struct {
	t        *tracker
	r        itemReader
	project  vendors.ProjectRef
	previous map[string]source.Item
	pending  map[string]bool
	listed   map[string]bool // the ids that a list gave
	items    []source.Item
}

func (l *loader) keep(id string) {
	if prev, ok := l.previous[id]; ok {
		l.items = append(l.items, prev)
	}
}

func (l *loader) missing(ids map[string]bool) map[string]bool {
	out := maps.Clone(ids)
	maps.DeleteFunc(out, func(id string, _ bool) bool { return l.listed[id] })
	return out
}

// loadAll reads the wanted items and their trees from the list. It gives the ids that it loaded.
func (l *loader) loadAll(ctx context.Context, nodes tree, wanted map[string]bool, depth int) (map[string]bool, error) {
	ids := nodes.complete(wanted)
	maps.DeleteFunc(ids, func(id string, _ bool) bool { return l.pending[id] })
	if err := l.fromList(ctx, ids, depth); err != nil {
		return nil, err
	}
	if err := l.load(ctx, l.missing(ids), 0); err != nil {
		return nil, err
	}
	return ids, nil
}

// loadChanged loads each wanted item that changed. Another one stays as it is.
func (l *loader) loadChanged(ctx context.Context, want []source.ItemStub) error {
	need, depth := map[string]bool{}, 0
	for n, s := range want {
		if prev, ok := l.previous[s.ID]; ok && !s.ActivityAt.IsZero() && prev.ActivityAt.Equal(s.ActivityAt) {
			l.items = append(l.items, prev)
			continue
		}
		need[s.ID] = true
		depth = n + listExtra // changed items have the newest activity, so they are near the top
	}
	return l.load(ctx, need, depth)
}

// loadTree adds the parents and the sub-items of the loaded items. An item that did not change stays.
func (l *loader) loadTree(ctx context.Context, nodes tree, loaded map[string]bool) error {
	need := map[string]bool{}
	for id := range nodes.complete(loaded) {
		if loaded[id] {
			continue
		}
		if prev, ok := l.previous[id]; ok && prev.ActivityAt.Equal(nodes.byID[id].ActivityAt) {
			l.items = append(l.items, prev)
		} else {
			need[id] = true
		}
	}
	if err := l.load(ctx, need, maxTree); err != nil {
		if stops(ctx, err) {
			return err
		}
		for id := range need {
			l.keep(id)
		}
	}
	return nil
}

// fromList reads the newest list until it has all ids, up to depth rows.
func (l *loader) fromList(ctx context.Context, ids map[string]bool, depth int) error {
	list, err := l.t.api.list(ctx, l.t.projectPath(l.project)+"issues/", newestFirst, depth,
		func(got []row) bool { return contains(rowIDs(got), ids) })
	if err != nil {
		return err
	}
	list = slices.DeleteFunc(list, func(r row) bool { return !ids[string(r.id)] })
	items, err := l.r.listed(list)
	if err != nil {
		return err
	}
	l.listed = rowIDs(list)
	l.items = append(l.items, items...)
	return nil
}

// load gets the items of need: a few one by one, more from the list, depth rows deep.
// The list order is not the activity order, so an item can be below depth. It then loads alone.
func (l *loader) load(ctx context.Context, need map[string]bool, depth int) error {
	need = maps.Clone(need)
	maps.DeleteFunc(need, func(id string, _ bool) bool { return l.pending[id] })
	l.listed = nil
	if len(need) > singles && depth > 0 {
		if err := l.fromList(ctx, need, depth); err != nil {
			return err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(l.missing(need))) {
		var row itemRow
		err := l.t.get(ctx, l.t.projectPath(l.project)+"issues/"+id+"/", expand, &row)
		switch {
		case err == nil:
			if item, ok := l.r.item(row); ok && row.ArchivedAt == "" {
				l.items = append(l.items, item)
			}
		case stops(ctx, err):
			return err
		case vendors.Code(err) == vendors.CodePendingIntake:
			l.pending[id] = true
			l.t.with(l.project.ID, func(s *project) {
				if s.pending == nil {
					s.pending = map[string]bool{}
				}
				s.pending[id] = true
			})
		case gone(err):
		default:
			l.keep(id)
		}
	}
	return nil
}
