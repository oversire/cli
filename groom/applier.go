package groom

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/wire"
)

// grace is the time between a write and the updated date of the tracker. A later change is a change of the user.
const grace = 2 * time.Minute

// reviewKind is the kind of the review records in ai-outputs.
const reviewKind = "groom-review"

// errNoJournal stops a write: with no old values there is no Undo.
var errNoJournal = errors.New("OverSire cannot save the old values. Nothing changed.") //nolint:staticcheck // a person reads the text

// relationKind gives the kind of a relate line. "": Groom does not write it.
func relationKind(name string) source.RelationKind {
	switch name {
	case "blocked_by":
		return source.RelBlockedBy
	case "blocks":
		return source.RelBlocks
	case "relates_to":
		return source.RelRelatesTo
	}
	return ""
}

// ApplyRequest is the lines of a review that the user wants to write.
type ApplyRequest struct {
	Project string                       `json:"project"`
	Lines   []wire.GroomProposal         `json:"lines"`
	Intake  map[string]source.IntakeItem `json:"intake"` // the intake item of each intake key
	Begin   bool                         `json:"begin"`  // false: the lines of a try again
	Review  time.Time                    `json:"review"` // the time of the review
}

// Outcome is the result of an Apply.
type Outcome struct {
	Written []string          `json:"written"` // line ids
	Failed  map[string]string `json:"failed"`  // line id to error
	Vague   []string          `json:"vague"`   // keys for Enhance
}

// Undone is the result of an Undo.
type Undone struct {
	Undone []string          `json:"undone"`
	Left   []string          `json:"left"` // changed after Groom
	Failed map[string]string `json:"failed"`
}

// Last is a Groom to undo.
type Last struct {
	Project string    `json:"project"`
	At      time.Time `json:"at,omitzero"`     // zero: no Groom to undo
	Changed []string  `json:"changed"`         // the items that changed after it
	Review  time.Time `json:"review,omitzero"` // a review that waits for the user
}

// Groom writes and undoes the lines of the reviews.
type Groom struct {
	b       *work.Board
	j       *Journal
	reviews *ai.Outputs

	mu   sync.Mutex
	busy map[string]*sync.Mutex // by project
}

func New(b *work.Board, j *Journal, reviews *ai.Outputs) *Groom {
	return &Groom{b: b, j: j, reviews: reviews, busy: map[string]*sync.Mutex{}}
}

// lock makes one call at a time write the items of a project.
func (g *Groom) lock(project string) (unlock func()) {
	g.mu.Lock()
	m := g.busy[project]
	if m == nil {
		m = &sync.Mutex{}
		g.busy[project] = m
	}
	g.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// locked holds the lock of a project and gives it as the last call left it.
func (g *Groom) locked(name string) (p work.Snap, unlock func(), err error) {
	if p, err = g.b.Project(name); err != nil {
		return p, nil, err
	}
	unlock = g.lock(p.Summary.Ref.Key)
	// Read again: the call that held the lock changed it.
	if p, err = g.b.Project(name); err != nil {
		unlock()
		return p, nil, err
	}
	return p, unlock, nil
}

// pass is one Apply or Undo of one project.
type pass struct {
	g   *Groom
	who event.Actor // the actor of the changes
	p   work.Snap   // as it was at the start
	ref session.ProjectRef
	t   source.Tracker
	in  source.IntakeTriager // nil: the tracker has no intake

	follow func(func()) // runs a function after the writes of the line

	intake     map[string]source.IntakeItem // by upper-case key
	pending    map[string]bool              // the ids of the pending intake items
	pendingErr error
}

func (g *Groom) pass(ctx context.Context, who event.Actor, p work.Snap) (*pass, error) {
	t, err := g.b.Tracker(ctx, p.Summary.Ref.Account)
	if err != nil {
		return nil, err
	}
	in, _ := t.(source.IntakeTriager)
	return &pass{g: g, who: who, p: p, ref: p.Summary.Ref, t: t, in: in, intake: map[string]source.IntakeItem{}}, nil
}

// line makes the writes of one line. A project in OverSire gets all of them or none.
func (x *pass) line(ctx context.Context, write func(*pass) error) error {
	return work.Atomic(ctx, x.t, func(t source.Tracker, follow func(func())) error {
		y := *x
		y.t, y.follow = t, follow
		if y.in != nil {
			y.in = t.(source.IntakeTriager)
		}
		return write(&y)
	})
}

// Apply writes the lines one item at a time. Each step reads the item first and skips a write that is there, so a second
// Apply writes no second comment. A failed line stops only that line.
func (g *Groom) Apply(ctx context.Context, who event.Actor, r ApplyRequest) (Outcome, error) {
	out := Outcome{Written: []string{}, Failed: map[string]string{}, Vague: []string{}}
	p, unlock, err := g.locked(r.Project)
	if err != nil {
		return out, err
	}
	defer unlock()
	if p.Intake == nil {
		return out, app.NotAllowed("%s has no intake.", p.Summary.Identifier)
	}
	// The writes are those of Groom. The app of the caller is the channel.
	x, err := g.pass(ctx, event.Actor{Type: event.ActorAgent, Name: "groom", Via: who.Via, Machine: who.Machine}, p)
	if err != nil {
		return out, err
	}
	if x.in, err = work.Need[source.IntakeTriager](g.b, x.t, "intake"); err != nil {
		return out, err
	}
	var review savedReview
	g.reviews.Body(reviewKind, x.ref.StoreKey(), &review)
	x.use(review, &r)
	if err := g.j.begin(x.ref, r.Review, r.Begin); err != nil {
		return out, errNoJournal
	}
	x.loadPending(ctx)
	x.lines(ctx, r.Lines, &out)
	// A written review is done. A review with a failed line stays for a try again.
	if len(out.Failed) == 0 && !review.At.IsZero() && review.At.Equal(r.Review) {
		_ = g.reviews.Delete(reviewKind, x.ref.StoreKey()) // the lines are written: an error changes nothing
	}
	g.b.Wrote(ctx, x.who, "", nil, vendors.VendorRefresh{Projects: []session.ProjectRef{x.ref}})
	return out, nil
}

// savedReview is what an Apply reads from the review record.
type savedReview struct {
	Intake map[string]source.IntakeItem `json:"intake"`
	At     time.Time                    `json:"at"`
}

// use takes from the review what the request does not give.
func (x *pass) use(review savedReview, r *ApplyRequest) {
	if r.Intake == nil {
		r.Intake = review.Intake
	}
	for key, i := range r.Intake {
		x.intake[strings.ToUpper(key)] = i
	}
	if r.Review.IsZero() {
		r.Review = review.At
	}
}

// loadPending reads which intake items wait. An error stops only a line that needs them.
func (x *pass) loadPending(ctx context.Context) {
	var waiting []source.IntakeItem
	waiting, x.pendingErr = x.in.Intake(ctx, x.ref)
	x.pending = map[string]bool{}
	for _, i := range waiting {
		x.pending[i.ID] = true
	}
}

// lines writes the lines in their order. A vague line goes to Enhance.
func (x *pass) lines(ctx context.Context, lines []wire.GroomProposal, out *Outcome) {
	for _, l := range lines {
		if l.Kind == "vague" {
			for _, k := range l.Keys {
				out.Vague = append(out.Vague, strings.ToUpper(k))
			}
			continue
		}
		if err := x.line(ctx, func(y *pass) error { return y.write(ctx, l) }); err != nil {
			out.Failed[l.ID()] = err.Error()
			continue
		}
		out.Written = append(out.Written, l.ID())
		x.g.b.Wrote(ctx, x.who, "groom-"+l.Kind, x.row(l), vendors.VendorRefresh{})
	}
}

// row is the groom.applied row of a written line.
func (x *pass) row(l wire.GroomProposal) *event.Draft {
	item := l.Keep
	if item == "" && len(l.Keys) > 0 {
		item = l.Keys[0]
	}
	item = strings.ToUpper(item)
	ident := x.p.Summary.Identifier
	payload := map[string]any{"kind": l.Kind}
	if l.Keep != "" {
		payload["keep"] = l.Keep
	}
	if l.Parent != "" {
		payload["parent"] = l.Parent
	}
	other := ""
	if l.Relation != nil {
		payload["relation"], other = l.Relation, l.Relation.Key
	}
	if len(l.Evidence) > 0 {
		payload["evidence"] = l.Evidence[:min(len(l.Evidence), 6)]
	}
	var summary string
	switch l.Kind {
	case "merge":
		summary = "Merged into " + cmp.Or(l.Keep, item, ident)
	case "done":
		summary = "Done: " + l.Reason
	case "obsolete":
		summary = "Obsolete: " + l.Reason
	case "fold":
		summary = "Folded under " + cmp.Or(l.Parent, ident)
	default:
		summary = "Related to " + cmp.Or(other, ident)
	}
	d := &event.Draft{Kind: wire.KindGroomApplied, Item: item, Project: strings.ToLower(ident), Summary: summary}
	d.Payload, _ = json.Marshal(payload) // strings only
	return d
}

func (x *pass) write(ctx context.Context, l wire.GroomProposal) error {
	switch l.Kind {
	case "merge":
		return x.merge(ctx, l)
	case "done":
		text := strings.Join(append([]string{"Done: " + l.Reason}, l.Evidence...), "\n")
		return x.closeAll(ctx, l.Keys, text, x.state("completed"), "decline")
	case "obsolete":
		return x.closeAll(ctx, l.Keys, "Obsolete: "+l.Reason, x.state("cancelled"), "decline")
	case "fold":
		if len(l.Keys) == 0 || l.Parent == "" {
			return nil
		}
		t, err := x.target(ctx, l.Keys[0])
		if err != nil {
			return err
		}
		parent, ok := x.find(l.Parent)
		if !ok {
			return fmt.Errorf("%s is not a loaded item.", l.Parent) //nolint:staticcheck // a person reads the text
		}
		return x.fold(ctx, t, parent.ref)
	case "relate":
		if len(l.Keys) == 0 || l.Relation == nil || relationKind(l.Relation.Kind) == "" {
			return nil
		}
		other, ok := x.find(l.Relation.Key)
		if !ok {
			return fmt.Errorf("%s is not a loaded item.", l.Relation.Key) //nolint:staticcheck // a person reads the text
		}
		t, err := x.target(ctx, l.Keys[0])
		if err != nil {
			return err
		}
		return x.relate(ctx, t, source.ItemRelation{Kind: relationKind(l.Relation.Kind), Item: other.ref})
	}
	return fmt.Errorf("OverSire cannot apply a %s line.", l.Kind) //nolint:staticcheck // a person reads the text
}

// merge writes the description of the item that stays, and closes the others as its duplicates.
func (x *pass) merge(ctx context.Context, l wire.GroomProposal) error {
	if l.Keep == "" {
		return nil
	}
	keep, err := x.target(ctx, l.Keep)
	if err != nil {
		return err
	}
	if text := strings.TrimSpace(l.Description); text != "" {
		if err := x.describe(ctx, keep, text); err != nil {
			return err
		}
	}
	for _, k := range l.Keys {
		if strings.EqualFold(k, l.Keep) {
			continue
		}
		o, err := x.target(ctx, k)
		if err != nil {
			return err
		}
		if err := x.relate(ctx, o, source.ItemRelation{Kind: source.RelDuplicate, Item: keep.ref}); err != nil {
			return err
		}
		if err := x.comment(ctx, o, "Merged into "+keep.ref.Key+" by Groom. "+l.Reason); err != nil {
			return err
		}
		if err := x.close(ctx, o, x.state("cancelled"), source.IntakeAction{Kind: "duplicate", DuplicateOf: keep.ref.ID}); err != nil {
			return err
		}
	}
	return nil
}

func (x *pass) closeAll(ctx context.Context, keys []string, comment, state string, intake source.IntakeActionKind) error {
	for _, k := range keys {
		t, err := x.target(ctx, k)
		if err != nil {
			return err
		}
		if err := x.comment(ctx, t, comment); err != nil {
			return err
		}
		if err := x.close(ctx, t, state, source.IntakeAction{Kind: intake}); err != nil {
			return err
		}
	}
	return nil
}

// state gives the first status of the tracker group, else of the done category.
func (x *pass) state(group string) string {
	n := slices.IndexFunc(x.p.StatusOptions, func(o source.StatusOption) bool { return o.Group == group })
	if n < 0 {
		n = slices.IndexFunc(x.p.StatusOptions, func(o source.StatusOption) bool { return x.p.Closed(o.ID) })
	}
	if n < 0 {
		return ""
	}
	return x.p.StatusOptions[n].ID
}

// target is an item of a line. intake is set when the item is in the intake.
type target struct {
	ref    session.ItemRef
	intake *source.IntakeItem
}

// find gives the item of a key: an intake item of the review, else a loaded item of the project.
func (x *pass) find(key string) (target, bool) {
	if i, ok := x.intake[strings.ToUpper(key)]; ok {
		ref := session.ItemRef{Project: x.ref, ID: i.WorkItemID, Key: strings.ToUpper(key)}
		if x.in != nil {
			ref.URL = x.in.IntakeURL(x.ref)
		}
		return target{ref, &i}, true
	}
	if n := slices.IndexFunc(x.p.Items, func(i source.Item) bool { return strings.EqualFold(i.Key, key) }); n >= 0 {
		return target{ref: x.p.Items[n].Ref(x.ref)}, true
	}
	return target{}, false
}

// target is find, and then the intake of the tracker: a triaged item is not in the loaded intake.
func (x *pass) target(ctx context.Context, key string) (target, error) {
	if t, ok := x.find(key); ok {
		return t, nil
	}
	prefix, digits, _ := strings.Cut(key, "-")
	number, err := strconv.Atoi(digits)
	if err == nil && strings.EqualFold(prefix, x.p.Summary.Identifier) {
		numbers, err := x.in.IntakeNumbers(ctx, x.ref)
		if err != nil {
			return target{}, err
		}
		items, err := x.in.Intake(ctx, x.ref, source.IntakePending, source.IntakeSnoozed, source.IntakeAccepted,
			source.IntakeDeclined, source.IntakeDuplicate)
		if err != nil {
			return target{}, err
		}
		if n := slices.IndexFunc(items, func(i source.IntakeItem) bool { return numbers[i.WorkItemID] == number }); n >= 0 {
			x.intake[strings.ToUpper(key)] = items[n]
			t, _ := x.find(key)
			return t, nil
		}
	}
	return target{}, fmt.Errorf("%s is not in this Groom run.", key) //nolint:staticcheck // a person reads the text
}

func (x *pass) entry(t target) entry {
	return entry{Key: strings.ToUpper(t.ref.Key), Ref: t.ref, Intake: t.intake}
}

// step saves the old values of an item, then writes. With no saved values it writes nothing.
func (x *pass) step(ctx context.Context, e entry, write func() error, show func(*source.Item)) error {
	if err := x.g.j.add(x.ref.Key, e); err != nil {
		return errNoJournal
	}
	if err := write(); err != nil {
		return err
	}
	x.follow(func() {
		_ = x.g.j.written(x.ref.Key, e.Key) // the entry line is enough for Undo
		x.wrote(ctx, e.Ref, show)
	})
	return nil
}

// wrote shows a written change and keeps its actor for the read that sees it.
func (x *pass) wrote(ctx context.Context, ref session.ItemRef, show func(*source.Item)) {
	if show != nil {
		x.g.b.Show(x.ref, ref.ID, show)
	}
	x.g.b.Wrote(ctx, x.who, "", nil, vendors.VendorRefresh{Projects: []session.ProjectRef{x.ref}, Hint: true,
		Marks: []vendors.VendorMark{{Kind: "item", ID: ref.ID, ActorType: x.who.Type, Actor: x.who.Name, Via: x.who.Via}}})
}

func (x *pass) triage(ctx context.Context, i source.IntakeItem, a source.IntakeAction) error {
	if x.in == nil {
		return vendors.Unsupported(source.CapIntake)
	}
	return x.in.Triage(ctx, x.ref, i, a)
}

// describe writes the new description. The OverSire block of the old one stays at the end.
func (x *pass) describe(ctx context.Context, t target, text string) error {
	var old string
	var revision int64
	if t.intake != nil {
		d, err := x.in.IntakeDetail(ctx, x.ref, *t.intake)
		if err != nil {
			return err
		}
		old, revision = d.Body, d.Revision
	} else {
		i, err := x.t.Item(ctx, t.ref)
		if err != nil {
			return err
		}
		old, revision = i.Body, i.Revision
	}
	body := keepingBlock(old, text)
	if body == old {
		return nil
	}
	e, patch := x.entry(t), source.ItemPatch{BodyMarkdown: &body}
	if revision > 0 {
		patch.Revision = &revision
	}
	e.Body = &old
	return x.step(ctx, e, func() error {
		if t.intake != nil {
			return x.triage(ctx, *t.intake, source.IntakeAction{Kind: "update", Patch: patch})
		}
		return x.t.Update(ctx, t.ref, patch)
	}, func(i *source.Item) { i.Body = body })
}

// blocks gives the marks of the block that OverSire writes into a description. The second pair is that of the old name.
func blocks() [][2]string {
	return [][2]string{
		{"OverSire block ▾ (OverSire updates this part)", "OverSire block ▴"},
		{"Cat Eye block ▾ (Cat Eye updates this part)", "Cat Eye block ▴"},
	}
}

func keepingBlock(old, text string) string {
	for _, m := range blocks() {
		start := strings.LastIndex(old, m[0])
		if start < 0 {
			continue
		}
		end := len(old)
		if n := strings.Index(old[start+len(m[0]):], m[1]); n >= 0 {
			end = start + len(m[0]) + n + len(m[1])
		}
		return text + "\n\n" + old[start:end]
	}
	return text
}

func (x *pass) relate(ctx context.Context, t target, r source.ItemRelation) error {
	rel, err := work.Need[source.RelationManager](x.g.b, x.t, "relations")
	if err != nil {
		return err
	}
	have, err := rel.Relations(ctx, t.ref)
	if err != nil || slices.ContainsFunc(have, func(o source.ItemRelation) bool { return o.Kind == r.Kind && o.Item.ID == r.Item.ID }) {
		return err
	}
	e := x.entry(t)
	e.Added = []source.ItemRelation{r}
	return x.step(ctx, e, func() error {
		if t.intake != nil {
			return x.triage(ctx, *t.intake, source.IntakeAction{Kind: "update", Relations: e.Added})
		}
		return rel.Relate(ctx, t.ref, source.RelationPatch{Add: e.Added})
	}, nil)
}

func (x *pass) comment(ctx context.Context, t target, text string) error {
	have, err := x.t.Comments(ctx, t.ref)
	if err != nil || slices.ContainsFunc(have, func(c source.Comment) bool { return strings.TrimSpace(c.Body) == strings.TrimSpace(text) }) {
		return err
	}
	return x.step(ctx, x.entry(t), func() error { return x.t.Comment(ctx, t.ref, text) }, nil)
}

// close gives an intake item the intake action, and a work item the state.
func (x *pass) close(ctx context.Context, t target, state string, a source.IntakeAction) error {
	e := x.entry(t)
	if t.intake != nil {
		if x.pendingErr != nil || !x.pending[t.intake.ID] {
			return x.pendingErr
		}
		e.Triaged = true
		if err := x.step(ctx, e, func() error { return x.triage(ctx, *t.intake, a) }, nil); err != nil {
			return err
		}
		x.follow(func() { x.triaged(t.intake.ID) })
		return nil
	}
	if state == "" {
		return errors.New("The project has no closed state.") //nolint:staticcheck // a person reads the text
	}
	if why := x.p.CloseRefusal(t.ref.ID, state); why != "" {
		return errors.New(why)
	}
	live, err := x.t.Item(ctx, t.ref)
	if err != nil || live.StatusOptionID == state {
		return err
	}
	e.Status = &live.StatusOptionID
	return x.step(ctx, e, func() error { return x.t.Update(ctx, t.ref, source.ItemPatch{Status: &state}) },
		func(i *source.Item) { i.StatusOptionID = state })
}

// triaged takes an item out of the intake of this Apply and of the loaded project.
func (x *pass) triaged(intakeID string) {
	delete(x.pending, intakeID)
	x.g.b.HideIntake(x.ref, intakeID)
}

// fold sets the parent. An intake item gets the parent, then Accept: a sub-item is not a new note.
func (x *pass) fold(ctx context.Context, t target, parent session.ItemRef) error {
	e := x.entry(t)
	if t.intake != nil {
		if x.pendingErr != nil || !x.pending[t.intake.ID] {
			return x.pendingErr
		}
		none := ""
		e.Parent, e.Triaged = &none, true
		err := x.step(ctx, e, func() error {
			if err := x.triage(ctx, *t.intake, source.IntakeAction{Kind: "update", Patch: source.ItemPatch{Parent: &parent.ID}}); err != nil {
				return err
			}
			return x.triage(ctx, *t.intake, source.IntakeAction{Kind: "accept"})
		}, nil)
		if err == nil {
			x.follow(func() { x.triaged(t.intake.ID) })
		}
		return err
	}
	live, err := x.t.Item(ctx, t.ref)
	if err != nil || live.ParentID == parent.ID {
		return err
	}
	e.Parent = &live.ParentID
	return x.step(ctx, e, func() error { return x.t.Update(ctx, t.ref, source.ItemPatch{Parent: &parent.ID}) },
		func(i *source.Item) { i.ParentID = parent.ID })
}

// Undo puts back the old values of each item that did not change after Groom, then removes the journal. The comments of
// Groom stay.
func (g *Groom) Undo(ctx context.Context, who event.Actor, project string) (Undone, error) {
	out := Undone{Undone: []string{}, Left: []string{}, Failed: map[string]string{}}
	p, unlock, err := g.locked(project)
	if err != nil {
		return out, err
	}
	defer unlock()
	ident := p.Summary.Identifier
	last, err := g.j.read(p.Summary.Ref.Key)
	if err != nil {
		return out, err
	}
	if last == nil || len(last.items) == 0 {
		return out, app.NotAllowed("No Groom to undo in %s.", ident)
	}
	x, err := g.pass(ctx, who, p)
	if err != nil {
		return out, err
	}
	x.ref = last.project
	for _, e := range last.items {
		live, readErr := x.t.Item(ctx, e.Ref)
		if !e.wrote && x.hasOld(ctx, e.entry, live, readErr) {
			continue
		}
		if readErr == nil && live.UpdatedAt.Sub(e.at) > grace {
			out.Left = append(out.Left, e.Key)
			continue
		}
		if err := x.line(ctx, func(y *pass) error { return y.putBack(ctx, e.entry) }); err != nil {
			out.Failed[e.Key] = err.Error()
			continue
		}
		out.Undone = append(out.Undone, e.Key)
	}
	if err := g.j.remove(p.Summary.Ref.Key); err != nil {
		return out, err
	}
	row := &event.Draft{Kind: wire.KindGroomUndone, Project: strings.ToLower(ident),
		Summary: fmt.Sprintf("Groom of %s undone: %d put back, %d left", ident, len(out.Undone), len(out.Left))}
	row.Payload, _ = json.Marshal(map[string]any{"project": ident, "undone": len(out.Undone), "left": len(out.Left)})
	g.b.Wrote(ctx, who, "groom", row, vendors.VendorRefresh{Projects: []session.ProjectRef{x.ref}})
	return out, nil
}

// hasOld tells that the item has the old values of an entry: its write did not happen. A value that does not read is
// not old. Each check reads only when the checks before it pass.
func (x *pass) hasOld(ctx context.Context, e entry, live source.Item, readErr error) bool {
	return e.oldFields(live, readErr) && x.hasOldBody(ctx, e, live, readErr) && x.waitsAgain(ctx, e) && x.lacksAdded(ctx, e)
}

// oldFields checks the status, and the parent of an item that is not in the intake.
func (e entry) oldFields(live source.Item, readErr error) bool {
	parent := e.Parent != nil && e.Intake == nil
	if (e.Status != nil || parent) && readErr != nil {
		return false
	}
	return (e.Status == nil || live.StatusOptionID == *e.Status) && (!parent || live.ParentID == *e.Parent)
}

func (x *pass) hasOldBody(ctx context.Context, e entry, live source.Item, readErr error) bool {
	switch {
	case e.Body == nil:
		return true
	case e.Intake == nil:
		return readErr == nil && live.Body == *e.Body
	case x.in == nil:
		return false
	}
	d, err := x.in.IntakeDetail(ctx, x.ref, *e.Intake)
	return err == nil && d.Body == *e.Body
}

// waitsAgain tells that an item that Groom triaged is pending.
func (x *pass) waitsAgain(ctx context.Context, e entry) bool {
	if !e.Triaged {
		return true
	}
	if x.in == nil {
		return false
	}
	waiting, err := x.in.Intake(ctx, x.ref)
	return err == nil && slices.ContainsFunc(waiting, func(i source.IntakeItem) bool { return i.ID == e.Intake.ID })
}

// lacksAdded tells that the item has none of the relations that Groom added.
func (x *pass) lacksAdded(ctx context.Context, e entry) bool {
	if len(e.Added) == 0 {
		return true
	}
	rel, ok := x.t.(source.RelationManager)
	if !ok {
		return false
	}
	have, err := rel.Relations(ctx, e.Ref)
	return err == nil && !slices.ContainsFunc(have, func(o source.ItemRelation) bool {
		return slices.ContainsFunc(e.Added, func(a source.ItemRelation) bool { return a.Kind == o.Kind && a.Item.ID == o.Item.ID })
	})
}

func (x *pass) putBack(ctx context.Context, e entry) error {
	if err := x.restore(ctx, e); err != nil {
		return err
	}
	if rel, ok := x.t.(source.RelationManager); ok && len(e.Added) > 0 {
		if err := rel.Relate(ctx, e.Ref, source.RelationPatch{Remove: e.Added}); err != nil {
			return err
		}
	}
	if err := x.t.Comment(ctx, e.Ref, "Groom undone."); err != nil {
		return err
	}
	x.follow(func() { x.wrote(ctx, e.Ref, e.show) })
	return nil
}

// restore writes the old values of the fields. An intake item that Groom triaged is pending first.
func (x *pass) restore(ctx context.Context, e entry) error {
	patch := source.ItemPatch{Status: e.Status, Parent: e.Parent, BodyMarkdown: e.Body}
	changes := e.Status != nil || e.Parent != nil || e.Body != nil
	if e.Intake == nil {
		if !changes {
			return nil
		}
		return x.t.Update(ctx, e.Ref, patch)
	}
	if e.Triaged {
		if err := x.triage(ctx, *e.Intake, source.IntakeAction{Kind: "pending"}); err != nil {
			return err
		}
	}
	if !changes {
		return nil
	}
	return x.triage(ctx, *e.Intake, source.IntakeAction{Kind: "update", Patch: patch})
}

// show puts the old values on a loaded item.
func (e entry) show(i *source.Item) {
	if e.Status != nil {
		i.StatusOptionID = *e.Status
	}
	if e.Parent != nil {
		i.ParentID = *e.Parent
	}
	if e.Body != nil {
		i.Body = *e.Body
	}
}

// Last gives the projects with a Groom to undo. With a project, it gives that one, with the items that changed after
// its Groom.
func (g *Groom) Last(ctx context.Context, project string) ([]Last, error) {
	journals, err := g.j.all()
	if err != nil {
		return nil, err
	}
	out := []Last{}
	var p work.Snap
	if project != "" {
		if p, err = g.b.Project(project); err != nil {
			return nil, err
		}
	}
	for _, r := range journals {
		last := Last{Project: r.project.Key, At: r.at, Changed: []string{}}
		if project != "" {
			if r.project.Key != p.Summary.Ref.Key {
				continue
			}
			x, err := g.pass(ctx, event.Actor{}, p)
			if err != nil {
				return nil, err
			}
			for _, e := range r.items {
				// An item that the tracker does not give stays undoable.
				live, err := x.t.Item(ctx, e.Ref)
				if err == nil && live.UpdatedAt.Sub(e.at) > grace && (e.wrote || !x.hasOld(ctx, e.entry, live, nil)) {
					last.Changed = append(last.Changed, e.Key)
				}
			}
		}
		out = append(out, last)
	}
	return g.waiting(project != "", p, out)
}

// waiting adds the reviews that wait for the user.
func (g *Groom) waiting(one bool, p work.Snap, out []Last) ([]Last, error) {
	projects := []work.Snap{p}
	if !one {
		var err error
		if projects, err = g.b.Projects(); err != nil {
			return nil, err
		}
	}
	for _, p := range projects {
		var r wire.GroomReview
		ref := p.Summary.Ref
		if _, ok := g.reviews.Body(reviewKind, ref.StoreKey(), &r); !ok || r.Result == nil {
			continue
		}
		if n := slices.IndexFunc(out, func(l Last) bool { return l.Project == ref.Key }); n >= 0 {
			out[n].Review = r.At
		} else {
			out = append(out, Last{Project: ref.Key, Changed: []string{}, Review: r.At})
		}
	}
	return out, nil
}

// Changed gives the items of a project that changed after its last Groom.
func (g *Groom) Changed(ctx context.Context, project string) ([]string, error) {
	list, err := g.Last(ctx, project)
	if err != nil || len(list) == 0 {
		return []string{}, err
	}
	return list[0].Changed, nil
}
