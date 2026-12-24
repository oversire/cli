package main

import (
	"context"
	"slices"

	"github.com/oversire/cli/aijobs"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/review"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// catchUps wires the catch-up of the items: the rows, the bases that are not pushed, the status and the AI.
func catchUps(board *work.Board, rows *events.Store, reviews *review.Engine, status *aijobs.Status, jobs aijobs.Options) *work.CatchUps {
	return work.NewCatchUps(board, work.CatchUpDeps{Rows: rows.Query, AI: jobs.AI, Outputs: jobs.Out,
		NotPushed: func(ctx context.Context) []wire.NotPushed {
			// The plan reviews are a short list: the code reviews are not read for this.
			page, err := reviews.List(ctx, wire.ReviewPlan, review.Fold{})
			if err != nil {
				return nil
			}
			return page.NotPushed
		},
		Status: func(key string) *wire.CatchStatus {
			records := status.Records()
			i := slices.IndexFunc(records, func(r aijobs.Record) bool { return r.Key == key })
			if i < 0 {
				return nil
			}
			r := records[i]
			steps := []wire.CatchStep{}
			for _, s := range r.Reply.NeedsYou {
				steps = append(steps, wire.CatchStep{Text: s.Text, Kind: s.Kind})
			}
			return &wire.CatchStatus{State: r.Reply.State, Headline: r.Reply.Headline, Steps: steps, At: r.At, ByAI: r.ByAI, Handled: r.Handled}
		}})
}
