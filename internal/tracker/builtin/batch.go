package builtin

import (
	"bytes"
	"context"
	"errors"

	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

func (a *adapter) Apply(ctx context.Context, b source.Batch) ([]source.OpResult, bool, error) {
	in := tracker.Batch{Caller: b.Caller, ID: b.ID, Hash: b.Hash, DryRun: b.DryRun, Agent: source.AgentOf(ctx)}
	for i, op := range b.Ops {
		change, err := a.change(ctx, op)
		if err != nil {
			return nil, false, &source.OpError{Index: i, Err: failure(err)}
		}
		in.Ops, in.Calls = append(in.Ops, change), append(in.Calls, op.Call)
	}
	results, err := a.s.Apply(ctx, in)
	var stopped *tracker.OpError
	switch {
	case errors.As(err, &stopped):
		return nil, false, &source.OpError{Index: stopped.Index, Err: failure(stopped.Err)}
	case err != nil:
		return nil, false, failure(err)
	}
	out := []source.OpResult{}
	for _, r := range results {
		res := source.OpResult{Call: r.Call, Epic: r.Epic, Revision: r.Revision}
		if r.Epic == "" {
			res.Ref = a.ref(r.Project, r.ID, r.Key)
		} else {
			res.Ref = vendors.ItemRef{Project: a.projectRef(r.Project, "")}
		}
		out = append(out, res)
	}
	return out, len(results) > 0 && results[0].Replayed, nil
}

// change is the store operation of one operation of a batch.
func (a *adapter) change(ctx context.Context, op source.Op) (tracker.Op, error) {
	item := op.Item.ID
	switch {
	case op.Create != nil:
		return tracker.CreateItem{Project: op.Project.ID, As: op.As, ItemDraft: draft(*op.Create)}, nil
	case op.CreateIntake != nil:
		return tracker.CreateIntake{Project: op.Project.ID, As: op.As, ItemDraft: draft(*op.CreateIntake)}, nil
	case op.Patch != nil:
		return tracker.EditItem{Item: item, ItemPatch: itemPatch(*op.Patch, op.Cause)}, nil
	case op.AssignMe:
		return tracker.AssignMe{Item: item}, nil
	case op.Comment != nil:
		return tracker.AddComment{Item: item, Body: *op.Comment}, nil
	case op.Relate != nil:
		return relate(item, *op.Relate), nil
	case op.Link != nil:
		return tracker.AddLink{Item: item, URL: op.Link.URL, Title: op.Link.Title}, nil
	case op.File != nil:
		sha := op.File.SHA256
		if sha == "" {
			var err error
			if sha, _, err = a.s.PutBytes(ctx, bytes.NewReader(op.File.Data)); err != nil {
				return nil, err
			}
		}
		return tracker.AddFile{Item: item, Name: op.File.Name, Mime: op.File.MimeType, SHA256: sha}, nil
	case op.SetEpic:
		return tracker.SetEpic{Item: item, Epic: op.Epic.ID}, nil
	case op.Triage != nil && op.Triage.Kind != "update":
		return tracker.Triage{Item: op.Intake.WorkItemID, TriageAction: triageAction(*op.Triage)}, nil
	}
	return projectChange(op)
}

// projectChange is change for an operation on an epic or on a project.
func projectChange(op source.Op) (tracker.Op, error) {
	switch {
	case op.CreateEpic != nil:
		return tracker.CreateEpic{Project: op.Project.ID, As: op.As, EpicDraft: epicDraft(*op.CreateEpic)}, nil
	case op.EditEpic != nil:
		return tracker.EditEpic{Epic: op.Epic.ID, EpicPatch: epicPatch(*op.EditEpic, op.Cause)}, nil
	case op.Post != nil:
		return tracker.PostUpdate{Epic: op.Epic.ID, Health: string(op.Post.Health), Body: op.Post.Body}, nil
	case op.CreateLabel != nil:
		return tracker.AddLabel{Project: op.Project.ID, As: op.As, Name: op.CreateLabel.Name, Color: op.CreateLabel.Color}, nil
	}
	return nil, errors.New("the operation has no change that a batch can do")
}
