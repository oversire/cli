package work

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// IntakeHit is an intake item with its key, for example OVERSIRE-12. Key is empty when the number is not known.
type IntakeHit struct {
	Item source.IntakeItem
	Key  string
}

func (b *Board) triager(ctx context.Context, s Snap) (source.IntakeTriager, error) {
	t, err := b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return nil, err
	}
	return Need[source.IntakeTriager](b, t, "intake")
}

// FindIntake finds an intake item by intake id, work item id or key: in the pending items, then in the snoozed ones.
// It gives vendors.ErrNotFound when no item matches.
func (b *Board) FindIntake(ctx context.Context, p Snap, id string) (IntakeHit, error) {
	t, err := b.triager(ctx, p)
	if err != nil {
		return IntakeHit{}, err
	}
	if p.Intake == nil {
		return IntakeHit{}, vendors.Unsupported(source.CapIntake)
	}
	id = strings.TrimSpace(id)
	number := 0
	if prefix, n, ok := strings.Cut(id, "-"); ok && strings.EqualFold(prefix, p.Summary.Identifier) {
		number, _ = strconv.Atoi(n)
	}
	find := func(items []source.IntakeItem) (IntakeHit, bool) {
		byID := func(i source.IntakeItem) bool { return i.ID == id || i.WorkItemID == id }
		// A key, and the key of the hit, need the numbers.
		if number > 0 || slices.ContainsFunc(items, byID) {
			b.loadNumbers(ctx, t, p, items)
		}
		i := slices.IndexFunc(items, func(i source.IntakeItem) bool { return byID(i) || number > 0 && b.number(p, i.WorkItemID) == number })
		if i < 0 {
			return IntakeHit{}, false
		}
		return IntakeHit{Item: items[i], Key: b.intakeKey(p, items[i].WorkItemID)}, true
	}
	if hit, ok := find(p.Intake); ok {
		return hit, nil
	}
	rest, err := t.Intake(vendors.WithUser(ctx), p.Summary.Ref, source.IntakeSnoozed)
	if err != nil {
		return IntakeHit{}, err
	}
	if hit, ok := find(b.intake(p.Summary.Ref, rest)); ok {
		return hit, nil
	}
	return IntakeHit{}, vendors.ErrNotFound
}

// PendingIntake gives the loaded intake items of a project with their keys. It calls no service: the key of an item
// of a linked tracker is empty until the daemon knows the number.
func (b *Board) PendingIntake(ctx context.Context, p Snap) []IntakeHit {
	if p.Summary.Ref.Account.Provider == vendors.BuiltinID {
		if t, err := b.triager(ctx, p); err == nil {
			b.loadNumbers(ctx, t, p, p.Intake)
		}
	}
	out := make([]IntakeHit, len(p.Intake))
	for n, i := range p.Intake {
		out[n] = IntakeHit{Item: i, Key: b.intakeKey(p, i.WorkItemID)}
	}
	return out
}

// IntakeText reads the description of an intake item and the address of the intake of its project.
func (b *Board) IntakeText(ctx context.Context, p Snap, i source.IntakeItem) (source.IntakeDetail, string, error) {
	t, err := b.triager(ctx, p)
	if err != nil {
		return source.IntakeDetail{}, "", err
	}
	d, err := t.IntakeDetail(ctx, p.Summary.Ref, i)
	return d, t.IntakeURL(p.Summary.Ref), err
}

// loadNumbers reads the numbers of the project when one of the items has none. A failed read leaves the keys out.
func (b *Board) loadNumbers(ctx context.Context, t source.IntakeTriager, s Snap, items []source.IntakeItem) {
	if !slices.ContainsFunc(items, func(i source.IntakeItem) bool { return b.number(s, i.WorkItemID) == 0 }) {
		return
	}
	found, err := t.IntakeNumbers(vendors.WithUser(ctx), s.Summary.Ref)
	if err != nil {
		b.o.Log.Warn("work: no intake numbers", "project", s.Summary.Identifier, "err", err) //nolint:sloglint // the line stays as it was
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := s.Summary.Ref.StoreKey()
	if b.numbers[key] == nil {
		b.numbers[key] = map[string]int{}
	}
	for id, n := range found {
		b.numbers[key][id] = n
	}
}

// number gives the known number of a work item, else 0.
func (b *Board) number(s Snap, workItemID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.numbers[s.Summary.Ref.StoreKey()][workItemID]
}

func (b *Board) intakeKey(s Snap, workItemID string) string {
	if n := b.number(s, workItemID); n > 0 {
		return s.Summary.Identifier + "-" + strconv.Itoa(n)
	}
	return ""
}
