package queue

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

// mapOrder is the order of a queue: the pins first, then the map (critical items, least slack, most unblocked work),
// then the key. A key that is not in the map goes by its priority. The keys are upper case.
type mapOrder struct {
	nodes    map[string]work.PlanNode
	pins     []string
	priority func(key string) string
}

// sorted gives the keys in queue order. Keys with the same place keep the given order.
func (o mapOrder) sorted(keys []string) []string {
	out := slices.Clone(keys)
	slices.SortStableFunc(out, o.compare)
	return out
}

func (o mapOrder) compare(a, b string) int {
	pin := func(k string) int {
		if i := slices.Index(o.pins, k); i >= 0 {
			return i
		}
		return math.MaxInt
	}
	if c := cmp.Compare(pin(a), pin(b)); c != 0 {
		return c
	}
	na, inA := o.nodes[a]
	nb, inB := o.nodes[b]
	switch {
	case inA && inB:
		slack := func(n work.PlanNode) int {
			if n.Slack == nil {
				return math.MaxInt
			}
			return *n.Slack
		}
		critical := func(n work.PlanNode) int { // 0 comes first
			if slack(n) <= 0 {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(critical(na), critical(nb)), cmp.Compare(slack(na), slack(nb)),
			cmp.Compare(nb.Unblocks, na.Unblocks), work.KeyOrder(a, b))
	case inA:
		return -1
	case inB:
		return 1
	}
	return cmp.Compare(rank(o.priority(a)), rank(o.priority(b)))
}

// insert gives the place of a new entry: after the last entry with the same or a higher priority.
func (o mapOrder) insert(priority string, keys []string) int {
	r := rank(priority)
	for i, k := range slices.Backward(keys) {
		if rank(o.priority(k)) <= r {
			return i + 1
		}
	}
	return 0
}

// why tells why the key has its place: pinned, critical, slack or not planned. slack is the days, with slack only.
func (o mapOrder) why(key string) (why string, slack *int) {
	n, ok := o.nodes[key]
	switch {
	case slices.Contains(o.pins, key):
		return "pinned", nil
	case !ok || n.Slack == nil:
		return "not planned", nil
	case *n.Slack <= 0:
		return "critical", nil
	}
	return "slack", n.Slack
}

// rank numbers a priority: urgent is 0, none and an unknown name come last.
func rank(priority string) int {
	i := slices.IndexFunc(source.Priorities, func(o source.StatusOption) bool {
		return o.ID == strings.ToLower(priority) || o.Name == priority
	})
	if i < 0 {
		return len(source.Priorities)
	}
	return i
}

// hold is why an entry does not start.
type hold struct {
	planFirst string   // the state of an item in Backlog or Triage
	unread    bool     // the relations are not read yet
	waits     []string // the open blockers
	area      string   // a code area that runs
	runs      string   // the key that runs in area
}

// mark is the short text of the hold, with its mark.
func (h hold) mark() string {
	switch {
	case h.planFirst != "":
		return "◇ Plan first: the item is in " + h.planFirst + ", not planned"
	case h.unread:
		return "Reads the relations…"
	case len(h.waits) > 0:
		return "⏸ Waits on " + strings.Join(h.waits, ", ")
	}
	return "⊘ Area busy: " + h.area + " · " + h.runs + " runs"
}

// sentence is the text of the hold in queue.list.
func (h hold) sentence() string {
	switch {
	case h.planFirst != "":
		return "The item is in " + h.planFirst + ", not planned. Plan it first, or set it to Todo to ship it as is."
	case h.unread:
		return "The relations are not loaded yet."
	case len(h.waits) > 0:
		return "Waits on the open blockers " + strings.Join(h.waits, ", ") + "."
	}
	return "The area " + h.area + " is busy: " + h.runs + " runs."
}
