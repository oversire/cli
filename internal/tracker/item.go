package tracker

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/oversire/cli/internal/core/event"
)

// Retention is the time that a deleted item or file stays.
const Retention = 30 * 24 * time.Hour

var (
	keyRefPattern   = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]*)-([0-9]+)$`)
	keyWordsPattern = regexp.MustCompile(`^(?:([A-Za-z][A-Za-z0-9]*)[- ]([0-9]+)|([0-9]+) ([A-Za-z][A-Za-z0-9]*))$`)
)

type Item struct {
	ID, Project, Key string
	Number           int
	Title, Body      string
	Status           string // the id of the status
	State, Group     string // the name and the group of the status
	Priority         string
	Estimate         string
	StartDay, DueDay string // YYYY-MM-DD
	Parent           string // the id of the parent
	ParentKey        string
	Epic             string // the id of the epic
	Triage           string // "": not in the intake
	SnoozedUntil     time.Time
	DuplicateOf      string
	Revision         int64
	// Author and UpdatedBy are names of people. AuthorAgent and Agent name the agent of the change, if one did it.
	Author, AuthorAgent string
	UpdatedBy, Agent    string
	CreatedAt           time.Time
	UpdatedAt           time.Time
	ActivityAt          time.Time
	ArchivedAt          time.Time
	DeletedAt           time.Time
	Labels              []Label
	Assignees           []Person
	Comments            int
	LastComment         *Comment

	textRevision int64
	textBy       string
	textAt       time.Time
}

type Comment struct {
	ID, Item, Body      string
	Author, Agent       string
	CreatedAt, EditedAt time.Time
}

type Link struct{ ID, URL, Title string }

// ItemFilter selects items. A zero field does not limit.
type ItemFilter struct {
	Project string
	IDs     []string
	// Since and Limit select the newest items by activity. Each open item comes too.
	Since time.Time
	Limit int
	// Archived, Deleted and Triage add these items.
	Archived, Deleted, Triage bool
	Short                     bool // no body, labels, assignees or comments
}

// where is the condition of the items that the filter shows, on the alias i.
func (f ItemFilter) where() (string, []any) {
	conds, args := []string{"1"}, []any{}
	if !f.Archived {
		conds = append(conds, "i.archived_at = 0")
	}
	if !f.Deleted {
		conds = append(conds, "i.deleted_at = 0")
	}
	if !f.Triage {
		conds = append(conds, "i.triage = ''")
	}
	if f.Project != "" {
		conds, args = append(conds, "i.project_id = ?"), append(args, f.Project)
	}
	if f.IDs != nil {
		conds, args = append(conds, "i.id IN (SELECT value FROM json_each(?))"), append(args, list(f.IDs))
	}
	return strings.Join(conds, " AND "), args
}

// Items gives the items that f selects, the newest activity first.
func (s *Store) Items(ctx context.Context, f ItemFilter) ([]Item, error) {
	where, args := f.where()
	if f.Limit > 0 || !f.Since.IsZero() {
		limit := f.Limit
		if limit <= 0 {
			limit = -1
		}
		newest := "SELECT i.id FROM items i WHERE " + where + " AND i.activity_at >= ? ORDER BY i.activity_at DESC, i.number DESC LIMIT ?"
		args = slices.Concat(args, args, []any{millis(f.Since), limit})
		where += " AND (COALESCE(s.grp, '') NOT IN ('completed', 'cancelled') OR i.id IN (" + newest + "))"
	}
	q := s.reads(ctx)
	items, err := s.queryItems(ctx, q, !f.Short, where+" ORDER BY i.activity_at DESC, i.number DESC", args...)
	if err != nil || f.Short {
		return items, err
	}
	return items, fill(ctx, q, items)
}

// Item gives one item that is not deleted.
func (s *Store) Item(ctx context.Context, id string) (Item, error) {
	return s.one(ctx, s.reads(ctx), id, "i.id = ?", id)
}

// ItemByRef gives the item of a key, of an old key, of an id, or of the id, key or URL that it had before a move.
func (s *Store) ItemByRef(ctx context.Context, ref string) (Item, error) {
	ref = strings.TrimSpace(ref)
	q := s.reads(ctx)
	where, args := "i.id = ?", []any{ref}
	if byKey, keys := keyWhere(ref); byKey != "" {
		where, args = byKey, keys
	}
	it, err := s.one(ctx, q, ref, where, args...)
	if !errors.Is(err, ErrNotFound) {
		return it, err
	}
	url := strings.TrimSuffix(ref, "/")
	if url == "" { // the origins with no key or URL hold ""
		return Item{}, err
	}
	return s.one(ctx, q, ref, `i.id IN (SELECT item_id FROM origins WHERE kind = 'item'
		AND (old_id = ? OR old_key = ? OR url IN (?, ?)))`, ref, ref, url, url+"/")
}

// keyWhere selects the item of a key or an old key. It gives "" when ref is not a key.
func keyWhere(ref string) (string, []any) {
	m := keyRefPattern.FindStringSubmatch(ref)
	if m == nil {
		return "", nil
	}
	n, _ := strconv.Atoi(m[2]) // the pattern has only digits
	key := strings.ToUpper(m[1])
	return "i.number = ? AND (p.key = ? OR EXISTS(SELECT 1 FROM json_each(p.old_keys) WHERE value = ?))", []any{n, key, key}
}

// DeletedItem gives the deleted item of a key.
func (s *Store) DeletedItem(ctx context.Context, key string) (Item, error) {
	where, args := keyWhere(key)
	if where == "" {
		return Item{}, fmt.Errorf("%w: item %s", ErrNotFound, key)
	}
	q := s.reads(ctx)
	items, err := s.queryItems(ctx, q, true, "i.deleted_at != 0 AND "+where, args...)
	if err != nil {
		return Item{}, err
	}
	if len(items) == 0 {
		return Item{}, fmt.Errorf("%w: no deleted item %s", ErrNotFound, key)
	}
	return items[0], fill(ctx, q, items)
}

// one gives the first item of where that is not deleted, with all its data.
func (s *Store) one(ctx context.Context, q querier, ref, where string, args ...any) (Item, error) {
	items, err := s.queryItems(ctx, q, true, "i.deleted_at = 0 AND "+where+" LIMIT 1", args...)
	if err != nil {
		return Item{}, err
	}
	if len(items) == 0 {
		return Item{}, fmt.Errorf("%w: item %s", ErrNotFound, ref)
	}
	return items[0], fill(ctx, q, items)
}

// queryItems reads the rows of the items that where selects. It reads no labels, people or comments.
func (s *Store) queryItems(ctx context.Context, q querier, withBody bool, where string, args ...any) ([]Item, error) {
	body := "''"
	if withBody {
		body = "i.body"
	}
	var out []Item
	err := each(ctx, q, func(rows *sql.Rows) error {
		var it Item
		var number, snoozed, textAt, created, updated, activity, archived, deleted int64
		err := rows.Scan(&it.ID, &it.Project, &it.Key, &number, &it.Title, &it.Body, &it.Status, &it.State, &it.Group,
			&it.Priority, &it.Estimate, &it.StartDay, &it.DueDay, &it.Parent, &it.ParentKey, &it.Epic, &it.Triage, &snoozed,
			&it.DuplicateOf, &it.Revision, &it.textRevision, &it.textBy, &textAt, &it.Author, &it.AuthorAgent, &it.UpdatedBy,
			&it.Agent, &created, &updated, &activity, &archived, &deleted)
		it.Number = int(number)
		it.Key += "-" + strconv.Itoa(it.Number)
		it.SnoozedUntil, it.textAt = moment(snoozed), moment(textAt)
		it.CreatedAt, it.UpdatedAt, it.ActivityAt = moment(created), moment(updated), moment(activity)
		it.ArchivedAt, it.DeletedAt = moment(archived), moment(deleted)
		if it.Triage == triageSnoozed && !it.SnoozedUntil.After(s.now()) {
			it.Triage = triagePending // a snooze ends at its time, with no job
		}
		out = append(out, it)
		return err
	}, `SELECT i.id, i.project_id, p.key, COALESCE(i.number, 0), i.title, `+body+`, i.status_id, COALESCE(s.name, ''),
		COALESCE(s.grp, ''), i.priority, i.estimate, i.start_day, i.due_day, i.parent_id,
		COALESCE(pp.key || '-' || pi.number, ''), COALESCE(ei.epic_id, ''), i.triage, i.snoozed_until, i.duplicate_of,
		i.revision, i.text_revision, i.text_by, i.text_at, COALESCE(a.name, ''), i.author_agent, COALESCE(u.name, ''),
		i.updated_agent, i.created_at, i.updated_at, i.activity_at, i.archived_at, i.deleted_at
		FROM items i JOIN projects p ON p.id = i.project_id AND p.account = '`+account+`'
		LEFT JOIN statuses s ON s.id = i.status_id
		LEFT JOIN items pi ON pi.id = i.parent_id LEFT JOIN projects pp ON pp.id = pi.project_id
		LEFT JOIN epic_items ei ON ei.item_id = i.id
		LEFT JOIN people a ON a.id = i.author LEFT JOIN people u ON u.id = i.updated_by
		WHERE `+where, args...)
	return out, err
}

// fill adds the labels, the people and the comments of the items, with one query for each.
func fill(ctx context.Context, q querier, items []Item) error {
	at, ids := map[string]*Item{}, make([]string, len(items))
	for i := range items {
		at[items[i].ID], ids[i] = &items[i], items[i].ID
	}
	in := list(ids)
	err := each(ctx, q, func(rows *sql.Rows) error {
		var item string
		var l Label
		err := rows.Scan(&item, &l.ID, &l.Name, &l.Color)
		at[item].Labels = append(at[item].Labels, l)
		return err
	}, `SELECT il.item_id, l.id, l.name, l.color FROM item_labels il JOIN labels l ON l.id = il.label_id
		WHERE il.item_id IN (SELECT value FROM json_each(?)) ORDER BY l.name`, in)
	if err != nil {
		return err
	}
	err = each(ctx, q, func(rows *sql.Rows) error {
		var item string
		var p Person
		err := rows.Scan(&item, &p.ID, &p.Name, &p.User)
		at[item].Assignees = append(at[item].Assignees, p)
		return err
	}, `SELECT ip.item_id, p.id, p.name, p.user FROM item_people ip JOIN people p ON p.id = ip.person_id
		WHERE ip.item_id IN (SELECT value FROM json_each(?)) ORDER BY p.name`, in)
	if err != nil {
		return err
	}
	return each(ctx, q, func(rows *sql.Rows) error {
		var c Comment
		var created, edited int64
		var count int
		err := rows.Scan(&c.ID, &c.Item, &c.Body, &c.Author, &c.Agent, &created, &edited, &count)
		c.CreatedAt, c.EditedAt = moment(created), moment(edited)
		at[c.Item].Comments, at[c.Item].LastComment = count, &c
		return err
	}, `SELECT id, item_id, body, author, agent, created_at, edited_at, n FROM (
		SELECT c.id, c.item_id, c.body, COALESCE(p.name, '') AS author, c.agent, c.created_at, c.edited_at,
			COUNT(*) OVER (PARTITION BY c.item_id) AS n,
			ROW_NUMBER() OVER (PARTITION BY c.item_id ORDER BY c.created_at DESC, c.rowid DESC) AS newest
		FROM comments c LEFT JOIN people p ON p.id = c.author
		WHERE c.item_id IN (SELECT value FROM json_each(?)) AND c.deleted_at = 0) WHERE newest = 1`, in)
}

// Comments gives the comments of each item by its id, oldest first.
func (s *Store) Comments(ctx context.Context, items []string) (map[string][]Comment, error) {
	out := map[string][]Comment{}
	err := each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var c Comment
		var created, edited int64
		err := rows.Scan(&c.ID, &c.Item, &c.Body, &c.Author, &c.Agent, &created, &edited)
		c.CreatedAt, c.EditedAt = moment(created), moment(edited)
		out[c.Item] = append(out[c.Item], c)
		return err
	}, `SELECT c.id, c.item_id, c.body, COALESCE(p.name, ''), c.agent, c.created_at, c.edited_at
		FROM comments c LEFT JOIN people p ON p.id = c.author
		WHERE c.item_id IN (SELECT value FROM json_each(?)) AND c.deleted_at = 0 ORDER BY c.created_at, c.rowid`, list(items))
	return out, err
}

// Links gives the links of each item by its id.
func (s *Store) Links(ctx context.Context, items []string) (map[string][]Link, error) {
	out := map[string][]Link{}
	err := each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var item string
		var l Link
		err := rows.Scan(&item, &l.ID, &l.URL, &l.Title)
		out[item] = append(out[item], l)
		return err
	}, "SELECT item_id, id, url, title FROM links WHERE item_id IN (SELECT value FROM json_each(?)) ORDER BY rowid", list(items))
	return out, err
}

// KeyOf gives the key that the words name: "eng-1", "eng 1" and "1 eng" are ENG-1. Else it gives "".
func KeyOf(words string) string {
	m := keyWordsPattern.FindStringSubmatch(strings.Join(strings.Fields(words), " "))
	if m == nil {
		return ""
	}
	return strings.ToUpper(cmp.Or(m[1], m[4])) + "-" + cmp.Or(m[2], m[3])
}

// NumberOf gives the number that the words name, as "240" or "#240". Else it gives 0.
func NumberOf(words string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(words), "#"))
	if err != nil {
		return 0
	}
	return max(n, 0)
}

// Search gives the items that have each word, or a word that starts with it, in the key, the title, the body or the
// comments, also the items that wait in the intake. nil projects searches all projects. The item of the key comes
// first, then the items of the number, then the best text, then the newest activity.
func (s *Store) Search(ctx context.Context, words string, projects []string, limit int) ([]Item, error) {
	var terms []string
	for _, w := range strings.Fields(words) {
		// A word with no letter and no digit has no token.
		if strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			term := `"` + strings.ReplaceAll(w, `"`, `""`) + `"*`
			// One letter starts a word of most bodies, and the rank of all of them is slow.
			if utf8.RuneCountInString(w) == 1 {
				term = "{key title} : " + term
			}
			terms = append(terms, term)
		}
	}
	if len(terms) == 0 {
		return nil, nil
	}
	// An old key of a project is not in the text index. Thus the key has its own condition.
	exact, exactArgs := "NULL", []any{}
	if key := KeyOf(words); key != "" {
		exact, exactArgs = keyWhere(key)
	}
	where, args := ItemFilter{Triage: true}.where()
	where, args = where+" AND i.triage IN ('', ?, ?)", append(args, triagePending, triageSnoozed)
	if projects != nil {
		where, args = where+" AND i.project_id IN (SELECT value FROM json_each(?))", append(args, list(projects))
	}
	q := s.reads(ctx)
	var ids []string
	err := each(ctx, q, func(rows *sql.Rows) error {
		var id string
		err := rows.Scan(&id)
		ids = append(ids, id)
		return err
	}, `WITH t AS MATERIALIZED (SELECT rowid AS row, bm25(item_text, 10.0, 5.0, 1.0, 1.0) AS score FROM item_text
			WHERE item_text MATCH ?)
		SELECT i.id FROM items i JOIN projects p ON p.id = i.project_id AND p.account = '`+account+`'
		LEFT JOIN t ON t.row = i.row
		WHERE (t.row IS NOT NULL OR (`+exact+`)) AND `+where+`
		ORDER BY (`+exact+`) DESC, i.number = ? DESC, t.score, i.activity_at DESC LIMIT ?`,
		slices.Concat([]any{strings.Join(terms, " ")}, exactArgs, args, exactArgs, []any{NumberOf(words), limit})...)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	items, err := s.queryItems(ctx, q, true, "i.id IN (SELECT value FROM json_each(?))", list(ids))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(items, func(a, b Item) int { return cmp.Compare(slices.Index(ids, a.ID), slices.Index(ids, b.ID)) })
	return items, fill(ctx, q, items)
}

// Activity is one entry of the history of an item.
type Activity struct {
	ID, Kind         string
	Actor, ActorType string
	Summary, Body    string
	At               time.Time
	Payload          json.RawMessage
	Changes          []FieldChange
}

// FieldChange is the old and the new value of one field. A change of the body has no values.
type FieldChange struct {
	Field string `json:"field"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
}

// History gives the history from before a move, and then the events of the item, oldest first.
func (s *Store) History(ctx context.Context, id string) ([]Activity, error) {
	it, err := s.Item(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []Activity
	q := s.reads(ctx)
	err = each(ctx, q, func(rows *sql.Rows) error {
		a := Activity{ActorType: "human"}
		var at int64
		err := rows.Scan(&at, &a.Actor, &a.Kind, &a.Body)
		a.At = moment(at)
		out = append(out, a)
		return err
	}, "SELECT at, actor, kind, body FROM old_activity WHERE item_id = ? ORDER BY at, rowid", id)
	if err != nil {
		return nil, err
	}
	changes := map[string][]FieldChange{}
	err = each(ctx, q, func(rows *sql.Rows) error {
		var event, values string
		if err := rows.Scan(&event, &values); err != nil {
			return err
		}
		var c []FieldChange
		err := json.Unmarshal([]byte(values), &c)
		changes[event] = c
		return err
	}, "SELECT event_id, changes FROM item_changes WHERE item_id = ?", id)
	if err != nil {
		return nil, err
	}
	page := event.Query{Item: it.Key, Limit: 1000}
	for {
		p, err := s.log.Page(ctx, page)
		if err != nil {
			return nil, fmt.Errorf("tracker: history: %w", err)
		}
		for _, r := range p.Rows {
			if r.Provider == provider {
				out = append(out, Activity{ID: r.ID, Kind: r.Kind, Actor: r.Actor.Name, ActorType: string(r.Actor.Type),
					Summary: r.Summary, At: r.At, Payload: r.Payload, Changes: changes[r.ID]})
			}
		}
		if !p.More {
			return out, nil
		}
		page.After = p.Next
	}
}

// item reads an item that is not deleted. ref is an id or "@name".
func (r *run) item(ref string) (Item, error) {
	it, err := r.anyItem(ref)
	if err == nil && !it.DeletedAt.IsZero() {
		err = fmt.Errorf("%w: item %s is deleted", ErrNotFound, it.Key)
	}
	return it, err
}

func (r *run) anyItem(ref string) (Item, error) {
	id, err := r.id(ref)
	if err != nil {
		return Item{}, err
	}
	items, err := r.s.queryItems(r.tx.Context(), r.tx, true, "i.id = ?", id)
	if err != nil {
		return Item{}, err
	}
	if len(items) == 0 {
		return Item{}, fmt.Errorf("%w: item %s", ErrNotFound, id)
	}
	return items[0], nil
}

// event writes an event row of the item.
func (r *run) event(it Item, k event.Kind, summary string) (string, error) {
	key, _, _ := strings.Cut(it.Key, "-")
	return r.emit(key, k, event.Subject{Item: it.Key, Parent: it.ParentKey, Summary: summary})
}

// activity records that something happened on the item.
func (r *run) activity(it Item) error {
	r.touch(it.Project, it.ID)
	_, err := r.exec("UPDATE items SET activity_at = ? WHERE id = ?", millis(r.at), it.ID)
	return err
}

func result(it Item) Result { return part(it, it.ID) }

// part is the result of an operation on a part of the item, as a comment.
func part(it Item, id string) Result {
	return Result{ID: id, Key: it.Key, Project: it.Project, Revision: it.Revision}
}

// ItemDraft is a new item. Status, Epic, Labels and Assignees are ids. Parent and Epic can be "@name".
type ItemDraft struct {
	Title, Body      string
	Status           string // "": the first backlog status
	Priority         string
	Estimate         string
	StartDay, DueDay string
	Parent, Epic     string
	Labels           []string
	Assignees        []string // nil: the default assignee of the project
}

// CreateItem makes an item with the next number of the project. As names its id for the operations after it.
type CreateItem struct {
	Project, As string
	ItemDraft
}

func (op CreateItem) apply(r *run) (Result, error) {
	it, err := r.createItem(op.Project, op.As, "", op.ItemDraft)
	if err != nil {
		return Result{}, err
	}
	if _, err := r.event(it, ItemCreated{Title: it.Title, State: it.State}, it.Title); err != nil {
		return Result{}, err
	}
	if op.Epic != "" {
		if err := r.setEpic(it, op.Epic); err != nil {
			return Result{}, err
		}
	}
	return result(it), nil
}

// createItem writes the row of a new item and its sets. It writes no event and links no epic.
func (r *run) createItem(project, as, triage string, d ItemDraft) (Item, error) {
	p, err := r.project(project)
	if err != nil {
		return Item{}, err
	}
	if p.archived {
		return Item{}, fmt.Errorf("%w: the project %s is archived", ErrState, p.key)
	}
	id := uuid.NewString()
	if d, err = r.checkDraft(id, p, d); err != nil {
		return Item{}, err
	}
	me, err := r.me()
	if err != nil {
		return Item{}, err
	}
	var number int
	err = r.tx.QueryRowContext(r.tx.Context(), `UPDATE projects SET next_number = next_number + 1 WHERE id = ?
		RETURNING next_number - 1`, p.id).Scan(&number)
	if err != nil {
		return Item{}, fmt.Errorf("tracker: number: %w", err)
	}
	now := millis(r.at)
	_, err = r.exec(`INSERT INTO items (id, project_id, number, title, body, status_id, priority, estimate, start_day, due_day,
		parent_id, triage, author, author_agent, updated_by, updated_agent, created_at, updated_at, activity_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, p.id, number, d.Title, d.Body, d.Status,
		d.Priority, d.Estimate, d.StartDay, d.DueDay, d.Parent, triage, me.ID, r.agent, me.ID, r.agent, now, now, now)
	if err != nil {
		return Item{}, err
	}
	for table, ids := range map[string][]string{"item_labels": d.Labels, "item_people": d.Assignees} {
		if len(ids) == 0 {
			continue
		}
		if err := r.replace(table, id, ids); err != nil {
			return Item{}, err
		}
	}
	it, err := r.item(id)
	if err != nil {
		return Item{}, err
	}
	r.touch(p.id, id)
	return it, r.name(as, result(it))
}

// checkDraft checks the draft of a new item, and gives it with its status, parent and assignees.
func (r *run) checkDraft(id string, p projectRow, d ItemDraft) (ItemDraft, error) {
	var err error
	if d.Title = strings.TrimSpace(d.Title); d.Title == "" {
		return d, fmt.Errorf("%w: the item has no title", ErrInvalid)
	}
	if err := errors.Join(checkDay(d.StartDay), checkDay(d.DueDay)); err != nil {
		return d, err
	}
	if d.Status == "" {
		err = r.tx.QueryRowContext(r.tx.Context(), `SELECT id FROM statuses WHERE project_id = ?
			ORDER BY grp != 'backlog', sort LIMIT 1`, p.id).Scan(&d.Status)
	} else {
		err = r.owned("statuses", p.id, []string{d.Status})
	}
	if err != nil {
		return d, fmt.Errorf("tracker: status: %w", err)
	}
	if d.Parent != "" {
		if d.Parent, err = r.parent(id, p.id, d.Parent); err != nil {
			return d, err
		}
	}
	if d.Labels, err = r.ids(d.Labels); err != nil {
		return d, err
	}
	if d.Assignees == nil && p.defaultAssignee != "" {
		d.Assignees = []string{p.defaultAssignee}
	}
	return d, errors.Join(r.owned("labels", p.id, d.Labels), r.known("people", d.Assignees))
}

// parent gives the id of the parent of an item, after the checks of the project and of the chain.
func (r *run) parent(item, project, ref string) (string, error) {
	p, err := r.item(ref)
	if err != nil {
		return "", err
	}
	if p.Project != project {
		return "", fmt.Errorf("%w: the parent %s", ErrOtherProject, p.Key)
	}
	var cycle bool
	err = r.tx.QueryRowContext(r.tx.Context(), `WITH RECURSIVE up(id) AS (VALUES (?) UNION
		SELECT i.parent_id FROM items i JOIN up ON i.id = up.id WHERE i.parent_id != '')
		SELECT EXISTS(SELECT 1 FROM up WHERE id = ?)`, p.ID, item).Scan(&cycle)
	switch {
	case err != nil:
		return "", fmt.Errorf("tracker: parent: %w", err)
	case cycle:
		return "", fmt.Errorf("%w: %s cannot be a parent of its own parent", ErrCycle, p.Key)
	}
	return p.ID, nil
}

func checkDay(day string) error {
	if _, err := time.Parse(time.DateOnly, day); day != "" && err != nil {
		return fmt.Errorf("%w: %q is not a day (YYYY-MM-DD)", ErrInvalid, day)
	}
	return nil
}

// replace writes the labels or the people of an item.
func (r *run) replace(table, item string, ids []string) error {
	column := map[string]string{"item_labels": "label_id", "item_people": "person_id"}[table]
	if _, err := r.exec("DELETE FROM "+table+" WHERE item_id = ?", item); err != nil {
		return err
	}
	_, err := r.exec("INSERT OR IGNORE INTO "+table+" (item_id, "+column+") SELECT ?, value FROM json_each(?)", item, list(ids))
	return err
}

// Cause is the reason of a change of the status.
type Cause struct{ Reason, Text string }

// ItemPatch changes the given fields. An empty value clears the field.
type ItemPatch struct {
	Title, Body, Status, Priority, Estimate, StartDay, DueDay, Parent *string

	Labels, Assignees []string // nil: no change
	// Revision is the revision that the writer read. It guards the title and the body.
	Revision *int64
	Cause    Cause
}

type EditItem struct {
	Item string
	ItemPatch
}

// edit collects the changes of one item.
type edit struct {
	r      *run
	it     Item // with the new values of the event subject
	set    columns
	fields []string      // the names of the changed fields, but the status
	labels []string      // the parts of the summary
	values []FieldChange // of fields
	state  *ItemStateChanged
	text   bool
}

func (e *edit) field(name, label, from, to string) {
	e.fields, e.labels = append(e.fields, name), append(e.labels, label)
	e.values = append(e.values, FieldChange{Field: name, From: from, To: to})
}

// plain changes a column that needs no check but its value.
func (e *edit) plain(name, column, old string, value *string) {
	if value == nil || *value == old {
		return
	}
	e.set.set(column, *value)
	e.field(name, name, old, *value)
}

func (e *edit) words(p ItemPatch) error {
	if p.Revision != nil && *p.Revision < e.it.textRevision && (p.Title != nil || p.Body != nil) {
		return &StaleError{Key: e.it.Key, Now: e.it.Revision, By: e.it.textBy, At: e.it.textAt}
	}
	if p.Title != nil {
		title := strings.TrimSpace(*p.Title)
		if title == "" {
			return fmt.Errorf("%w: the item has no title", ErrInvalid)
		}
		if title != e.it.Title {
			e.set.set("title", title)
			e.field("title", "Title", e.it.Title, title)
			e.it.Title, e.text = title, true
		}
	}
	if p.Body != nil && *p.Body != e.it.Body {
		label := "Description (changed)"
		switch d := utf8.RuneCountInString(*p.Body) - utf8.RuneCountInString(e.it.Body); {
		case d > 0:
			label = fmt.Sprintf("Description (+%d characters)", d)
		case d < 0:
			label = fmt.Sprintf("Description (−%d characters)", -d)
		}
		e.set.set("body", *p.Body)
		e.field("body", label, "", "")
		e.text = true
	}
	return nil
}

func (e *edit) plains(p ItemPatch) error {
	for _, day := range []*string{p.StartDay, p.DueDay} {
		if day != nil {
			if err := checkDay(*day); err != nil {
				return err
			}
		}
	}
	e.plain("Priority", "priority", e.it.Priority, p.Priority)
	e.plain("Start", "start_day", e.it.StartDay, p.StartDay)
	e.plain("Due", "due_day", e.it.DueDay, p.DueDay)
	e.plain("Estimate", "estimate", e.it.Estimate, p.Estimate)
	return nil
}

func (e *edit) status(p ItemPatch) error {
	if p.Status == nil || *p.Status == e.it.Status {
		return nil
	}
	if err := e.r.owned("statuses", e.it.Project, []string{*p.Status}); err != nil {
		return err
	}
	to := &ItemStateChanged{From: e.it.State, Reason: p.Cause.Reason}
	err := e.r.tx.QueryRowContext(e.r.tx.Context(), "SELECT name, grp FROM statuses WHERE id = ?", *p.Status).Scan(&to.To, &to.Group)
	if err != nil {
		return fmt.Errorf("tracker: status: %w", err)
	}
	e.set.set("status_id", *p.Status)
	e.state = to
	return nil
}

func (e *edit) newParent(p ItemPatch) error {
	if p.Parent == nil {
		return nil
	}
	var parent Item
	id := ""
	if *p.Parent != "" {
		var err error
		if id, err = e.r.parent(e.it.ID, e.it.Project, *p.Parent); err != nil {
			return err
		}
		if parent, err = e.r.item(id); err != nil {
			return err
		}
	}
	if id == e.it.Parent {
		return nil
	}
	e.set.set("parent_id", id)
	from := e.it.ParentKey
	e.it.ParentKey = ""
	if id != "" {
		e.it.ParentKey = parent.Key
	}
	e.field("parent", "parent", from, e.it.ParentKey)
	return nil
}

func (e *edit) sets(p ItemPatch) error {
	if p.Labels != nil {
		var err error
		if p.Labels, err = e.r.ids(p.Labels); err != nil {
			return err
		}
		if err := e.r.owned("labels", e.it.Project, p.Labels); err != nil {
			return err
		}
		if err := e.members("labels", "labels", "item_labels", "label_id", p.Labels); err != nil {
			return err
		}
	}
	if p.Assignees == nil {
		return nil
	}
	if err := e.r.known("people", p.Assignees); err != nil {
		return err
	}
	return e.members("Assignees", "people", "item_people", "person_id", p.Assignees)
}

// members replaces the labels or the people of the item when the set changes.
func (e *edit) members(name, table, join, column string, ids []string) error {
	var same bool
	var from, to string
	err := e.r.tx.QueryRowContext(e.r.tx.Context(), `WITH old(id) AS (SELECT `+column+` FROM `+join+` WHERE item_id = ?1),
		new(id) AS (SELECT DISTINCT value FROM json_each(?2))
		SELECT NOT EXISTS(SELECT id FROM old EXCEPT SELECT id FROM new) AND NOT EXISTS(SELECT id FROM new EXCEPT SELECT id FROM old),
		COALESCE((SELECT group_concat(name, ', ' ORDER BY name) FROM `+table+` WHERE id IN (SELECT id FROM old)), ''),
		COALESCE((SELECT group_concat(name, ', ' ORDER BY name) FROM `+table+` WHERE id IN (SELECT id FROM new)), '')`,
		e.it.ID, list(ids)).Scan(&same, &from, &to)
	if err != nil {
		return fmt.Errorf("tracker: %s: %w", name, err)
	}
	if same {
		return nil
	}
	e.field(name, name, from, to)
	return e.r.replace(join, e.it.ID, ids)
}

func (op EditItem) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	e := &edit{r: r, it: it}
	for _, step := range []func(ItemPatch) error{e.words, e.plains, e.status, e.newParent, e.sets} {
		if err := step(op.ItemPatch); err != nil {
			return Result{}, err
		}
	}
	if e.fields == nil && e.state == nil {
		return result(it), nil
	}
	return e.save(op.Cause)
}

// save writes the columns with a new revision, and then the event rows.
func (e *edit) save(why Cause) (Result, error) {
	me, err := e.r.me()
	if err != nil {
		return Result{}, err
	}
	e.it.Revision++
	if e.text {
		by, err := e.r.by()
		if err != nil {
			return Result{}, err
		}
		e.set.set("text_revision", e.it.Revision)
		e.set.set("text_by", by)
		e.set.set("text_at", millis(e.r.at))
	}
	now := millis(e.r.at)
	e.set.set("revision", e.it.Revision)
	e.set.set("updated_at", now)
	e.set.set("updated_by", me.ID)
	e.set.set("updated_agent", e.r.agent)
	e.set.set("activity_at", now)
	if err := e.r.update("items", e.it.ID, e.set); err != nil {
		return Result{}, err
	}
	e.r.touch(e.it.Project, e.it.ID)
	if e.it.Triage != "" {
		return result(e.it), e.intakeRow()
	}
	return result(e.it), e.rows(why)
}

func (e *edit) rows(why Cause) error {
	if s := e.state; s != nil {
		summary := s.To
		if s.From == "" {
			summary = "None → " + summary
		} else {
			summary = s.From + " → " + summary
		}
		if why.Reason != "" {
			summary += ": " + why.Text
		}
		id, err := e.r.event(e.it, *s, summary)
		if err != nil {
			return err
		}
		if err := e.r.keep(id, e.it.ID, []FieldChange{{Field: "status", From: s.From, To: s.To}}); err != nil {
			return err
		}
	}
	if e.fields == nil {
		return nil
	}
	id, err := e.r.event(e.it, ItemUpdated{Fields: e.fields}, strings.Join(e.labels, ", "))
	if err != nil {
		return err
	}
	return e.r.keep(id, e.it.ID, e.values)
}

// intakeRow writes the one row of an edit in the intake, with the field names of the intake rows.
func (e *edit) intakeRow() error {
	names := map[string]string{"Priority": "priority", "Start": "startDate", "Due": "dueDate", "Estimate": "estimate",
		"Assignees": "assignees"}
	fields, values := []string{}, e.values
	for _, f := range e.fields {
		fields = append(fields, cmp.Or(names[f], f))
	}
	if s := e.state; s != nil {
		fields = append(fields, "status")
		values = append(values, FieldChange{Field: "status", From: s.From, To: s.To})
	}
	id, err := e.r.event(e.it, IntakeUpdated{Intake: e.it.ID, Title: e.it.Title, Fields: fields}, e.it.Title)
	if err != nil {
		return err
	}
	return e.r.keep(id, e.it.ID, values)
}

// keep stores the values of an event row for the history.
func (r *run) keep(event, item string, values []FieldChange) error {
	b, _ := json.Marshal(values) // strings always marshal
	_, err := r.exec("INSERT INTO item_changes (event_id, item_id, changes) VALUES (?, ?, ?)", event, item, string(b))
	return err
}

// AssignMe adds the user to the assignees of the item. The other assignees stay.
type AssignMe struct{ Item string }

func (op AssignMe) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	me, err := r.me()
	if err != nil {
		return Result{}, err
	}
	ids := []string{me.ID}
	err = each(r.tx.Context(), r.tx, func(rows *sql.Rows) error {
		var id string
		err := rows.Scan(&id)
		ids = append(ids, id)
		return err
	}, "SELECT person_id FROM item_people WHERE item_id = ?", it.ID)
	if err != nil {
		return Result{}, err
	}
	return EditItem{Item: it.ID, ItemPatch: ItemPatch{Assignees: ids}}.apply(r)
}

type ArchiveItem struct {
	Item string
	On   bool
}

func (op ArchiveItem) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil || it.ArchivedAt.IsZero() != op.On {
		return result(it), err
	}
	at := int64(0)
	if op.On {
		at = millis(r.at)
	}
	if _, err := r.exec("UPDATE items SET archived_at = ?, activity_at = ? WHERE id = ?", at, millis(r.at), it.ID); err != nil {
		return Result{}, err
	}
	r.touch(it.Project, it.ID)
	_, err = r.event(it, ItemArchived{Title: it.Title, Archived: op.On}, it.Title)
	return result(it), err
}

// DeleteItem marks an item as deleted. It goes out of each list, and it can come back for 30 days.
type DeleteItem struct{ Item string }

func (op DeleteItem) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	var parent bool
	err = r.tx.QueryRowContext(r.tx.Context(), "SELECT EXISTS(SELECT 1 FROM items WHERE parent_id = ? AND deleted_at = 0)",
		it.ID).Scan(&parent)
	switch {
	case err != nil:
		return Result{}, fmt.Errorf("tracker: sub-items: %w", err)
	case parent:
		return Result{}, fmt.Errorf("%w: %s has sub-items. Delete or move them first", ErrState, it.Key)
	}
	me, err := r.me()
	if err != nil {
		return Result{}, err
	}
	if _, err := r.exec("UPDATE items SET deleted_at = ?, updated_by = ?, updated_agent = ?, activity_at = ? WHERE id = ?",
		millis(r.at), me.ID, r.agent, millis(r.at), it.ID); err != nil {
		return Result{}, err
	}
	r.touch(it.Project, it.ID)
	if it.Triage != "" {
		_, err = r.event(it, IntakeDeleted{Intake: it.ID, Title: it.Title}, it.Title)
	} else {
		_, err = r.event(it, ItemDeleted{Title: it.Title}, it.Title)
	}
	return result(it), err
}

type RestoreItem struct{ Item string }

func (op RestoreItem) apply(r *run) (Result, error) {
	it, err := r.anyItem(op.Item)
	if err != nil || it.DeletedAt.IsZero() {
		return result(it), err
	}
	if r.at.Sub(it.DeletedAt) > Retention {
		return Result{}, fmt.Errorf("%w: %s was deleted more than 30 days ago", ErrNotFound, it.Key)
	}
	if it.Parent != "" {
		if _, err := r.item(it.Parent); err != nil {
			return Result{}, fmt.Errorf("%w: restore the parent %s first", ErrState, it.ParentKey)
		}
	}
	if _, err := r.exec("UPDATE items SET deleted_at = 0, activity_at = ? WHERE id = ?", millis(r.at), it.ID); err != nil {
		return Result{}, err
	}
	r.touch(it.Project, it.ID)
	_, err = r.event(it, ItemRestored{Title: it.Title}, it.Title)
	return result(it), err
}

type AddComment struct{ Item, Body string }

func (op AddComment) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(op.Body) == "" {
		return Result{}, fmt.Errorf("%w: the comment is empty", ErrInvalid)
	}
	me, err := r.me()
	if err != nil {
		return Result{}, err
	}
	id := uuid.NewString()
	_, err = r.exec("INSERT INTO comments (id, item_id, body, author, agent, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		id, it.ID, op.Body, me.ID, r.agent, millis(r.at))
	if err != nil {
		return Result{}, err
	}
	r.commented[it.ID] = true
	summary := "New comment"
	if lines := strings.FieldsFunc(op.Body, func(c rune) bool { return c == '\n' || c == '\r' }); len(lines) > 0 {
		summary = lines[0]
	}
	key, _, _ := strings.Cut(it.Key, "-")
	_, err = r.emit(key, CommentCreated{Comment: id}, event.Subject{ID: provider + "-comment:" + id, Item: it.Key,
		Parent: it.ParentKey, Summary: summary})
	if err != nil {
		return Result{}, err
	}
	return part(it, id), r.activity(it)
}

// comment gives the item of a comment that is not deleted.
func (r *run) comment(id string) (Item, error) {
	var item string
	err := r.tx.QueryRowContext(r.tx.Context(), "SELECT item_id FROM comments WHERE id = ? AND deleted_at = 0", id).Scan(&item)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Item{}, fmt.Errorf("%w: comment %s", ErrNotFound, id)
	case err != nil:
		return Item{}, fmt.Errorf("tracker: comment: %w", err)
	}
	return r.item(item)
}

type EditComment struct{ ID, Body string }

func (op EditComment) apply(r *run) (Result, error) {
	it, err := r.comment(op.ID)
	if err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(op.Body) == "" {
		return Result{}, fmt.Errorf("%w: the comment is empty", ErrInvalid)
	}
	res := part(it, op.ID)
	n, err := r.exec("UPDATE comments SET body = ?, edited_at = ? WHERE id = ? AND body != ?", op.Body, millis(r.at), op.ID, op.Body)
	if err != nil || n == 0 {
		return res, err
	}
	if _, err := r.event(it, CommentUpdated{Comment: op.ID}, "Comment edited"); err != nil {
		return Result{}, err
	}
	return res, r.activity(it)
}

type DeleteComment struct{ ID string }

func (op DeleteComment) apply(r *run) (Result, error) {
	it, err := r.comment(op.ID)
	if err != nil {
		return Result{}, err
	}
	if _, err := r.exec("UPDATE comments SET deleted_at = ? WHERE id = ?", millis(r.at), op.ID); err != nil {
		return Result{}, err
	}
	if _, err := r.event(it, CommentDeleted{Comment: op.ID}, "Comment deleted"); err != nil {
		return Result{}, err
	}
	return part(it, op.ID), r.activity(it)
}

// AddLink adds a link to the item. A link with the same URL stays as it is.
type AddLink struct{ Item, URL, Title string }

func (op AddLink) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	url := strings.TrimSpace(op.URL)
	if url == "" {
		return Result{}, fmt.Errorf("%w: the link has no URL", ErrInvalid)
	}
	n, err := r.exec("INSERT OR IGNORE INTO links (id, item_id, url, title) VALUES (?, ?, ?, ?)", uuid.NewString(), it.ID, url, op.Title)
	if err != nil {
		return Result{}, err
	}
	res := part(it, "")
	err = r.tx.QueryRowContext(r.tx.Context(), "SELECT id FROM links WHERE item_id = ? AND url = ?", it.ID, url).Scan(&res.ID)
	if err != nil {
		return Result{}, fmt.Errorf("tracker: link: %w", err)
	}
	if n == 0 {
		return res, nil
	}
	if _, err := r.event(it, ItemLinkAdded{URL: url, Title: op.Title}, cmp.Or(op.Title, url)); err != nil {
		return Result{}, err
	}
	return res, r.activity(it)
}

type RemoveLink struct{ Item, URL string }

func (op RemoveLink) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	n, err := r.exec("DELETE FROM links WHERE item_id = ? AND url = ?", it.ID, strings.TrimSpace(op.URL))
	if err != nil {
		return Result{}, err
	}
	if n == 0 {
		return Result{}, fmt.Errorf("%w: %s has no link %s", ErrNotFound, it.Key, op.URL)
	}
	if _, err := r.event(it, ItemUpdated{Fields: []string{"links"}}, "links"); err != nil {
		return Result{}, err
	}
	return result(it), r.activity(it)
}
