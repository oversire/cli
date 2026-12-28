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
	"unicode"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// unsentWait is the time that one command waits for its tracker.
const unsentWait = 2 * time.Second

// command is what the writes of one command share.
type command struct {
	until time.Time // the end of its wait; zero before the first call of the tracker
	note  string    // not "": a change is not at the tracker yet
}

type commandKey struct{}

func commandOf(ctx context.Context) *command {
	c, _ := ctx.Value(commandKey{}).(*command)
	return c
}

// withCommand gives ctx one wait for all its writes.
func withCommand(ctx context.Context) context.Context {
	if commandOf(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, commandKey{}, &command{})
}

func (c *command) limit() time.Time {
	if c.until.IsZero() {
		c.until = time.Now().Add(unsentWait)
	}
	return c.until
}

// held tells that a change of the command is not at the tracker: the command starts no read.
func held(ctx context.Context) bool {
	c := commandOf(ctx)
	return c != nil && c.note != ""
}

func (b *Board) home() bool { return b.o.Home == nil || b.o.Home() }

// send does one write of an item at its tracker. A write of a linked item goes into the list first, and the call waits
// for it until the time of the command ends. held: the tracker did not answer, and the change stays.
func (b *Board) send(ctx context.Context, t source.Tracker, c *change) (held bool, err error) {
	_, batch := t.(source.BatchWriter)
	if b.o.Outbox == nil || b.base != nil || batch || builtin(c.Op.Item.Project.Account) || !b.home() {
		return false, apply(ctx, t, c.Op)
	}
	ctx = withCommand(ctx)
	cm := commandOf(ctx)
	deadline := cm.limit()
	result := make(chan outcome, 1)
	c.At, c.caller = b.o.Now(), result
	if err := b.o.Outbox.add(context.WithoutCancel(ctx), c); err != nil {
		return false, err
	}
	b.unsentChanged()
	wait, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var r outcome
	select {
	case r = <-result:
	case <-wait.Done():
		if b.o.Outbox.leave(c, result) {
			r = b.notYet()
		} else {
			r = <-result // the sender has it already
		}
	}
	if r.held {
		cm.note = b.saved(c.Op.Item.Project.Account, r)
	}
	return r.held, r.err
}

// notYet is the outcome of a change whose try did not end in the wait.
func (b *Board) notYet() outcome {
	return outcome{held: true, reason: vendors.ErrTransport.Error(), next: b.o.Now().Add(backoff(1))}
}

// apply does the call of a change at the tracker.
func apply(ctx context.Context, t source.Tracker, op source.Op) error {
	switch {
	case op.Patch != nil:
		return t.Update(ctx, op.Item, *op.Patch)
	case op.Comment != nil:
		return t.Comment(ctx, op.Item, *op.Comment)
	}
	if sa, ok := t.(source.SelfAssigner); ok && op.AssignMe {
		return sa.AssignMe(ctx, op.Item)
	}
	return errors.New("work: the tracker has no call for this change")
}

// saved is the answer of a command whose change is not at the tracker yet.
func (b *Board) saved(account vendors.AccountID, r outcome) string {
	why := strings.TrimSuffix(r.reason, ".")
	switch r.reason {
	case vendors.ErrTransport.Error():
		why = "no answer"
	case vendors.ErrRateLimited.Error():
		why = "rate limit"
	}
	return fmt.Sprintf("Saved. %s does not have it yet: %s. OverSire tries again in %s.",
		b.o.Vendors.Name(account.Provider), why, fleet.OfflineFor(r.next.Sub(b.o.Now()).Round(time.Second)))
}

// reasonOf gives the words of a try with no answer. They hold no address.
func reasonOf(err error) string {
	switch {
	case errors.Is(err, vendors.ErrRateLimited):
		return vendors.ErrRateLimited.Error()
	case errors.Is(err, vendors.ErrTransport), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return vendors.ErrTransport.Error()
	}
	return err.Error()
}

// backoff is the wait after the try number tries: 30 s, then double, at most 10 min.
func backoff(tries int) time.Duration {
	return min(30*time.Second<<min(tries-1, 5), 10*time.Minute)
}

// unsentChanged drops the cached projects and tells the open pages: the list of the unsent changes is new.
func (b *Board) unsentChanged() {
	b.mu.Lock()
	b.gen++
	clear(b.cache)
	b.mu.Unlock()
	if b.o.Notify != nil {
		b.o.Notify()
	}
}

// SendUnsent sends the changes that wait, until ctx ends. Only the home sends. The changes of one item go one after
// the other, and different items go at the same time.
func (b *Board) SendUnsent(ctx context.Context) error {
	o := b.o.Outbox
	if o == nil {
		<-ctx.Done()
		return nil
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		next := time.Minute // a machine that becomes the home looks again
		if b.home() {
			var items []string
			items, next = o.claim(b.o.Now())
			for _, item := range items {
				wg.Go(func() {
					defer o.release(item)
					for ctx.Err() == nil && b.try(ctx, item) {
					}
				})
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-o.wake:
		case <-time.After(next):
		}
	}
}

// try sends the first change of an item. It tells that the next one can go.
func (b *Board) try(ctx context.Context, item string) bool {
	c, v, ok := b.o.Outbox.begin(item)
	if !ok {
		return false
	}
	defer b.o.Outbox.end(c)
	call := ctx
	if v.Tries == 0 { // a person waits for a first try
		call = vendors.WithUser(ctx)
	}
	err := b.deliver(call, v)
	switch {
	case ctx.Err() != nil: // a stop of the daemon: the change stays as it is
		return false
	case err == nil:
		b.sent(ctx, c, v)
	case vendors.NoAnswer(err) || errors.Is(err, context.Canceled):
		b.unanswered(ctx, c, v, err)
		return false
	default:
		b.refused(ctx, c, v, err)
	}
	return true
}

// deliver gives a change to its tracker. A comment of an earlier try does not go two times.
func (b *Board) deliver(ctx context.Context, v change) error {
	t, err := b.Tracker(ctx, v.Op.Item.Project.Account)
	if err != nil {
		return vendors.Transport(err) // for example, the token cannot be read now: the tracker refused nothing
	}
	if v.Op.Comment != nil && (v.loaded || v.Tries > 0) {
		list, err := t.Comments(ctx, v.Op.Item)
		if err != nil {
			return vendors.Transport(err) // a read that fails counts as no answer
		}
		if slices.ContainsFunc(list, v.is) {
			return nil
		}
	}
	return apply(ctx, t, v.Op)
}

// is tells that a comment of the tracker is that of the change.
func (c change) is(x source.Comment) bool {
	// A tracker can change the marks of the Markdown, so only the letters and digits count.
	letters := func(text string) string {
		return cmp.Or(strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, text), strings.TrimSpace(text))
	}
	return !x.CreatedAt.Before(c.At.Add(-2*time.Minute)) && letters(x.Body) == letters(*c.Op.Comment)
}

// sent removes a change that the tracker has. The change stays in view until a read has it. When its command answered
// already, the read that names its actor starts here.
func (b *Board) sent(ctx context.Context, c *change, v change) {
	ctx = context.WithoutCancel(ctx)
	caller, watchers := b.o.Outbox.waiters(c)
	p := v.Op.Item.Project
	s, _ := b.snapshot(p.StoreKey())
	b.Show(p, v.Op.Item.ID, v.shown(s.Me))
	if err := b.o.Outbox.remove(ctx, c); err != nil {
		b.o.Log.WarnContext(ctx, "work: a sent change stays in the file", "item", v.Op.Item.Key, "err", err)
	}
	b.unsentChanged()
	if caller == nil {
		b.o.Log.InfoContext(ctx, "work: sent a change late", "item", v.Op.Item.Key)
		b.Wrote(ctx, v.Who, "", nil, vendors.VendorRefresh{Projects: []session.ProjectRef{p},
			Marks: []vendors.VendorMark{mark(v.Who, v.Op.Item.ID, v.Marked)}})
	}
	tell(outcome{}, caller, watchers)
}

// unanswered keeps a change for a later try, and tells each call that waits for its item.
func (b *Board) unanswered(ctx context.Context, c *change, v change, cause error) {
	var after time.Duration
	var e *vendors.Error
	if errors.As(cause, &e) {
		after = e.RetryAfter
	}
	tries := v.Tries + 1
	r := outcome{held: true, reason: reasonOf(cause), next: b.o.Now().Add(max(backoff(tries), after))}
	err := b.o.Outbox.edit(context.WithoutCancel(ctx), c, func(c *change) { c.Tries, c.Reason, c.NextTry = tries, r.reason, r.next })
	if err != nil {
		b.o.Log.WarnContext(ctx, "work: no write of an unsent change", "item", v.Op.Item.Key, "err", err)
	}
	if tries == 1 {
		b.o.Log.InfoContext(ctx, "work: a change is not at the tracker yet", "item", v.Op.Item.Key, "code", vendors.Code(cause))
	}
	b.unsentChanged()
	b.o.Outbox.answer(c.item(), r)
}

// refused gives the error to a command that still waits, and the value goes back. After the answer of the command, the
// change stays as refused, and a row tells it.
func (b *Board) refused(ctx context.Context, c *change, v change, cause error) {
	ctx = context.WithoutCancel(ctx)
	caller, watchers := b.o.Outbox.waiters(c)
	var err error
	if caller != nil {
		err = b.o.Outbox.remove(ctx, c)
	} else {
		at := b.o.Now()
		err = b.o.Outbox.edit(ctx, c, func(c *change) {
			c.Refused, c.RefusedAt, c.Reason, c.NextTry = true, at, cause.Error(), time.Time{}
		})
		b.refusedRow(ctx, v, cause)
		b.o.Log.WarnContext(ctx, "work: the tracker refused a change", "item", v.Op.Item.Key, "code", vendors.Code(cause))
	}
	if err != nil {
		b.o.Log.WarnContext(ctx, "work: no write of an unsent change", "item", v.Op.Item.Key, "err", err)
	}
	b.unsentChanged()
	tell(outcome{err: cause}, caller, watchers)
}

// refusedRow writes the row of a refused change, and reads the project again.
func (b *Board) refusedRow(ctx context.Context, v change, cause error) {
	p := v.Op.Item.Project
	loaded, _ := b.snapshot(p.StoreKey())
	s := WithCategories(loaded, b.o.Settings.Now())
	text := v.said(s)
	d := event.Draft{Kind: "item.change_refused", Item: v.Op.Item.Key, Provider: p.Account.Provider,
		Project: strings.ToLower(cmp.Or(s.Summary.Identifier, p.Key)), Summary: "Refused: " + text + ". " + cause.Error(),
		ID: fmt.Sprintf("app:%s:%s:refused:%s", b.o.Machine(), v.Op.Item.Key, v.ID)}
	d.Payload, _ = json.Marshal(map[string]any{"change": text, "reason": cause.Error()}) // strings only
	if i, ok := s.item(v.Op.Item.ID); ok {
		if parent, ok := s.item(i.ParentID); ok {
			d.ParentItem = parent.Key
		}
	}
	who := event.Actor{Type: event.ActorProvider, Name: b.o.Vendors.Name(p.Account.Provider), Via: "daemon"}
	b.Wrote(ctx, who, "refused", &d, vendors.VendorRefresh{Projects: []session.ProjectRef{p}})
}

// Comment adds a comment to an item. At a linked tracker it can go later.
func (b *Board) Comment(ctx context.Context, who event.Actor, it Item, markdown string) error {
	t, err := b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return err
	}
	_, err = b.send(ctx, t, &change{Op: source.Op{Item: it.Ref(), Comment: &markdown}, Who: who})
	return err
}

// lastList reads a list that a write of a linked item needs. When the tracker does not answer in the time of the
// command, it gives the last list that the tracker gave.
func lastList[T any](ctx context.Context, b *Board, name string, read func(context.Context) ([]T, error)) ([]T, error) {
	b.mu.Lock()
	kept, ok := b.lists[name].([]T)
	b.mu.Unlock()
	call := ctx
	if cm := commandOf(ctx); ok && cm != nil {
		var cancel context.CancelFunc
		call, cancel = context.WithDeadline(ctx, cm.limit())
		defer cancel()
	}
	list, err := read(call)
	switch {
	case err == nil:
		b.mu.Lock()
		defer b.mu.Unlock()
		b.lists[name] = list
	case ok && vendors.NoAnswer(err):
		return kept, nil
	}
	return list, err
}

// unsentActions gives the entries of the table for the changes that a tracker does not have. key is the arg of the item.
func (w *ItemWrites) unsentActions(key app.ActionArg) []app.Action {
	id := app.ActionArg{Name: "change", Type: app.ArgString, Help: "The change id, from item.get."}
	required := id
	required.Required = true
	return []app.Action{
		{ID: "item.sendChanges", Title: "Send changes", Kind: app.ActionChange, Command: "item send", Args: []app.ActionArg{key, id},
			Help: "Sends the changes of an item that its tracker does not have yet, and waits as a write does. With `change` it " +
				"also tries a refused change again.", Run: w.b.whole("", w.sendChanges)},
		{ID: "item.dropChange", Title: "Delete a change", Kind: app.ActionChange, Command: "item drop-change",
			Args: []app.ActionArg{key, required},
			Help: "Deletes a change that the tracker does not have, or that it refused.", Run: w.b.whole("", w.dropChange)},
	}
}

// sendChanges is item.sendChanges.
func (w *ItemWrites) sendChanges(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Key    string `json:"key"`
		Change string `json:"change"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	key := strings.ToUpper(strings.TrimSpace(in.Key))
	results, account, err := w.b.o.Outbox.retry(context.WithoutCancel(ctx), key, in.Change)
	if err != nil {
		return app.Answer{}, err
	}
	w.b.unsentChanged()
	wait, cancel := context.WithDeadline(ctx, commandOf(ctx).limit())
	defer cancel()
	for _, result := range results {
		var r outcome
		select {
		case r = <-result:
		case <-wait.Done():
			r = w.b.notYet()
		}
		if r.err != nil {
			return app.Answer{}, r.err
		}
		if r.held {
			return app.Answer{Summary: w.b.saved(account, r)}, nil
		}
	}
	text := fmt.Sprintf("1 change of %s is", key)
	if len(results) > 1 {
		text = fmt.Sprintf("%d changes of %s are", len(results), key)
	}
	return app.Answer{Summary: text + " at " + w.b.o.Vendors.Name(account.Provider) + " now."}, nil
}

// dropChange is item.dropChange.
func (w *ItemWrites) dropChange(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Key    string `json:"key"`
		Change string `json:"change"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	key := strings.ToUpper(strings.TrimSpace(in.Key))
	if err := w.b.o.Outbox.drop(context.WithoutCancel(ctx), key, in.Change); err != nil {
		return app.Answer{}, err
	}
	w.b.unsentChanged()
	return app.Answer{Summary: "Deleted the change of " + key + "."}, nil
}
