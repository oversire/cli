package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/binding"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/launch"
	"github.com/oversire/cli/questions"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/verify/finding"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// contextWait is the most time that work.context waits for the other machines.
const contextWait = 15 * time.Second

// openWork makes the board of the loaded work, the relations of its items in the folder data, and the actions that
// read and change them (OVERSIRE-1259, 1264, 1266).
func openWork(o work.Options, data string, signals func() work.Signals, bindings *binding.Index, receipts work.Receipts) (*work.Board, *work.Relations, *binding.Binder, []action.Spec) {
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
	writes := work.Writes{Items: work.NewItemWrites(b, rel), Epics: work.NewEpicWrites(b), Intake: work.NewIntakeWrites(b, binder),
		Creates: work.NewCreates(b, binder)}
	return b, rel, binder, slices.Concat(work.NewReads(b, rel).Actions(), work.NewEpicReads(b, rel, signals).Actions(), writes.Items.Actions(),
		writes.Creates.Actions(), writes.Epics.Actions(), work.NewProjectWrites(b).Actions(), writes.Intake.Actions(),
		work.NewBatches(b, writes, receipts).Actions())
}

// planningRuns gives the items with an open run of the Plan runbook of the project: the map marks them.
func planningRuns(runs *runbook.Runs, books *runbook.Definitions) func(context.Context, string) map[string]bool {
	return func(ctx context.Context, project string) map[string]bool {
		out := map[string]bool{}
		plan, ok := books.Plan(project)
		for _, r := range runs.All(ctx).Runs {
			if ok && r.State.Open() && r.Runbook.ID == plan.ID {
				out[r.Item.Key] = true
			}
		}
		return out
	}
}

// itemContext makes work.context. The sessions and the questions of an item come from all machines.
func itemContext(o work.ContextOptions, starts *launch.Desk, asked *questions.Board, keyOf func(wire.DaemonSession) string,
	places *events.Resolver, members *group.Store) *work.Context {
	o.Sessions = func(key string) (out []work.SessionFact) {
		ctx, cancel := context.WithTimeout(context.Background(), contextWait)
		defer cancel()
		here := members.Self().Machine
		for _, m := range starts.All(ctx) {
			for _, s := range m.Sessions {
				if !strings.EqualFold(cmp.Or(keyOf(s), places.Item(events.Hint{Branch: s.Branch})), key) {
					continue
				}
				state := string(s.State)
				if s.Reason == wire.ReasonQuestion {
					state = "needsInput"
				}
				out = append(out, work.SessionFact{Machine: m.Machine, Local: strings.EqualFold(m.Machine, here), Agent: s.Harness,
					State: state, Since: s.StateSince.UTC().Format(time.RFC3339), Repo: s.Repo, Branch: s.Branch, Workspace: s.Workspace,
					Message: s.LastMessage})
			}
		}
		slices.SortStableFunc(out, func(a, b work.SessionFact) int {
			if a.Local != b.Local {
				if a.Local {
					return -1
				}
				return 1
			}
			return strings.Compare(a.Machine, b.Machine)
		})
		return out
	}
	o.Questions = func(key string) []work.QuestionFact {
		ctx, cancel := context.WithTimeout(context.Background(), contextWait)
		defer cancel()
		return asked.Of(ctx, key)
	}
	return work.NewContext(o)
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
func ticketLink(acts *action.Book, machine string) func(ctx context.Context, agent, key, url, title string) error {
	return func(ctx context.Context, agent, key, url, title string) error {
		args, err := json.Marshal(map[string]string{"key": key, "url": url, "title": title})
		if err != nil {
			return err
		}
		res, err := acts.Command(ctx, server.Who{Type: wire.ActorHuman, Via: "cli", Machine: machine}, "item.link", wire.ActionRequest{Args: args, Agent: agent})
		switch {
		case err != nil:
			return err
		case res.Status != wire.AppCallOK:
			return errors.New(res.Summary)
		}
		return nil
	}
}

// findingFixer gives the Fixer of the findings: the item through the item create, the run through the runbook start.
func findingFixer(o finding.FixOptions, acts *action.Book, creates *work.Creates, starter *runbook.Starter, books *runbook.Definitions) *finding.Fixer {
	o.Runbook = func(id string) error {
		_, err := books.Find(id)
		return err
	}
	o.Review = func(ctx context.Context, who server.Who, project string) string {
		args, err := json.Marshal(map[string]string{"project": project})
		if err != nil {
			return ""
		}
		a, err := acts.Run(ctx, "project.review", action.Call{Who: who, Args: args})
		if err != nil {
			return ""
		}
		return a.Summary
	}
	o.Create = func(ctx context.Context, who server.Who, project, title, body string, labels []string) (string, error) {
		made, err := creates.Create(ctx, who, work.NewItem{Project: project, Title: title, Body: body, Labels: creates.Known(ctx, project, labels)})
		return made.Ref.Key, err
	}
	o.Start = func(ctx context.Context, who server.Who, key, book string) (string, error) {
		run, err := starter.Start(ctx, who, key, runbook.RunAsk{Runbook: book})
		return string(run.ID), err
	}
	return finding.NewFixer(o)
}
