package work

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const (
	maxBatch   = 500              // the calls of a batch, and its operations in one step
	batchStart = 35 * time.Second // no new call of a linked batch starts after this: the caller waits 60 s
	batchRead  = 10               // the seconds that a batch waits for the read after it

	otherBatch = "The id %s is of a batch with other calls. Give a new id."
)

var batchName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// batchActions are the changes of items, epics and intake that a batch can hold. A delete needs its own approval.
func batchActions() []string {
	return []string{"item.create", "item.edit", "item.update", "item.setStatus", "item.start", "item.reopen",
		"item.setPriority", "item.setLabels", "item.assign", "item.assignMe", "item.comment", "item.relate", "item.link",
		"item.attach", "item.setEpic", "epic.create", "epic.update", "epic.addItems", "epic.removeItems", "intake.create",
		"intake.edit", "intake.accept", "intake.decline", "intake.snooze", "intake.merge"}
}

// Writes are the types whose actions a batch can hold.
type Writes struct {
	Items   *ItemWrites
	Epics   *EpicWrites
	Intake  *IntakeWrites
	Creates *Creates
}

// specs gives the actions of a batch by id.
func (w Writes) specs() map[string]app.Action {
	out, ids := map[string]app.Action{}, batchActions()
	for _, s := range slices.Concat(w.Items.Actions(), w.Epics.Actions(), w.Intake.Actions(), w.Creates.Actions()) {
		if slices.Contains(ids, s.ID) {
			out[s.ID] = s
		}
	}
	return out
}

// Receipts keeps the progress of a batch at a linked tracker (tracker.Store).
type Receipts interface {
	Receipt(ctx context.Context, caller, id string) (tracker.Receipt, error)
	SaveReceipt(ctx context.Context, r tracker.Receipt) error
}

// Batches makes many changes in one call (OVERSIRE-1345). At a tracker with a BatchWriter, all of them or none are
// made. At another one, the calls run one after the other.
type Batches struct {
	b     *Board
	w     Writes
	r     Receipts
	specs map[string]app.Action
}

func NewBatches(b *Board, w Writes, r Receipts) *Batches { return &Batches{b, w, r, w.specs()} }

// Actions gives the entries of the table.
func (x *Batches) Actions() []app.Action {
	return []app.Action{{ID: "item.batch", Title: "Batch", Kind: app.ActionChange, Command: "item batch",
		Help: "Makes many changes of items, epics and intake in one call. For a project in OverSire all are made or none. " +
			"Send the same batch again to get the same answer, with no second change.",
		Args: batchArgs(), Run: x.b.whole("item.batch", x.run)}}
}

func batchArgs() []app.ActionArg {
	return []app.ActionArg{
		{Name: "id", Type: app.ArgString, Required: true, Help: "An id of 8 to 64 characters. The answer stays with it for 7 days."},
		{Name: "calls", Type: app.ArgObjects, Required: true, Help: fmt.Sprintf("At most %d calls, in their order.", maxBatch),
			Fields: []app.ActionArg{
				{Name: "action", Type: app.ArgString, Required: true, Help: "One of: " + strings.Join(batchActions(), ", ") + "."},
				{Name: "args", Type: app.ArgObject, Help: "The args of the action. `@name` is what an earlier call made."},
				{Name: "as", Type: app.ArgString, Help: "A name for the item or the epic that the call makes."},
			}},
		{Name: "dryRun", Type: app.ArgBool, Help: "True does the checks and changes nothing."},
	}
}

type batchCall struct {
	As     string         `json:"as,omitempty"`
	Action string         `json:"action"`
	Args   map[string]any `json:"args,omitempty"`
}

// batch is one item.batch call.
type batch struct {
	ID     string      `json:"id"`
	Calls  []batchCall `json:"calls"`
	DryRun bool        `json:"dryRun"`

	who  event.Actor
	hash string  // of the calls
	uses [][]int // for each call, the calls whose names it has
}

func (in *batch) caller() string {
	return string(in.who.Type) + "/" + in.who.Name + "/" + in.who.Machine
}

type batchResult struct {
	As       string `json:"as,omitempty"`
	Action   string `json:"action"`
	Status   string `json:"status"` // ok, failed, undone or notRun; in a receipt also started
	Key      string `json:"key,omitempty"`
	Epic     string `json:"epic,omitempty"`
	Revision int64  `json:"revision,omitempty"`
	Error    string `json:"error,omitempty"`
	Note     string `json:"note,omitempty"`
}

func (r *batchResult) fail(err error) { r.Status, r.Error = "failed", err.Error() }

type batchAnswer struct {
	ID       string        `json:"id"`
	Atomic   bool          `json:"atomic"`
	Applied  int           `json:"applied"`
	More     bool          `json:"more"`
	Replayed bool          `json:"replayed"`
	Results  []batchResult `json:"results"`
}

func (in *batch) answer(atomic bool) batchAnswer {
	out := batchAnswer{ID: in.ID, Atomic: atomic, Results: make([]batchResult, len(in.Calls))}
	for i, call := range in.Calls {
		out.Results[i] = batchResult{As: call.As, Action: call.Action}
	}
	return out
}

// done marks each call that did not fail as ok, with what its operations made.
func (a *batchAnswer) done(results []source.OpResult) {
	for i := range a.Results {
		if a.Results[i].Status != "failed" {
			a.Results[i].Status = "ok"
		}
	}
	for _, r := range results {
		res := &a.Results[r.Call]
		if r.Ref.Key != "" {
			res.Key, res.Revision = r.Ref.Key, r.Revision
		}
		if r.Epic != "" {
			res.Epic, res.Revision = r.Epic, r.Revision
		}
	}
}

// reply is the answer of the action. It fails when a call is not done.
func (a batchAnswer) reply(dryRun bool) (app.Answer, error) {
	done, failed := 0, -1
	for i, r := range a.Results {
		switch r.Status {
		case "ok":
			done++
		case "failed":
			if failed < 0 {
				failed = i
			}
		case "":
			a.Results[i].Status = "notRun"
		}
	}
	summary := fmt.Sprintf("%d calls are done.", done)
	if dryRun {
		summary = "The batch is good. Nothing changed."
	} else {
		a.Applied = done
	}
	if done == len(a.Results) {
		return app.Answer{Summary: summary, Data: a}, nil
	}
	text := fmt.Sprintf("%d of %d calls are not done.", len(a.Results)-done, len(a.Results))
	if failed >= 0 {
		why := strings.TrimSuffix(a.Results[failed].Error, ".")
		text += fmt.Sprintf(" Call %d (%s): %s.", failed+1, a.Results[failed].Action, why)
	}
	if a.More {
		text += " Send the same batch again."
	}
	return app.Answer{Data: a}, errors.New(text)
}

func (x *Batches) run(ctx context.Context, c app.Call) (app.Answer, error) {
	in, err := x.read(c)
	if err != nil {
		return app.Answer{}, err
	}
	account, err := x.account(in)
	if err != nil {
		return app.Answer{}, err
	}
	p, err := x.b.o.Vendors.Provider(ctx, account)
	if err != nil {
		return app.Answer{}, err
	}
	var out batchAnswer
	if t, ok := p.(storeTracker); ok {
		out, err = x.together(ctx, in, t)
	} else {
		out, err = x.inTurn(ctx, in)
	}
	if err != nil {
		return app.Answer{}, err
	}
	return out.reply(in.DryRun)
}

// read gives the batch of the call. It refuses all that no call of it can put right.
func (x *Batches) read(c app.Call) (*batch, error) {
	if err := app.CheckArgs(batchArgs(), c.Args); err != nil {
		return nil, app.NotAllowed("%s", err)
	}
	in := &batch{who: c.Who}
	if err := c.Decode(in); err != nil {
		return nil, err
	}
	if n := len(in.ID); n < 8 || n > 64 {
		return nil, app.NotAllowed("Give an id of 8 to 64 characters.")
	}
	if n := len(in.Calls); n == 0 || n > maxBatch {
		return nil, app.NotAllowed("Give 1 to %d calls. The batch has %d.", maxBatch, n)
	}
	taken, names := map[string]bool{}, map[string]int{} // names: the calls that make a thing
	in.uses = make([][]int, len(in.Calls))
	for i, call := range in.Calls {
		if err := x.check(in, i, names); err != nil {
			return nil, err
		}
		if call.As == "" {
			continue
		}
		if !batchName.MatchString(call.As) || taken[call.As] {
			return nil, call.refuse(i, "the name %q must be new, and of 1 to 32 letters, digits, - or _.", call.As)
		}
		taken[call.As] = true
		if strings.HasSuffix(call.Action, ".create") {
			names[call.As] = i
		}
	}
	raw, err := json.Marshal(in.Calls)
	sum := sha256.Sum256(raw)
	in.hash = hex.EncodeToString(sum[:])
	return in, err
}

// refuse is the refusal of the call at the index i of a batch.
func (c batchCall) refuse(i int, format string, a ...any) error {
	return app.NotAllowed("Call %d (%s): %s", i+1, c.Action, fmt.Sprintf(format, a...))
}

// check checks the action and the args of the call at the index i, and notes the earlier calls whose names it has.
func (x *Batches) check(in *batch, i int, names map[string]int) error {
	call := in.Calls[i]
	spec, ok := x.specs[call.Action]
	if !ok {
		return call.refuse(i, "a batch cannot do this action.")
	}
	if spec.HumanOnly && in.who.Type == event.ActorAgent {
		return call.refuse(i, "an agent cannot run it.")
	}
	for _, name := range []string{"worktree", "machine", "branch", "shareParentGroup"} {
		if _, ok := call.Args[name]; ok {
			return call.refuse(i, "a batch takes no %s. Bind the folder after it.", name)
		}
	}
	raw, err := json.Marshal(call.Args)
	if err != nil {
		return err
	}
	if err := app.CheckArgs(spec.Args, raw); err != nil {
		return call.refuse(i, "%s", err)
	}
	_, err = named(call.Args, func(name string) (session.ItemRef, error) {
		n, ok := names[name]
		if !ok {
			return session.ItemRef{}, call.refuse(i, "no earlier call makes @%s.", name)
		}
		in.uses[i] = append(in.uses[i], n)
		return session.ItemRef{}, nil
	})
	return err
}

// named gives a copy of args with each "@name" changed to what made gives for the name.
func named(args map[string]any, made func(string) (session.ItemRef, error)) (map[string]any, error) {
	var failed error
	find := func(v any) (session.ItemRef, bool) {
		text, _ := v.(string)
		name, ok := strings.CutPrefix(text, "@")
		if !ok {
			return session.ItemRef{}, false
		}
		ref, err := made(name)
		failed = cmp.Or(failed, err)
		return ref, true
	}
	key := func(r session.ItemRef) string { return r.Key }
	id := func(r session.ItemRef) string { return r.ID }
	put := func(m map[string]any, arg string, of func(session.ItemRef) string) {
		if ref, ok := find(m[arg]); ok {
			m[arg] = of(ref)
		}
	}
	out := maps.Clone(args)
	for arg, of := range map[string]func(session.ItemRef) string{"key": key, "other": key, "of": key, "parent": key, "id": id, "epic": id} {
		put(out, arg, of)
	}
	if keys, ok := out["keys"].([]any); ok {
		keys = slices.Clone(keys)
		for n, v := range keys {
			if ref, ok := find(v); ok {
				keys[n] = ref.Key
			}
		}
		out["keys"] = keys
	}
	if patch, ok := out["patch"].(map[string]any); ok {
		patch = maps.Clone(patch)
		put(patch, "parent", id)
		out["patch"] = patch
	}
	if relations, ok := out["relations"].([]any); ok {
		relations = slices.Clone(relations)
		for n, v := range relations {
			r, _ := v.(map[string]any)
			item, _ := r["item"].(map[string]any)
			ref, ok := find(item["id"])
			if !ok {
				ref, ok = find(item["key"])
			}
			if ok {
				r = maps.Clone(r)
				r["item"] = ref
				relations[n] = r
			}
		}
		out["relations"] = relations
	}
	return out, failed
}

// targets gives the accounts of the projects, items and epics that the args name. It skips a name of the batch.
func (x *Batches) targets(args map[string]any) (map[string]vendors.AccountID, error) {
	out := map[string]vendors.AccountID{}
	var failed error
	text := func(v any) string {
		s, _ := v.(string)
		if isMade(s) {
			return ""
		}
		return s
	}
	item := func(v any) {
		if key := text(v); key != "" {
			it, err := x.b.Item(key)
			if failed = cmp.Or(failed, err); err == nil {
				out[it.Item.Key] = it.Project.Summary.Ref.Account
			}
		}
	}
	item(args["key"])
	keys, _ := args["keys"].([]any)
	for _, k := range keys {
		item(k)
	}
	if project := text(args["project"]); project != "" {
		s, err := x.b.Project(project)
		if failed = cmp.Or(failed, err); err == nil {
			out[s.Summary.Identifier] = s.Summary.Ref.Account
		}
	} else if epic := text(args["epic"]); epic != "" && len(out) == 0 && !strings.EqualFold(epic, "none") {
		hit, err := x.b.Epic(epic, "")
		if failed = cmp.Or(failed, err); err == nil {
			out[hit.Epic.Title] = hit.Project.Summary.Ref.Account
		}
	}
	return out, failed
}

// account gives the one tracker account of the batch. The call of a target that is not loaded fails in its turn. A
// batch with no loaded target is for the built-in store.
func (x *Batches) account(in *batch) (vendors.AccountID, error) {
	var first vendors.AccountID
	at := ""
	for _, call := range in.Calls {
		targets, _ := x.targets(call.Args)
		for _, name := range slices.Sorted(maps.Keys(targets)) {
			a := targets[name]
			if at != "" && a != first {
				return first, app.NotAllowed("A batch writes to one tracker account. %s is in %s:%s, %s is in %s:%s.",
					at, first.Provider, first.ID, name, a.Provider, a.ID)
			}
			first, at = a, name
		}
	}
	if at == "" {
		return vendors.AccountID{Provider: vendors.BuiltinID, ID: vendors.BuiltinAccount}, nil
	}
	return first, nil
}

// call runs one call of the batch on the board of specs, and keeps what it made under its name.
func (x *Batches) call(ctx context.Context, b *Board, specs map[string]app.Action, in *batch, call batchCall,
	made map[string]session.ItemRef) (app.Answer, map[string]any, error) {
	args, err := named(call.Args, func(name string) (session.ItemRef, error) { return made[name], nil })
	if err != nil {
		return app.Answer{}, nil, err
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return app.Answer{}, nil, err
	}
	a, err := specs[call.Action].Run(ctx, app.Call{Who: in.who, Args: raw})
	if err != nil || call.As == "" || !strings.HasSuffix(call.Action, ".create") {
		return a, args, err
	}
	project, _ := args["project"].(string)
	s, err := b.Project(project)
	data, _ := a.Data.(map[string]any)
	ref := session.ItemRef{Project: s.Summary.Ref}
	ref.ID, _ = data["id"].(string)
	ref.Key, _ = data["key"].(string)
	made[call.As] = ref
	return a, args, err
}

// together runs all calls on a draft, then writes their operations in one step.
func (x *Batches) together(ctx context.Context, in *batch, t storeTracker) (batchAnswer, error) {
	out := in.answer(true)
	ask := source.Batch{ID: in.ID, Caller: in.caller(), Hash: in.hash}
	if !in.DryRun {
		old, err := out.apply(ctx, t, ask)
		if err != nil || out.Replayed {
			out.done(old)
			return out, err
		}
	}
	ops, failed, err := x.plan(ctx, in, t, &out)
	if err != nil {
		return out, err
	}
	var results []source.OpResult
	if len(ops) > 0 && (failed < 0 || in.DryRun) {
		ask.DryRun, ask.Ops = in.DryRun, ops
		results, err = out.apply(ctx, t, ask)
		if stopped, ok := errors.AsType[*source.OpError](err); ok {
			failed = ops[stopped.Index].Call
			out.Results[failed].fail(stopped.Err)
		} else if err != nil {
			return out, err
		}
	}
	if failed >= 0 && !in.DryRun {
		for i := range failed {
			out.Results[i].Status = "undone"
		}
		return out, nil
	}
	out.done(results)
	if !in.DryRun && !out.Replayed {
		x.settle(ctx, in.who, ops, results, &out)
	}
	return out, nil
}

// apply writes the operations of ask, or reads the results that the store has for them, and notes which.
func (a *batchAnswer) apply(ctx context.Context, t storeTracker, ask source.Batch) ([]source.OpResult, error) {
	results, replayed, err := t.Apply(ctx, ask)
	if errors.Is(err, vendors.ErrOtherBatch) {
		return nil, app.NotAllowed(otherBatch, ask.ID)
	}
	a.Replayed = replayed
	return results, err
}

// plan runs the calls on a draft of the board and gives their operations, and the index of a failed call, else -1.
// A dry run goes on after a failed call. Too many operations are a refusal.
func (x *Batches) plan(ctx context.Context, in *batch, t storeTracker, out *batchAnswer) ([]source.Op, int, error) {
	d, rec := x.b.draft(t)
	specs := Writes{NewItemWrites(d, x.w.Items.rel), NewEpicWrites(d), &IntakeWrites{d, noFolders{}}, &Creates{d, noFolders{}}}.specs()
	made := map[string]session.ItemRef{}
	failed := -1
	for i, call := range in.Calls {
		rec.call, rec.as = i, cmp.Or(call.As, ":"+strconv.Itoa(i))
		n := len(rec.ops)
		if _, _, err := x.call(ctx, d, specs, in, call, made); err != nil {
			out.Results[i].fail(err)
			rec.ops, failed = rec.ops[:n], i
			if !in.DryRun {
				break
			}
		}
	}
	if n := len(rec.ops); n > maxBatch {
		return nil, failed, app.NotAllowed("The calls give %d operations. The limit is %d.", n, maxBatch)
	}
	return rec.ops, failed, nil
}

// settle follows a written batch: one read of each project, then the folders of the new items.
func (x *Batches) settle(ctx context.Context, who event.Actor, ops []source.Op, results []source.OpResult, out *batchAnswer) {
	var read []session.ProjectRef
	var related []string
	keys := map[string]string{} // by "@name"
	for i, op := range ops {
		projects := []session.ProjectRef{op.Project, op.Item.Project, op.Epic.Project}
		if op.Relate != nil {
			related = append(related, results[i].Ref.Key)
			for _, r := range slices.Concat(op.Relate.Add, op.Relate.Remove) {
				related = append(related, r.Item.Key)
				if builtin(r.Item.Project.Account) {
					projects = append(projects, r.Item.Project)
				}
			}
		}
		for _, p := range projects {
			read = addProject(read, p)
		}
		if op.As != "" {
			keys["@"+op.As] = results[i].Ref.Key
		}
	}
	x.b.Wrote(ctx, who, "", nil, vendors.VendorRefresh{Projects: read, Wait: batchRead})
	if related != nil {
		x.w.Items.rel.Forget(related...)
	}
	for i, op := range ops {
		var err error
		switch {
		case op.Create != nil:
			parent, ok := keys[op.Create.Parent]
			if !ok {
				s, _ := x.b.snapshot(op.Project.StoreKey())
				p, _ := Snap{ProjectSnapshot: s}.item(op.Create.Parent)
				parent = p.Key
			}
			subject := Subject{Key: results[i].Ref.Key, Title: op.Create.Title, Parent: parent, Project: op.Project}
			_, err = x.w.Creates.binder.Bind(ctx, who, subject, Request{}, "create")
		case op.Triage != nil && op.Triage.Kind == "accept":
			subject := Subject{Key: results[i].Ref.Key, Title: op.Intake.Name, Project: op.Item.Project}
			_, err = x.w.Intake.binder.Ensure(ctx, who, subject, "intake")
		}
		if err != nil {
			out.Results[op.Call].Note = "No worktree binding: " + err.Error()
		}
	}
}

// addProject adds p to the list when it is a project that the list does not have.
func addProject(list []session.ProjectRef, p session.ProjectRef) []session.ProjectRef {
	if p.ID == "" || slices.ContainsFunc(list, func(x session.ProjectRef) bool { return x.StoreKey() == p.StoreKey() }) {
		return list
	}
	return append(list, p)
}

type linkedKey struct{}

// linkedRun is a run of a batch at a linked tracker. The context of its calls has it, see Board.Wrote.
type linkedRun struct {
	id   string
	call int
	read []session.ProjectRef
}

func (r *linkedRun) later(projects []session.ProjectRef) {
	for _, p := range projects {
		r.read = addProject(r.read, p)
	}
}

// progress is what the receipt of a linked batch keeps.
type progress struct {
	Results []batchResult              `json:"results"`
	Made    map[string]session.ItemRef `json:"made"`
}

// inTurn runs the calls one after the other. The receipt keeps each result, so a second send goes on and makes no call
// two times. A call that was started and has no result is failed: its change can be there.
func (x *Batches) inTurn(ctx context.Context, in *batch) (batchAnswer, error) {
	out := in.answer(false)
	if in.DryRun {
		x.rehearse(in, &out)
		return out, nil
	}
	kept := progress{Results: out.Results, Made: map[string]session.ItemRef{}}
	receipt, replayed, err := x.receipt(ctx, in, &kept)
	out.Replayed = replayed
	if err != nil {
		return out, err
	}
	save := func() error {
		var err error
		if receipt.Body, err = json.Marshal(kept); err != nil {
			return err
		}
		return x.r.SaveReceipt(ctx, receipt)
	}
	run := &linkedRun{id: in.ID}
	batched := context.WithValue(ctx, linkedKey{}, run)
	start := x.b.o.Now()
	for i, call := range in.Calls {
		res := &kept.Results[i]
		if res.Status == "started" {
			res.fail(errors.New("The change can be made already. Check it.")) //nolint:staticcheck // a person reads the text
			out.Replayed = false
			if err := save(); err != nil {
				return out, err
			}
		}
		if res.Status != "" && res.Status != "notRun" {
			continue
		}
		if slices.ContainsFunc(in.uses[i], func(n int) bool { return kept.Results[n].Status != "ok" }) {
			res.Status = "notRun"
			continue
		}
		if x.b.o.Now().Sub(start) >= batchStart {
			out.More = true
			break
		}
		out.Replayed = false
		res.Status = "started"
		if err := save(); err != nil {
			return out, err
		}
		run.call = i
		a, args, err := x.call(batched, x.b, x.specs, in, call, kept.Made)
		if ctx.Err() != nil {
			return out, ctx.Err() // the daemon stops: the call stays started
		}
		if err != nil {
			res.fail(err)
		} else {
			x.note(res, call, args, a)
		}
		if err := save(); err != nil {
			return out, err
		}
	}
	x.b.Wrote(ctx, in.who, "", nil, vendors.VendorRefresh{Projects: run.read})
	out.Results = kept.Results
	return out, nil
}

// rehearse is the dry run of a linked batch: only the checks that need no vendor call.
func (x *Batches) rehearse(in *batch, out *batchAnswer) {
	out.done(nil)
	for i, call := range in.Calls {
		if _, err := x.targets(call.Args); err != nil {
			out.Results[i].fail(err)
		}
	}
}

// receipt gives the receipt of a linked batch and puts its progress into kept. replayed tells that the receipt is of
// an earlier send.
func (x *Batches) receipt(ctx context.Context, in *batch, kept *progress) (r tracker.Receipt, replayed bool, err error) {
	r, err = x.r.Receipt(ctx, in.caller(), in.ID)
	replayed = err == nil
	switch {
	case errors.Is(err, tracker.ErrNotFound):
		return tracker.Receipt{Caller: in.caller(), ID: in.ID, Hash: in.hash}, replayed, nil
	case err != nil:
		return r, replayed, err
	case r.Hash != in.hash:
		return r, replayed, app.NotAllowed(otherBatch, in.ID)
	}
	if err := json.Unmarshal(r.Body, kept); err != nil {
		return r, replayed, fmt.Errorf("work: batch %s: %w", in.ID, err)
	}
	return r, replayed, nil
}

// note puts the result of a done call of a linked batch.
func (x *Batches) note(res *batchResult, call batchCall, args map[string]any, a app.Answer) {
	res.Status = "ok"
	data, _ := a.Data.(map[string]any)
	key, _ := data["key"].(string)
	given, _ := args["key"].(string)
	res.Key = cmp.Or(key, strings.ToUpper(given))
	if strings.HasPrefix(a.Summary, "Saved. ") { // the tracker does not have the change yet
		res.Note = a.Summary
	}
	switch call.Action {
	case "epic.create":
		res.Epic, _ = data["id"].(string)
	case "item.create":
		if strings.Contains(a.Summary, ". ") { // a part after the create did not work
			res.Note = a.Summary
		}
	case "intake.create": // a later call of the batch finds it before the read
		project, _ := args["project"].(string)
		entry, ok := data["intake"].(source.IntakeItem)
		if s, err := x.b.Project(project); err == nil && ok {
			x.b.showIntake(s.Summary.Ref, entry)
		}
	}
}
