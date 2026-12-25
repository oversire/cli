package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// No command opens the app for a call.
func TestAppRemovedCommands(t *testing.T) {
	c, _, _ := testCLI(t, "")
	err := c.dispatch(context.Background(), []string{"app", "auto-open", "off"})
	if exitCode(err) != 1 || err.Error() != "No command opens the app now." {
		t.Error(err)
	}
}

// The app owns the login item. Only a version 2.0 or later knows the flag.
func TestAppLoginItem(t *testing.T) {
	for name, tc := range map[string]struct {
		version string // empty: no app
		ran     string // the arguments of the run
		code    int
		err     string
	}{
		"app 2.0.0": {version: "2.0.0", ran: "--login-item on"},
		"older app": {version: "1.3.171", code: 1, err: "This OverSire.app is older than 2.0. Update it, then try again."},
		"no app":    {code: 3, err: "The OverSire app is not on this Mac. Install it, then try again."},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _ := testCLI(t, "")
			app := filepath.Join(t.TempDir(), "OverSire.app")
			if tc.version != "" {
				if err := os.MkdirAll(filepath.Join(app, "Contents"), 0o755); err != nil {
					t.Fatal(err)
				}
				plist := "<key>CFBundleShortVersionString</key>\n\t<string>" + tc.version + "</string>"
				if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			run := &noRun{}
			c.apps, c.bundle = []string{app}, run
			err := c.dispatch(context.Background(), []string{"app", "login-item", "on"})
			if tc.err == "" && err != nil || tc.err != "" && (exitCode(err) != tc.code || err.Error() != tc.err) {
				t.Fatal(err)
			}
			want := [][]string(nil)
			if tc.ran != "" {
				want = [][]string{append([]string{filepath.Join(app, "Contents", "MacOS", "oversire")}, strings.Fields(tc.ran)...)}
			}
			if !reflect.DeepEqual(run.calls, want) {
				t.Fatalf("%q", run.calls)
			}
		})
	}
}

func TestActionSendsCommand(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	if err := c.dispatch(context.Background(), []string{"item", "create", "--project", "acme", "--title", "New"}); err != nil {
		t.Fatal(err)
	}
	if got := app.last(t).Command; got != "item create" {
		t.Fatal(got)
	}
}
