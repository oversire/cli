package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// openWork makes the board of the loaded work, the relations of its items in the folder data, and the actions that
// read and change them (OVERSIRE-1259, 1264).
func openWork(o work.Options, data string, signals func() work.Signals) (*work.Board, *work.Relations, []action.Spec) {
	b := work.NewBoard(o)
	rel := work.NewRelations(b, filepath.Join(data, "relations.json"))
	return b, rel, slices.Concat(work.NewReads(b).Actions(), work.NewEpicReads(b, rel, signals).Actions(), work.NewItemWrites(b, rel).Actions())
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
