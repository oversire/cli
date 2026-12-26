package work

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// storeTracker is what the actions of a batch need from a tracker that writes a batch in one step.
type storeTracker interface {
	provider.Tracker
	provider.BatchWriter
	provider.MemberLister
	provider.SelfAssigner
	provider.LabelManager
	provider.RelationManager
	provider.LinkManager
	provider.AttachmentUploader
	provider.ItemKeyResolver
	provider.EpicTracker
	provider.EpicUpdater
	provider.IntakeTriager
	provider.IntakeCreator
}

// recorder is the tracker of a draft. It reads from the real tracker, and it keeps each write as an operation. A new
// thing has the id and the key "@name" until the operations run.
type recorder struct {
	storeTracker
	d      *Board // the draft
	call   int
	as     string // the name of the thing that the call makes
	ops    []provider.Op
	labels map[string][]string                // by item id, the labels after the operations
	made   map[string][]provider.StatusOption // by project id, the new labels
}

func newRecorder(t storeTracker) *recorder {
	return &recorder{storeTracker: t, labels: map[string][]string{}, made: map[string][]provider.StatusOption{}}
}

// Atomic gives run a tracker that makes all writes of run in one step, or none of them when run or the step fails.
// follow runs a function after the writes. A tracker with no BatchWriter makes each write at once: run gets t.
func Atomic(ctx context.Context, t provider.Tracker, run func(t provider.Tracker, follow func(func())) error) error {
	s, ok := t.(storeTracker)
	if !ok {
		return run(t, atOnce)
	}
	r := newRecorder(s)
	var later []func()
	if err := run(r, func(f func()) { later = append(later, f) }); err != nil {
		return err
	}
	if len(r.ops) > 0 {
		if _, _, err := s.Apply(ctx, provider.Batch{Ops: r.ops}); err != nil {
			return err
		}
	}
	for _, f := range later {
		f()
	}
	return nil
}

func atOnce(f func()) { f() }

// draft gives a board for the plan of a batch. It reads from b, a change of it stays in it, and its tracker of the
// account of t records the writes.
func (b *Board) draft(t storeTracker) (*Board, *recorder) {
	r := newRecorder(t)
	o := b.o
	o.Vendors = draftVendors{b.o.Vendors, r}
	o.Refresh = func(context.Context, wire.VendorRefresh) (wire.VendorRefreshAnswer, error) {
		return wire.VendorRefreshAnswer{}, nil
	}
	r.d = NewBoard(o)
	r.d.base = b
	return r.d, r
}

type draftVendors struct {
	Vendors
	r *recorder
}

// Provider gives no other account: a write of a draft must not go out.
func (v draftVendors) Provider(_ context.Context, id wire.AccountID) (provider.Provider, error) {
	if id != v.r.Account() {
		return nil, errors.New("A batch writes to one tracker account.")
	}
	return v.r, nil
}

// noFolders is the binder of a draft: the batch sets the folders after its operations ran.
type noFolders struct{}

func (noFolders) Bind(context.Context, server.Who, binding.Subject, binding.Request, string) (wire.WorktreeBinding, error) {
	return wire.WorktreeBinding{}, nil
}

func (noFolders) Ensure(context.Context, server.Who, binding.Subject, string) (wire.WorktreeBinding, error) {
	return wire.WorktreeBinding{}, nil
}

func (r *recorder) add(op provider.Op) {
	op.Call = r.call
	r.ops = append(r.ops, op)
}

func isMade(id string) bool { return strings.HasPrefix(id, "@") }

// Apply keeps the operations of a step inside the draft, for example those of Atomic.
func (r *recorder) Apply(_ context.Context, b provider.Batch) ([]provider.OpResult, bool, error) {
	for _, op := range b.Ops {
		r.add(op)
	}
	return make([]provider.OpResult, len(b.Ops)), false, nil
}

func (r *recorder) Create(_ context.Context, p wire.ProjectRef, d provider.ItemDraft) (wire.ItemRef, error) {
	ref := wire.ItemRef{Project: p, ID: "@" + r.as, Key: "@" + r.as}
	r.add(provider.Op{As: r.as, Project: p, Create: &d})
	r.labels[ref.ID] = d.Labels
	return ref, nil
}

func (r *recorder) Update(ctx context.Context, i wire.ItemRef, patch wire.ItemPatch) error {
	r.add(provider.Op{Item: i, Patch: &patch, Cause: provider.CauseOf(ctx)})
	if patch.Labels != nil {
		r.labels[i.ID] = patch.Labels
	}
	return nil
}

func (r *recorder) AssignMe(_ context.Context, i wire.ItemRef) error {
	r.add(provider.Op{Item: i, AssignMe: true})
	return nil
}

func (r *recorder) Comment(_ context.Context, i wire.ItemRef, markdown string) error {
	r.add(provider.Op{Item: i, Comment: &markdown})
	return nil
}

func (r *recorder) Relate(_ context.Context, i wire.ItemRef, p wire.RelationPatch) error {
	r.add(provider.Op{Item: i, Relate: &p})
	return nil
}

func (r *recorder) AddLink(_ context.Context, i wire.ItemRef, url, title string) error {
	r.add(provider.Op{Item: i, Link: &provider.LinkDraft{URL: url, Title: title}})
	return nil
}

func (r *recorder) Attach(_ context.Context, i wire.ItemRef, f provider.Upload) (string, error) {
	r.add(provider.Op{Item: i, File: &provider.FileDraft{Upload: f}})
	return "", nil
}

func (r *recorder) SetEpic(_ context.Context, i wire.ItemRef, epicID string) error {
	r.add(provider.Op{Item: i, SetEpic: true, Epic: provider.Epic{ID: epicID}})
	return nil
}

func (r *recorder) CreateEpic(_ context.Context, p wire.ProjectRef, d provider.EpicDraft) (provider.Epic, error) {
	r.add(provider.Op{As: r.as, Project: p, CreateEpic: &d})
	e := provider.Epic{ID: "@" + r.as, Project: p, Title: d.Title, State: d.State}
	if e.State == "" {
		e.State = provider.EpicPlanned
	}
	return e, nil
}

func (r *recorder) UpdateEpic(ctx context.Context, e provider.Epic, patch provider.EpicPatch) (provider.Epic, error) {
	r.add(provider.Op{Epic: e, EditEpic: &patch, Cause: provider.CauseOf(ctx)})
	if patch.Title != nil {
		e.Title = *patch.Title
	}
	if patch.State != nil {
		e.State = *patch.State
	}
	return e, nil
}

func (r *recorder) PostEpicUpdate(_ context.Context, e provider.Epic, h provider.EpicHealth, markdown string) error {
	r.add(provider.Op{Epic: e, Post: &provider.EpicPost{Health: h, Body: markdown}})
	return nil
}

func (r *recorder) Labels(ctx context.Context, p wire.ProjectRef) ([]provider.StatusOption, error) {
	all, err := r.storeTracker.Labels(ctx, p)
	return slices.Concat(all, r.made[p.ID]), err
}

func (r *recorder) ItemLabelIDs(ctx context.Context, i wire.ItemRef) ([]string, error) {
	if ids, ok := r.labels[i.ID]; ok || isMade(i.ID) {
		return ids, nil
	}
	return r.storeTracker.ItemLabelIDs(ctx, i)
}

func (r *recorder) CreateLabel(_ context.Context, p wire.ProjectRef, name, color string) (string, error) {
	as := "label:" + strconv.Itoa(len(r.ops))
	r.add(provider.Op{As: as, Project: p, CreateLabel: &provider.LabelDraft{Name: name, Color: color}})
	r.made[p.ID] = append(r.made[p.ID], provider.StatusOption{ID: "@" + as, Name: name})
	return "@" + as, nil
}

func (r *recorder) CreateIntake(_ context.Context, p wire.ProjectRef, d provider.ItemDraft) (wire.ItemRef, provider.IntakeItem, error) {
	ref := wire.ItemRef{Project: p, ID: "@" + r.as, Key: "@" + r.as}
	r.add(provider.Op{As: r.as, Project: p, CreateIntake: &d})
	entry := provider.IntakeItem{ID: ref.ID, WorkItemID: ref.ID, Name: d.Title, Priority: d.Priority, Status: provider.IntakePending}
	r.d.showIntake(p, entry)
	return ref, entry, nil
}

func (r *recorder) IntakeDetail(ctx context.Context, p wire.ProjectRef, i provider.IntakeItem) (provider.IntakeDetail, error) {
	var d provider.IntakeDetail
	var err error
	if !isMade(i.WorkItemID) {
		d, err = r.storeTracker.IntakeDetail(ctx, p, i)
	}
	if ids, ok := r.labels[i.WorkItemID]; ok {
		d.Labels = ids
	}
	return d, err
}

// Triage takes an update as the change of its item. An accepted item is an item of the draft then.
func (r *recorder) Triage(ctx context.Context, p wire.ProjectRef, i provider.IntakeItem, a provider.IntakeAction) error {
	item := wire.ItemRef{Project: p, ID: i.WorkItemID}
	if a.Kind == "update" {
		if !emptyPatch(a.Patch) {
			if err := r.Update(ctx, item, a.Patch); err != nil {
				return err
			}
		}
		if len(a.Relations) > 0 {
			return r.Relate(ctx, item, wire.RelationPatch{Add: a.Relations})
		}
		return nil
	}
	r.add(provider.Op{Item: item, Intake: i, Triage: &a})
	if a.Kind != "accept" || r.d == nil {
		return nil
	}
	key := i.WorkItemID
	if !isMade(key) {
		s, _ := r.d.snapshot(p.StoreKey())
		key = r.d.intakeKey(Snap{ProjectSnapshot: s}, i.WorkItemID)
	}
	r.d.ShowItem(p, provider.Item{ID: i.WorkItemID, Key: key, Title: i.Name, Fields: map[string]string{}, Labels: r.labels[i.WorkItemID]})
	return nil
}
