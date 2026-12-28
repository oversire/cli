package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
)

type settingsDrafts []event.Draft

func (d *settingsDrafts) Add(_ context.Context, row event.Draft) { *d = append(*d, row) }

// The commands change a real settings book of the daemon.
func TestSettingsCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var rows settingsDrafts
	book, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json"), Machine: "mbp", Rows: &rows, Log: c.log})
	if err != nil {
		t.Fatal(err)
	}
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	acts.Add(webserver.SettingsActions(book)...)
	appDaemon(t, c, acts.Routes()...)
	file := filepath.Join(t.TempDir(), "ci.json")
	if err := os.WriteFile(file, []byte(`{"runsPerRepo":20}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args string
		out  string // a part of the output, or the text of the error
	}{
		{"set agents ci.approve=true startLabel=bot", "Agents settings saved on mbp."},
		{"show agents", `"startLabel": "bot"`},
		{"patch ci --file " + file, "CI settings saved on mbp."},
		{"show ci", `"runsPerRepo": 20`},
		{"set ci nothing=1", "CI has no setting nothing."},
		{"show nothing", "Unknown section."},
		{"set ci", "oversire settings set SECTION KEY=VALUE..."},
	} {
		out.Reset()
		got := ""
		if err := c.dispatch(context.Background(), append([]string{"settings"}, strings.Fields(tc.args)...)); err != nil {
			got = err.Error()
		}
		if got += out.String(); !strings.Contains(got, tc.out) {
			t.Errorf("%s: %s", tc.args, got)
		}
	}
	catalog, err := event.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	for _, row := range rows {
		if p := catalog.Problems(row); len(p) > 0 {
			t.Error(p)
		}
	}
	// A client reads a conflict from the data of the failed call.
	res, err := c.callAction(context.Background(), c.newAppFlags("settings"), "settings.patch",
		map[string]any{"section": "ci", "value": map[string]any{}, "baseHash": "old"})
	if err != nil || res.Status != app.AppCallFailed || string(res.Data) != `{"conflict":true}` {
		t.Errorf("stale hash: %+v %v", res, err)
	}
}

// With no app, the daemon changes the links of a project, and the artifact service of the home takes its target from
// the settings.
func TestProjectSettingsOfTheDaemon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	dir := t.TempDir()
	book, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}, Log: c.log})
	if err != nil {
		t.Fatal(err)
	}
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	acts.Add(webserver.NewProjectActions(book, webserver.ProjectSources{
		Projects: func() []settings.Project { return []settings.Project{{Identifier: "ACME", ID: "p1"}} },
		Accounts: func() []webserver.AccountLabel { return nil },
	}).Actions()...)
	appDaemon(t, c, acts.Routes()...)

	db, err := corestore.Open(context.Background(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := artifact.MoveState(context.Background(), dir, db); err != nil {
		t.Fatal(err)
	}
	comments := artifact.NewCommentStore(db, nil, func(artifact.CommentChange) {})
	host, drafts, err := artifact.NewHost(dir, artifact.HostParts{Comments: comments})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := artifact.NewService(artifact.Deps{DB: db, Root: dir, Machine: "mbp", Store: drafts, Host: host, Comments: comments})
	if err != nil {
		t.Fatal(err)
	}
	store := fleet.NewRoster(filepath.Join(dir, "group.json"), &memSecrets{m: map[string]string{}}, peer.New(http.DefaultClient), nil)
	(&homeSettings{log: c.log, book: book}).shareTargets(svc, fleet.NewSyncer(store, peer.New(http.DefaultClient), nil, nil))

	if err := c.dispatch(context.Background(), []string{"project", "links", "--project", "ACME", "--add", "acme/app"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "GitHub: acme/app") {
		t.Error(out.String())
	}
	if err := c.dispatch(context.Background(), []string{"project", "artifacts", "ACME", "--to", "claude:btd"}); err != nil {
		t.Fatal(err)
	}
	if got := svc.Targets().Projects["ACME"]; got != "claude:btd" {
		t.Errorf("target %q", got)
	}
}
