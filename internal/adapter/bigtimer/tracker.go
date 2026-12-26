package bigtimer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const membersAge = time.Hour

// tracker is one login. The maps keep what the reads saw, so that Poll can name the subject of a change.
type tracker struct {
	c       *client
	account vendors.AccountID

	mu            sync.Mutex
	members       []member
	membersAt     time.Time         // zero: no good read
	prefixes      map[string]string // project id → prefix
	issues        map[string]knownIssue
	epicIDs       map[string]string    // epic key → id
	commentIssues map[string]string    // comment id → issue id
	links         map[string][2]string // link id → from, to
	touched       map[string]time.Time // issue id → last link change
}

type knownIssue struct {
	key, project string
	epic         bool
}

// The bodies of the server (api/openapi.yaml). A JSON null gives the zero value.

type member struct {
	UUID   string `json:"uuid"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Status string `json:"status"` // invited, active, deactivated
}

type project struct {
	UUID   string `json:"uuid"`
	Name   string `json:"name"`
	Prefix string `json:"issue_prefix"`
}

type issue struct {
	UUID            string    `json:"uuid"`
	Project         string    `json:"project_uuid"`
	Number          int       `json:"number"`
	Key             string    `json:"key"`
	Kind            string    `json:"kind"`
	Title           string    `json:"title"`
	Details         string    `json:"details"`
	Status          string    `json:"status"`
	Size            string    `json:"size"`
	StartDate       string    `json:"start_date"`
	DueDate         string    `json:"due_date"`
	Assignee        string    `json:"assignee_uuid"`
	Parent          string    `json:"parent_uuid"`
	EpicUUID        string    `json:"epic_uuid"`
	EpicKey         string    `json:"epic_key"`
	CreatedBy       string    `json:"created_by"`
	UpdatedBy       string    `json:"updated_by"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	ActivityAt      time.Time `json:"activity_at"`
	CommentCount    int       `json:"comment_count"`
	ItemCount       int       `json:"item_count"`
	ItemsDone       int       `json:"items_done"`
	ItemsInProgress int       `json:"items_in_progress"`
	ItemsBlocked    int       `json:"items_blocked"`
	EstimateMinutes *int      `json:"estimate_minutes"`
	Health          string    `json:"health"`
}

var statuses = []source.StatusOption{ //nolint:gochecknoglobals // a fixed table that no code changes
	{ID: "open", Name: "Open", Color: "#9CA3AF", Group: "unstarted"},
	{ID: "in_progress", Name: "In progress", Color: "#3B82F6", Group: "started"},
	{ID: "blocked", Name: "Blocked", Color: "#EF4444", Group: "started"},
	{ID: "client_reviewing", Name: "Client reviewing", Color: "#F59E0B", Group: "started"},
	{ID: "done", Name: "Done", Color: "#22C55E", Group: "completed"},
	{ID: "cancelled", Name: "Cancelled", Color: "#6B7280", Group: "cancelled"},
}

const openStatuses = "open,in_progress,blocked,client_reviewing"

func (t *tracker) ID() string                 { return vendorID }
func (t *tracker) Account() vendors.AccountID { return t.account }

func (t *tracker) Flags() []vendors.Capability {
	return []vendors.Capability{source.CapSubItems, source.CapDates, source.CapEstimate}
}

// PollPolicy: the server has no general rate limit.
func (t *tracker) PollPolicy() vendors.PollPolicy {
	return vendors.PollPolicy{MinInterval: time.Minute, RequestsPerHour: 600}
}

func (t *tracker) get(ctx context.Context, path string, query url.Values, out any) error {
	return t.c.call(ctx, http.MethodGet, path, query, nil, out)
}

func issuePath(id string) string { return "/v1/issues/" + url.PathEscape(id) }

func (t *tracker) Probe(ctx context.Context) (vendors.Identity, error) {
	var me struct {
		Member member `json:"member"`
		Token  struct {
			Scopes []string `json:"scopes"`
		} `json:"token"`
	}
	if err := t.get(ctx, "/v1/me", nil, &me); err != nil {
		return vendors.Identity{}, err
	}
	if !slices.Contains(me.Token.Scopes, "write") && !slices.Contains(me.Token.Scopes, "admin") {
		return vendors.Identity{}, &vendors.Error{Kind: vendors.ErrForbidden}
	}
	return vendors.Identity{Person: vendors.PersonRef{ID: me.Member.UUID, Name: me.Member.Name}, Scopes: me.Token.Scopes}, nil
}

// people gives all members, kept for one hour. After a good read a failed one keeps the last list: with no
// names each person would be "Unknown".
func (t *tracker) people(ctx context.Context) ([]member, error) {
	t.mu.Lock()
	list, at := t.members, t.membersAt
	t.mu.Unlock()
	if !at.IsZero() && t.c.now().Sub(at) < membersAge {
		return list, nil
	}
	var fresh struct {
		Items []member `json:"items"`
	}
	if err := t.get(ctx, "/v1/members", nil, &fresh); err != nil {
		if at.IsZero() {
			return nil, err
		}
		return list, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.members, t.membersAt = fresh.Items, t.c.now()
	return fresh.Items, nil
}

// names gives id → name of each member that joined, also of the deactivated ones.
func (t *tracker) names(ctx context.Context) (map[string]string, error) {
	list, err := t.people(ctx)
	names := map[string]string{}
	for _, m := range list {
		if m.Status != "invited" {
			names[m.UUID] = m.Name
		}
	}
	return names, err
}

func (t *tracker) Members(ctx context.Context) ([]vendors.PersonDetail, error) {
	list, err := t.people(ctx)
	if err != nil {
		return nil, err
	}
	var out []vendors.PersonDetail
	for _, m := range list {
		if m.Status == "active" {
			out = append(out, vendors.PersonDetail{ID: m.UUID, Name: m.Name, Email: m.Email, Sources: []string{vendorID + ":" + t.account.ID}})
		}
	}
	return out, nil
}

// Projects: the server leaves out the archived ones.
func (t *tracker) Projects(ctx context.Context) ([]source.Project, error) {
	rows, _, err := pages[project](ctx, t.c, "/v1/projects", nil, 20)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]source.Project, len(rows))
	for i, r := range rows {
		t.prefixes[r.UUID] = r.Prefix
		out[i] = source.Project{
			Ref: vendors.ProjectRef{Account: t.account, ID: r.UUID, Key: r.Prefix}, Identifier: r.Prefix, Title: r.Name,
			URL: "bigtimer://issues?project=" + r.Prefix,
		}
	}
	return out, nil
}

func (t *tracker) Statuses(context.Context, vendors.ProjectRef) ([]source.StatusOption, error) {
	return slices.Clone(statuses), nil
}

// Items: each open issue, then the newest limit issues of any status.
func (t *tracker) Items(ctx context.Context, p vendors.ProjectRef, since time.Time, limit int) ([]source.Item, error) {
	q := url.Values{"project": {p.ID}, "kind": {"issue"}, "order": {"activity"}}
	if !since.IsZero() {
		q.Set("updated_since", since.UTC().Format("2006-01-02T15:04:05Z"))
	}
	q.Set("status", openStatuses)
	rows, _, err := pages[issue](ctx, t.c, "/v1/issues", q, 20)
	if err != nil {
		return nil, err
	}
	q.Del("status")
	q.Set("limit", strconv.Itoa(min(max(limit, 1), pageSize)))
	var latest struct {
		Items []issue `json:"items"`
	}
	if err := t.get(ctx, "/v1/issues", q, &latest); err != nil {
		return nil, err
	}
	out, err := t.items(ctx, unique(append(rows, latest.Items...)))
	slices.SortFunc(out, func(a, b source.Item) int {
		return cmp.Or(b.ActivityAt.Compare(a.ActivityAt), cmp.Compare(a.ID, b.ID))
	})
	return out, err
}

// unique keeps the first row of each issue.
func unique(rows []issue) []issue {
	seen := map[string]bool{}
	return slices.DeleteFunc(rows, func(r issue) bool {
		again := seen[r.UUID]
		seen[r.UUID] = true
		return again
	})
}

// Index gives an error for a cut: a short index would show the items past it as removed.
func (t *tracker) Index(ctx context.Context, p vendors.ProjectRef) ([]source.ItemStub, error) {
	rows, cut, err := pages[issue](ctx, t.c, "/v1/issues", url.Values{"project": {p.ID}, "kind": {"issue"}}, 10)
	if err != nil {
		return nil, err
	}
	if cut {
		return nil, vendors.Vendor("index_truncated", "The project has more issues than the index holds.")
	}
	t.remember(rows...)
	epics := t.epicsOf(rows)
	out := make([]source.ItemStub, len(rows))
	for i, r := range rows {
		out[i] = source.ItemStub{ID: r.UUID, ParentID: r.Parent, StateID: r.Status, ActivityAt: t.activity(r), EpicID: epics[r.UUID], Key: r.Key}
	}
	return out, nil
}

func (t *tracker) row(ctx context.Context, idOrKey string) (issue, error) {
	var r issue
	err := t.get(ctx, issuePath(idOrKey), nil, &r)
	if err == nil {
		t.remember(r)
	}
	return r, err
}

func (t *tracker) Item(ctx context.Context, i vendors.ItemRef) (source.Item, error) {
	r, err := t.row(ctx, i.ID)
	if err != nil {
		return source.Item{}, err
	}
	out, err := t.items(ctx, []issue{r})
	if err != nil {
		return source.Item{}, err
	}
	return out[0], nil
}

// items converts the rows of one answer, in their order.
func (t *tracker) items(ctx context.Context, rows []issue) ([]source.Item, error) {
	names, err := t.names(ctx)
	if err != nil {
		return nil, err
	}
	t.remember(rows...)
	epics := t.epicsOf(rows)
	out := make([]source.Item, len(rows))
	for n, r := range rows {
		fields := map[string]string{}
		for k, v := range map[string]string{source.FieldEstimate: r.Size, source.FieldStart: r.StartDate, source.FieldDue: r.DueDate} {
			if v != "" {
				fields[k] = v
			}
		}
		assignees := []string{}
		if r.Assignee != "" {
			assignees = append(assignees, cmp.Or(names[r.Assignee], "Unknown"))
		}
		out[n] = source.Item{
			ID: r.UUID, Key: r.Key, Title: r.Title, URL: itemURL(r.Key), StatusOptionID: r.Status, Fields: fields,
			Assignees: assignees, Labels: []string{}, Author: names[r.CreatedBy], UpdatedBy: names[r.UpdatedBy],
			UpdatedAt: r.UpdatedAt, ActivityAt: t.activity(r), CommentCount: r.CommentCount, Body: r.Details,
			ParentID: r.Parent, EpicID: epics[r.UUID], CreatedAt: r.CreatedAt,
		}
	}
	return out, nil
}

// epicsOf gives issue id → epic id. A sub-item has only the epic key, or the epic of its parent in rows.
func (t *tracker) epicsOf(rows []issue) map[string]string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string]string{}
	for _, r := range rows {
		out[r.UUID] = cmp.Or(r.EpicUUID, t.epicIDs[r.EpicKey])
	}
	for _, r := range rows {
		if out[r.UUID] == "" && r.Parent != "" {
			out[r.UUID] = out[r.Parent]
		}
	}
	return out
}

// activity adds the time of the last link change: the server does not move activity_at for it.
func (t *tracker) activity(r issue) time.Time {
	at := r.ActivityAt
	if at.IsZero() {
		at = r.UpdatedAt
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if link := t.touched[r.UUID]; link.After(at) {
		return link
	}
	return at
}

func (t *tracker) remember(rows ...issue) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range rows {
		t.issues[r.UUID] = knownIssue{r.Key, r.Project, r.Kind == "epic"}
		if r.Kind == "epic" {
			t.epicIDs[r.Key] = r.UUID
		}
		if t.prefixes[r.Project] == "" {
			t.prefixes[r.Project] = strings.TrimSuffix(r.Key, "-"+strconv.Itoa(r.Number))
		}
	}
}

func itemURL(key string) string { return "bigtimer://issue/" + key }

func (t *tracker) ref(id string, k knownIssue) vendors.ItemRef {
	t.mu.Lock()
	prefix := t.prefixes[k.project]
	t.mu.Unlock()
	return vendors.ItemRef{Project: vendors.ProjectRef{Account: t.account, ID: k.project, Key: prefix}, ID: id, Key: k.key, URL: itemURL(k.key)}
}

func (t *tracker) Comments(ctx context.Context, i vendors.ItemRef) ([]source.Comment, error) {
	var list struct {
		Items []struct {
			UUID      string    `json:"uuid"`
			Issue     string    `json:"issue_uuid"`
			Author    string    `json:"author_uuid"`
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"created_at"`
		} `json:"items"`
	}
	if err := t.get(ctx, issuePath(i.ID)+"/comments", nil, &list); err != nil {
		return nil, err
	}
	names, err := t.names(ctx)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []source.Comment
	for _, c := range list.Items {
		t.commentIssues[c.UUID] = c.Issue
		out = append(out, source.Comment{ID: c.UUID, Author: cmp.Or(names[c.Author], "Unknown"), CreatedAt: c.CreatedAt, URL: i.URL, Body: c.Body})
	}
	slices.SortStableFunc(out, func(a, b source.Comment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

func (t *tracker) Epics(ctx context.Context, p vendors.ProjectRef) ([]source.Epic, error) {
	rows, _, err := pages[issue](ctx, t.c, "/v1/issues", url.Values{"project": {p.ID}, "kind": {"epic"}}, 20)
	if err != nil {
		return nil, err
	}
	t.remember(rows...)
	out := make([]source.Epic, len(rows))
	for i, r := range rows {
		out[i] = epic(r, p)
	}
	return out, nil
}

var epicStates = map[string]source.EpicState{ //nolint:gochecknoglobals // a fixed table that no code changes
	"in_progress": source.EpicActive, "client_reviewing": source.EpicActive, "blocked": source.EpicPaused,
	"done": source.EpicDone, "cancelled": source.EpicCanceled,
}

func epic(r issue, p vendors.ProjectRef) source.Epic {
	e := source.Epic{
		ID: r.UUID, Key: r.Key, Title: r.Title, Goal: r.Details, State: cmp.Or(epicStates[r.Status], source.EpicPlanned),
		NativeState: r.Status, Lead: r.Assignee, StartDate: day(r.StartDate), TargetDate: day(r.DueDate), URL: itemURL(r.Key),
		Project: p, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		Counts: &source.EpicCounts{Total: r.ItemCount, Done: r.ItemsDone, InProgress: r.ItemsInProgress, Blocked: r.ItemsBlocked, EstimateMinutes: r.EstimateMinutes},
	}
	switch r.Health {
	case "on_track", "at_risk", "off_track":
		e.Health = source.EpicHealth(r.Health)
	}
	return e
}

// day is the local midnight of a date of the server, else zero.
func day(date string) time.Time {
	at, err := time.ParseInLocation(time.DateOnly, date, time.Local)
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

// relationKinds maps the kind of a link, as the issue sees it.
var relationKinds = map[string]source.RelationKind{ //nolint:gochecknoglobals // a fixed table that no code changes
	"blocks": source.RelBlocks, "blocked_by": source.RelBlockedBy, "relates": source.RelRelatesTo,
	"duplicate_of": source.RelDuplicate, "duplicated_by": source.RelDuplicate,
}

type link struct {
	UUID  string `json:"uuid"`
	Kind  string `json:"kind"`
	Issue struct {
		UUID    string `json:"uuid"`
		Key     string `json:"key"`
		Project string `json:"project_uuid"`
	} `json:"issue"`
}

func (t *tracker) linksOf(ctx context.Context, id string) ([]link, error) {
	var list struct {
		Relations []link `json:"relations"`
	}
	err := t.get(ctx, issuePath(id)+"/relations", nil, &list)
	return list.Relations, err
}

// Relations also keeps the two ends of each link, so that Poll can name them when the link goes away.
func (t *tracker) Relations(ctx context.Context, i vendors.ItemRef) ([]source.ItemRelation, error) {
	rows, err := t.linksOf(ctx, i.ID)
	if errors.Is(err, vendors.ErrNotFound) {
		return []source.ItemRelation{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []source.ItemRelation{}
	for _, r := range rows {
		kind, ok := relationKinds[r.Kind]
		if !ok {
			continue
		}
		other := r.Issue
		t.mu.Lock()
		k := knownIssue{other.Key, other.Project, t.issues[other.UUID].epic}
		t.issues[other.UUID] = k
		if t.prefixes[other.Project] == "" {
			t.prefixes[other.Project] = other.Key[:max(strings.LastIndex(other.Key, "-"), 0)]
		}
		if r.Kind == "blocked_by" || r.Kind == "duplicated_by" {
			t.links[r.UUID] = [2]string{other.UUID, i.ID}
		} else {
			t.links[r.UUID] = [2]string{i.ID, other.UUID}
		}
		t.mu.Unlock()
		out = append(out, source.ItemRelation{Kind: kind, Item: t.ref(other.UUID, k)})
	}
	return out, nil
}

var itemKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*-[0-9]+$`)

func (t *tracker) ItemByKey(ctx context.Context, key string) (vendors.ItemRef, error) {
	if !itemKey.MatchString(key) {
		return vendors.ItemRef{}, &vendors.Error{Kind: vendors.ErrNotFound}
	}
	r, err := t.row(ctx, strings.ToUpper(key))
	if err == nil && r.Kind == "epic" {
		err = &vendors.Error{Kind: vendors.ErrNotFound}
	}
	if err != nil {
		return vendors.ItemRef{}, err
	}
	return t.ref(r.UUID, knownIssue{key: r.Key, project: r.Project}), nil
}

func (t *tracker) SearchItems(ctx context.Context, query string, projects []vendors.ProjectRef, limit int) ([]source.Item, error) {
	text := strings.TrimSpace(query)
	if text == "" || limit <= 0 || projects != nil && len(projects) == 0 {
		return nil, nil
	}
	var rows []issue
	if itemKey.MatchString(text) {
		r, err := t.row(ctx, strings.ToUpper(text))
		switch {
		case errors.Is(err, vendors.ErrNotFound):
		case err != nil:
			return nil, err
		case r.Kind != "epic":
			rows = append(rows, r)
		}
	}
	q := url.Values{"q": {text}, "kind": {"issue"}, "order": {"activity"}, "limit": {strconv.Itoa(min(limit, pageSize))}}
	if len(projects) == 1 {
		q.Set("project", projects[0].ID)
	}
	var found struct {
		Items []issue `json:"items"`
	}
	if err := t.get(ctx, "/v1/issues", q, &found); err != nil {
		return nil, err
	}
	rows = unique(append(rows, found.Items...))
	if projects != nil {
		rows = slices.DeleteFunc(rows, func(r issue) bool {
			return !slices.ContainsFunc(projects, func(p vendors.ProjectRef) bool { return p.ID == r.Project })
		})
	}
	return t.items(ctx, rows[:min(len(rows), limit)])
}

// auditFields names the fields of the audit log. Another field keeps the name of the server.
var auditFields = map[string]string{ //nolint:gochecknoglobals // a fixed table that no code changes
	"parent_uuid": "Parent", "epic_uuid": "Epic", "title": "Title", "due_date": "Due", "start_date": "Start", "size": "Estimate",
}

// Timeline: the server has the status names, so statuses and current are not used.
func (t *tracker) Timeline(ctx context.Context, i vendors.ItemRef, _ []source.StatusOption, _ string) ([]source.ActivityEntry, error) {
	var history struct {
		Transitions []struct {
			From string    `json:"from_status"`
			To   string    `json:"to_status"`
			At   time.Time `json:"transitioned_at"`
			By   string    `json:"created_by"`
		} `json:"transitions"`
		Changes []struct {
			Version int       `json:"version"`
			Field   string    `json:"field"`
			Old     string    `json:"old"`
			New     string    `json:"new"`
			Actor   string    `json:"actor_uuid"`
			Channel string    `json:"channel"`
			At      time.Time `json:"at"`
		} `json:"changes"`
	}
	if err := t.get(ctx, issuePath(i.ID)+"/history", nil, &history); err != nil {
		return nil, err
	}
	names, err := t.names(ctx)
	if err != nil {
		return nil, err
	}
	var out []source.ActivityEntry
	add := func(c source.ItemChange, actor string, at time.Time) {
		out = append(out, source.NewActivityEntry("", i.ID, c, actor, i.URL, at))
	}
	status := func(id string) string {
		if n := slices.IndexFunc(statuses, func(s source.StatusOption) bool { return s.ID == id }); n >= 0 {
			return statuses[n].Name
		}
		return id
	}
	for _, m := range history.Transitions {
		add(source.ItemChange{Kind: "status", From: status(m.From), To: status(m.To)}, names[m.By], m.At)
	}
	for _, r := range history.Changes {
		// Version 1 is the creation. A status change is in the transitions.
		if r.Version <= 1 || r.Field == "status" {
			continue
		}
		from, to := auditValue(r.Old), auditValue(r.New)
		var c source.ItemChange
		switch r.Field {
		case "assignee_uuid":
			switch {
			case to != "":
				c = source.ItemChange{Kind: "assigned", User: cmp.Or(names[to], to)}
			case from != "":
				c = source.ItemChange{Kind: "unassigned", User: cmp.Or(names[from], from)}
			default:
				continue
			}
		case "parent_uuid", "epic_uuid":
			t.mu.Lock()
			from, to = cmp.Or(t.issues[from].key, from), cmp.Or(t.issues[to].key, to)
			t.mu.Unlock()
			fallthrough
		default:
			c = source.ItemChange{Kind: "field", Name: cmp.Or(auditFields[r.Field], r.Field), From: from, To: to}
		}
		add(c, cmp.Or(names[r.Actor], r.Channel), r.At)
	}
	// The history stays useful with no comments.
	if comments, err := t.Comments(ctx, i); err == nil {
		for _, c := range comments {
			add(source.ItemChange{Kind: "comments", New: 1, Last: &c}, c.Author, c.CreatedAt)
		}
	}
	slices.SortStableFunc(out, func(a, b source.ActivityEntry) int { return a.At.Compare(b.At) })
	return out, nil
}

// auditValue reads the JSON text of an audit value. A string loses its quotes, and null is no value.
func auditValue(raw string) string {
	if raw == "null" {
		return ""
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		return s
	}
	return raw
}
