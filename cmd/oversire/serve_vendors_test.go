package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/adapter/plane"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet/fleettest"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/server/servertest"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/internal/vendors"
)

// vendorRunner is the child process seam: each binary tells version 9.0.0, and each command tells ok.
type vendorRunner struct{}

func (vendorRunner) Exec(_ context.Context, c proc.Cmd) (proc.Exit, error) {
	switch {
	case slices.Equal(c.Args, []string{"--version"}):
		return proc.Exit{Stdout: []byte("9.0.0\n")}, nil
	case slices.Equal(c.Args, []string{"skill"}):
		return proc.Exit{Stdout: []byte("Use wi list.\n")}, nil
	}
	return proc.Exit{Stdout: []byte("ok\n")}, nil
}

type vendorRows struct{ rows []event.Draft }

func (r *vendorRows) Add(_ context.Context, d event.Draft) {
	r.rows = append(r.rows, d)
}

// vendorBook is the action table of the home "mbp" with no app: one Plane account and a plane-cli on the PATH.
func vendorBook(t *testing.T) (book *webserver.ActionBook, rows *vendorRows, bin string) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	id := vendors.AccountID{Provider: "plane", ID: "ocral"}
	_, db := usagetest.OpenCore(t, nil)
	accounts, err := vendors.NewAccounts(t.Context(), vendors.Options{Vault: &fleettest.Secrets{},
		DB: db, Home: func() bool { return true },
		Plan: func() vendors.Plan {
			return vendors.Plan{Links: []vendors.VendorProjectLink{{Identifier: "OVERSIRE", Account: id}}}
		}, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.Save(context.Background(), id, map[string]string{"workspace": "ocral"}, "plane_api_0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin = filepath.Join(dir, "plane-cli")
	if err := os.WriteFile(bin, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	rows = &vendorRows{}
	calls := vendors.NewCalls(vendors.CallsOptions{Accounts: accounts, Providers: checks.NewRegistry(plane.Descriptor(plane.Env{}), github.Descriptor(github.Env{})),
		Run: vendorRunner{}, Install: vendors.NewInstaller(vendors.InstallerOptions{Run: vendorRunner{}, Root: t.TempDir()}),
		Rows: rows, Machine: "mbp", Environ: func(string) string { return "" }, Paths: []string{dir}, Now: time.Now})
	book = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: log})
	book.Add(webserver.VendorCLIActions(calls)...)
	return book, rows, bin
}

func TestServeVendors(t *testing.T) {
	book, rows, bin := vendorBook(t)
	o, out := testOptions(t, "")
	env := map[string]string{}
	o.Getenv = func(k string) string { return env[k] }
	c := cli.New(o)
	servertest.Serve(t, o.Paths, o.Log, nil, book.Routes()...)
	run := func(args ...string) {
		t.Helper()
		out.Reset()
		if err := c.Dispatch(context.Background(), args); err != nil {
			t.Fatal(args, err)
		}
	}

	env["CLAUDE_CODE_SESSION_ID"] = "5b6e"
	run("vendor", "run", "--project", "oversire", "--", "wi", "list")
	if out.String() != "ok\n" || len(rows.rows) != 1 || rows.rows[0].ActorType != event.ActorAgent || !strings.HasPrefix(rows.rows[0].Actor, "claude") {
		t.Fatalf("%q %+v", out, rows.rows)
	}

	// The --json answers are the answers that the app and the daemon of release 1 gave. Only the id differs.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{args: []string{"vendor", "ls", "--json"}, want: `{"status":"ok","summary":"1 vendor CLI.","data":[{"provider":"plane","vendor":"Plane",` +
			`"binary":"plane-cli","path":"BIN","version":"9.0.0","minVersion":"0.2.2","source":"path","state":"ok",` +
			`"accounts":["plane:ocral"],"projects":["OVERSIRE"]}]}`},
		{args: []string{"vendor", "skill", "plane", "--json"}, want: `{"status":"ok","summary":"The skill of plane-cli.","data":` +
			`{"vendor":"plane","binary":"plane-cli","path":"BIN","reference":"skill","markdown":"MD"}}`},
	} {
		run(tc.args...)
		var got, want map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		delete(got, "id")
		if data, ok := got["data"].(map[string]any); ok {
			md, _ := data["markdown"].(string)
			if !strings.HasPrefix(md, "# Plane (plane): plane-cli through OverSire\n") || !strings.HasSuffix(md, "## plane-cli reference\n\nUse wi list.\n") {
				t.Fatal(md)
			}
			data["markdown"] = "MD"
		}
		quoted, _ := json.Marshal(bin)
		if err := json.Unmarshal([]byte(strings.ReplaceAll(tc.want, `"BIN"`, string(quoted))), &want); err != nil {
			t.Fatal(err)
		}
		if !servertest.JSONEqual(got, want) {
			t.Errorf("%v:\n got %v\nwant %v", tc.args, got, want)
		}
	}
	t.Run("a paired CLI cannot install", func(t *testing.T) {
		err := pairedCLI(t, book.Routes()...).Dispatch(context.Background(), []string{"vendor", "install", "plane"})
		if e, ok := errors.AsType[*cli.ExitError](err); !ok || e.Code != 1 || err.Error() != "vendor.install runs only from a CLI on mbp." {
			t.Fatal(err)
		}
	})
}
