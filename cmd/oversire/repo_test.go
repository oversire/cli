package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/code/catalog"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/server/servertest"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
)

type fakeVendors struct{}

func (fakeVendors) Accounts() []vendors.AccountID {
	return []vendors.AccountID{{Provider: "fake-tracker", ID: "fake"}, {Provider: "fake-code", ID: "fake"}}
}

func (fakeVendors) Layer(id vendors.AccountID) vendors.Layer {
	if id.Provider == "fake-tracker" {
		return vendors.LayerTracker
	}
	return vendors.LayerCodeHost
}

func (fakeVendors) Provider(_ context.Context, id vendors.AccountID) (vendors.Adapter, error) {
	if id.Provider == "fake-tracker" {
		return adaptertest.NewFakeTracker(), nil
	}
	return adaptertest.NewFakeCodeHost(), nil
}

// The commands run on a real catalog of the daemon.
func TestCatalogCommands(t *testing.T) {
	o, out := testOptions(t, "")
	c := cli.New(o)
	set, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json"), Machine: "mbp", Rows: servertest.NoRows{}, Log: o.Log})
	if err != nil {
		t.Fatal(err)
	}
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: o.Log})
	acts.Add(catalog.New(catalog.Options{Path: filepath.Join(t.TempDir(), "catalog.json"), Vendors: fakeVendors{}, Settings: set,
		Capabilities: checks.Capabilities,
		Put:          func(context.Context, json.RawMessage) error { return nil }, Log: o.Log}).Actions()...)
	servertest.Serve(t, o.Paths, o.Log, nil, acts.Routes()...)
	for _, tc := range []struct {
		args string
		out  string // a part of the output, or of the error
	}{
		{"project catalog-refresh", "Fetched 1 workspace."},
		{"repo catalog-refresh", "Fetched the repos of all owners."},
		{"project track fake/FAKE", "Tracked fake/FAKE."},
		{"project ls --available fake", "fake/FAKE  tracked  Fake project"},
		{"project untrack fake --all", "Untracked all projects of fake."},
		{"repo track fake-org --all", "Tracked all repos of fake-org."},
		{"repo ls --available", "fake/app  tracked"},
		{"repo untrack fake/app", "fake/app is not tracked."},
		{"repo frob", "oversire repo ls --available"},
	} {
		out.Reset()
		words := strings.Fields(tc.args)
		got := ""
		if err := c.Dispatch(t.Context(), words); err != nil {
			got = err.Error()
		}
		if got += out.String(); !strings.Contains(got, tc.out) {
			t.Errorf("%s: %q, want %q", tc.args, got, tc.out)
		}
	}
}
