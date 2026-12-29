package usage

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
)

// ErrBadUsageQuery wraps each error that a bad query value causes.
var ErrBadUsageQuery = errors.New("bad usage query")

const (
	defaultUsageLimit = 200
	maxUsageLimit     = 1000
	maxUsageDims      = 2
	bucketMillis      = 15 * 60 * 1000 // fits each zone offset: 15 minutes
	usageDays         = 30
)

// AccountLinks maps an observed account to a defined account (the accounts ticket sets it).
type AccountLinks interface {
	Defined(observed string) (string, bool)
}

func badUsage(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrBadUsageQuery, fmt.Sprintf(format, a...))
}

// ParseUsageQuery reads the parameters of GET /v1/usage (see parseUsageSpan for the default span).
func ParseUsageQuery(v url.Values, now time.Time, homeZone *time.Location) (UsageQuery, error) {
	q := UsageQuery{
		Agent: v.Get("agent"), Account: v.Get("account"), Item: event.UpperKey(v.Get("item")), Epic: event.UpperKey(v.Get("epic")),
		Project: v.Get("project"), Model: v.Get("model"), Phase: v.Get("phase"), Harness: v.Get("harness"),
		Machine: v.Get("machine"), Session: v.Get("session"), Scope: v.Get("scope"), Day: v.Get("day"),
	}
	if v.Get("item") != "" && q.Item == "" {
		return q, badUsage("item %q is not a key", v.Get("item"))
	}
	if v.Get("epic") != "" && q.Epic == "" {
		return q, badUsage("epic %q is not a key", v.Get("epic"))
	}
	for _, d := range strings.Split(v.Get("by"), ",") {
		if d = strings.TrimSpace(d); d != "" {
			q.By = append(q.By, d)
		}
	}
	var err error
	if q.Tree, err = usageFlag(v, "tree"); err != nil {
		return q, err
	}
	if v.Get("cost") == "list" {
		q.Cost, q.List = true, true
	} else if q.Cost, err = usageFlag(v, "cost"); err != nil {
		return q, badUsage("cost %q is not 1, 0 or list", v.Get("cost"))
	}
	if homeZone == nil {
		homeZone = time.UTC
	}
	loc, err := usageZone(v.Get("tz"), homeZone)
	if err != nil {
		return q, err
	}
	q.TZ = loc.String()
	if q.Since, q.Until, err = parseUsageSpan(v, loc, now, q.Day); err != nil {
		return q, err
	}
	if q.Limit, err = usageLimit(v.Get("limit")); err != nil {
		return q, err
	}
	return q, checkScope(q.Scope)
}

func usageFlag(v url.Values, name string) (bool, error) {
	switch s := v.Get(name); s {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	default:
		return false, badUsage("%s %q is not 1 or 0", name, s)
	}
}

// usageZone gives the zone of tz, or fallback when tz is empty.
func usageZone(tz string, fallback *time.Location) (*time.Location, error) {
	if tz == "" {
		return fallback, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, badUsage("tz %q is not a zone", tz)
	}
	return loc, nil
}

func usageLimit(s string) (int, error) {
	if s == "" {
		return defaultUsageLimit, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > maxUsageLimit {
		return 0, badUsage("limit %q is not 1 to %d", s, maxUsageLimit)
	}
	return n, nil
}

func checkScope(scope string) error {
	if scope != "" && scope != "main" && scope != "subagent" {
		return badUsage("scope %q is not main or subagent", scope)
	}
	return nil
}

// parseUsageSpan reads since and until. With no day, an empty since gives 30 days before now and an empty until gives now.
func parseUsageSpan(v url.Values, loc *time.Location, now time.Time, day string) (since, until time.Time, err error) {
	if since, err = parseUsageTime(v.Get("since"), loc, false); err != nil {
		return since, until, err
	}
	if until, err = parseUsageTime(v.Get("until"), loc, true); err != nil {
		return since, until, err
	}
	if since.IsZero() && day == "" {
		since = now.AddDate(0, 0, -usageDays)
	}
	if until.IsZero() && day == "" {
		until = now
	}
	return since, until, nil
}

// parseUsageTime reads RFC 3339 or YYYY-MM-DD. A date is the start of the day in loc, and with end the start of the next day.
func parseUsageTime(s string, loc *time.Location, end bool) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	d, err := time.ParseInLocation(time.DateOnly, s, loc)
	if err != nil {
		return time.Time{}, badUsage("%q is not RFC 3339 or YYYY-MM-DD", s)
	}
	if end {
		d = d.AddDate(0, 0, 1)
	}
	return d.UTC(), nil
}

type usageAgg struct {
	key           map[string]string
	tokens        TokenCounts
	messages      int64
	first, last   int64
	models        map[string]bool
	agents        map[string]bool
	subType, task string
	phase         string
}

// UsageCell is the tokens of one account, model, item and time bucket of one group of an answer. Group is the index of the
// group in the answer, or -1 for a cell of the total only. Account is the defined account, else the account that the
// observed one links to, else the Mac login id of the harness (<harness>:login). Hour is the start of the 15-minute bucket. Item is set only by UsageHours.Cells with byItem.
type UsageCell struct {
	Group   int
	Account string
	Model   string
	Item    string
	Hour    time.Time
	Tokens  TokenCounts
}

type cellKey struct {
	gid, account, model string
	bucket              int64
}

// UsageCoster prices the cells of an answer: the total, and each group by its index (the length of byGroup is groups).
type UsageCoster interface {
	Cost(ctx context.Context, cells []UsageCell, groups int) (total UsageCost, byGroup []UsageCost, err error)
	// ListCost is Cost at the list price: it ignores the accounts.
	ListCost(ctx context.Context, cells []UsageCell, groups int) (total UsageCost, byGroup []UsageCost, err error)
}

// Usage gives the token totals of the rows that match q, in groups by q.By. With q.Cost and a cost, it also sets the cost.
// It keeps the last answers (see usageCache). Callers must not change the answer.
func (s *Store) Usage(ctx context.Context, q UsageQuery, links AccountLinks, cost UsageCoster) (TokenUsagePage, error) {
	return s.cachedUsage(ctx, q, links, cost)
}

func (s *Store) usage(ctx context.Context, q UsageQuery, links AccountLinks, cost UsageCoster) (TokenUsagePage, error) {
	page := TokenUsagePage{By: []string{}, Groups: []TokenUsageGroup{}}
	q, loc, err := checkUsageQuery(q)
	if err != nil {
		return page, err
	}
	page.Since, page.Until, page.TZ, page.By = q.Since, q.Until, q.TZ, append([]string{}, q.By...)
	f := &usageFold{q: q, loc: loc, links: links, cost: q.Cost && cost != nil, values: usageDimensions(),
		groups: map[string]*usageAgg{}, cells: map[cellKey]*UsageCell{}}
	if f.needsEpic() {
		if f.epics, err = s.loadEpics(ctx); err != nil {
			return page, err
		}
	}
	if err := s.readUsage(ctx, f); err != nil {
		return page, err
	}
	page.Total = f.total
	page.Groups = append(page.Groups, f.sorted()...)
	if len(page.Groups) > q.Limit {
		page.Groups, page.More = page.Groups[:q.Limit], true
	}
	if f.cost {
		price := cost.Cost
		if q.List {
			price = cost.ListCost
		}
		if err := setCost(ctx, &page, q.By, f.cells, price); err != nil {
			return page, err
		}
	}
	return page, nil
}

// usageDimensions gives for each dimension the value that a row has.
func usageDimensions() map[string]func(*usageRow) string {
	return map[string]func(*usageRow) string{
		"agent":    func(r *usageRow) string { return r.agent },
		"account":  func(r *usageRow) string { return r.resolved },
		"item":     func(r *usageRow) string { return r.item },
		"epic":     func(r *usageRow) string { return r.epic },
		"project":  func(r *usageRow) string { return r.project },
		"model":    func(r *usageRow) string { return r.model },
		"phase":    func(r *usageRow) string { return r.phase },
		"day":      func(r *usageRow) string { return r.day },
		"session":  func(r *usageRow) string { return r.session },
		"subagent": func(r *usageRow) string { return r.subagent },
		"harness":  func(r *usageRow) string { return r.harness },
		"machine":  func(r *usageRow) string { return r.machine },
		"scope":    (*usageRow).scope,
	}
}

// checkUsageQuery refuses a bad query. It gives q with its limit, its zone and its time span set, and the zone.
func checkUsageQuery(q UsageQuery) (UsageQuery, *time.Location, error) {
	if err := checkDimensions(q.By); err != nil {
		return q, nil, err
	}
	if q.Tree && q.Item == "" {
		return q, nil, badUsage("tree needs item")
	}
	if err := checkScope(q.Scope); err != nil {
		return q, nil, err
	}
	switch {
	case q.Limit == 0:
		q.Limit = defaultUsageLimit
	case q.Limit < 0 || q.Limit > maxUsageLimit:
		return q, nil, badUsage("limit is 1 to %d", maxUsageLimit)
	}
	loc, err := usageZone(q.TZ, time.UTC)
	if err != nil {
		return q, nil, err
	}
	q.TZ = loc.String()
	if q.Day == "" {
		return q, loc, nil
	}
	d, err := time.ParseInLocation(time.DateOnly, q.Day, loc)
	if err != nil {
		return q, nil, badUsage("day %q is not YYYY-MM-DD", q.Day)
	}
	// The day narrows the span.
	if start := d.UTC(); q.Since.IsZero() || start.After(q.Since) {
		q.Since = start
	}
	if next := d.AddDate(0, 0, 1).UTC(); q.Until.IsZero() || next.Before(q.Until) {
		q.Until = next
	}
	return q, loc, nil
}

func checkDimensions(by []string) error {
	if len(by) > maxUsageDims {
		return badUsage("at most %d dimensions", maxUsageDims)
	}
	known := usageDimensions()
	for i, d := range by {
		if known[d] == nil {
			return badUsage("%q is not a dimension", d)
		}
		if slices.Contains(by[:i], d) {
			return badUsage("dimension %q twice", d)
		}
	}
	return nil
}

// usageRow is one row of the grouped query.
type usageRow struct {
	agent, account, observed, item, parent, project, phase, harness, machine, session, subagent, model string
	bucket, messages, first, last                                                                      int64
	tokens                                                                                             TokenCounts
	subType, task, groupPhase                                                                          string
	resolved, epic, day                                                                                string // see usageFold.resolve
}

func (r *usageRow) scope() string {
	if r.subagent == "" {
		return "main"
	}
	return "subagent"
}

func scanUsageRow(rows scanner) (usageRow, error) {
	var r usageRow
	t := &r.tokens
	err := rows.Scan(&r.agent, &r.account, &r.observed, &r.item, &r.parent, &r.project, &r.phase, &r.harness, &r.machine,
		&r.session, &r.subagent, &r.model, &r.bucket, &r.messages, &t.Input, &t.Output, &t.CacheRead, &t.CacheWrite5m,
		&t.CacheWrite1h, &t.Reasoning, &r.first, &r.last, &r.subType, &r.task, &r.groupPhase)
	return r, err
}

// readUsage runs the grouped query and gives each of its rows to f.
func (s *Store) readUsage(ctx context.Context, f *usageFold) error {
	sel, group := f.columns()
	where, args, err := s.usageWhere(ctx, f.q, f.epics)
	if err != nil {
		return err
	}
	query := "SELECT " + strings.Join(sel, ", ") + `, COUNT(*), SUM(input), SUM(output), SUM(cache_read), SUM(cache_write_5m),
		SUM(cache_write_1h), SUM(reasoning), MIN(at), MAX(at), COALESCE(MIN(NULLIF(subagent_type, '')), ''),
		COALESCE(MIN(NULLIF(subagent_task, '')), ''), MIN(phase) FROM usage WHERE ` + strings.Join(where, " AND ")
	if len(group) > 0 {
		query += " GROUP BY " + strings.Join(group, ", ")
	}
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanUsageRow(rows)
		if err != nil {
			return err
		}
		f.add(r)
	}
	return rows.Err()
}

// usageWhere gives the conditions of q that the database can apply. epics is set when q has an epic.
func (s *Store) usageWhere(ctx context.Context, q UsageQuery, epics *epicIndex) (where []string, args []any, err error) {
	where, args = []string{"1 = 1"}, []any{}
	eq := func(col, val string) {
		if val != "" {
			where, args = append(where, col+" = ?"), append(args, val)
		}
	}
	// "-" selects the rows with no value.
	for _, c := range [][2]string{{"agent", q.Agent}, {"project", q.Project}} {
		if col := c[0]; c[1] == "-" {
			where = append(where, "("+col+" IS NULL OR "+col+" = '')")
		} else {
			eq(col, c[1])
		}
	}
	eq("model", q.Model)
	eq("phase", q.Phase)
	eq("harness", q.Harness)
	eq("machine", q.Machine)
	eq("session", q.Session)
	switch q.Scope {
	case "main":
		where = append(where, "(subagent IS NULL OR subagent = '')")
	case "subagent":
		where = append(where, "subagent <> ''")
	}
	switch {
	case q.Tree:
		children, err := s.log.Children(ctx, []string{q.Item})
		if err != nil {
			return nil, nil, err
		}
		where = append(where, "(item = ? OR parent_item = ? OR item IN (SELECT value FROM json_each(?)))")
		args = append(args, q.Item, q.Item, jsonList(children))
	default:
		eq("item", q.Item)
	}
	if q.Epic != "" {
		// Each row that usageFold.resolve keeps, so the indexes of item and parent_item find them.
		where = append(where, "(item IN (SELECT value FROM json_each(?)) OR parent_item IN (SELECT value FROM json_each(?)))")
		keys := jsonList(append(epics.members(q.Epic), q.Epic))
		args = append(args, keys, keys)
	}
	if !q.Since.IsZero() {
		where, args = append(where, "at >= ?"), append(args, q.Since.UnixMilli())
	}
	if !q.Until.IsZero() {
		where, args = append(where, "at < ?"), append(args, q.Until.UnixMilli())
	}
	return where, args, nil
}

// usageFold puts the rows of the grouped query in the groups, the total and the cost cells of an answer.
type usageFold struct {
	q      UsageQuery
	loc    *time.Location
	links  AccountLinks
	cost   bool
	epics  *epicIndex
	values map[string]func(*usageRow) string

	total  TokenUsageTotal
	groups map[string]*usageAgg
	cells  map[cellKey]*UsageCell
}

func (f *usageFold) by(d string) bool { return slices.Contains(f.q.By, d) }

func (f *usageFold) needsAccount() bool { return f.by("account") || f.q.Account != "" || f.cost }

func (f *usageFold) needsEpic() bool { return f.by("epic") || f.q.Epic != "" }

// columns gives the select list and the group list. A column that no dimension or filter needs is a constant.
func (f *usageFold) columns() (sel, group []string) {
	add := func(expr string, need bool) {
		if need {
			sel, group = append(sel, expr), append(group, expr)
		} else {
			sel = append(sel, "''")
		}
	}
	add("COALESCE(agent, '')", f.by("agent") || f.q.Agent != "")
	add("COALESCE(account, '')", f.needsAccount())
	add("COALESCE(observed_account, '')", f.needsAccount())
	add("COALESCE(item, '')", f.by("item") || f.needsEpic())
	add("COALESCE(parent_item, '')", f.needsEpic())
	add("COALESCE(project, '')", f.by("project"))
	add("phase", f.by("phase"))
	add("harness", f.by("harness") || f.cost)
	add("machine", f.by("machine"))
	add("session", true)
	add("COALESCE(subagent, '')", true)
	add("model", true)
	if bucket := "at / " + strconv.Itoa(bucketMillis); f.by("day") || f.cost {
		add(bucket, true)
	} else {
		sel = append(sel, "0") // the bucket is a number
	}
	return sel, group
}

// resolve sets the account, the epic and the day of r. It is false when a filter on the account or the epic drops r.
func (f *usageFold) resolve(r *usageRow) bool {
	if f.needsAccount() {
		r.resolved = resolveAccount(r.account, r.observed, f.links)
		if f.q.Account != "" && r.resolved != f.q.Account {
			return false
		}
	}
	if f.needsEpic() {
		r.epic = f.epics.of(r.item, r.parent)
		if f.q.Epic != "" && !f.epics.holds(f.q.Epic, r.item, r.parent) {
			return false
		}
	}
	if f.by("day") {
		r.day = time.UnixMilli(r.bucket * bucketMillis).In(f.loc).Format(time.DateOnly)
	}
	return true
}

// key gives the values of the dimensions of r, and the id of its group.
func (f *usageFold) key(r *usageRow) (map[string]string, string) {
	key := map[string]string{}
	for _, d := range f.q.By {
		key[d] = f.values[d](r)
		if d == "session" {
			key["subagent"] = r.subagent
		}
	}
	return key, groupID(f.q.By, key)
}

func (f *usageFold) add(r usageRow) {
	if !f.resolve(&r) {
		return
	}
	key, gid := f.key(&r)
	if f.cost {
		f.addCell(gid, r)
	}
	g := f.groups[gid]
	if g == nil {
		g = &usageAgg{key: key, models: map[string]bool{}, agents: map[string]bool{}, first: r.first, last: r.last,
			subType: r.subType, task: r.task, phase: r.groupPhase}
		f.groups[gid] = g
	}
	g.tokens.Add(r.tokens)
	g.messages += r.messages
	g.first, g.last = min(g.first, r.first), max(g.last, r.last)
	g.models[r.model] = true
	g.agents[r.session+"\x00"+r.subagent] = true
	g.subType, g.task = cmp.Or(g.subType, r.subType), cmp.Or(g.task, r.task)
	f.total.Tokens.Add(r.tokens)
	f.total.Messages += r.messages
}

func (f *usageFold) addCell(gid string, r usageRow) {
	account := definedAccount(r.account, r.observed, f.links)
	if account == "" {
		account = agent.LoginAccountID(r.harness)
	}
	ck := cellKey{gid, account, r.model, r.bucket}
	c := f.cells[ck]
	if c == nil {
		c = &UsageCell{Account: account, Model: r.model, Hour: time.UnixMilli(r.bucket * bucketMillis).UTC()}
		f.cells[ck] = c
	}
	c.Tokens.Add(r.tokens)
}

// sorted gives the groups: by day when that is a dimension, then the most tokens first. With no dimension it is empty.
func (f *usageFold) sorted() []TokenUsageGroup {
	if len(f.q.By) == 0 {
		return nil
	}
	out := make([]TokenUsageGroup, 0, len(f.groups))
	for _, g := range f.groups {
		row := TokenUsageGroup{Key: g.key, Tokens: g.tokens, Messages: g.messages,
			First: time.UnixMilli(g.first).UTC(), Last: time.UnixMilli(g.last).UTC(), Models: sortedKeys(g.models), Agents: len(g.agents)}
		if f.by("session") || f.by("subagent") {
			row.SubagentType, row.SubagentTask = g.subType, g.task
		}
		if f.by("session") {
			row.Phase = UsagePhase(g.phase)
		}
		out = append(out, row)
	}
	byDay := f.by("day")
	slices.SortFunc(out, func(a, b TokenUsageGroup) int {
		if byDay {
			if c := strings.Compare(a.Key["day"], b.Key["day"]); c != 0 {
				return c
			}
		}
		return cmp.Or(cmp.Compare(b.Tokens.Total(), a.Tokens.Total()), strings.Compare(groupID(f.q.By, a.Key), groupID(f.q.By, b.Key)))
	})
	return out
}

// setCost prices the cells. A cell of a group that the limit cut goes to the total only.
func setCost(ctx context.Context, page *TokenUsagePage, by []string, cells map[cellKey]*UsageCell,
	price func(context.Context, []UsageCell, int) (UsageCost, []UsageCost, error)) error {
	index := make(map[string]int, len(page.Groups))
	for i, g := range page.Groups {
		index[groupID(by, g.Key)] = i
	}
	list := make([]UsageCell, 0, len(cells))
	for ck, c := range cells {
		c.Group = -1
		if i, ok := index[ck.gid]; ok && len(by) > 0 {
			c.Group = i
		}
		list = append(list, *c)
	}
	slices.SortFunc(list, func(a, b UsageCell) int {
		return cmp.Or(a.Group-b.Group, strings.Compare(a.Account, b.Account), strings.Compare(a.Model, b.Model), a.Hour.Compare(b.Hour))
	})
	total, byGroup, err := price(ctx, list, len(page.Groups))
	if err != nil {
		return err
	}
	page.Total.Cost = &total
	for i := range page.Groups {
		if i < len(byGroup) {
			page.Groups[i].Cost = &byGroup[i]
		}
	}
	return nil
}

// groupID gives the id of a group from the values of its dimensions.
func groupID(by []string, key map[string]string) string {
	var parts []string
	for _, d := range by {
		parts = append(parts, key[d], key["subagent"])
	}
	return strings.Join(parts, "\x00")
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// definedAccount gives the defined account of a row, else the account that the observed one links to, else "".
func definedAccount(account, observed string, links AccountLinks) string {
	if account != "" {
		return account
	}
	if links != nil && observed != "" {
		if d, ok := links.Defined(observed); ok {
			return d
		}
	}
	return ""
}

// resolveAccount gives the account of a row: the defined account, else the linked one, else the observed one, else unknown.
func resolveAccount(account, observed string, links AccountLinks) string {
	if account != "" {
		return account
	}
	if links != nil && observed != "" {
		if d, ok := links.Defined(observed); ok && d != "" {
			return d
		}
	}
	if observed != "" {
		return observed
	}
	return "unknown"
}

// epicIndex holds what the epic rules need: the last epic event of each item, the links and the epic keys.
type epicIndex struct {
	state map[string]string // item -> epic of its last epic.* row; "" after a removal
	links map[string]string // item -> parent from item_links
	epics map[string]bool
}

func (s *Store) loadEpics(ctx context.Context) (*epicIndex, error) {
	ep := &epicIndex{state: map[string]string{}, links: map[string]string{}, epics: map[string]bool{}}
	rows, err := s.core.Read(ctx).QueryContext(ctx, `SELECT item, COALESCE(parent_item, ''), kind FROM events
		WHERE kind IN ('epic.item_added', 'epic.item_removed') AND item IS NOT NULL ORDER BY at, seq`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var item, parent, kind string
		if err := rows.Scan(&item, &parent, &kind); err != nil {
			rows.Close()
			return nil, err
		}
		if parent != "" {
			ep.epics[parent] = true
		}
		if kind == "epic.item_added" {
			ep.state[item] = parent
		} else {
			ep.state[item] = ""
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	links, err := s.core.Read(ctx).QueryContext(ctx, "SELECT item, parent FROM item_links WHERE parent IS NOT NULL AND parent <> ''")
	if err != nil {
		return nil, err
	}
	defer links.Close()
	for links.Next() {
		var item, parent string
		if err := links.Scan(&item, &parent); err != nil {
			return nil, err
		}
		ep.links[item] = parent
	}
	return ep, links.Err()
}

// of gives the epic of a row: the epic of its item, else of its parent, else the parent when it is in no epic.
func (e *epicIndex) of(item, parent string) string {
	if epic := e.EpicOf(item); epic != "" {
		return epic
	}
	up := e.links[item]
	if _, ok := e.state[item]; ok && (up == "" || e.epics[up]) {
		return "" // an epic event removed it
	}
	up = cmp.Or(up, parent)
	return cmp.Or(e.EpicOf(up), up)
}

// maxDepth is the most levels from a sub-item up to its epic.
const maxDepth = 4

// holds tells if a row belongs to key: an epic with its items and their sub-items, or an item with its sub-items.
func (e *epicIndex) holds(key, item, parent string) bool {
	if item == key || e.of(item, parent) == key {
		return true
	}
	if e.epics[key] {
		return false
	}
	up := cmp.Or(e.links[item], parent)
	for range maxDepth {
		if up == key {
			return true
		}
		up = e.links[up]
	}
	return false
}

// members gives the items that epic holds, sorted, without the epic.
func (e *epicIndex) members(epic string) []string {
	var out []string
	for _, m := range []map[string]string{e.state, e.links} {
		for item := range m {
			if item != epic && e.holds(epic, item, "") {
				out = append(out, item)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// EpicOf gives the epic of an item: the item when it is an epic, its last epic event, else the epic of its parent.
// An item in no epic gives "". A removal from an epic wins over a link to an epic.
func (e *epicIndex) EpicOf(item string) string {
	for range maxDepth {
		if e.epics[item] {
			return item
		}
		epic, ok := e.state[item]
		if epic != "" {
			return epic
		}
		if item = e.links[item]; item == "" || ok && e.epics[item] {
			return ""
		}
	}
	return ""
}

// ParentOf gives the parent of an item from item_links.
func (e *epicIndex) ParentOf(item string) string { return e.links[item] }

// jsonList gives keys as a JSON list for json_each, which has no limit on their number.
func jsonList(keys []string) string {
	b, _ := json.Marshal(keys) // strings always marshal
	return string(b)
}
