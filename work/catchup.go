package work

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

const (
	treePages = 20 // of events.MaxLimit rows each
	freshDays = 24 * time.Hour * 6
	kindView  = "item.viewed"
)

// CatchUpDeps are the parts of a catch-up that the board does not hold.
type CatchUpDeps struct {
	Rows      func(ctx context.Context, q event.EventQuery) (event.EventPage, error)
	NotPushed func(ctx context.Context) []twork.NotPushed
	Status    func(key string) *twork.CatchStatus
	AI        Engine
	Outputs   *ai.Outputs
}

// CatchUps tells where an item stands, from the event rows of its tree (OVERSIRE-383). No AI: the recap adds only text.
type CatchUps struct {
	b *Board
	d CatchUpDeps
}

func NewCatchUps(b *Board, d CatchUpDeps) *CatchUps { return &CatchUps{b: b, d: d} }

// tree is an item with its sub-items and their event rows.
type tree struct {
	key    string
	item   Item
	rows   []event.Record // oldest first
	now    time.Time
	since  *time.Time
	fresh  []event.Record // the rows after since, without the looks
	subs   []string       // the keys of the sub-items
	titles map[string]string
	closed map[string]bool
}

// payload holds the fields of the payloads that the catch-up reads.
type payload struct {
	Kind       string          `json:"kind"`
	Round      int             `json:"round"`
	Reason     string          `json:"reason"`
	Conclusion string          `json:"conclusion"`
	Failed     json.RawMessage `json:"failed"`
	Turn       int             `json:"turn"`
	Items      []string        `json:"items"`
	Tag        string          `json:"tag"`
	Question   string          `json:"question"`
}

func payloadOf(e event.Record) (p payload) {
	_ = json.Unmarshal(e.Payload, &p) // a field of another type stays empty
	return p
}

// keyState is the state of one key.
type keyState struct {
	key    string
	mark   twork.CatchMark
	note   string
	at     time.Time // zero: no row
	action twork.CatchAction
	event  string
}

func (c *CatchUps) marks() fleet.Collection[twork.ReadMark] {
	return fleet.NewCollection[twork.ReadMark](c.b.o.Store, twork.CollectionReadMarks, c.b.o.Machine)
}

func (c *CatchUps) item(ctx context.Context, key string) (Item, error) {
	it, err := c.b.Ask(ctx, key)
	if app.Refused(err) {
		err = app.Refuse(app.NotFound, "%s", err)
	}
	return it, err
}

func (c *CatchUps) tree(ctx context.Context, key string) (*tree, error) {
	it, err := c.item(ctx, key)
	if err != nil {
		return nil, err
	}
	t := &tree{key: strings.ToUpper(it.Item.Key), item: it, now: c.b.now(), titles: map[string]string{}, closed: map[string]bool{}}
	s := WithCategories(it.Project, c.b.o.Settings.Now())
	for _, sub := range s.Children(it.Item.ID) {
		k := strings.ToUpper(sub.Key)
		t.subs, t.titles[k], t.closed[k] = append(t.subs, k), sub.Title, s.Closed(sub.StatusOptionID)
	}
	q := event.EventQuery{Item: t.key, Tree: true, Limit: 1000}
	for range treePages {
		page, err := c.d.Rows(ctx, q)
		if err != nil {
			return nil, err
		}
		t.rows = append(t.rows, page.Events...)
		if q.After = page.Next; !page.More {
			break
		}
	}
	slices.SortStableFunc(t.rows, func(a, b event.Record) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Seq, b.Seq)) })
	mark, _, err := c.marks().Get(t.key)
	if err != nil {
		return nil, err
	}
	if t.since = mark.LookedAt; t.since != nil {
		for _, e := range t.rows {
			if e.At.After(*t.since) && e.Kind != kindView {
				t.fresh = append(t.fresh, e)
			}
		}
	}
	return t, nil
}

// CatchUp gives where the item stands: the Now line, the sub-items, the pending points and what is new.
func (c *CatchUps) CatchUp(ctx context.Context, key string) (twork.CatchUp, error) {
	t, err := c.tree(ctx, key)
	if err != nil {
		return twork.CatchUp{}, err
	}
	out := t.catchUp()
	for _, np := range c.d.NotPushed(ctx) {
		if slices.ContainsFunc(np.Items, t.holds) {
			out.Pending = append(out.Pending, twork.CatchPending{Kind: twork.CatchPendingNotPushed,
				Text: fmt.Sprintf("Not pushed: %s %s +%d", np.Repo, np.Base, np.Ahead), Yours: true})
		}
	}
	out.Status = c.d.Status(t.key)
	c.addRecap(t, &out)
	return out, nil
}

// Seen sets the last look of the user at the item.
func (c *CatchUps) Seen(ctx context.Context, key string, who event.Actor) error {
	it, err := c.item(ctx, key)
	if err != nil {
		return err
	}
	key = strings.ToUpper(it.Item.Key)
	marks := c.marks()
	mark, _, err := marks.Get(key)
	if err != nil {
		return err
	}
	now := c.b.now()
	mark.ID, mark.LookedAt = key, &now
	if err := marks.Put(key, mark); err != nil {
		return err
	}
	c.b.Wrote(ctx, who, "viewed", &event.Draft{Kind: kindView, Item: key, Project: strings.ToLower(it.Project.Summary.Identifier),
		Summary: "Opened the item page", Payload: json.RawMessage(`{"page":"overview"}`)}, vendors.VendorRefresh{})
	return nil
}

func (t *tree) holds(key string) bool {
	key = strings.ToUpper(key)
	return key == t.key || slices.Contains(t.subs, key)
}

// keyOf gives the key of a row. A row with no item is of the item of the tree.
func (t *tree) keyOf(e event.Record) string { return strings.ToUpper(cmp.Or(e.Item, t.key)) }

func (t *tree) catchUp() twork.CatchUp {
	byKey := map[string][]event.Record{}
	for _, e := range t.rows {
		byKey[t.keyOf(e)] = append(byKey[t.keyOf(e)], e)
	}
	out := twork.CatchUp{Board: []twork.CatchRow{}, Pending: []twork.CatchPending{}, Since: t.since, Folded: t.since != nil && len(t.fresh) == 0,
		Counts: t.counts(), Lines: t.lines(), Decided: []twork.CatchLine{}}
	states := []keyState{t.state(t.key, byKey[t.key])}
	for _, k := range t.subs {
		st := t.state(k, byKey[k])
		states = append(states, st)
		if st.mark == twork.CatchTodo && t.closed[k] {
			st.mark, st.note = twork.CatchMerged, "done"
		}
		row := twork.CatchRow{Key: k, Title: t.titles[k], Mark: st.mark, Note: st.note, Ships: t.ships(k)}
		if !st.at.IsZero() {
			row.At = &st.at
		}
		out.Board = append(out.Board, row)
	}
	out.Now = t.nowLine(states)
	for _, s := range states {
		if s.mark != twork.CatchYours {
			continue
		}
		p := twork.CatchPending{Kind: twork.CatchPendingReview, Key: s.key, Yours: true, Event: s.event,
			Text: "Review " + t.short(s.key) + ", " + strings.ReplaceAll(s.note, " · not merged", "") + "."}
		if s.action == twork.CatchAnswer {
			p.Kind, p.Text = twork.CatchPendingQuestion, "Answer "+t.short(s.key)+": "+s.note+"."
		}
		out.Pending = append(out.Pending, p)
	}
	for _, e := range t.rows {
		if e.ActorType != event.ActorHuman {
			continue
		}
		switch e.Kind {
		case "prompt.submitted", "review.submitted", "comment.created":
			out.LastWords = &twork.CatchWords{Text: e.Summary, Key: t.keyOf(e), Kind: e.Kind, At: e.At}
		case "question.answered", "review.approved", "review.unapproved":
			out.Decided = append(out.Decided, twork.CatchLine{Mark: twork.CatchYours, Text: e.Summary, At: &e.At, IDs: []string{e.ID},
				Reason: payloadOf(e).Question})
		}
	}
	out.Decided = out.Decided[max(0, len(out.Decided)-4):]
	return out
}

// lastOf gives the index of the last row of one of the kinds, or -1.
func lastOf(rows []event.Record, kinds ...string) int {
	for i := len(rows) - 1; i >= 0; i-- {
		if slices.Contains(kinds, rows[i].Kind) {
			return i
		}
	}
	return -1
}

// open gives the last row of kind start with no row of ends of its session after it.
func open(rows []event.Record, start string, ends ...string) (event.Record, bool) {
	i := lastOf(rows, start)
	if i < 0 || slices.ContainsFunc(rows[i+1:], func(e event.Record) bool {
		return slices.Contains(ends, e.Kind) && (e.Session == "" || e.Session == rows[i].Session)
	}) {
		return event.Record{}, false
	}
	return rows[i], true
}

// failedCI gives the last CI row and the note for it, when that run failed.
func failedCI(rows []event.Record) (event.Record, string, bool) {
	i := lastOf(rows, "ci.completed")
	if i < 0 {
		return event.Record{}, "", false
	}
	p := payloadOf(rows[i])
	if p.Conclusion != "failure" {
		return event.Record{}, "", false
	}
	note := "CI failed"
	if p.Failed != nil {
		_, after, ok := strings.Cut(rows[i].Summary, ": ")
		if !ok {
			after = rows[i].Summary
		}
		note += ": " + after
	}
	return rows[i], note, true
}

// state gives the state of one key from its rows. Merged wins, then your turn, then a failed CI, then a working agent.
func (t *tree) state(key string, rows []event.Record) keyState {
	s := keyState{key: key}
	set := func(e event.Record, mark twork.CatchMark, note string) keyState {
		s.mark, s.note, s.at, s.event = mark, note, e.At, e.ID
		return s
	}
	if i := lastOf(rows, "item.shipped", "pr.merged"); i >= 0 {
		return set(rows[i], twork.CatchMerged, "merged "+t.day(rows[i].At))
	}
	// A review is open until your answer or a merge.
	if i := lastOf(rows, "review.ready"); i >= 0 && lastOf(rows[i:], "review.submitted", "review.approved", "review.unapproved") < 0 {
		p := payloadOf(rows[i])
		note := "code review"
		s.action = twork.CatchReviewCode
		if p.Kind == "plan" {
			note, s.action = "plan review", twork.CatchReviewPlan
		}
		if p.Round > 0 {
			note += " round " + strconv.Itoa(p.Round)
		}
		return set(rows[i], twork.CatchYours, note+" · not merged")
	}
	if w, ok := open(rows, "wait.started", "wait.ended", "session.ended"); ok {
		reason := cmp.Or(payloadOf(w).Reason, "input")
		s.action = twork.CatchContinue
		if reason == "question" || reason == "permission" {
			s.action = twork.CatchAnswer
		}
		return set(w, twork.CatchYours, "waits for your "+reason)
	}
	if e, note, ok := failedCI(rows); ok {
		return set(e, twork.CatchFailed, note)
	}
	if w, ok := open(rows, "turn.started", "turn.ended", "turn.interrupted", "session.ended"); ok {
		turn := "a turn"
		if n := payloadOf(w).Turn; n > 0 {
			turn = "turn " + strconv.Itoa(n)
		}
		return set(w, twork.CatchWorks, "agent works · "+turn)
	}
	s.mark, s.note = twork.CatchTodo, "idle"
	if len(rows) == 0 {
		s.note = "no events"
	} else {
		s.at = rows[len(rows)-1].At
	}
	return s
}

// ships gives the release tags that hold the key.
func (t *tree) ships(key string) []string {
	out := []string{}
	for _, e := range t.rows {
		if e.Kind != "release.published" {
			continue
		}
		if p := payloadOf(e); slices.ContainsFunc(p.Items, func(k string) bool { return strings.EqualFold(k, key) }) {
			out = append(out, cmp.Or(p.Tag, e.Summary))
		}
	}
	return out
}

// nowLine gives your turn first, the oldest wait first. Else a failure, else the newest working agent.
func (t *tree) nowLine(states []keyState) *twork.CatchNow {
	of := func(mark twork.CatchMark) []keyState {
		var out []keyState
		for _, s := range states {
			if s.mark == mark {
				out = append(out, s)
			}
		}
		slices.SortStableFunc(out, func(a, b keyState) int { return a.at.Compare(b.at) })
		return out
	}
	line := func(s keyState, text string) *twork.CatchNow {
		return &twork.CatchNow{Mark: s.mark, Key: s.key, Text: text, Since: s.at, Action: s.action}
	}
	if y := of(twork.CatchYours); len(y) > 0 {
		return line(y[0], "Your turn: "+t.short(y[0].key)+": "+y[0].note)
	}
	if f := of(twork.CatchFailed); len(f) > 0 {
		s := f[len(f)-1]
		return line(s, t.short(s.key)+": "+s.note)
	}
	if w := of(twork.CatchWorks); len(w) > 0 {
		s := w[len(w)-1]
		return line(s, "Agent works on "+t.short(s.key)+" · "+strings.TrimPrefix(s.note, "agent works · "))
	}
	return nil
}

func (t *tree) counts() (c twork.CatchCounts) {
	merged := map[string]bool{}
	for _, e := range t.fresh {
		switch e.Kind {
		case "git.commit":
			c.Commits++
		case "release.published":
			c.Releases++
		case "item.shipped", "pr.merged":
			merged[strings.ToUpper(cmp.Or(e.Item, e.ID))] = true
		case "wait.started":
			if r := payloadOf(e).Reason; r == "question" || r == "permission" {
				c.Questions++
			}
		case "ci.completed":
			if payloadOf(e).Conclusion != "failure" {
				continue
			}
			c.CIFails++
			if slices.ContainsFunc(t.rows, func(l event.Record) bool {
				return l.Kind == "ci.completed" && l.Item == e.Item && l.At.After(e.At) && payloadOf(l).Conclusion == "success"
			}) {
				c.CIFixed++
			}
		}
	}
	c.Merges = len(merged)
	return c
}

// lines gives the 3 most important new rows: a failed CI, your turn, a release, a merge.
func (t *tree) lines() []twork.CatchLine {
	type ranked struct {
		e    event.Record
		rank int
		mark twork.CatchMark
	}
	var all []ranked
	for _, e := range t.fresh {
		switch {
		case e.Kind == "ci.completed" && payloadOf(e).Conclusion == "failure":
			all = append(all, ranked{e, 0, twork.CatchFailed})
		case e.Kind == "review.ready" || e.Kind == "wait.started":
			all = append(all, ranked{e, 1, twork.CatchYours})
		case e.Kind == "release.published":
			all = append(all, ranked{e, 2, twork.CatchRelease})
		case e.Kind == "item.shipped" || e.Kind == "pr.merged":
			all = append(all, ranked{e, 3, twork.CatchMerged})
		}
	}
	slices.SortStableFunc(all, func(a, b ranked) int { return cmp.Or(cmp.Compare(a.rank, b.rank), b.e.At.Compare(a.e.At)) })
	out := []twork.CatchLine{}
	for _, r := range all[:min(len(all), 3)] {
		out = append(out, twork.CatchLine{Mark: r.mark, Text: t.short(t.keyOf(r.e)) + ": " + r.e.Summary, At: &r.e.At, IDs: []string{r.e.ID}})
	}
	return out
}

// short gives "374" for another key of the same project, else the key.
func (t *tree) short(key string) string {
	project, _, _ := strings.Cut(t.key, "-")
	if p, n, ok := strings.Cut(key, "-"); ok && p == project && key != t.key {
		return n
	}
	return key
}

// day gives "Wed", or "Wed 1 Nov" for an older day.
func (t *tree) day(at time.Time) string {
	if t.now.Sub(at) < freshDays {
		return at.Local().Format("Mon")
	}
	return at.Local().Format("Mon 2 Jan")
}
