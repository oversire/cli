package work

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

const (
	// cliLimit is the byte limit of item.markdown and item.list for a command. MCP cuts each answer itself.
	cliLimit     = 256_000
	historyKept  = 200
	activityRead = 500
	detailCap    = 50
	membersKept  = 10 * time.Minute
)

// Reads answers the read actions of items, activity, intake and projects.
type Reads struct {
	b *Board

	mu      sync.Mutex
	members map[wire.AccountID]memberList
}

type memberList struct {
	at   time.Time
	list []wire.PersonDetail
}

func NewReads(b *Board) *Reads {
	return &Reads{b: b, members: map[wire.AccountID]memberList{}}
}

// Actions gives the entries of the table.
func (r *Reads) Actions() []action.Spec {
	arg := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help}
	}
	required := func(name, help string) action.Arg {
		return action.Arg{Name: name, Type: action.String, Help: help, Required: true}
	}
	key := required("key", "The item key, for example OVERSIRE-12.")
	project := arg("project", action.String, "The project identifier, for example OVERSIRE.")
	of := required("project", project.Help)
	read := func(id, title, command, help string, run func(context.Context, action.Call) (action.Answer, error), args ...action.Arg) action.Spec {
		return action.Spec{ID: id, Title: title, Kind: action.Read, Command: command, Help: help, Args: args, Run: run}
	}
	return []action.Spec{
		read("activity.list", "Activity", "activity list",
			"Lists the tracker activity, newest first: status changes, comments, assignments. Returns {entries}.", r.activity,
			project, arg("unread", action.Bool, "Only unread entries."), arg("limit", action.Int, "Default 30, at most 200.")),
		read("intake.list", "List intake", "intake list",
			"Lists the intake items of a project, or of all projects that have an intake. Give id for one item. detail adds the body and the labels.",
			r.intake, project, arg("status", action.String, "pending (default), snoozed or all. All is pending and snoozed."),
			arg("id", action.String, "One item: the intake item id, the work item id or the key."),
			arg("detail", action.Bool, "Add the body and the labels."), arg("limit", action.Int, "The most rows. Default 50, at most 200.")),
		read("item.get", "Item", "item show",
			"Reads one item: title, status, group, priority, assignees, labels, parent, Markdown body, sub-items, comment count and the last comment.",
			r.get, key),
		read("item.history", "Item history", "item history",
			"The timeline of an item: status changes, field changes and comments, oldest first.", r.history,
			key, arg("limit", action.Int, "At most this many entries, the newest.")),
		read("item.list", "Items", "item list",
			"Lists the loaded items, active first. Filters: `project`, `group` (a list of todo, progress, review, blocked, done), "+
				"`assignee` (a name, or me), `label`, `text`, `createdSince` (a day as YYYY-MM-DD). It lists loaded items only. Returns {items, total}.",
			r.list, project, arg("group", action.String, "One or more of todo, progress, review, blocked, done. Separate with commas."),
			arg("assignee", action.String, "An assignee name or id, or me."), arg("label", action.String, "A label name."),
			arg("text", action.String, "Words in the key, title or body."),
			arg("createdSince", action.String, "Only items made on this day or later, as YYYY-MM-DD. An item with no creation time is left out."),
			arg("limit", action.Int, "At most this many items. Default 50, at most 200.")),
		read("item.markdown", "Item as Markdown", "item show",
			"Reads one item as Markdown for an agent: title, facts, link, description and all comments, oldest first.", r.markdown, key),
		read("project.labels", "Labels", "project labels", "Lists the labels of a project. Returns [{id, name, color}].", r.labels, of),
		read("project.northStar", "North star", "project north-star",
			"Gives the north star of a project: one short text about the goal of the work.", r.northStar, of),
		read("project.people", "Project people", "project people",
			"Lists the tracker members of a project. Use the ids or names with item.assign. Returns [{id, name, me}].", r.people, of),
		read("project.statuses", "Statuses", "project statuses",
			"Lists the statuses of a project with their group and category. Returns [{id, name, group, category, color}].", r.statuses, of),
	}
}

// facts is one item, as the item page of the app shows it.
type facts struct {
	Key       string   `json:"key"`
	Title     string   `json:"title"`
	URL       string   `json:"url"`
	Project   string   `json:"project"`
	Status    string   `json:"status,omitempty"`
	Group     string   `json:"group"`
	Priority  string   `json:"priority,omitempty"`
	Assignees []string `json:"assignees"`
	Labels    []string `json:"labels"`
	Parent    string   `json:"parent,omitempty"`
	UpdatedAt string   `json:"updatedAt"`
	Body      string   `json:"body,omitempty"`
	StartDate string   `json:"startDate,omitempty"`
	DueDate   string   `json:"dueDate,omitempty"`
	Estimate  string   `json:"estimate,omitempty"`
	CreatedAt string   `json:"createdAt,omitempty"`
}

// stamp is a time as the app wrote it: UTC with no fraction. The zero time is empty.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (s Snap) facts(i provider.Item) facts {
	o, _ := s.option(i.StatusOptionID)
	parent, _ := s.item(i.ParentID)
	return facts{Key: i.Key, Title: i.Title, URL: i.URL, Project: s.Summary.Identifier, Status: o.Name,
		Group: string(s.group(i.StatusOptionID)), Priority: i.Fields[provider.FieldPriority],
		Assignees: append([]string{}, i.Assignees...), Labels: append([]string{}, i.Labels...), Parent: parent.Key,
		UpdatedAt: stamp(i.UpdatedAt), StartDate: i.Fields[provider.FieldStart], DueDate: i.Fields[provider.FieldDue],
		Estimate: i.Fields[provider.FieldEstimate], CreatedAt: stamp(i.CreatedAt)}
}

type subItem struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status,omitempty"`
	Done   bool   `json:"done"`
}

type comment struct {
	ID        string `json:"id"`
	Author    string `json:"author,omitempty"`
	CreatedAt string `json:"createdAt"`
	URL       string `json:"url"`
	Body      string `json:"body,omitempty"`
}

// item decodes the args into in and finds the item of the key.
func (r *Reads) item(c action.Call, in any, key *string) (Item, Snap, error) {
	if err := c.Decode(in); err != nil {
		return Item{}, Snap{}, err
	}
	it, err := r.b.Item(*key)
	if err != nil {
		return Item{}, Snap{}, err
	}
	return it, withCategories(it.Project, r.b.o.Settings.Now()), nil
}

func (r *Reads) comments(ctx context.Context, it Item) ([]provider.Comment, error) {
	t, err := r.b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return nil, err
	}
	return t.Comments(provider.WithUser(ctx), it.Ref())
}

// silent is the note of a tracker that did not answer.
func (r *Reads) silent(it Item) string {
	return r.b.o.Vendors.Name(it.Project.Summary.Ref.Account.Provider) + " did not answer."
}

func (r *Reads) get(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
	}
	it, s, err := r.item(c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	out := struct {
		facts
		SubItems     []subItem `json:"subItems"`
		CommentCount int       `json:"commentCount"`
		LastComment  *comment  `json:"lastComment,omitempty"`
		CommentsNote string    `json:"commentsNote,omitempty"`
	}{facts: s.facts(it.Item), SubItems: []subItem{}, CommentCount: it.Item.CommentCount}
	out.Body = strings.TrimSpace(it.Item.Body)
	below := s.openBelow()
	for _, k := range s.Children(it.Item.ID) {
		o, _ := s.option(k.StatusOptionID)
		out.SubItems = append(out.SubItems, subItem{Key: k.Key, Title: k.Title, Status: o.Name, Done: s.finished(k, below)})
	}
	// The list holds no current comment data, so read the comments now.
	last := it.Item.LastComment
	if list, err := r.comments(ctx, it); err != nil {
		out.CommentsNote = r.silent(it) + " The count is from the last read."
	} else {
		out.CommentCount, last = len(list), nil
		if len(list) > 0 {
			last = &list[len(list)-1]
		}
	}
	if last != nil {
		out.LastComment = &comment{ID: last.ID, Author: last.Author, CreatedAt: stamp(last.CreatedAt), URL: last.URL, Body: last.Body}
	}
	return action.Answer{Summary: it.Item.Key + ": " + it.Item.Title, Data: action.Clip(out, action.ReadLimit)}, nil
}

func (r *Reads) markdown(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
	}
	it, s, err := r.item(c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	data := map[string]any{"key": it.Item.Key}
	comments, err := r.comments(ctx, it)
	if err != nil {
		data["commentsNote"] = r.silent(it) + " The comments are missing."
		comments = nil
	}
	links := ""
	if t, err := r.b.Tracker(ctx, it.Project.Summary.Ref.Account); err == nil {
		if lm, ok := t.(provider.LinkManager); ok {
			if urls, err := lm.Links(provider.WithUser(ctx), it.Ref()); err == nil && len(urls) > 0 {
				links = "\n## Links\n- " + strings.Join(urls, "\n- ") + "\n"
			}
		}
	}
	limit := action.ReadLimit
	if c.Door == action.DoorCLI {
		limit = cliLimit
	}
	// The links always stay.
	data["markdown"] = cutLines(s.markdown(it.Item, comments), limit-len(links)) + links
	return action.Answer{Summary: it.Item.Key + ": " + it.Item.Title, Data: data}, nil
}

// markdown gives the item for a coding agent: title, facts, link, description and the comments, oldest first.
func (s Snap) markdown(i provider.Item, comments []provider.Comment) string {
	o, _ := s.option(i.StatusOptionID)
	lines := []string{"Project: " + s.Summary.Ref.Account.ID + "/" + s.Summary.Title, "Work item: " + i.Key, "Status: " + cmp.Or(o.Name, "None")}
	var names []string
	for name := range i.Fields {
		if name != "Status" && name != "Title" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		lines = append(lines, name+": "+i.Fields[name])
	}
	if len(i.Labels) > 0 {
		lines = append(lines, "Labels: "+strings.Join(i.Labels, ", "))
	}
	if len(i.Assignees) > 0 {
		lines = append(lines, "Assignees: @"+strings.Join(i.Assignees, ", @"))
	}
	out := "# " + i.Title + "\n\n" + strings.Join(lines, " · ") + "\n" + i.URL + "\n\n" +
		cmp.Or(strings.TrimSpace(i.Body), "_No description_") + "\n\n## Comments\n"
	if len(comments) == 0 {
		return out + "_None_\n"
	}
	comments = slices.Clone(comments)
	slices.SortStableFunc(comments, func(a, b provider.Comment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	for _, c := range comments {
		out += fmt.Sprintf("- @%s (%s): %s\n", cmp.Or(c.Author, "someone"), c.CreatedAt.UTC().Format(time.DateOnly),
			strings.ReplaceAll(strings.TrimSpace(c.Body), "\n", "\n  "))
	}
	return out
}

// cutLines cuts the text at the last line end before limit bytes and adds a note line.
func cutLines(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	limit = max(0, limit)
	head := text[:limit]
	if n := strings.LastIndexByte(head, '\n'); n >= 0 {
		head = head[:n]
	}
	return fmt.Sprintf("%s\n\n_The text is cut at %d bytes._\n", strings.ToValidUTF8(head, "\uFFFD"), limit)
}

// limitOf gives a limit from 1 to 200.
func limitOf(given *int, fallback int) int {
	if given != nil {
		fallback = *given
	}
	return min(200, max(1, fallback))
}

func (r *Reads) history(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key   string `json:"key"`
		Limit *int   `json:"limit"`
	}
	it, s, err := r.item(c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	t, err := r.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return action.Answer{}, err
	}
	timeline, err := Need[provider.TimelineReader](r.b, t, "timeline")
	if err != nil {
		return action.Answer{}, err
	}
	present, _ := s.option(it.Item.StatusOptionID)
	all, err := timeline.Timeline(provider.WithUser(ctx), it.Ref(), s.StatusOptions, present.Name)
	data := map[string]any{"entries": []any{}}
	if err != nil {
		data["historyNote"] = r.silent(it)
	}
	if err != nil || len(all) == 0 {
		return action.Answer{Summary: "No history.", Data: data}, nil
	}
	slices.SortStableFunc(all, func(a, b provider.ActivityEntry) int { return a.At.Compare(b.At) })
	all = all[max(0, len(all)-historyKept):]
	all = all[max(0, len(all)-limitOf(in.Limit, 50)):]
	rows := make([]map[string]any, len(all))
	for n, e := range all {
		kind := e.Change.Kind
		if kind == "comments" {
			kind = "comment"
		}
		rows[n] = map[string]any{"at": stamp(e.At), "actor": orNull(e.Actor), "kind": kind, "text": e.Text, "itemKey": it.Item.Key}
	}
	data["entries"] = rows
	return action.Answer{Summary: entries(len(rows)) + " for " + it.Item.Key + ".", Data: action.Clip(data, action.ReadLimit)}, nil
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func entries(n int) string {
	if n == 1 {
		return "1 entry"
	}
	return fmt.Sprintf("%d entries", n)
}

// words is a list of words: an array, or one string with commas.
type words []string

func (w *words) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) != nil {
		return json.Unmarshal(b, (*[]string)(w))
	}
	for part := range strings.SplitSeq(one, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*w = append(*w, part)
		}
	}
	return nil
}

func (r *Reads) list(_ context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project      string `json:"project"`
		Group        words  `json:"group"`
		Assignee     string `json:"assignee"`
		Label        string `json:"label"`
		Text         string `json:"text"`
		CreatedSince string `json:"createdSince"`
		Limit        *int   `json:"limit"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	projects, err := r.projects(in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	var since time.Time
	if in.CreatedSince != "" {
		if since, err = time.ParseInLocation(time.DateOnly, strings.TrimSpace(in.CreatedSince), time.Local); err != nil {
			return action.Answer{}, action.NotAllowed("createdSince must be a date as YYYY-MM-DD.")
		}
	}
	groups := map[string]bool{}
	for _, g := range in.Group {
		groups[strings.ToLower(g)] = true
	}
	text := strings.ToLower(strings.TrimSpace(in.Text))
	matches := func(s Snap, i provider.Item) bool {
		if len(groups) > 0 && !groups[string(s.group(i.StatusOptionID))] {
			return false
		}
		if who := in.Assignee; who != "" && !slices.ContainsFunc(i.Assignees, func(a string) bool {
			if strings.EqualFold(who, "me") {
				return a != "" && (strings.EqualFold(a, s.Me) || strings.EqualFold(a, s.MeID))
			}
			return strings.EqualFold(a, who)
		}) {
			return false
		}
		if in.Label != "" && !slices.ContainsFunc(i.Labels, func(l string) bool { return strings.EqualFold(l, in.Label) }) {
			return false
		}
		if !since.IsZero() && (i.CreatedAt.IsZero() || i.CreatedAt.Before(since)) {
			return false
		}
		return slices.ContainsFunc([]string{i.Key, i.Title, i.Body}, func(field string) bool { return strings.Contains(strings.ToLower(field), text) })
	}
	rows, total, limit := []facts{}, 0, limitOf(in.Limit, 50)
	for _, s := range projects {
		for _, i := range s.Sorted() {
			if !matches(s, i) {
				continue
			}
			if total++; len(rows) < limit {
				rows = append(rows, s.facts(i))
			}
		}
	}
	most := action.ReadLimit
	if c.Door == action.DoorCLI {
		most = cliLimit
	}
	summary := fmt.Sprintf("%d items.", total)
	if total == 1 {
		summary = "1 item."
	}
	return action.Answer{Summary: summary, Data: action.Clip(map[string]any{"items": rows, "total": total}, most)}, nil
}

// projects gives the named project, or all loaded projects for no name.
func (r *Reads) projects(name string) ([]Snap, error) {
	if name == "" {
		return r.b.projects()
	}
	s, err := r.b.Project(name)
	return []Snap{s}, err
}

func (r *Reads) activity(_ context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project string `json:"project"`
		Unread  bool   `json:"unread"`
		Limit   *int   `json:"limit"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	projects, err := r.projects(in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	prefix := ""
	if in.Project != "" {
		prefix = projects[0].Summary.Ref.StoreKey() + "|"
	}
	all, err := r.b.o.Docs.Activity(prefix, time.Time{})
	if err != nil {
		return action.Answer{}, err
	}
	marks, err := store.NewCollection[wire.ReadMark](r.b.o.Store, wire.CollectionReadMarks, r.b.o.Machine).All()
	if err != nil {
		return action.Answer{}, err
	}
	loaded := map[string]Snap{}
	for _, s := range projects {
		loaded[s.Summary.Ref.StoreKey()] = s
	}
	rows, limit := []map[string]any{}, limitOf(in.Limit, 30)
	for _, e := range all[:min(len(all), activityRead)] {
		s := loaded[e.ProjectKey]
		item, _ := s.item(e.ItemID)
		// The user did not make this change, and did not read the item.
		mine := e.Actor != "" && (strings.EqualFold(e.Actor, s.Me) || strings.EqualFold(e.Actor, s.MeID))
		unread := !mine && marks[strings.ToUpper(cmp.Or(e.ItemKey, item.Key))].ReadAt == nil
		if in.Unread && !unread {
			continue
		}
		rows = append(rows, map[string]any{"at": stamp(e.At), "key": orNull(item.Key), "text": e.Text, "actor": orNull(e.Actor),
			"unread": unread, "url": e.URL})
		if len(rows) == limit {
			break
		}
	}
	return action.Answer{Summary: entries(len(rows)) + ".", Data: action.Clip(map[string]any{"entries": rows}, action.ReadLimit)}, nil
}

type intakeRow struct {
	Project      string   `json:"project"`
	ID           string   `json:"id"`
	WorkItemID   string   `json:"workItemId"`
	Title        string   `json:"title"`
	CreatedAt    string   `json:"createdAt"`
	Status       string   `json:"status"`
	Key          string   `json:"key,omitempty"`
	Priority     string   `json:"priority,omitempty"`
	Author       string   `json:"author,omitempty"`
	Source       string   `json:"source,omitempty"`
	SnoozedUntil string   `json:"snoozedUntil,omitempty"`
	Body         *string  `json:"body,omitempty"`
	Labels       []string `json:"labels,omitzero"`
}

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
	rows := make([]intakeRow, len(shown))
	for n, f := range shown {
		i := f.hit.Item
		rows[n] = intakeRow{Project: f.s.Summary.Identifier, ID: i.ID, WorkItemID: i.WorkItemID, Title: i.Name, CreatedAt: stamp(i.CreatedAt),
			Status: string(cmp.Or(i.Status, provider.IntakePending)), Key: f.hit.Key, Priority: i.Priority, Author: i.Author,
			Source: i.Source, SnoozedUntil: stamp(i.SnoozedUntil)}
		if d, ok := details[i.WorkItemID]; ok {
			rows[n].Body, rows[n].Labels = &d.Body, append([]string{}, d.Labels...)
		}
	}
	summary := fmt.Sprintf("%d intake items.", len(all))
	if len(all) == 1 {
		summary = "1 intake item."
	}
	return action.Answer{Summary: summary, Data: map[string]any{"items": rows, "total": len(all)}}, nil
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

// project decodes the args and finds the project.
func (r *Reads) project(c action.Call) (Snap, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return Snap{}, err
	}
	return r.b.Project(in.Project)
}

func (r *Reads) northStar(_ context.Context, c action.Call) (action.Answer, error) {
	s, err := r.project(c)
	if err != nil {
		return action.Answer{}, err
	}
	type entry struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	// The vision entry of the project memory has a fixed id.
	v, ok, err := store.NewCollection[entry](r.b.o.Store, "memory", r.b.o.Machine).Get("vision-" + s.Summary.Ref.StoreKey())
	if err != nil {
		return action.Answer{}, err
	}
	if !ok || v.Kind != "vision" {
		return action.Answer{Summary: s.Summary.Identifier + " has no north star."}, nil
	}
	return action.Answer{Summary: v.Text, Data: map[string]any{"text": v.Text}}, nil
}

func (r *Reads) statuses(_ context.Context, c action.Call) (action.Answer, error) {
	s, err := r.project(c)
	if err != nil {
		return action.Answer{}, err
	}
	rows := []map[string]any{}
	for _, o := range s.StatusOptions {
		row := map[string]any{"id": o.ID, "name": o.Name, "category": s.category(o), "color": o.Color}
		if o.Group != "" {
			row["group"] = o.Group
		}
		rows = append(rows, row)
	}
	return action.Answer{Summary: fmt.Sprintf("%d statuses in %s.", len(rows), s.Summary.Identifier), Data: rows}, nil
}

func (r *Reads) labels(ctx context.Context, c action.Call) (action.Answer, error) {
	s, err := r.project(c)
	if err != nil {
		return action.Answer{}, err
	}
	t, err := r.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return action.Answer{}, err
	}
	lm, err := Need[provider.LabelManager](r.b, t, "labels")
	if err != nil {
		return action.Answer{}, err
	}
	list, err := lm.Labels(provider.WithUser(ctx), s.Summary.Ref)
	if err != nil {
		return action.Answer{}, err
	}
	rows := []map[string]any{}
	for _, l := range list {
		rows = append(rows, map[string]any{"id": l.ID, "name": l.Name, "color": l.Color})
	}
	return action.Answer{Summary: fmt.Sprintf("%d labels in %s.", len(rows), s.Summary.Identifier), Data: rows}, nil
}

func (r *Reads) people(ctx context.Context, c action.Call) (action.Answer, error) {
	s, err := r.project(c)
	if err != nil {
		return action.Answer{}, err
	}
	list, err := r.memberList(ctx, s.Summary.Ref.Account)
	if err != nil {
		return action.Answer{}, err
	}
	rows := []map[string]any{}
	for _, p := range list {
		rows = append(rows, map[string]any{"id": p.ID, "name": p.Name, "me": p.ID == s.MeID})
	}
	return action.Answer{Summary: fmt.Sprintf("%d people in %s.", len(rows), s.Summary.Identifier), Data: rows}, nil
}

// memberList keeps the members of an account for 10 minutes.
func (r *Reads) memberList(ctx context.Context, account wire.AccountID) ([]wire.PersonDetail, error) {
	now := r.b.o.Now()
	r.mu.Lock()
	kept, ok := r.members[account]
	r.mu.Unlock()
	if ok && now.Sub(kept.at) < membersKept {
		return kept.list, nil
	}
	t, err := r.b.Tracker(ctx, account)
	if err != nil {
		return nil, err
	}
	ml, err := Need[provider.MemberLister](r.b, t, "member list")
	if err != nil {
		return nil, err
	}
	list, err := ml.Members(provider.WithUser(ctx))
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.members[account] = memberList{now, list}
	return list, nil
}
