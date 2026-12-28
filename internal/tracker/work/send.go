package work

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// send does one write of an item or an epic at its tracker. A write of a linked one goes into the list first, and the
// call waits for it until the time of the command ends. held: the tracker did not answer, and the change stays. c gets
// the id of a new file and the epic as the tracker gives it.
func (b *Board) send(ctx context.Context, t source.Tracker, c *change) (held bool, err error) {
	_, batch := t.(source.BatchWriter)
	if b.o.Outbox == nil || b.base != nil || batch || builtin(c.Op.Item.Project.Account) || !b.home() {
		c.made, err = apply(ctx, t, &c.Op)
		return false, err
	}
	if err := b.keepBytes(ctx, c); err != nil {
		return false, err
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
	if !r.held { // the change left the list: no other goroutine reads it
		c.made = r.made
	}
	return r.held, r.err
}

// keepBytes puts the bytes of a new file in the store of the home. The document of the change holds only their hash.
func (b *Board) keepBytes(ctx context.Context, c *change) error {
	if c.Op.File == nil {
		return nil
	}
	f := *c.Op.File
	if f.SHA256 == "" { // else the store has them
		sum := sha256.Sum256(f.Data)
		f.SHA256 = hex.EncodeToString(sum[:])
		keeper, err := b.Keeper(ctx)
		if err == nil {
			err = keeper.PutBytes(ctx, f.SHA256, bytes.NewReader(f.Data))
		}
		if err != nil {
			return fmt.Errorf("work: keep the bytes of %s: %w", f.Name, err)
		}
	}
	c.Size, f.Data = len(f.Data), nil
	c.Op.File = &f
	return nil
}

// notYet is the outcome of a change whose try did not end in the wait.
func (b *Board) notYet() outcome {
	return outcome{held: true, reason: vendors.ErrTransport.Error(), next: b.o.Now().Add(backoff(1))}
}

var errNoCall = errors.New("work: the tracker has no call for this change")

// apply does the call of a change at the tracker. made is the id of a new file.
func apply(ctx context.Context, t source.Tracker, op *source.Op) (made string, err error) {
	switch {
	case op.Triage != nil:
		return "", triage(ctx, t, op)
	case op.Patch != nil:
		return "", t.Update(ctx, op.Item, *op.Patch)
	case op.Comment != nil:
		return "", t.Comment(ctx, op.Item, *op.Comment)
	case op.Relate != nil:
		if rm, ok := t.(source.RelationManager); ok {
			return "", rm.Relate(ctx, op.Item, *op.Relate)
		}
	case op.Link != nil:
		if lm, ok := t.(source.LinkManager); ok {
			return "", lm.AddLink(ctx, op.Item, op.Link.URL, op.Link.Title)
		}
	case op.File != nil:
		if au, ok := t.(source.AttachmentUploader); ok {
			return au.Attach(ctx, op.Item, op.File.Upload)
		}
	case op.AssignMe:
		if sa, ok := t.(source.SelfAssigner); ok {
			return "", sa.AssignMe(ctx, op.Item)
		}
	default:
		return "", applyEpic(ctx, t, op)
	}
	return "", errNoCall
}

// applyEpic does the call of a change of an epic, or of the epic of an item.
func applyEpic(ctx context.Context, t source.Tracker, op *source.Op) error {
	switch {
	case op.SetEpic:
		if et, ok := t.(source.EpicTracker); ok {
			return et.SetEpic(ctx, op.Item, op.Epic.ID)
		}
	case op.EditEpic != nil:
		if et, ok := t.(source.EpicTracker); ok {
			e, err := et.UpdateEpic(ctx, op.Epic, *op.EditEpic)
			if err == nil {
				op.Epic = e
			}
			return err
		}
	case op.Post != nil:
		if eu, ok := t.(source.EpicUpdater); ok {
			return eu.PostEpicUpdate(ctx, op.Epic, op.Post.Health, noteOf(*op.Post))
		}
	}
	return errNoCall
}

// triage does the triage of an intake item. Its comment goes first, then the start label of a queued accept.
func triage(ctx context.Context, t source.Tracker, op *source.Op) error {
	tr, ok := t.(source.IntakeTriager)
	if !ok {
		return errNoCall
	}
	if op.Comment != nil {
		if err := t.Comment(ctx, op.Item, *op.Comment); err != nil { // the item stays in the intake
			return fmt.Errorf("Could not comment: %w", err) //nolint:staticcheck // a person reads the text
		}
	}
	actions := []source.IntakeAction{*op.Triage}
	if op.Patch != nil {
		actions = slices.Insert(actions, 0, source.IntakeAction{Kind: "update", Patch: *op.Patch})
	}
	for _, a := range actions {
		if err := tr.Triage(ctx, op.Item.Project, op.Intake, a); err != nil {
			return fmt.Errorf("Could not %s: %w", triageWord(a.Kind), err) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// noteOf gives the text of an epic update. With no note it names the health.
func noteOf(p source.EpicPost) string {
	if p.Body == "" && p.Health != "" {
		return "Health: " + healthLabel(p.Health)
	}
	return p.Body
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
	err := b.deliver(call, &v)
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

// deliver gives a change to its tracker. A change of an earlier try does not go two times.
func (b *Board) deliver(ctx context.Context, v *change) error {
	t, err := b.Tracker(ctx, v.Op.Item.Project.Account)
	if err != nil {
		return vendors.Transport(err) // for example, the token cannot be read now: the tracker refused nothing
	}
	if v.loaded || v.Tries > 0 {
		done, err := v.atTracker(ctx, t)
		if err != nil {
			return vendors.Transport(err) // a read that fails counts as no answer
		}
		if done {
			return nil
		}
	}
	if v.Op.File != nil {
		keeper, err := b.Keeper(ctx)
		if err != nil {
			return vendors.Transport(err)
		}
		f := *v.Op.File
		if f.Data, err = readBytes(ctx, keeper, f.SHA256); err != nil {
			return err
		}
		v.Op.File = &f
	}
	v.made, err = apply(ctx, t, &v.Op)
	return err
}

// atTracker tells that an earlier try made the change. It takes the parts that the tracker has out of the change. A
// write that is harmless a second time has no check.
func (c *change) atTracker(ctx context.Context, t source.Tracker) (bool, error) {
	op := &c.Op
	if op.Comment != nil || op.Post != nil {
		done, err := c.atComments(ctx, t)
		if err != nil || op.Triage == nil {
			return done, err
		}
	}
	switch {
	case op.Triage != nil && op.Triage.Kind != "update":
		tr, ok := t.(source.IntakeTriager)
		if !ok {
			return false, nil
		}
		list, err := tr.Intake(ctx, op.Item.Project, cmp.Or(op.Intake.Status, source.IntakePending))
		return err == nil && !slices.ContainsFunc(list, func(i source.IntakeItem) bool { return i.ID == op.Intake.ID }), err
	case op.Relate != nil:
		if rm, ok := t.(source.RelationManager); ok {
			return c.atRelations(ctx, rm)
		}
	case op.Link != nil:
		lm, ok := t.(source.LinkManager)
		if !ok {
			return false, nil
		}
		list, err := lm.Links(ctx, op.Item)
		return slices.Contains(list, op.Link.URL), err
	case op.File != nil:
		reader, ok := t.(source.AttachmentReader)
		if !ok {
			return false, nil
		}
		list, err := reader.Attachments(ctx, op.Item)
		return slices.ContainsFunc(list, func(a source.Attachment) bool { return c.isFile(a.Name, a.Size, a.CreatedAt) }), err
	}
	return false, nil
}

// atComments tells that the tracker has the comment or the epic note of the change. A triage goes on without its
// comment.
func (c *change) atComments(ctx context.Context, t source.Tracker) (bool, error) {
	op := &c.Op
	at, text := op.Item, ""
	if op.Post != nil {
		at.ID, text = op.Epic.ID, noteOf(*op.Post)
	} else {
		text = *op.Comment
	}
	list, err := t.Comments(ctx, at)
	if err != nil && op.Post != nil && !vendors.NoAnswer(err) {
		return false, nil // the tracker cannot read the comments of an epic
	}
	found := slices.ContainsFunc(list, func(x source.Comment) bool { return c.is(x, text) })
	if found && op.Triage != nil {
		op.Comment = nil
	}
	return found, err
}

// atRelations takes the relations that the tracker has out of the change. done: none is left.
func (c *change) atRelations(ctx context.Context, rm source.RelationManager) (done bool, err error) {
	list, err := rm.Relations(ctx, c.Op.Item)
	if err != nil {
		return false, err
	}
	has := func(r source.ItemRelation) bool {
		return slices.ContainsFunc(list, func(x source.ItemRelation) bool { return sameRelation(x, r) })
	}
	rest := source.RelationPatch{Add: slices.DeleteFunc(slices.Clone(c.Op.Relate.Add), has),
		Remove: slices.DeleteFunc(slices.Clone(c.Op.Relate.Remove), func(r source.ItemRelation) bool { return !has(r) })}
	c.Op.Relate = &rest
	return len(rest.Add)+len(rest.Remove) == 0, nil
}

// is tells that a comment of the tracker is the text of the change.
func (c change) is(x source.Comment, text string) bool {
	// A tracker can change the marks of the Markdown, so only the letters and digits count.
	letters := func(text string) string {
		return cmp.Or(strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, text), strings.TrimSpace(text))
	}
	return !c.after(x.CreatedAt) && letters(x.Body) == letters(text)
}

// isFile tells that a file of the tracker is that of the change.
func (c change) isFile(name string, size int, made time.Time) bool {
	return !c.after(made) && name == c.Op.File.Name && size == c.Size
}

// after tells that the change is newer than a thing of the tracker, so the thing is not from it. The clocks can
// differ by 2 minutes.
func (c change) after(made time.Time) bool { return made.Before(c.At.Add(-2 * time.Minute)) }

// sent removes a change that the tracker has. The change stays in view until a read has it. When its command answered
// already, the read that names its actor starts here.
func (b *Board) sent(ctx context.Context, c *change, v change) {
	ctx = context.WithoutCancel(ctx)
	caller, watchers := b.o.Outbox.waiters(c)
	p := v.Op.Item.Project
	m := mark(v.Who, v.Op.Item.ID, v.Marked)
	marks := []vendors.VendorMark{m}
	switch {
	case v.Op.Triage != nil:
		if v.triaged() {
			b.HideIntake(p, v.Op.Intake.ID)
		}
		marks = nil
	case v.Op.EditEpic != nil || v.Op.Post != nil:
		marks[0].Kind, marks[0].ID = "epic", v.Op.Epic.ID
		b.keep(p, after, func(s *source.ProjectSnapshot) { v.shownEpic(s) })
	default:
		s, _ := b.snapshot(p.StoreKey())
		b.Show(p, v.Op.Item.ID, v.shown(s.Me))
	}
	if err := b.o.Outbox.remove(ctx, c); err != nil {
		b.o.Log.WarnContext(ctx, "work: a sent change stays in the file", "item", v.Op.Item.Key, "err", err)
	}
	b.unsentChanged()
	if caller == nil {
		b.o.Log.InfoContext(ctx, "work: sent a change late", "item", v.Op.Item.Key)
		if c.Op.Relate != nil {
			b.rel.took(c.Op) // v lacks the parts that an earlier try made
		}
		b.Wrote(ctx, v.Who, "", nil, vendors.VendorRefresh{Projects: []session.ProjectRef{p}, Marks: marks})
	}
	tell(outcome{made: v.made}, caller, watchers)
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
// change stays as refused, and a row tells it. A refused triage does not stay: no page of an item shows it, and the
// item is in the intake again.
func (b *Board) refused(ctx context.Context, c *change, v change, cause error) {
	ctx = context.WithoutCancel(ctx)
	caller, watchers := b.o.Outbox.waiters(c)
	if c.Op.Relate != nil {
		b.rel.Forget(relationKeys(c.Op)...) // a part of the change can be in the tracker
	}
	var err error
	if caller != nil || v.Op.Triage != nil {
		err = b.o.Outbox.remove(ctx, c)
	} else {
		at := b.o.Now()
		err = b.o.Outbox.edit(ctx, c, func(c *change) {
			c.Refused, c.RefusedAt, c.Reason, c.NextTry = true, at, cause.Error(), time.Time{}
		})
	}
	if caller == nil {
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
	key.Required = false
	key.Help += " Give key or epic."
	epic := app.ActionArg{Name: "epic", Type: app.ArgString, Help: "The id or the short ID of an epic, in place of key."}
	id := app.ActionArg{Name: "change", Type: app.ArgString, Help: "The change id, from item.get."}
	required := id
	required.Required = true
	return []app.Action{
		{ID: "item.sendChanges", Title: "Send changes", Kind: app.ActionChange, Command: "item send", Args: []app.ActionArg{key, epic, id},
			Help: "Sends the changes of an item or an epic that its tracker does not have yet, and waits as a write does. With " +
				"`change` it also tries a refused change again.", Run: w.b.whole("", w.sendChanges)},
		{ID: "item.dropChange", Title: "Delete a change", Kind: app.ActionChange, Command: "item drop-change",
			Args: []app.ActionArg{key, epic, required},
			Help: "Deletes a change that the tracker does not have, or that it refused.", Run: w.b.whole("", w.dropChange)},
	}
}

// unsentArgs are the args of item.sendChanges and item.dropChange.
type unsentArgs struct {
	Key    string `json:"key"`
	Epic   string `json:"epic"`
	Change string `json:"change"`
}

// thing gives the match of the changes of the item or the epic of the args, and its name for a person.
func (w *ItemWrites) thing(c app.Call) (in unsentArgs, of func(*change) bool, name string, err error) {
	if err := c.Decode(&in); err != nil {
		return in, nil, "", err
	}
	key, epic := strings.ToUpper(strings.TrimSpace(in.Key)), strings.TrimSpace(in.Epic)
	switch {
	case (key == "") == (epic == ""):
		return in, nil, "", app.NotAllowed("Give key or epic, not both.")
	case key != "":
		return in, ofKey(key), key, nil
	}
	hit, err := w.b.Epic(epic, "")
	switch {
	case err == nil:
		return in, ofEpic(hit.Epic.ID), hit.Epic.Title, nil
	case len(w.b.o.Outbox.changes(ofEpic(epic))) > 0: // no loaded project has the epic now
		return in, ofEpic(epic), epic, nil
	}
	return in, nil, "", err
}

// sendChanges is item.sendChanges.
func (w *ItemWrites) sendChanges(ctx context.Context, c app.Call) (app.Answer, error) {
	in, of, name, err := w.thing(c)
	if err != nil {
		return app.Answer{}, err
	}
	results, account, err := w.b.o.Outbox.retry(context.WithoutCancel(ctx), of, name, in.Change)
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
	text := fmt.Sprintf("1 change of %s is", name)
	if len(results) > 1 {
		text = fmt.Sprintf("%d changes of %s are", len(results), name)
	}
	return app.Answer{Summary: text + " at " + w.b.o.Vendors.Name(account.Provider) + " now."}, nil
}

// dropChange is item.dropChange.
func (w *ItemWrites) dropChange(ctx context.Context, c app.Call) (app.Answer, error) {
	in, of, name, err := w.thing(c)
	if err != nil {
		return app.Answer{}, err
	}
	if err := w.b.o.Outbox.drop(context.WithoutCancel(ctx), of, name, in.Change); err != nil {
		return app.Answer{}, err
	}
	w.b.unsentChanged()
	return app.Answer{Summary: "Deleted the change of " + name + "."}, nil
}
