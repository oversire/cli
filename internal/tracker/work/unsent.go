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

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// unsentKind holds one document for each change that a tracker does not have.
const unsentKind = "tracker.unsent"

// change is one change of a linked item or epic that its tracker does not have. A triage with a comment or with the
// start label has Op.Comment or Op.Patch too: they go first, and one refusal takes them all. Op.Item of a change of an
// epic has no ID.
type change struct {
	ID        string      `json:"id"` // sorts by time, and never repeats
	Op        source.Op   `json:"op"`
	Who       event.Actor `json:"who"`
	Labels    []string    `json:"labels,omitzero"`    // the names of Op.Patch.Labels
	Assignees []string    `json:"assignees,omitzero"` // the names of Op.Patch.Assignees
	Marked    string      `json:"marked,omitempty"`   // the status whose row the command wrote
	Size      int         `json:"size,omitempty"`     // of the bytes of Op.File
	At        time.Time   `json:"at"`
	Tries     int         `json:"tries,omitempty"`
	NextTry   time.Time   `json:"nextTry,omitzero"`
	Reason    string      `json:"reason,omitempty"` // why the last try failed
	Refused   bool        `json:"refused,omitempty"`
	RefusedAt time.Time   `json:"refusedAt,omitzero"`

	made     string         // the id of the new file
	loaded   bool           // from the start of the daemon: an earlier try is possible
	sending  bool           // a try runs now
	caller   chan<- outcome // the command that made the change and still waits
	watchers []chan<- outcome
}

// outcome is what a call that waits learns about a change. The zero value: the tracker has it.
type outcome struct {
	held   bool // no answer: the change stays
	reason string
	next   time.Time
	err    error  // the tracker refused it
	made   string // the id of the new file
}

// item names the item or the epic of the change: its changes go in order.
func (c *change) item() string {
	return itemKey(c.Op.Item.Project, cmp.Or(c.Op.Item.ID, epicThing(c.Op.Epic.ID)))
}

// epicThing is the id of an epic in the list, where an item has its id.
func epicThing(epicID string) string { return "epic:" + epicID }

func itemKey(p session.ProjectRef, itemID string) string { return p.StoreKey() + "|" + itemID }

// ofKey matches the changes of the item of the key.
func ofKey(key string) func(*change) bool {
	return func(c *change) bool { return strings.EqualFold(c.Op.Item.Key, key) }
}

// ofEpic matches the changes of an epic.
func ofEpic(epicID string) func(*change) bool {
	return func(c *change) bool { return c.Op.Item.ID == "" && c.Op.Epic.ID == epicID }
}

// Outbox keeps the changes of linked items that their tracker does not have, in core.db. Reads take them from memory.
type Outbox struct {
	docs *corestore.Docs
	wake chan struct{} // a signal for the sender

	writing sync.Mutex // one write of the documents at a time; a read does not take it

	mu   sync.Mutex
	list []*change // oldest first
	last int64     // the newest id
	busy map[string]bool
}

// OpenOutbox loads the changes of the file.
func OpenOutbox(ctx context.Context, db *corestore.DB) (*Outbox, error) {
	o := &Outbox{docs: db.Docs(unsentKind), wake: make(chan struct{}, 1), busy: map[string]bool{}}
	all, err := o.docs.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("work: read the unsent changes: %w", err)
	}
	for _, d := range all {
		c := &change{loaded: true}
		if err := json.Unmarshal(d.Body, c); err != nil {
			return nil, fmt.Errorf("work: read the unsent change %s: %w", d.ID, err)
		}
		c.NextTry = time.Time{} // the start of the daemon sends them all
		id, _ := strconv.ParseInt(c.ID, 10, 64)
		o.list, o.last = append(o.list, c), max(o.last, id)
	}
	return o, nil
}

// DropUnsent deletes each unsent change of a file. A restore uses it: an old change can overwrite newer data.
func DropUnsent(ctx context.Context, db *corestore.DB) error {
	docs := db.Docs(unsentKind)
	all, err := docs.All(ctx)
	for n := 0; err == nil && n < len(all); n++ {
		err = docs.Delete(ctx, all[n].ID)
	}
	if err != nil {
		return fmt.Errorf("work: drop the unsent changes: %w", err)
	}
	return nil
}

// Waiting tells why the home must not move now: changes wait for their tracker. "": none waits.
func (o *Outbox) Waiting() string {
	list := o.changes(func(c *change) bool { return !c.Refused })
	if len(list) == 0 {
		return ""
	}
	ids := make([]string, len(list))
	for n, c := range list {
		ids[n] = c.Op.Item.Key + " " + c.ID
	}
	count := "1 change is"
	if len(list) > 1 {
		count = strconv.Itoa(len(list)) + " changes are"
	}
	return count + " not at the tracker yet (" + strings.Join(ids, ", ") + "). Send with `oversire item send KEY`, " +
		"or delete with `oversire item drop-change KEY ID`. Then move the home."
}

// Hashes gives the hashes of the files of the changes. The store keeps their bytes, also those of a refused change.
func (o *Outbox) Hashes() (out []string) {
	for _, c := range o.changes(func(c *change) bool { return c.Op.File != nil }) {
		out = append(out, c.Op.File.SHA256)
	}
	return out
}

func (o *Outbox) poke() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// changes gives copies of the changes that match, oldest first. A nil Outbox has none.
func (o *Outbox) changes(match func(*change) bool) []change {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []change
	for _, c := range o.list {
		if match(c) {
			out = append(out, *c)
		}
	}
	return out
}

// unanswered tells that a change waited for the tracker of the account and got no answer.
func (o *Outbox) unanswered(account vendors.AccountID, now time.Time) bool {
	return len(o.changes(func(c *change) bool {
		return !c.Refused && c.Op.Item.Project.Account == account && now.Sub(c.At) >= unsentWait
	})) > 0
}

// of gives the changes of one item.
func (o *Outbox) of(item string) []change {
	return o.changes(func(c *change) bool { return c.item() == item })
}

// first gives the oldest change of an item that the tracker did not refuse. The caller holds mu.
func (o *Outbox) first(item string) *change {
	n := slices.IndexFunc(o.list, func(c *change) bool { return !c.Refused && c.item() == item })
	if n < 0 {
		return nil
	}
	return o.list[n]
}

// add saves a new change, and tries its item at once.
func (o *Outbox) add(ctx context.Context, c *change) error {
	o.writing.Lock()
	defer o.writing.Unlock()
	o.mu.Lock()
	o.last = max(c.At.UnixNano(), o.last+1)
	c.ID = fmt.Sprintf("%019d", o.last)
	o.mu.Unlock()
	if err := o.docs.Put(ctx, c.ID, c); err != nil {
		return fmt.Errorf("work: keep a change: %w", err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if head := o.first(c.item()); head != nil {
		head.NextTry = time.Time{}
	}
	o.list = append(o.list, c)
	o.poke()
	return nil
}

// edit changes a change and its document. A change that was removed stays removed.
func (o *Outbox) edit(ctx context.Context, c *change, set func(*change)) error {
	o.writing.Lock()
	defer o.writing.Unlock()
	o.mu.Lock()
	set(c)
	saved, there := *c, slices.Contains(o.list, c)
	o.mu.Unlock()
	if !there {
		return nil
	}
	return o.docs.Put(ctx, saved.ID, &saved)
}

func (o *Outbox) remove(ctx context.Context, c *change) error {
	o.writing.Lock()
	defer o.writing.Unlock()
	o.mu.Lock()
	o.list = slices.DeleteFunc(o.list, func(x *change) bool { return x == c })
	o.mu.Unlock()
	return o.docs.Delete(ctx, c.ID)
}

// claim takes the items whose first change is due. next is the time until another one is due.
func (o *Outbox) claim(now time.Time) (items []string, next time.Duration) {
	next = time.Minute
	o.mu.Lock()
	defer o.mu.Unlock()
	seen := map[string]bool{}
	for _, c := range o.list {
		item := c.item()
		if c.Refused || seen[item] {
			continue
		}
		seen[item] = true
		switch wait := c.NextTry.Sub(now); {
		case o.busy[item]:
		case wait > 0:
			next = min(next, wait)
		default:
			o.busy[item], items = true, append(items, item)
		}
	}
	return items, next
}

func (o *Outbox) release(item string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.busy, item)
	o.poke()
}

// begin starts a try of the first change of an item. v is its state before the try.
func (o *Outbox) begin(item string) (c *change, v change, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c = o.first(item); c == nil {
		return nil, change{}, false
	}
	c.sending = true
	return c, *c, true
}

func (o *Outbox) end(c *change) {
	o.mu.Lock()
	defer o.mu.Unlock()
	c.sending = false
}

// answer gives r to each call that waits for a change of the item.
func (o *Outbox) answer(item string, r outcome) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range o.list {
		if c.item() == item {
			tell(r, c.caller, c.watchers)
			c.caller, c.watchers = nil, nil
		}
	}
}

// find gives the place of the change id of a thing, else -1. The caller holds mu.
func (o *Outbox) find(of func(*change) bool, id string) int {
	return slices.IndexFunc(o.list, func(c *change) bool { return c.ID == id && of(c) })
}

// retry tries the changes of an item or an epic now, and gives one channel for the outcome of each. With id it tries
// that change, also a refused one. account is that of the thing, name its name for a person.
func (o *Outbox) retry(ctx context.Context, of func(*change) bool, name, id string) (results []<-chan outcome, account vendors.AccountID, err error) {
	if o == nil {
		return nil, account, app.NotAllowed("%s has no change to send.", name)
	}
	if id != "" {
		o.mu.Lock()
		n := o.find(of, id)
		var c *change
		if n >= 0 {
			c = o.list[n]
		}
		o.mu.Unlock()
		if c == nil {
			return nil, account, app.NotAllowed("%s has no change %s.", name, id)
		}
		if err := o.edit(ctx, c, func(c *change) { c.Refused, c.RefusedAt = false, time.Time{} }); err != nil {
			return nil, account, fmt.Errorf("work: keep a change: %w", err)
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range o.list {
		if c.Refused || !of(c) {
			continue
		}
		if head := o.first(c.item()); head != nil {
			head.NextTry = time.Time{}
		}
		if id != "" && c.ID != id {
			continue
		}
		result := make(chan outcome, 1)
		c.watchers, results, account = append(c.watchers, result), append(results, result), c.Op.Item.Project.Account
	}
	if len(results) == 0 {
		return nil, account, app.NotAllowed("%s has no change to send.", name)
	}
	o.poke()
	return results, account, nil
}

// drop deletes a change that is not on its way to the tracker.
func (o *Outbox) drop(ctx context.Context, of func(*change) bool, name, id string) error {
	if o == nil {
		return app.NotAllowed("%s has no change %s.", name, id)
	}
	o.mu.Lock()
	n := o.find(of, id)
	if n < 0 || o.list[n].sending {
		defer o.mu.Unlock()
		if n < 0 {
			return app.NotAllowed("%s has no change %s.", name, id)
		}
		return app.NotAllowed("OverSire sends this change now. Try again after some seconds.")
	}
	c := o.list[n]
	o.list = slices.Delete(o.list, n, n+1)
	tell(outcome{err: app.NotAllowed("The change was dropped.")}, c.caller, c.watchers)
	c.caller, c.watchers = nil, nil
	o.poke()
	o.mu.Unlock()
	return o.remove(ctx, c)
}

// waiters takes the calls that wait for the change. caller is nil when the command that made it does not wait.
func (o *Outbox) waiters(c *change) (caller chan<- outcome, watchers []chan<- outcome) {
	o.mu.Lock()
	defer o.mu.Unlock()
	caller, watchers, c.caller, c.watchers = c.caller, c.watchers, nil, nil
	return caller, watchers
}

// leave ends the wait of the command that made the change. False: the sender took it, and the outcome comes.
func (o *Outbox) leave(c *change, caller chan<- outcome) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c.caller != caller {
		return false
	}
	c.caller = nil
	return true
}

// tell gives the outcome to each call that waits. The channels have room for it.
func tell(r outcome, caller chan<- outcome, watchers []chan<- outcome) {
	for _, to := range append(watchers, caller) {
		if to != nil {
			to <- r
		}
	}
}
