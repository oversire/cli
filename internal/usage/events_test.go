//nolint:errcheck // a test ignores a failed write; it sees what arrives
package usage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/tracker/source"
)

// openEvents gives the events of a daemon at storeT0.
func openEvents(t *testing.T) *Events {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	file := func(name string) *store.DB {
		db, err := store.Open(ctx, filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	s, err := NewEvents(ctx, file("core.db"), file("telemetry.db"), func() time.Time { return storeT0.Add(time.Hour) })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func pageIDs(p event.EventPage) string {
	var out []string
	for _, e := range p.Events {
		out = append(out, e.ID)
	}
	return strings.Join(out, " ")
}

func TestAppendDropsARepeat(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	rows, err := s.Append(ctx, []event.Draft{draft("hook:a", "turn.ended", "oversire-374"), draft("hook:a", "turn.ended", "OVERSIRE-374")})
	if err != nil || len(rows) != 1 || rows[0].Item != "OVERSIRE-374" || rows[0].Seq != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	rows, _ = s.Append(ctx, []event.Draft{draft("hook:a", "turn.ended", "OVERSIRE-374")})
	if len(rows) != 0 {
		t.Fatalf("a repeat is new: %+v", rows)
	}
	if h, _ := s.Log().Head(ctx); h != 1 {
		t.Fatalf("head %d", h)
	}
}

func TestQueryByItemAndTree(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	parent := draft("hook:p", "plan.started", "OVERSIRE-371")
	child := draft("hook:c", "turn.ended", "OVERSIRE-374")
	child.ParentItem = "OVERSIRE-371"
	late := draft("git:1", "git.commit", "OVERSIRE-375") // the link comes later
	other := draft("hook:o", "turn.ended", "OVERSIRE-9")
	if _, err := s.Append(ctx, []event.Draft{parent, child, late, other}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetLinks(ctx, []source.ItemLink{{Item: "OVERSIRE-375", Parent: "OVERSIRE-371"}}); err != nil {
		t.Fatal(err)
	}
	page, err := s.Log().Query(ctx, event.EventQuery{Item: "oversire-371"})
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	page, _ = s.Log().Query(ctx, event.EventQuery{Item: "OVERSIRE-371", Tree: true})
	if pageIDs(page) != "hook:p hook:c git:1" || page.Events[2].ParentItem != "OVERSIRE-371" {
		t.Fatalf("tree %s %+v", pageIDs(page), page.Events)
	}
	page, _ = s.Log().Query(ctx, event.EventQuery{Item: "OVERSIRE-371", Tree: true, Kinds: []string{"git.*", "plan.started"}})
	if pageIDs(page) != "hook:p git:1" {
		t.Fatalf("kinds %s", pageIDs(page))
	}
	page, _ = s.Log().Query(ctx, event.EventQuery{Item: "OVERSIRE-371", Tree: true, Limit: 1})
	if pageIDs(page) != "hook:p" || !page.More || page.Next != 1 || page.Head != 4 {
		t.Fatalf("limit %+v", page)
	}
	page, _ = s.Log().Query(ctx, event.EventQuery{Item: "OVERSIRE-371", Tree: true, After: page.Next})
	if pageIDs(page) != "hook:c git:1" || page.More {
		t.Fatalf("after %+v", page)
	}
	// A new row of a linked item gets its parent at write time.
	rows, _ := s.Append(ctx, []event.Draft{draft("git:2", "git.push", "OVERSIRE-375")})
	if rows[0].ParentItem != "OVERSIRE-371" {
		t.Fatalf("%+v", rows[0])
	}
	// A move to another parent changes the old rows.
	s.SetLinks(ctx, []source.ItemLink{{Item: "OVERSIRE-375", Parent: "OVERSIRE-300"}})
	page, _ = s.Log().Query(ctx, event.EventQuery{Item: "OVERSIRE-300", Tree: true})
	if pageIDs(page) != "git:1 git:2" {
		t.Fatalf("moved %s", pageIDs(page))
	}
}

// An epic row keeps the epic as its parent. A sub-item link, or no parent, must not replace it.
func TestSetLinksKeepsEpicRows(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	added := draft("plane:epic-m1:add:a", "epic.item_added", "OVERSIRE-375")
	added.ParentItem = "EPIC-AB12"
	plain := draft("hook:x", "item.updated", "OVERSIRE-375")
	solo := draft("plane:epic-m1:add:b", "epic.item_added", "OVERSIRE-376")
	solo.ParentItem = "EPIC-AB12"
	if _, err := s.Append(ctx, []event.Draft{added, plain, solo}); err != nil {
		t.Fatal(err)
	}
	n, err := s.SetLinks(ctx, []source.ItemLink{{Item: "OVERSIRE-375", Parent: "OVERSIRE-371"}, {Item: "OVERSIRE-376"}})
	if err != nil || n != 1 {
		t.Fatalf("changed %d %v", n, err)
	}
	page, _ := s.Log().Query(ctx, event.EventQuery{Item: "OVERSIRE-375"})
	for _, e := range page.Events {
		if want := map[string]string{"hook:x": "OVERSIRE-371"}[e.ID]; want == "" && e.ParentItem != "EPIC-AB12" || want != "" && e.ParentItem != want {
			t.Fatalf("%s has parent %q", e.ID, e.ParentItem)
		}
	}
	page, _ = s.Log().Query(ctx, event.EventQuery{Item: "EPIC-AB12", Tree: true})
	if pageIDs(page) != "plane:epic-m1:add:a plane:epic-m1:add:b" {
		t.Fatalf("epic rows lost their parent: %s", pageIDs(page))
	}
}

func TestQueryTreeOnEpicKey(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	epicRow := func(id, kind, item string) event.Draft {
		d := draft(id, kind, item)
		d.ParentItem = "EPIC-AB12"
		return d
	}
	sub := draft("hook:sub", "turn.ended", "OVERSIRE-376")
	sub.ParentItem = "OVERSIRE-375"
	gone := epicRow("plane:add:c", "epic.item_added", "OVERSIRE-377")
	rem := epicRow("plane:rm:c", "epic.item_removed", "OVERSIRE-377")
	rem.At = storeT0.Add(time.Minute)
	if _, err := s.Append(ctx, []event.Draft{draft("plane:created", "epic.created", "EPIC-AB12"),
		epicRow("plane:add:a", "epic.item_added", "OVERSIRE-375"), draft("hook:y", "turn.ended", "OVERSIRE-375"), sub,
		gone, rem, draft("hook:gone", "turn.ended", "OVERSIRE-377"), draft("hook:other", "turn.ended", "OVERSIRE-9")}); err != nil {
		t.Fatal(err)
	}
	read := func(q event.EventQuery) event.EventPage {
		t.Helper()
		q.Item, q.Tree = "EPIC-AB12", true
		page, err := s.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	want := "plane:created plane:add:a hook:y hook:sub plane:add:c plane:rm:c"
	if got := pageIDs(read(event.EventQuery{})); got != want {
		t.Fatalf("epic tree %s", got)
	}
	var paged []string
	for after, more := int64(0), true; more; {
		page := read(event.EventQuery{After: after, Limit: 2})
		paged, after, more = append(paged, pageIDs(page)), page.Next, page.More
	}
	if got := strings.Join(paged, " "); got != want {
		t.Fatalf("pages %s", got)
	}
	if got := pageIDs(read(event.EventQuery{Kinds: []string{"turn.ended"}})); got != "hook:y hook:sub" {
		t.Fatalf("kinds %s", got)
	}
	// A key of a normal item has the rows of the log.
	page, err := s.Query(ctx, event.EventQuery{Item: "OVERSIRE-375", Tree: true})
	if log, _ := s.Log().Query(ctx, event.EventQuery{Item: "OVERSIRE-375", Tree: true}); err != nil || pageIDs(page) != pageIDs(log) {
		t.Fatalf("item tree %s %v", pageIDs(page), err)
	}
}

func TestSpoolDrain(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	path := filepath.Join(t.TempDir(), "events.spool")
	sp := event.NewSpool(path)
	if n, err := sp.Drain(ctx, s); n != 0 || err != nil {
		t.Fatalf("empty %d %v", n, err)
	}
	sp.Write([]event.Draft{draft("hook:1", "turn.ended", "X-1"), draft("hook:1", "turn.ended", "X-1")})
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("not json\n")
	f.Close()
	sp.Write([]event.Draft{draft("hook:2", "turn.ended", "X-1")})
	n, err := sp.Drain(ctx, s)
	if n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if _, err := os.Stat(path + ".draining"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the spool stays")
	}
}

func TestAppendAfterABadDraft(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	if _, err := s.Append(ctx, []event.Draft{{ID: "bad"}}); err == nil {
		t.Fatal("a bad draft passed")
	}
	done := make(chan []event.Record, 1)
	go func() {
		rows, _ := s.Append(ctx, []event.Draft{draft("hook:ok", "turn.ended", "OVERSIRE-1")})
		done <- rows
	}()
	select {
	case rows := <-done:
		if len(rows) != 1 {
			t.Fatalf("rows: %+v", rows)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Append blocks after an error")
	}
}

// A stop between the two files leaves the old parent in telemetry.db. The next call repairs it.
func TestSetLinksRepairsTelemetry(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	row := urow("claude:u1", storeT0)
	row.Item = "X-2"
	span := srow("claude:s1", 0, time.Minute)
	span.Item = "X-2"
	s.Usage().AppendUsage(ctx, []TokenUsage{row})
	s.Usage().AppendSpans(ctx, []AgentSpan{span})
	if _, _, err := s.Log().SetLinks(ctx, []event.Link{{Item: "X-2", Parent: "X-1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetLinks(ctx, []source.ItemLink{{Item: "X-2", Parent: "X-1"}}); err != nil {
		t.Fatal(err)
	}
	u, _ := s.Usage().UsageTail(ctx, 0, 0)
	sp, _ := s.Usage().SpansTail(ctx, 0, 0)
	if len(u.Rows) != 1 || len(sp.Rows) != 1 || u.Rows[0].ParentItem != "X-1" || sp.Rows[0].ParentItem != "X-1" {
		t.Fatalf("%+v %+v", u.Rows, sp.Rows)
	}
}

func TestSetLinksMovesUsageParent(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	r := urow("claude:m1", storeT0)
	r.Item = "OVERSIRE-859"
	s.Usage().AppendUsage(ctx, []TokenUsage{r})
	s.SetLinks(ctx, []source.ItemLink{{Item: "OVERSIRE-859", Parent: "OVERSIRE-844"}})
	page, _ := s.Usage().UsageTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "OVERSIRE-844" {
		t.Fatalf("%+v", page.Rows[0])
	}
	s.SetLinks(ctx, []source.ItemLink{{Item: "OVERSIRE-859"}})
	page, _ = s.Usage().UsageTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "" {
		t.Fatalf("%+v", page.Rows[0])
	}
}

func TestSetLinksMovesSpanParent(t *testing.T) {
	s, ctx := openEvents(t), context.Background()
	s.Usage().AppendSpans(ctx, []AgentSpan{srow("claude:t1", 0, time.Second)})
	s.SetLinks(ctx, []source.ItemLink{{Item: "OVERSIRE-859", Parent: "OVERSIRE-844"}})
	page, _ := s.Usage().SpansTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "OVERSIRE-844" {
		t.Fatalf("%+v", page.Rows[0])
	}
	s.SetLinks(ctx, []source.ItemLink{{Item: "OVERSIRE-859"}})
	page, _ = s.Usage().SpansTail(ctx, 0, 0)
	if page.Rows[0].ParentItem != "" {
		t.Fatalf("%+v", page.Rows[0])
	}
}
