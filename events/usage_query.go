package events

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

	"github.com/oversire/cli/wire"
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

var usageDimensions = []string{"agent", "account", "item", "epic", "project", "model", "phase", "day", "session", "subagent", "harness", "machine", "scope"}

// AccountLinks maps an observed account to a defined account (the accounts ticket sets it).
type AccountLinks interface {
	Defined(observed string) (string, bool)
}

func badUsage(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrBadUsageQuery, fmt.Sprintf(format, a...))
}

// ParseUsageQuery reads the parameters of GET /v1/usage. A zero since gives 30 days before now, but not with day.
func ParseUsageQuery(v url.Values, now time.Time, homeZone *time.Location) (wire.UsageQuery, error) {
	q := wire.UsageQuery{
		Agent: v.Get("agent"), Account: v.Get("account"), Item: upperKey(v.Get("item")), Epic: upperKey(v.Get("epic")),
		Project: v.Get("project"), Model: v.Get("model"), Phase: v.Get("phase"), Harness: v.Get("harness"),
		Machine: v.Get("machine"), Session: v.Get("session"), Scope: v.Get("scope"), Day: v.Get("day"), Limit: defaultUsageLimit,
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
	switch t := v.Get("tree"); t {
	case "", "0", "false":
	case "1", "true":
		q.Tree = true
	default:
		return q, badUsage("tree %q is not 1 or 0", t)
	}
	switch c := v.Get("cost"); c {
	case "", "0", "false":
	case "1", "true":
		q.Cost = true
	default:
		return q, badUsage("cost %q is not 1 or 0", c)
	}
	loc := homeZone
	if loc == nil {
		loc = time.UTC
	}
	if tz := v.Get("tz"); tz != "" {
		l, err := time.LoadLocation(tz)
		if err != nil {
			return q, badUsage("tz %q is not a zone", tz)
		}
		loc = l
	}
	q.TZ = loc.String()
	var err error
	if q.Since, err = parseUsageTime(v.Get("since"), loc, false); err != nil {
		return q, err
	}
	if q.Until, err = parseUsageTime(v.Get("until"), loc, true); err != nil {
		return q, err
	}
	if q.Since.IsZero() && q.Day == "" {
		q.Since = now.AddDate(0, 0, -usageDays)
	}
	if q.Until.IsZero() && q.Day == "" {
		q.Until = now
	}
	if l := v.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxUsageLimit {
			return q, badUsage("limit %q is not 1 to %d", l, maxUsageLimit)
		}
		q.Limit = n
	}
	if q.Scope != "" && q.Scope != "main" && q.Scope != "subagent" {
		return q, badUsage("scope %q is not main or subagent", q.Scope)
	}
	return q, nil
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

// usageCol is one column of the grouped query. A column that no dimension or filter needs is a constant.
type usageCol struct {
	expr string
	need bool
}

type usageAgg struct {
	tokens         wire.TokenCounts
	messages       int64
	first, last    int64
	models         map[string]bool
	agents         map[string]bool
	subType, task  string
	phase          string
	order, sortDay string
}

// UsageCell is the tokens of one account, model, item and time bucket of one group of an answer. Group is the index of the
// group in the answer, or -1 for a cell of the total only. Account is the defined account, else the account that the
// observed one links to, else the Mac login id of the harness (<harness>:login). Hour is the start of the 15-minute bucket. Item is set only by AccountItemHours.
type UsageCell struct {
	Group   int
	Account string
	Model   string
	Item    string
	Hour    time.Time
	Tokens  wire.TokenCounts
}

type cellKey struct {
	gid, account, model string
	bucket              int64
}

// UsageCoster prices the cells of an answer: the total, and each group by its index (the length of byGroup is groups).
type UsageCoster interface {
	Cost(ctx context.Context, cells []UsageCell, groups int) (total wire.UsageCost, byGroup []wire.UsageCost, err error)
}

// Usage gives the token totals of the rows that match q, in groups by q.By. With q.Cost and a cost, it also sets the cost.
// It keeps the last answers (see usageCache). Callers must not change the answer.
func (s *Store) Usage(ctx context.Context, q wire.UsageQuery, links AccountLinks, cost UsageCoster) (wire.TokenUsagePage, error) {
	return s.cachedUsage(ctx, q, links, cost)
}

func (s *Store) usage(ctx context.Context, q wire.UsageQuery, links AccountLinks, cost UsageCoster) (wire.TokenUsagePage, error) {
	page := wire.TokenUsagePage{By: []string{}, Groups: []wire.TokenUsageGroup{}}
	if len(q.By) > maxUsageDims {
		return page, badUsage("at most %d dimensions", maxUsageDims)
	}
	dims := map[string]bool{}
	for _, d := range q.By {
		if !slices.Contains(usageDimensions, d) {
			return page, badUsage("%q is not a dimension", d)
		}
		if dims[d] {
			return page, badUsage("dimension %q twice", d)
		}
		dims[d] = true
	}
	if q.Tree && q.Item == "" {
		return page, badUsage("tree needs item")
	}
	if q.Scope != "" && q.Scope != "main" && q.Scope != "subagent" {
		return page, badUsage("scope %q is not main or subagent", q.Scope)
	}
	limit := q.Limit
	switch {
	case limit == 0:
		limit = defaultUsageLimit
	case limit < 0 || limit > maxUsageLimit:
		return page, badUsage("limit is 1 to %d", maxUsageLimit)
	}
	loc := time.UTC
	if q.TZ != "" {
		l, err := time.LoadLocation(q.TZ)
		if err != nil {
			return page, badUsage("tz %q is not a zone", q.TZ)
		}
		loc = l
	}
	since, until := q.Since, q.Until
	if q.Day != "" {
		d, err := time.ParseInLocation(time.DateOnly, q.Day, loc)
		if err != nil {
			return page, badUsage("day %q is not YYYY-MM-DD", q.Day)
		}
		start, next := d.UTC(), d.AddDate(0, 0, 1).UTC()
		if since.IsZero() || start.After(since) {
			since = start
		}
		if until.IsZero() || next.Before(until) {
			until = next
		}
	}
	page.Since, page.Until, page.TZ, page.By = since, until, loc.String(), append([]string{}, q.By...)

	var ep *epicIndex
	if q.Epic != "" || dims["epic"] {
		var err error
		if ep, err = s.loadEpics(ctx); err != nil {
			return page, err
		}
	}
	withCost := q.Cost && cost != nil
	needAccount := dims["account"] || q.Account != "" || withCost
	needEpic := dims["epic"] || q.Epic != ""
	cols := []usageCol{
		{"COALESCE(agent, '')", dims["agent"] || q.Agent != ""},
		{"COALESCE(account, '')", needAccount},
		{"COALESCE(observed_account, '')", needAccount},
		{"COALESCE(item, '')", dims["item"] || needEpic},
		{"COALESCE(parent_item, '')", needEpic},
		{"COALESCE(project, '')", dims["project"]},
		{"phase", dims["phase"]},
		{"harness", dims["harness"] || withCost},
		{"machine", dims["machine"]},
		{"session", true},
		{"COALESCE(subagent, '')", true},
		{"model", true},
		{"at / " + strconv.Itoa(bucketMillis), dims["day"] || withCost},
	}
	var sel, group []string
	for _, c := range cols {
		if c.need {
			sel, group = append(sel, c.expr), append(group, c.expr)
		} else if c.expr == cols[len(cols)-1].expr {
			sel = append(sel, "0")
		} else {
			sel = append(sel, "''")
		}
	}
	where, args := []string{"1 = 1"}, []any{}
	eq := func(col, val string) {
		if val != "" {
			where, args = append(where, col+" = ?"), append(args, val)
		}
	}
	if q.Agent == "-" {
		where = append(where, "(agent IS NULL OR agent = '')")
	} else {
		eq("agent", q.Agent)
	}
	if q.Project == "-" {
		where = append(where, "(project IS NULL OR project = '')")
	} else {
		eq("project", q.Project)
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
	if q.Item != "" {
		if q.Tree {
			children, err := s.log.Children(ctx, []string{q.Item})
			if err != nil {
				return page, err
			}
			where = append(where, "(item = ? OR parent_item = ? OR item IN (SELECT value FROM json_each(?)))")
			args = append(args, q.Item, q.Item, jsonList(children))
		} else {
			eq("item", q.Item)
		}
	}
	if !since.IsZero() {
		where, args = append(where, "at >= ?"), append(args, since.UnixMilli())
	}
	if !until.IsZero() {
		where, args = append(where, "at < ?"), append(args, until.UnixMilli())
	}
	query := "SELECT " + strings.Join(sel, ", ") + `, COUNT(*), SUM(input), SUM(output), SUM(cache_read), SUM(cache_write_5m),
		SUM(cache_write_1h), SUM(reasoning), MIN(at), MAX(at), COALESCE(MIN(NULLIF(subagent_type, '')), ''),
		COALESCE(MIN(NULLIF(subagent_task, '')), ''), MIN(phase) FROM usage WHERE ` + strings.Join(where, " AND ")
	if len(group) > 0 {
		query += " GROUP BY " + strings.Join(group, ", ")
	}
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()

	groups := map[string]*usageAgg{}
	keys := map[string]map[string]string{}
	cells := map[cellKey]*UsageCell{}
	for rows.Next() {
		var agent, account, observed, item, parent, project, phase, harness, machine, session, subagent, model string
		var bucket, n, first, last int64
		var t wire.TokenCounts
		var a usageAgg
		if err := rows.Scan(&agent, &account, &observed, &item, &parent, &project, &phase, &harness, &machine, &session, &subagent,
			&model, &bucket, &n, &t.Input, &t.Output, &t.CacheRead, &t.CacheWrite5m, &t.CacheWrite1h, &t.Reasoning, &first, &last,
			&a.subType, &a.task, &a.phase); err != nil {
			return page, err
		}
		resolved := ""
		if needAccount {
			resolved = resolveAccount(account, observed, links)
			if q.Account != "" && resolved != q.Account {
				continue
			}
		}
		epic := ""
		if needEpic {
			epic = ep.of(item, parent)
			if q.Epic != "" && item != q.Epic && epic != q.Epic {
				continue
			}
		}
		scope := "subagent"
		if subagent == "" {
			scope = "main"
		}
		day := ""
		if dims["day"] {
			day = time.UnixMilli(bucket * bucketMillis).In(loc).Format(time.DateOnly)
		}
		key := map[string]string{}
		id := make([]string, 0, len(q.By))
		for _, d := range q.By {
			switch d {
			case "agent":
				key[d] = agent
			case "account":
				key[d] = resolved
			case "item":
				key[d] = item
			case "epic":
				key[d] = epic
			case "project":
				key[d] = project
			case "model":
				key[d] = model
			case "phase":
				key[d] = phase
			case "day":
				key[d] = day
			case "session":
				key["session"], key["subagent"] = session, subagent
			case "subagent":
				key[d] = subagent
			case "harness":
				key[d] = harness
			case "machine":
				key[d] = machine
			case "scope":
				key[d] = scope
			}
			id = append(id, key[d], key["subagent"])
		}
		gid := strings.Join(id, "\x00")
		if withCost {
			acct := definedAccount(account, observed, links)
			if acct == "" {
				acct = wire.LoginAccountID(harness)
			}
			ck := cellKey{gid, acct, model, bucket}
			c := cells[ck]
			if c == nil {
				c = &UsageCell{Account: ck.account, Model: model, Hour: time.UnixMilli(bucket * bucketMillis).UTC()}
				cells[ck] = c
			}
			c.Tokens.Add(t)
		}
		g := groups[gid]
		if g == nil {
			g = &usageAgg{models: map[string]bool{}, agents: map[string]bool{}, first: first, last: last}
			g.subType, g.task, g.phase = a.subType, a.task, a.phase
			groups[gid], keys[gid] = g, key
		}
		g.tokens.Add(t)
		g.messages += n
		g.first, g.last = min(g.first, first), max(g.last, last)
		g.models[model] = true
		g.agents[session+"\x00"+subagent] = true
		if g.subType == "" {
			g.subType = a.subType
		}
		if g.task == "" {
			g.task = a.task
		}
		page.Total.Tokens.Add(t)
		page.Total.Messages += n
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	for gid, g := range groups {
		if len(q.By) == 0 {
			break
		}
		out := wire.TokenUsageGroup{Key: keys[gid], Tokens: g.tokens, Messages: g.messages,
			First: time.UnixMilli(g.first).UTC(), Last: time.UnixMilli(g.last).UTC(), Models: sortedKeys(g.models), Agents: len(g.agents)}
		if dims["session"] || dims["subagent"] {
			out.SubagentType, out.SubagentTask = g.subType, g.task
		}
		if dims["session"] {
			out.Phase = wire.UsagePhase(g.phase)
		}
		page.Groups = append(page.Groups, out)
	}
	byDay := dims["day"]
	slices.SortFunc(page.Groups, func(a, b wire.TokenUsageGroup) int {
		if byDay {
			if c := strings.Compare(a.Key["day"], b.Key["day"]); c != 0 {
				return c
			}
		}
		if c := cmpInt(b.Tokens.Total(), a.Tokens.Total()); c != 0 {
			return c
		}
		return strings.Compare(groupLabel(q.By, a), groupLabel(q.By, b))
	})
	if len(page.Groups) > limit {
		page.Groups, page.More = page.Groups[:limit], true
	}
	if withCost {
		if err := setCost(ctx, &page, q.By, cells, cost); err != nil {
			return page, err
		}
	}
	return page, nil
}

// setCost prices the cells. A cell of a group that the limit cut goes to the total only.
func setCost(ctx context.Context, page *wire.TokenUsagePage, by []string, cells map[cellKey]*UsageCell, cost UsageCoster) error {
	index := make(map[string]int, len(page.Groups))
	for i, g := range page.Groups {
		index[groupLabel(by, g)] = i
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
	total, byGroup, err := cost.Cost(ctx, list, len(page.Groups))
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

func cmpInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func groupLabel(by []string, g wire.TokenUsageGroup) string {
	var parts []string
	for _, d := range by {
		parts = append(parts, g.Key[d], g.Key["subagent"])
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

// of gives the epic of an item: its last epic event, else its link, else the parent of the row, else itself when it is an epic.
func (e *epicIndex) of(item, parent string) string {
	if epic, ok := e.state[item]; ok {
		return epic
	}
	switch {
	case e.links[item] != "":
		return e.links[item]
	case parent != "":
		return parent
	case e.epics[item]:
		return item
	}
	return ""
}

// EpicOf gives the epic of an item for the tie rules: the item when it is an epic, its last epic event, else the epic
// of its parent. An item in no epic gives "".
func (e *epicIndex) EpicOf(item string) string {
	for range 4 {
		if e.epics[item] {
			return item
		}
		if epic, ok := e.state[item]; ok {
			return epic
		}
		if item = e.links[item]; item == "" {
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
