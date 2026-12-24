package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/binding"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// openWork makes the board of the loaded work, the relations of its items in the folder data, and the actions that
// read and change them (OVERSIRE-1259, 1264, 1266).
func openWork(o work.Options, data string, signals func() work.Signals, bindings *binding.Index) (*work.Board, *work.Relations, *binding.Binder, []action.Spec) {
	b := work.NewBoard(o)
	rel := work.NewRelations(b, filepath.Join(data, "relations.json"))
	binder := binding.NewBinder(binding.Options{Index: bindings, Settings: o.Settings, Now: time.Now,
		Item: func(key string) (binding.Subject, bool) {
			it, err := b.Item(key)
			return it.Subject(), err == nil
		},
		Records: store.NewCollection[wire.WorktreeBinding](o.Store, wire.CollectionWorktreeBindings, o.Machine),
		Rows: func(ctx context.Context, who server.Who, row wire.EventDraft) error {
			b.Wrote(ctx, who, "worktree", &row, wire.VendorRefresh{})
			return nil
		}})
	return b, rel, binder, slices.Concat(work.NewReads(b).Actions(), work.NewEpicReads(b, rel, signals).Actions(), work.NewItemWrites(b, rel).Actions(),
		work.NewCreates(b, binder).Actions(), work.NewEpicWrites(b).Actions(), work.NewProjectWrites(b).Actions(), work.NewIntakeWrites(b, binder).Actions())
}

// followBindings puts the store ops on the index of the bindings. A change of a binding calls changed, the sender of
// the bindings page.
func followBindings(x *binding.Index, changed func()) func([]wire.StoreOp) {
	return func(ops []wire.StoreOp) {
		x.Apply(ops)
		if slices.ContainsFunc(ops, func(o wire.StoreOp) bool { return o.Collection == wire.CollectionWorktreeBindings }) {
			changed()
		}
	}
}

// ticketLink adds the link of an artifact with item.link. The book runs it at home.
func ticketLink(acts *action.Book) func(ctx context.Context, agent, key, url, title string) error {
	return func(ctx context.Context, agent, key, url, title string) error {
		args, err := json.Marshal(map[string]string{"key": key, "url": url, "title": title})
		if err != nil {
			return err
		}
		res, handled, err := acts.Take(ctx, wire.AppCall{ID: "a-" + wire.RandomHex(8), Action: "item.link", Args: args, Agent: agent})
		switch {
		case err != nil:
			return err
		case !handled:
			return errors.New("the daemon does not run the actions yet")
		case res.Status != wire.AppCallOK:
			return errors.New(res.Summary)
		}
		return nil
	}
}
