package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
)

func init() {
	internalRoute("GET /v1/settings", "a new home copies the settings of the old home")
}

// The commands change a real settings book of the daemon.
func TestSettingsCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	book, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json"), Machine: "mbp", Rows: noRows{}, Log: c.log})
	if err != nil {
		t.Fatal(err)
	}
	acts := action.NewBook(action.Options{Machine: "mbp", Log: c.log})
	acts.Add(book.Actions()...)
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
	// A client reads a conflict from the data of the failed call.
	res, err := c.callApp(context.Background(), c.newAppFlags("settings"), "settings.patch",
		map[string]any{"section": "ci", "value": map[string]any{}, "baseHash": "old"})
	if err != nil || res.Status != wire.AppCallFailed || string(res.Data) != `{"conflict":true}` {
		t.Errorf("stale hash: %+v %v", res, err)
	}
}
