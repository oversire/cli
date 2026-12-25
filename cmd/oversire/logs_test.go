package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/obs"
	webserver "github.com/oversire/cli/internal/server"
)

func TestLogsCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	level := &slog.LevelVar{}
	book := obs.NewBook(&strings.Builder{}, level)
	dir := t.TempDir()
	t.Cleanup(book.Close)
	if err := book.Keep(dir); err != nil {
		t.Fatal(err)
	}
	appDaemon(t, c, webserver.LogRoutes(book, true, func(string) error { return nil })...)
	log := slog.New(book)
	log.Info("poll done", "account", "plane:acme")
	log.Warn("poll failed")
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.dispatch(context.Background(), append([]string{"logs"}, args...)); err != nil {
			t.Fatal(args, err)
		}
		return out.String()
	}
	if s := run(); !strings.Contains(s, `INFO  poll done account="plane:acme"`) || !strings.Contains(s, "WARN  poll failed") {
		t.Fatal(s)
	}
	if s := run("--level", "warn", "--grep", "poll", "-n", "5"); strings.Contains(s, "poll done") || !strings.Contains(s, "poll failed") {
		t.Fatal(s)
	}
	if s := run("--json"); !strings.Contains(s, `"message": "poll failed"`) {
		t.Fatal(s)
	}
	if s := run("level"); !strings.HasPrefix(s, "The log level is info.\nOVERSIRE_LOG_LEVEL") {
		t.Fatal(s)
	}
	if s := run("level", "debug"); !strings.HasPrefix(s, "The log level is info.") { // the env wins
		t.Fatal(s)
	}
	run("clear")
	if s := run(); strings.Contains(s, "poll") {
		t.Fatal(s)
	}
	for _, bad := range [][]string{{"-n", "0"}, {"level", "info", "x"}, {"nope"}} {
		if err := c.dispatch(context.Background(), append([]string{"logs"}, bad...)); exitCode(err) != 2 {
			t.Error(bad, err)
		}
	}
}

func init() {
	coverRoute("GET /v1/logs", "logs")
	coverRoute("DELETE /v1/logs", "logs clear")
	coverRoute("PUT /v1/logs/settings", "logs level")
}
