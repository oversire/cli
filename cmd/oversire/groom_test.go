package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/groom"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

type oneTracker struct{ p provider.Provider }

func (v oneTracker) Provider(context.Context, wire.AccountID) (provider.Provider, error) {
	return v.p, nil
}
func (oneTracker) Name(string) string { return "Fake" }

// The commands run on the Groom of a real daemon.
func TestGroomCommands(t *testing.T) {
	c, out, _ := testCLI(t, "")
	ctx, dir := t.Context(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	f := providertest.NewFakeTracker()
	now := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC) // the time of the first changes of the fake
	m, err := mirror.Open(filepath.Join(dir, "mirror.db"), nil)
	must(err)
	t.Cleanup(func() { m.Close() })
	oplog, err := store.Open(filepath.Join(dir, "store.db"), time.Now)
	must(err)
	t.Cleanup(func() { oplog.Close() })
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	must(err)
	book := docs.New(docs.Config{Store: m})
	board := work.NewBoard(work.Options{Docs: book, Vendors: oneTracker{f}, Settings: set, Machine: func() string { return "mbp" },
		Refresh: func(context.Context, wire.VendorRefresh) (wire.VendorRefreshAnswer, error) {
			return wire.VendorRefreshAnswer{}, nil
		}})
	projects, err := f.Projects(ctx)
	must(err)
	items, err := f.Items(ctx, projects[0].Ref, time.Time{}, 100)
	must(err)
	statuses, err := f.Statuses(ctx, projects[0].Ref)
	must(err)
	must(book.PutProject(ctx, poll.TrackerRead{Summary: projects[0], StatusOptions: statuses, Items: items, Intake: []provider.IntakeItem{}, FetchedAt: now}, nil))
	journal := groom.NewJournal(filepath.Join(dir, "groom"), store.NewAdopter("", ""), func() time.Time { return now })
	grooms := groom.New(board, journal, ai.NewOutputs(store.NewCollection[wire.AIOutput](oplog, "ai-outputs", func() string { return "mbp" }), time.Now))
	acts := action.NewBook(action.Options{Machine: "mbp", Log: c.log})
	acts.Add(grooms.Actions()...)
	app := appDaemon(t, c, acts.Routes()...)

	// The Groom page applies one line. Later the user changes the item.
	_, err = acts.Run(ctx, "groom.apply", action.Call{Who: server.Who{Type: wire.ActorHuman}, Door: action.DoorApp,
		Args: json.RawMessage(`{"project":"FAKE","lines":[{"kind":"done","keys":["FAKE-2"],"reason":"r"}]}`)})
	must(err)
	ref, err := f.ItemByKey(ctx, "FAKE-2")
	must(err)
	title := "later"
	other, err := f.ItemByKey(ctx, "FAKE-1")
	must(err)
	for range 130 { // each change of the fake takes one second
		must(f.Update(ctx, other, wire.ItemPatch{Title: &title}))
	}
	must(f.Update(ctx, ref, wire.ItemPatch{Title: &title}))

	at := now.Local().Format("2006-01-02 15:04")
	for _, tc := range []struct{ args, out string }{
		{"last", "FAKE has a Groom to undo.\nFAKE: " + at + "\n"},
		{"last fake", "FAKE has a Groom to undo.\nFAKE: " + at + "\nChanged after Groom: FAKE-2\n"},
		{"undo fake", "Undo put back 0 items in FAKE.\nChanged after Groom, so not put back: FAKE-2\n"},
		{"last", "No Groom to undo.\n"},
		{"undo FAKE", "No Groom to undo in FAKE."},
		{"", "oversire groom undo <PROJECT>"},
		{"undo", "give --project"},
		{"frob", `unknown groom command "frob"`},
	} {
		out.Reset()
		got := ""
		if err := c.dispatch(ctx, append([]string{"groom"}, strings.Fields(tc.args)...)); err != nil {
			got = err.Error()
		}
		if got = out.String() + got; !strings.Contains(got, tc.out) {
			t.Errorf("groom %s: %q", tc.args, got)
		}
	}
	if app.count() != 0 {
		t.Error("the app got a call")
	}
}
