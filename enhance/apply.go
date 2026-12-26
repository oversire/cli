package enhance

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/wire"
)

// Runner runs one write of the action table (action.Book).
type Runner interface {
	Run(ctx context.Context, id string, c app.Call) (app.Answer, error)
}

// ApplyEnhance is the args of enhance.apply.
type ApplyEnhance struct {
	Target string   `json:"target"`
	Skip   []string `json:"skip"` // ids of the changes that stay out
	Accept bool     `json:"accept"`
	Queue  bool     `json:"queue"` // with accept
}

// change is one change of a view, with what its write needs.
type change struct {
	wire.EnhanceChange
	labelID string
	item    session.ItemRef
}

// target is what the changes go to: an intake item that is still in the intake, else a loaded item.
type target struct {
	view     wire.EnhanceView
	changes  []change
	labelIDs []string // of the labels that the item has
	revision int64    // of the text that the changes start from; 0: the tracker has none
	atomic   bool     // the tracker makes a batch all or nothing
}

// Changes gives the Enhance of an item key or an intake item id, and the changes that Apply can write.
func (e *Enhance) Changes(ctx context.Context, subject string) (wire.EnhanceView, error) {
	rec, err := e.lookup(subject)
	if err != nil {
		return wire.EnhanceView{}, err
	}
	t, err := e.target(ctx, rec, nil)
	return t.view, err
}

// Apply writes the changes that skip does not name, then accepts an intake item when asked. With nothing to write and
// no accept, it discards the result.
func (e *Enhance) Apply(ctx context.Context, who event.Actor, a ApplyEnhance) (string, error) {
	e.applying.Lock()
	defer e.applying.Unlock()
	rec, err := e.lookup(a.Target)
	if err != nil {
		return "", err
	}
	a.Accept = a.Accept || a.Queue
	switch {
	case rec.State == stateApplied:
		return "", app.NotAllowed("The result of %s is written already.", rec.Subject)
	case rec.State == stateRunning:
		return "", app.NotAllowed("Enhance works on %s. Wait for its result.", rec.Subject)
	case rec.State == stateFailed && a.Accept:
		return "", app.NotAllowed("Enhance has no result for %s.", rec.Subject)
	}
	t, err := e.target(ctx, rec, a.Skip)
	if err != nil {
		return "", err
	}
	if a.Accept && t.view.Intake == "" {
		return "", app.NotAllowed("%s is not in the intake. It has no accept step.", rec.Subject)
	}
	stop := func() {
		Free(ctx, e.o.Sessions, e.o.Launch, func() runtime.Order { return e.order("stop") }, e.o.Log, keyPrefix+rec.Subject)
	}
	if len(t.changes) == 0 && !a.Accept {
		stop()
		if err := e.o.Reviews.Delete(reviewKind, rec.Subject); err != nil {
			return "", err
		}
		return "The Enhance result of " + rec.Subject + " is discarded.", nil
	}
	if err := e.write(ctx, who, rec, t, a); err != nil {
		return "", err
	}
	stop()
	rec.State, rec.At = stateApplied, e.now()
	if err := e.put(rec); err != nil {
		return "", err
	}
	if err := e.o.Reviews.Put(writtenKind, rec.Subject, "", map[string]bool{"accepted": a.Accept}, keep); err != nil {
		return "", err
	}
	if a.Accept {
		return "OverSire wrote the changes of " + rec.Subject + " and accepted it.", nil
	}
	return "OverSire wrote the changes of " + rec.Subject + ".", nil
}

// write runs the writes of the action table. They give the rows of the events.
func (e *Enhance) write(ctx context.Context, who event.Actor, rec review, t target, a ApplyEnhance) error {
	var patch source.ItemPatch
	var relations []source.ItemRelation
	added, duplicate := []string{}, ""
	for _, c := range t.changes {
		switch c.Kind {
		case "description":
			patch.BodyMarkdown = &c.Value
		case "priority":
			patch.Priority = &c.Value
		case "label":
			added = append(added, c.labelID)
		case "relation":
			relations = append(relations, source.ItemRelation{Kind: source.RelationKind(c.Relation), Item: c.item})
		case "duplicate":
			duplicate = c.Value
		}
	}
	if t.revision > 0 {
		patch.Revision = &t.revision
	}
	if len(added) > 0 {
		patch.Labels = append(slices.Clone(t.labelIDs), added...)
	}
	edit := patch.BodyMarkdown != nil || patch.Priority != nil || patch.Labels != nil || len(relations) > 0
	run := func(id string, args any) error {
		raw, err := json.Marshal(args)
		if err != nil {
			return err
		}
		_, err = e.o.Actions.Run(ctx, id, app.Call{Who: who, Args: raw})
		return err
	}
	if t.view.Intake == "" {
		if !edit {
			return nil
		}
		return run("item.update", map[string]any{"key": rec.Subject, "patch": patch, "relations": relations})
	}
	of := func(more map[string]any) map[string]any {
		more["project"], more["id"] = rec.Project, t.view.Intake
		return more
	}
	type one struct {
		Action string         `json:"action"`
		Args   map[string]any `json:"args"`
	}
	var calls []one
	if edit {
		calls = append(calls, one{"intake.edit", of(map[string]any{"patch": patch, "relations": relations})})
	}
	switch {
	case !a.Accept:
	case duplicate != "":
		calls = append(calls, one{"intake.merge", of(map[string]any{"of": duplicate})})
	default:
		calls = append(calls, one{"intake.accept", of(map[string]any{"queue": a.Queue})})
	}
	// The edit and the step after it are made together when the tracker can do that.
	if t.atomic && len(calls) > 1 {
		return run("item.batch", map[string]any{"id": rand.Text(), "calls": calls})
	}
	for _, c := range calls {
		if err := run(c.Action, c.Args); err != nil {
			return err
		}
	}
	return nil
}

// lookup finds the record of an item key or an intake item id.
func (e *Enhance) lookup(subject string) (review, error) {
	subject = strings.TrimSpace(subject)
	records, err := e.records()
	if err != nil {
		return review{}, err
	}
	n := slices.IndexFunc(records, func(r review) bool { return strings.EqualFold(r.Subject, subject) || r.Intake == subject })
	if n < 0 {
		return review{}, app.NotAllowed("Enhance has no result for %s.", subject)
	}
	return records[n], nil
}

// target reads what the record goes to, and gives the changes of its result that skip does not name.
func (e *Enhance) target(ctx context.Context, rec review, skip []string) (target, error) {
	t := target{view: wire.EnhanceView{Target: rec.Subject, Project: rec.Project, Title: rec.Title, State: rec.State,
		Result: rec.Result, Original: rec.Original, Changes: []wire.EnhanceChange{}, Error: rec.Error, Reply: rec.Reply, At: rec.At,
		Session: e.turns.Asked(keyPrefix+rec.Subject, rec.At)}}
	p, err := e.o.Board.Project(rec.Project)
	if err != nil {
		return t, err
	}
	var body, priority string
	var labels []string
	if rec.Intake != "" && p.Intake != nil {
		hit, err := e.o.Board.FindIntake(ctx, p, rec.Intake)
		if err != nil && !errors.Is(err, vendors.ErrNotFound) {
			return t, err
		}
		if err == nil {
			d, _, err := e.o.Board.IntakeText(vendors.WithUser(ctx), p, hit.Item)
			if err != nil {
				return t, err
			}
			t.view.Intake, body, priority, labels, t.revision = hit.Item.ID, d.Body, hit.Item.Priority, d.Labels, d.Revision
		}
	}
	if t.view.Intake == "" {
		it, err := e.o.Board.Item(rec.Subject)
		if err != nil {
			return t, nil // declined or deleted: the result has nothing to write to
		}
		body, priority, labels, t.revision = it.Item.Body, it.Item.Fields[source.FieldPriority], it.Item.Labels, it.Item.Revision
	}
	t.view.Queue = t.view.Intake != "" && e.o.Settings.Now().Agents.StartLabel != ""
	if rec.State != stateReady || rec.Result == nil {
		return t, nil
	}
	tracker, err := e.o.Board.Tracker(ctx, p.Summary.Ref.Account)
	if err != nil {
		return t, err
	}
	_, t.atomic = tracker.(source.BatchWriter)
	result := rec.Result
	add := func(c change) {
		if !slices.Contains(skip, c.ID) && !slices.ContainsFunc(t.changes, func(o change) bool { return o.ID == c.ID }) {
			t.changes = append(t.changes, c)
			t.view.Changes = append(t.view.Changes, c.EnhanceChange)
		}
	}
	original := rec.Original
	if original == "" {
		original = body
	}
	if text := keeping(result.Description, original); strings.TrimSpace(text) != strings.TrimSpace(body) {
		add(change{EnhanceChange: wire.EnhanceChange{ID: "description", Kind: "description", Value: text, Old: body}})
	}
	if source.Has(tracker, source.CapPriority) {
		for _, o := range source.Priorities {
			if o.ID != "none" && strings.EqualFold(o.ID, result.Priority) && !strings.EqualFold(o.ID, priority) {
				add(change{EnhanceChange: wire.EnhanceChange{ID: "priority", Kind: "priority", Value: o.ID, Old: priority}})
			}
		}
	}
	if manager, ok := tracker.(source.LabelManager); ok && len(result.Labels) > 0 {
		all, err := manager.Labels(vendors.WithUser(ctx), p.Summary.Ref)
		if err != nil {
			return t, err
		}
		id := func(name string) string {
			n := slices.IndexFunc(all, func(o source.StatusOption) bool { return strings.EqualFold(o.Name, name) })
			if n < 0 {
				return ""
			}
			return all[n].ID
		}
		for _, name := range labels {
			if has := id(name); has != "" {
				t.labelIDs = append(t.labelIDs, has)
			}
		}
		for _, name := range result.Labels {
			if found := id(name); found != "" && !slices.Contains(t.labelIDs, found) {
				add(change{EnhanceChange: wire.EnhanceChange{ID: "label:" + name, Kind: "label", Value: name}, labelID: found})
			}
		}
	}
	if len(result.Relations) == 0 {
		return t, nil
	}
	_, relates := tracker.(source.RelationManager)
	waits, err := e.waits()
	if err != nil {
		return t, err
	}
	for _, r := range result.Relations {
		n := slices.IndexFunc(p.Items, func(i source.Item) bool { return strings.EqualFold(i.Key, r.Key) })
		if n < 0 || strings.EqualFold(r.Key, rec.Subject) {
			continue
		}
		other := p.Items[n]
		c := change{EnhanceChange: wire.EnhanceChange{ID: "relation:" + other.Key, Kind: "relation", Value: other.Key,
			Title: other.Title, Reason: r.Reason}, item: other.Ref(p.Summary.Ref)}
		kind := map[string]source.RelationKind{"blocked_by": source.RelBlockedBy, "blocks": source.RelBlocks, "relates_to": source.RelRelatesTo}[r.Kind]
		switch {
		case r.Kind == "duplicate" && t.view.Intake != "":
			c.Kind = "duplicate"
		case r.Kind == "duplicate":
			kind = source.RelRelatesTo // an item has no duplicate action
		}
		if c.Kind == "relation" {
			if kind == "" || !relates {
				continue
			}
			c.Relation = string(kind)
			if !slices.Contains(skip, c.ID) && !waits.add(strings.ToUpper(rec.Subject), strings.ToUpper(other.Key), kind) {
				continue
			}
		}
		add(c)
	}
	return t, nil
}

// blockers holds which item waits for which, by upper-case key.
type blockers map[string][]string

// add takes a new relation of the item me. False: the relation makes a cycle.
func (b blockers) add(me, other string, kind source.RelationKind) bool {
	from, to := me, other
	switch kind {
	case source.RelBlockedBy:
	case source.RelBlocks:
		from, to = other, me
	default:
		return true
	}
	seen, next := map[string]bool{}, []string{to}
	for len(next) > 0 {
		k := next[len(next)-1]
		next = next[:len(next)-1]
		if k == from {
			return false
		}
		if !seen[k] {
			seen[k] = true
			next = append(next, b[k]...)
		}
	}
	b[from] = append(b[from], to)
	return true
}

// waits reads the blockers from the loaded relations of all items.
func (e *Enhance) waits() (blockers, error) {
	projects, err := e.o.Board.Projects()
	if err != nil {
		return nil, err
	}
	out := blockers{}
	for _, p := range projects {
		for _, i := range p.Items {
			key := strings.ToUpper(i.Key)
			relations, _ := e.o.Relations.Of(key)
			for _, r := range relations {
				switch other := strings.ToUpper(r.Item.Key); r.Kind {
				case source.RelBlockedBy:
					out[key] = append(out[key], other)
				case source.RelBlocks:
					out[other] = append(out[other], key)
				}
			}
		}
	}
	return out, nil
}

func (e *Enhance) show(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Target string `json:"target"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	v, err := e.Changes(vendors.WithUser(ctx), in.Target)
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: fmt.Sprintf("Enhance of %s: %s.", v.Target, v.State), Data: v}, nil
}

func (e *Enhance) apply(ctx context.Context, c app.Call) (app.Answer, error) {
	var in ApplyEnhance
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	// The writes can take more than a call waits. They go on.
	return e.o.Board.Finish(ctx, "", func(ctx context.Context) (app.Answer, error) {
		summary, err := e.Apply(vendors.WithUser(ctx), c.Who, in)
		return app.Answer{Summary: summary}, err
	})
}
