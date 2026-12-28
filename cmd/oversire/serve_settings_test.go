package main

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/cli"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/server/servertest"
	"github.com/oversire/cli/internal/settings"
)

// With no app, the daemon changes the links of a project, and the artifact service of the home takes its target from
// the settings.
func TestProjectSettingsOfTheDaemon(t *testing.T) {
	o, out := testOptions(t, "")
	c := cli.New(o)
	dir := t.TempDir()
	book, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: servertest.NoRows{}, Log: o.Log})
	if err != nil {
		t.Fatal(err)
	}
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: o.Log})
	acts.Add(webserver.NewProjectActions(book, webserver.ProjectSources{
		Projects: func() []settings.Project { return []settings.Project{{Identifier: "ACME", ID: "p1"}} },
		Accounts: func() []webserver.AccountLabel { return nil },
	}).Actions()...)
	servertest.Serve(t, o.Paths, o.Log, nil, acts.Routes()...)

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
	store := fleet.NewRoster(filepath.Join(dir, "group.json"), fleettest.NewSecrets(), peer.New(http.DefaultClient), nil)
	(&homeSettings{log: o.Log, book: book}).shareTargets(svc, fleet.NewSyncer(store, peer.New(http.DefaultClient), nil, nil))

	if err := c.Dispatch(context.Background(), []string{"project", "links", "--project", "ACME", "--add", "acme/app"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "GitHub: acme/app") {
		t.Error(out.String())
	}
	if err := c.Dispatch(context.Background(), []string{"project", "artifacts", "ACME", "--to", "claude:btd"}); err != nil {
		t.Fatal(err)
	}
	if got := svc.Targets().Projects["ACME"]; got != "claude:btd" {
		t.Errorf("target %q", got)
	}
}
