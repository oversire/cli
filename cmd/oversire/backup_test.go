package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/cli"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/server/servertest"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker"
)

// The commands copy a real ticket store and home store, and restore puts the copy back.
func TestBackupCommand(t *testing.T) {
	o, out := testOptions(t, "")
	c := cli.New(o)
	book, err := settings.Open(settings.Options{Path: o.Paths.Settings(), Machine: "mbp", Rows: servertest.NoRows{}, Log: o.Log})
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	dbs, err := openDataFiles(t.Context(), data, o.Paths.Dir, o.Log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbs.close() })
	write := func(ops ...tracker.Op) []tracker.Result {
		t.Helper()
		res, err := dbs.tickets.Apply(t.Context(), tracker.Batch{Ops: ops})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	project := write(tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: "ABC", Name: "ABC"}})[0].ID
	item := tracker.CreateItem{Project: project, ItemDraft: tracker.ItemDraft{Title: "one"}}
	write(item)
	// pins gives the collection of the home store of one daemon start.
	pins := func(db *corestore.DB) fleet.Collection[json.RawMessage] {
		return fleet.NewCollection[json.RawMessage](fleet.NewRecords(db, webserver.RecordShapes(), nil), "pins",
			func() string { return "mbp" })
	}
	pin := func(id string) {
		t.Helper()
		if err := pins(dbs.core).Put(id, json.RawMessage(`{"id":"`+id+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	pin("before")
	if err := dbs.core.Docs("tracker.unsent").Put(t.Context(), "1", map[string]string{"id": "1"}); err != nil {
		t.Fatal(err)
	}
	backups := openBackup(data, "mbp", dbs.core, dbs.tickets.HasItems, book.Now, o.Log)
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: o.Log})
	acts.Add(webserver.SettingsActions(book)...)
	acts.Add(backupActions(backups)...)
	servertest.Serve(t, o.Paths, o.Log, nil, acts.Routes()...)
	cfg, _, err := o.Paths.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = data
	if err := o.Paths.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	folder, name := t.TempDir(), ""
	run := func(args, want string) {
		t.Helper()
		out.Reset()
		got := ""
		if err := c.Dispatch(context.Background(), append([]string{"backup"}, strings.Fields(args)...)); err != nil {
			got = err.Error()
		}
		if got += out.String(); !strings.Contains(got, want) {
			t.Fatalf("%s: %q, want %q", args, got, want)
		}
	}
	const agent = " --harness claude --session s1"
	run("folder", "No backup folder is set.")
	run("status", "No backup folder is set.")
	run("now", "no folder is set.")
	run("folder "+folder+agent, "An agent cannot change the backup settings.")
	run("folder relative", "The value of Backup is not valid.")
	run("folder "+folder, "Backup settings saved on mbp.")
	run("folder", folder)
	run("now", "Backup made: ")
	list, err := backups.List(t.Context())
	if err != nil || len(list) != 1 || list[0].Counts["items"] != 1 || list[0].Counts["projects"] != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	name = list[0].Name
	run("ls", name)
	run("check", "The backup is good: "+name)
	run("check 2000-01-01T00-00-00", "there is no copy with this name")
	run("status", "Folder: "+folder+". Last good copy: ")
	run("status --json", `"items": 1`)

	write(item)
	pin("after")
	run("restore "+name+agent, "An agent cannot run oversire backup restore.")
	run("restore "+name, "the daemon runs.")
	if err := dbs.close(); err != nil {
		t.Fatal(err)
	}
	run("restore "+name, "Restored "+name+", 1 items")
	if !strings.Contains(out.String(), filepath.Join(data, "core.db.before-")) {
		t.Errorf("output %q", out.String())
	}
	after, _, err := tracker.ReadCopy(t.Context(), filepath.Join(data, "core.db"))
	if err != nil || after["items"] != 1 {
		t.Errorf("%v %v", after, err)
	}
	restored, err := openDataFiles(t.Context(), data, o.Paths.Dir, o.Log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restored.close() }()
	if all, err := pins(restored.core).All(); err != nil || len(all) != 1 || all["before"] == nil {
		t.Errorf("pins %v %v", all, err)
	}
	// An old change can overwrite newer data at its tracker.
	if all, err := restored.core.Docs("tracker.unsent").All(t.Context()); err != nil || len(all) != 0 {
		t.Errorf("unsent changes %v %v", all, err)
	}
}
