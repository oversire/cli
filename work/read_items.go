package work

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	// cliLimit is the byte limit of item.markdown and item.list. MCP cuts each answer itself.
	cliLimit     = 256_000
	listMost     = 1000 // the most rows of item.list
	historyKept  = 200
	activityRead = 500
	detailCap    = 50
	membersKept  = 10 * time.Minute

	keysMost   = 200 // the most keys of one item.get or item.markdown
	eachMost   = 20  // the most items of one call whose tracker reads one item at a time
	eachAtOnce = 4
	eachStart  = 35 * time.Second // no item starts after this, because the caller waits 60 s
	answerMost = 8 << 20          // the most bytes of the items: a member cuts a forwarded answer at 16 MB
)

// Reads answers the read actions of items, activity, intake and projects.
type Reads struct {
	b   *Board
	rel *Relations

	mu      sync.Mutex
	members map[wire.AccountID]memberList
}

type memberList struct {
	at   time.Time
	list []wire.PersonDetail
}

func NewReads(b *Board, rel *Relations) *Reads {
	return &Reads{b: b, rel: rel, members: map[wire.AccountID]memberList{}}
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
	one := arg("key", action.String, key.Help+" Give key or keys.")
	keys := arg("keys", action.Strings, fmt.Sprintf("At most %d item keys, in place of key. The answer is {items, missing, more}: "+
		"give the keys of more in a new call.", keysMost))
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
			r.get, one, keys, arg("full", action.Bool,
				"Add the comments, links, attachments, relations, areas, pictures, siblings, parent and epic.")),
		read("item.history", "Item history", "item history",
			"The timeline of an item: status changes, field changes and comments, oldest first.", r.history,
			key, arg("limit", action.Int, "At most this many entries, the newest.")),
		read("item.list", "Items", "item list",
			"Lists items, active first. Filters: `project`, `group` (a list of todo, progress, review, blocked, done), "+
				"`assignee` (a name, or me), `label`, `text`, `createdSince` (a day as YYYY-MM-DD), `updatedSince`. It lists the loaded "+
				"items: each open item and the newest closed ones. With the `project` of an OverSire project, or with `updatedSince`, "+
				"it also reads all closed items of OverSire projects, the newest first. `offset` gives the next page. Returns {items, total}.",
			r.list, project, arg("group", action.String, "One or more of todo, progress, review, blocked, done. Separate with commas."),
			arg("assignee", action.String, "An assignee name or id, or me."), arg("label", action.String, "A label name."),
			arg("text", action.String, "Words in the key, title or body."),
			arg("createdSince", action.String, "Only items made on this day or later, as YYYY-MM-DD. An item with no creation time is left out."),
			arg("updatedSince", action.String, "Only items that changed on this day or later (YYYY-MM-DD), or at this time (RFC 3339) or later."),
			arg("limit", action.Int, "At most this many items. Default 50, at most 1000."),
			arg("offset", action.Int, "Leave out this many items from the start, for the next page.")),
		read("item.markdown", "Item as Markdown", "item show",
			"Reads one item as Markdown for an agent: title, facts, link, description and all comments, oldest first.", r.markdown, one, keys),
		read("project.list", "Projects", "project ls",
			"Lists the tracked projects with their count of open items, items in progress and blocked items. Returns {projects}.", r.projectList),
		read("project.labels", "Labels", "project labels", "Lists the labels of a project. Returns [{id, name, color}].", r.labels, of),
		read("project.northStar", "North star", "project north-star",
			"Gives the north star of a project: one short text about the goal of the work.", r.northStar, of),
		read("project.people", "Project people", "project people",
			"Lists the tracker members of a project. Use the ids or names with item.assign. Returns [{id, name, me}].", r.people, of),
		read("project.statuses", "Statuses", "project statuses",
			"Lists the statuses of a project with their group and category. Returns [{id, name, group, category, color}].", r.statuses, of),
	}
}

// stamp is a time as the app wrote it: UTC with no fraction. The zero time is empty.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// row gives the facts of an item that each read has.
func (s Snap) row(i provider.Item) wire.ItemRow {
	o, _ := s.option(i.StatusOptionID)
	parent, _ := s.item(i.ParentID)
	return wire.ItemRow{Key: i.Key, Title: i.Title, URL: i.URL, Project: s.Summary.Identifier, Status: o.Name, StatusID: i.StatusOptionID,
		Group: string(s.group(i.StatusOptionID)), Priority: i.Fields[provider.FieldPriority],
		Assignees: append([]string{}, i.Assignees...), Labels: append([]string{}, i.Labels...), Parent: parent.Key,
		UpdatedAt: stamp(i.UpdatedAt), StartDate: i.Fields[provider.FieldStart], DueDate: i.Fields[provider.FieldDue],
		Estimate: i.Fields[provider.FieldEstimate], CreatedAt: stamp(i.CreatedAt)}
}

// subRows gives items as sub-items or siblings.
func (s Snap) subRows(items []provider.Item) []wire.SubItemRow {
	below, out := s.OpenBelow(), []wire.SubItemRow{}
	for _, k := range items {
		o, _ := s.option(k.StatusOptionID)
		out = append(out, wire.SubItemRow{Key: k.Key, Title: k.Title, Status: o.Name, StatusID: k.StatusOptionID, Done: s.finished(k, below)})
	}
	return out
}

// itemRead is the args of item.get and item.markdown.
type itemRead struct {
	Key  string   `json:"key"`
	Keys []string `json:"keys"`
	Full bool     `json:"full"` // item.get only
}

// manyItems is the data of a read with keys, each list in the order of the keys.
type manyItems struct {
	Items   []json.RawMessage `json:"items"`
	Missing []string          `json:"missing"` // no loaded item has the key
	More    []string          `json:"more"`    // not read: give them in a new call
}

// reading is one item of a read, with what its tracker holds.
type reading struct {
	key      string // as the call gives it, in upper case
	it       Item
	s        Snap
	tracker  provider.Tracker // nil: there is no tracker to ask
	read     bool             // false: the read did not start
	silent   bool             // the comments did not load
	comments []provider.Comment
	links    []string
	files    []wire.ItemAttachment
	pictures []string
	notes    []string // the parts that did not load
}

func (x *reading) note(part string) { x.notes = append(x.notes, "The "+part+" did not load.") }

// take adds what the tracker listed for many items in one call. err is that of the call.
func (x *reading) take(ctx context.Context, d provider.ItemDetail, err error, full, links bool) {
	x.read = true
	if err != nil {
		x.silent = true
		if links {
			x.note("links")
		}
		if full {
			x.note("attachments")
		}
		return
	}
	x.comments = d.Comments
	if links {
		x.links = d.Links
	}
	if !full {
		return
	}
	if reader, ok := x.tracker.(provider.AttachmentReader); ok {
		x.files = fileRows(ctx, reader, x.it.Ref(), d.Files, x.note)
	}
	x.pictures = pictureIDs(x.tracker, x.it.Item.Body, x.comments)
}

// load reads the parts of one item from its tracker. full adds the files and the pictures, links the links.
func (x *reading) load(ctx context.Context, full, links bool) {
	ref, t := x.it.Ref(), x.tracker
	x.read = true
	var err error
	if x.comments, err = t.Comments(ctx, ref); err != nil {
		x.silent, x.comments = true, nil
	}
	if lm, ok := t.(provider.LinkManager); ok && links {
		if x.links, err = lm.Links(ctx, ref); err != nil {
			x.note("links")
		}
	}
	if !full {
		return
	}
	if reader, ok := t.(provider.AttachmentReader); ok {
		x.files = attachments(ctx, reader, ref, x.note)
	}
	x.pictures = pictureIDs(t, x.it.Item.Body, x.comments)
}

// find gives the items of the keys of a call. A call with one key fails for an item that no tracker has.
func (r *Reads) find(ctx context.Context, in itemRead) (list []*reading, missing []string, err error) {
	keys := in.Keys
	switch {
	case len(keys) == 0:
		keys = []string{in.Key} // Item refuses an empty key
	case in.Key != "":
		return nil, nil, action.NotAllowed("Give key or keys, not both.")
	case len(keys) > keysMost:
		return nil, nil, action.NotAllowed("Give at most %d keys.", keysMost)
	}
	set := r.b.o.Settings.Now()
	seen := map[string]bool{}
	missing = []string{}
	for _, k := range keys {
		k = strings.ToUpper(strings.TrimSpace(k))
		if seen[k] {
			continue
		}
		seen[k] = true
		var it Item
		if len(in.Keys) == 0 {
			it, err = r.b.ask(ctx, k)
		} else {
			it, err = r.b.Item(k)
		}
		switch {
		case err == nil:
			list = append(list, &reading{key: k, it: it, s: withCategories(it.Project, set)})
		case len(in.Keys) == 0 || !action.Refused(err):
			return nil, nil, err
		default:
			missing = append(missing, k)
		}
	}
	return list, missing, nil
}

// fetch reads what the trackers hold of the items. A tracker that lists details gets one call for all its items.
// Each other tracker gets calls for each item: for at most eachMost items, and none that starts after eachStart.
func (r *Reads) fetch(ctx context.Context, list []*reading, full, links bool) (relations error) {
	start := r.b.o.Now()
	user := provider.WithUser(ctx)
	batches := map[wire.AccountID][]*reading{}
	var each []*reading
	var keys []string
	for _, x := range list {
		account := x.it.Project.Summary.Ref.Account
		t, err := r.b.Tracker(ctx, account)
		if err != nil {
			x.read, x.silent = true, true
			x.note("links, attachments and relations")
			continue
		}
		x.tracker = t
		if _, ok := t.(provider.DetailLister); ok {
			batches[account] = append(batches[account], x)
		} else if len(each) < eachMost {
			each = append(each, x)
		} else {
			continue
		}
		keys = append(keys, x.it.Item.Key)
	}
	var wg sync.WaitGroup
	if full && len(keys) > 0 {
		wg.Go(func() { relations = r.rel.Load(ctx, keys) })
	}
	for _, items := range batches {
		refs := make([]wire.ItemRef, len(items))
		for n, x := range items {
			refs[n] = x.it.Ref()
		}
		details, err := items[0].tracker.(provider.DetailLister).Details(user, refs)
		for _, x := range items {
			x.take(user, details[x.it.Item.Key], err, full, links)
		}
	}
	slots := make(chan struct{}, eachAtOnce)
	for _, x := range each {
		slots <- struct{}{}
		if r.b.o.Now().Sub(start) > eachStart {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			x.load(user, full, links)
		})
	}
	wg.Wait()
	return relations
}

// answer gives the data of a call. With one key it is the data of the item. With keys, the items that were not
// read, and those over the byte limit of the answer, are in more.
func (r *Reads) answer(in itemRead, list []*reading, missing []string, data func(*reading) any) (action.Answer, error) {
	if len(in.Keys) == 0 {
		x := list[0]
		return action.Answer{Summary: x.it.Item.Key + ": " + x.it.Item.Title, Data: data(x)}, nil
	}
	out := manyItems{Items: []json.RawMessage{}, Missing: missing, More: []string{}}
	size := 0
	for _, x := range list {
		if x.read && size <= answerMost {
			raw, err := json.Marshal(data(x))
			if err != nil {
				return action.Answer{}, err
			}
			if size += len(raw); size <= answerMost {
				out.Items = append(out.Items, raw)
				continue
			}
		}
		out.More = append(out.More, x.key)
	}
	return action.Answer{Summary: count(len(out.Items), "item") + ".", Data: out}, nil
}

// silent is the note of a tracker that did not answer.
func (r *Reads) silent(it Item) string {
	return r.b.o.Vendors.Name(it.Project.Summary.Ref.Account.Provider) + " did not answer."
}

func (r *Reads) get(ctx context.Context, c action.Call) (action.Answer, error) {
	var in itemRead
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	list, missing, err := r.find(ctx, in)
	// The page of a deleted item reads it in full, to restore it.
	if action.Refused(err) && len(in.Keys) == 0 && in.Full {
		key := strings.ToUpper(strings.TrimSpace(in.Key))
		if it, ok := r.b.deleted(ctx, key); ok {
			list, err = []*reading{{key: key, it: it, s: withCategories(it.Project, r.b.o.Settings.Now())}}, nil
		}
	}
	if err != nil {
		return action.Answer{}, err
	}
	relations := r.fetch(ctx, list, in.Full, in.Full)
	var p *pageData
	if in.Full {
		if p, err = r.pageData(list, relations); err != nil {
			return action.Answer{}, err
		}
	}
	return r.answer(in, list, missing, func(x *reading) any { return r.view(x, p) })
}

// view gives one item of item.get. p is nil with no full.
func (r *Reads) view(x *reading, p *pageData) any {
	it, s := x.it, x.s
	out := wire.ItemView{ItemRow: s.row(it.Item), Body: strings.TrimSpace(it.Item.Body), Revision: it.Item.Revision,
		CommentCount: it.Item.CommentCount, SubItems: s.subRows(s.Children(it.Item.ID))}
	// The list holds no current comment data, so the comments come from this read.
	last := it.Item.LastComment
	if x.silent {
		out.CommentsNote = r.silent(it) + " The count is from the last read."
	} else {
		out.CommentCount, last = len(x.comments), nil
		if len(x.comments) > 0 {
			last = &x.comments[len(x.comments)-1]
		}
	}
	if last != nil {
		out.LastComment = &wire.LastComment{ID: last.ID, Author: last.Author, CreatedAt: stamp(last.CreatedAt), URL: last.URL, Body: last.Body}
	}
	if p == nil {
		return action.Clip(out, action.ReadLimit)
	}
	for _, c := range x.comments {
		out.Comments = append(out.Comments, commentRow(c))
	}
	r.full(x, p, &out)
	if x.tracker != nil {
		for _, c := range []provider.Capability{provider.CapCommentEdit, provider.CapLinkRemove, provider.CapAttachmentRemove,
			provider.CapItemRemove} {
			if provider.Has(x.tracker, c) {
				out.Can = append(out.Can, string(c))
			}
		}
	}
	if !it.Item.DeletedAt.IsZero() {
		out.Deleted = &wire.ItemDeleted{By: it.Item.UpdatedBy, Agent: it.Item.Agent, At: stamp(it.Item.DeletedAt),
			Until: stamp(it.Item.RestoreBy)}
	}
	return action.Clip(out, cliLimit)
}

func commentRow(c provider.Comment) wire.ItemComment {
	return wire.ItemComment{ID: c.ID, Author: c.Author, Agent: c.Agent, At: stamp(c.CreatedAt), Edited: c.Edited, URL: c.URL, Body: c.Body}
}

func (r *Reads) markdown(ctx context.Context, c action.Call) (action.Answer, error) {
	var in itemRead
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	list, missing, err := r.find(ctx, in)
	if err != nil {
		return action.Answer{}, err
	}
	r.fetch(ctx, list, false, true)
	return r.answer(in, list, missing, func(x *reading) any {
		data := map[string]any{"key": x.it.Item.Key}
		if x.silent {
			data["commentsNote"] = r.silent(x.it) + " The comments are missing."
		}
		links := ""
		if len(x.links) > 0 {
			links = "\n## Links\n- " + strings.Join(x.links, "\n- ") + "\n"
		}
		// The links always stay.
		data["markdown"] = cutLines(x.s.markdown(x.it.Item, x.comments), cliLimit-len(links)) + links
		return data
	})
}

// markdown gives the item for a coding agent: title, facts, link, description and the comments, oldest first.
func (s Snap) markdown(i provider.Item, comments []provider.Comment) string {
	o, _ := s.option(i.StatusOptionID)
	lines := []string{"Project: " + s.Summary.Ref.Account.ID + "/" + s.Summary.Title, "Work item: " + i.Key, "Status: " + cmp.Or(o.Name, "None")}
	if i.Revision > 0 { // for item edit --revision
		lines = append(lines, "Revision: "+strconv.FormatInt(i.Revision, 10))
	}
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
	it, s, err := r.b.open(ctx, c, &in, &in.Key)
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

func (r *Reads) list(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project      string `json:"project"`
		Group        words  `json:"group"`
		Assignee     string `json:"assignee"`
		Label        string `json:"label"`
		Text         string `json:"text"`
		CreatedSince string `json:"createdSince"`
		UpdatedSince string `json:"updatedSince"`
		Limit        *int   `json:"limit"`
		Offset       int    `json:"offset"`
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
	var updated time.Time
	if in.UpdatedSince != "" {
		if updated, err = sinceOf(in.UpdatedSince); err != nil {
			return action.Answer{}, action.NotAllowed("updatedSince must be a date as YYYY-MM-DD, or a time as RFC 3339.")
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
		if i.UpdatedAt.Before(updated) {
			return false
		}
		return slices.ContainsFunc([]string{i.Key, i.Title, i.Body}, func(field string) bool { return strings.Contains(strings.ToLower(field), text) })
	}
	limit := 50
	if in.Limit != nil {
		limit = min(listMost, max(1, *in.Limit))
	}
	extra, err := r.extras(projects)
	if err != nil {
		return action.Answer{}, err
	}
	// The board has a part of the closed items only. A named project, or a time, reads them from the ticket store.
	fromStore := (len(groups) == 0 || groups[string(provider.StatusDone)]) && (in.Project != "" || !updated.IsZero())
	rows, total := []wire.ItemRow{}, 0
	for _, s := range projects {
		var list []provider.Item
		if fromStore && builtin(s.Summary.Ref.Account) {
			if s, list, err = r.every(ctx, s, updated); err != nil {
				return action.Answer{}, err
			}
		} else {
			list = s.Sorted()
		}
		below := s.OpenBelow()
		for _, i := range list {
			if !matches(s, i) {
				continue
			}
			if total++; total > in.Offset && len(rows) < limit {
				rows = append(rows, extra.row(s, i, below))
			}
		}
	}
	summary := fmt.Sprintf("%d items.", total)
	if total == 1 {
		summary = "1 item."
	}
	return action.Answer{Summary: summary, Data: action.Clip(wire.ItemList{Items: rows, Total: total}, cliLimit)}, nil
}

// every gives a built-in project with each open item and each closed one with activity from since on, in one read of
// the ticket store. The list is in page order, but the closed items have the newest activity first.
func (r *Reads) every(ctx context.Context, s Snap, since time.Time) (Snap, []provider.Item, error) {
	t, err := r.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return s, nil, err
	}
	if s.Items, err = t.Items(ctx, s.Summary.Ref, since, 0); err != nil {
		return s, nil, err
	}
	list := s.Sorted()
	done := slices.IndexFunc(list, func(i provider.Item) bool { return s.group(i.StatusOptionID) == provider.StatusDone })
	if done >= 0 { // the done items are last
		slices.SortStableFunc(list[done:], func(a, b provider.Item) int { return b.ActivityAt.Compare(a.ActivityAt) })
	}
	// The parent of a row can be older than since.
	parents := make([]string, len(list))
	for n, i := range list {
		parents[n] = i.ParentID
	}
	s.ProjectSnapshot = r.b.filled(s.ProjectSnapshot, parents)
	return s, list, nil
}

// projects gives the named project, or all loaded projects for no name.
func (r *Reads) projects(name string) ([]Snap, error) {
	if name == "" {
		return r.b.Projects()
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
	marks, err := fleet.NewCollection[wire.ReadMark](r.b.o.Store, wire.CollectionReadMarks, r.b.o.Machine).All()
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
		unread := !s.mine(e.Actor) && marks[strings.ToUpper(cmp.Or(e.ItemKey, item.Key))].ReadAt == nil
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
	text, err := r.b.Vision(s.Summary.Ref)
	if err != nil {
		return action.Answer{}, err
	}
	if text == "" {
		return action.Answer{Summary: s.Summary.Identifier + " has no north star."}, nil
	}
	return action.Answer{Summary: text, Data: map[string]any{"text": text}}, nil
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
