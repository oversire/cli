package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/events/eventstest"
	"github.com/oversire/cli/internal/core/obs"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

func init() { coverRoute("GET /v1/traces/{trace}", "why") }

func TestWhy(t *testing.T) {
	c, out, _ := testCLI(t, "")
	book := obs.NewBook(&strings.Builder{}, &slog.LevelVar{})
	dir := t.TempDir()
	t.Cleanup(book.Close)
	if err := book.Keep(dir); err != nil {
		t.Fatal(err)
	}
	rows := eventstest.Open(t, time.Now)
	const trace, other = "4bf92f3577b34da6a3ce929d0e0e4736", "4bf92f0000000000000000000000000a"
	if _, err := rows.Append(context.Background(), []wire.EventDraft{{ID: "github:run/1", Kind: "ci.completed", At: time.Now().Add(-time.Minute),
		ActorType: wire.ActorProvider, Actor: "github", Via: "poll", Item: "OVERSIRE-12", Summary: "Test failed", Trace: trace}}); err != nil {
		t.Fatal(err)
	}
	appDaemon(t, c, webserver.TraceRoute(book, rows.Log()))
	slog.New(book).Warn("request", "name", "GET /v1/x", "trace", trace, "err", "no file")
	run := func(args ...string) (string, int) {
		t.Helper()
		out.Reset()
		err := c.dispatch(context.Background(), append([]string{"why"}, args...))
		var exit *exitError
		if errors.As(err, &exit) {
			return exit.Error(), exit.code
		}
		if err != nil {
			t.Fatal(args, err)
		}
		return out.String(), 0
	}

	text, code := run("4BF92F")
	event, line := strings.Index(text, "OVERSIRE-12 ci.completed: Test failed"), strings.Index(text, "request GET /v1/x no file")
	if code != 0 || event < 0 || line < event || !strings.Contains(text, trace) {
		t.Fatal(code, text)
	}
	if text, code := run(trace, "--json"); code != 0 || !strings.Contains(text, `"signal": "event"`) {
		t.Fatal(code, text)
	}

	slog.New(book).Info("request", "trace", other)
	for _, tc := range []struct {
		arg  string
		code int
		part string
	}{
		{"4bf92f", 1, other},
		{"aaaaaa", 1, "no event and no log line"},
		{"4bf92", 2, "usage"},
		{"not-hex", 2, "usage"},
	} {
		if text, code := run(tc.arg); code != tc.code || !strings.Contains(text, tc.part) {
			t.Errorf("%s: %d %s", tc.arg, code, text)
		}
	}
}
