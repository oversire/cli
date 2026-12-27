package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"

	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider/providertest"
)

type oneTracker struct{ p vendors.Adapter }

func (v oneTracker) Provider(context.Context, vendors.AccountID) (vendors.Adapter, error) {
	return v.p, nil
}
func (oneTracker) Name(string) string          { return "Fake" }
func (oneTracker) Emitted(string, string) bool { return false }

// Send makes the launcher of the step test a launcher of Groom.
func (*bookLauncher) Send(context.Context, string, runtime.Order, session.SendPayload) error {
	return nil
}

type groomRuntimes struct{ onePicker }

func (groomRuntimes) Get(string) (runtime.Runtime, bool) { return nil, false }

type noQuestions struct{}

func (noQuestions) Open() []session.DaemonQuestion { return nil }

// The commands run on the Groom of a real daemon.
func TestGroomCommands(t *testing.T) {
	c, out, _ := testCLI(t, `[{"kind":"done","keys":["FAKE-2"],"reason":"r"}]`)
	ctx, dir := t.Context(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	f := providertest.NewFakeTracker()
	now := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC) // the time of the first changes of the fake
	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	must(err)
	t.Cleanup(func() { m.Close() })
	oplog, err := fleet.Open(filepath.Join(dir, "store.db"), webserver.RecordShapes(), time.Now)
	must(err)
	t.Cleanup(func() { oplog.Close() })
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	must(err)
	book := docs.New(docs.Config{DB: m})
	must(set.EditProject(ctx, event.Actor{Type: event.ActorHuman}, "FAKE", func(project, _ map[string]any) ([]string, error) {
		project["orcaRoot"] = dir
		return []string{"orcaRoot"}, nil
	}))
	board := work.NewBoard(work.Options{Docs: book, Vendors: oneTracker{f}, Settings: set, Store: oplog, Machine: func() string { return "mbp" },
		Refresh: func(context.Context, vendors.VendorRefresh) (vendors.VendorRefreshAnswer, error) {
			return vendors.VendorRefreshAnswer{}, nil
		}})
	projects, err := f.Projects(ctx)
	must(err)
	items, err := f.Items(ctx, projects[0].Ref, time.Time{}, 100)
	must(err)
	statuses, err := f.Statuses(ctx, projects[0].Ref)
	must(err)
	must(book.PutProject(ctx, poll.TrackerRead{Summary: projects[0], StatusOptions: statuses, Items: items, Intake: []source.IntakeItem{}, FetchedAt: now}, nil))
	journal := groom.NewJournal(filepath.Join(dir, "groom"), automation.NewAdopter("", ""), func() time.Time { return now })
	reviews := ai.NewOutputs(fleet.NewCollection[ai.AIOutput](oplog, "ai-outputs", func() string { return "mbp" }), time.Now)
	grooms := groom.New(board, journal, reviews)
	held := session.NewBook("mbp", "", nil, nil)
	launcher := &bookLauncher{book: held}
	runs := groom.NewRuns(groom.RunOptions{Writes: grooms, Board: board, Settings: set, Launch: launcher, Runtimes: groomRuntimes{},
		Agents: agents.NewCatalog(oplog, nil, nil, func() string { return "mbp" }, nil), Sessions: held, Questions: noQuestions{},
		Reviews: reviews, Files: filepath.Join(dir, "files"), Busy: func(context.Context, string) bool { return false },
		Owns: func() bool { return true }, Now: time.Now, Log: c.log})
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	acts.Add(grooms.Actions()...)
	acts.Add(runs.Actions()...)
	app := appDaemon(t, c, acts.Routes()...)

	// The Groom page applies one line. Later the user changes the item.
	_, err = acts.Run(ctx, "groom.apply", webserver.Call{Who: event.Actor{Type: event.ActorHuman},
		Args: json.RawMessage(`{"project":"FAKE","lines":[{"kind":"done","keys":["FAKE-2"],"reason":"r"}]}`)})
	must(err)
	ref, err := f.ItemByKey(ctx, "FAKE-2")
	must(err)
	title := "later"
	other, err := f.ItemByKey(ctx, "FAKE-1")
	must(err)
	for range 130 { // each change of the fake takes one second
		must(f.Update(ctx, other, source.ItemPatch{Title: &title}))
	}
	must(f.Update(ctx, ref, source.ItemPatch{Title: &title}))

	// The agent of the start ends its turn with a result.
	end := func() {
		done, rt, text := session.PhaseDone, agent.RuntimeOversire, "```oversire-result\n{\"proposals\":[]}\n```"
		held.Apply(session.Patch{ID: "s1", Source: session.FromWire, Runtime: &rt, State: &done, LastMessage: &text})
		runs.Check(ctx)
	}
	at := now.Local().Format("2006-01-02 15:04")
	for _, tc := range []struct{ args, out string }{
		{"last", "FAKE has a Groom to undo.\nFAKE: " + at + "\n"},
		{"last fake", "FAKE has a Groom to undo.\nFAKE: " + at + "\nChanged after Groom: FAKE-2\n"},
		{"undo fake", "Undo put back 0 items in FAKE.\nChanged after Groom, so not put back: FAKE-2\n"},
		{"last", "No Groom to undo.\n"},
		{"start fake --no-stale", "Groom starts for FAKE. It reads "},
		{"last", "No Groom to undo. FAKE has a review that waits.\nFAKE: a review waits ("},
		{"show", "FAKE\tready\n"},
		{"show fake", "Scope: 0 intake, 0 backlog. Most items of one run: 200.\nSession: s1\n"},
		{"start fake --dry-run", "Scope: 0 intake, 0 backlog."},
		{"ask-again fake", "Groom of FAKE checks its lines again."},
		{"undo FAKE", "No Groom to undo in FAKE."},
		{"", "oversire groom undo <PROJECT>"},
		{"undo", "give --project"},
		{"frob", `unknown groom command "frob"`},
		{"apply fake", "give --lines"},
		{"apply fake --lines -", "Groom wrote 1 of 1 lines in FAKE."},
	} {
		if strings.HasPrefix(tc.out, "No Groom to undo. FAKE has a review") {
			end()
		}
		out.Reset()
		got := ""
		if err := c.dispatch(ctx, append([]string{"groom"}, strings.Fields(tc.args)...)); err != nil {
			got = err.Error()
		}
		if got = out.String() + got; !strings.Contains(got, tc.out) {
			t.Errorf("groom %s: %q", tc.args, got)
		}
	}
	res, err := acts.Command(ctx, event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}, "groom.apply", coreapp.ActionRequest{Args: json.RawMessage(`{"project":"FAKE","lines":[]}`), Agent: "claude"})
	must(err)
	if res.Summary != "An agent cannot run groom.apply. Ask the user to run it." {
		t.Errorf("an agent: %q", res.Summary)
	}
	if app.count() != 0 {
		t.Error("the app got a call")
	}
}
