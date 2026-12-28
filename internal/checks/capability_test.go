package checks_test

import (
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/bigtimer"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// fakeCI has the CI layer. The methods that it does not set panic.
type fakeCI struct {
	checks.CIProvider
	account vendors.AccountID
	flags   []vendors.Capability
}

func (f fakeCI) ID() string                  { return f.account.Provider }
func (f fakeCI) Account() vendors.AccountID  { return f.account }
func (f fakeCI) Flags() []vendors.Capability { return f.flags }

type fakeLabels struct {
	fakeCI
	source.LabelManager
}

func TestFlags(t *testing.T) {
	ok := fakeCI{flags: []vendors.Capability{checks.CapRerun}}
	if err := checks.CheckFlags(ok); err != nil {
		t.Error(err)
	}
	bad := fakeLabels{fakeCI: fakeCI{flags: []vendors.Capability{source.CapLabels}}}
	if err := checks.CheckFlags(bad); err == nil {
		t.Error("a flag with an interface passed")
	}
}

// The adapter test cannot see the interfaces that are only here.
func TestBigTimerCapabilities(t *testing.T) {
	p, err := bigtimer.Descriptor(bigtimer.Env{}).Make(
		vendors.Account{Values: map[string]string{"server": "https://bt.example"}, Token: "btk_good"})
	if err != nil {
		t.Fatal(err)
	}
	want := "dates epicHealth epics estimate itemKeys itemSearch liveFeed relations subItems timeline"
	var got []string
	for _, c := range checks.Capabilities(p) {
		got = append(got, string(c))
	}
	if strings.Join(got, " ") != want {
		t.Error(got)
	}
}

func TestRegistry(t *testing.T) {
	account := vendors.AccountID{Provider: "ci", ID: "acme"}
	maker := func(p vendors.Adapter) func(vendors.Account) (vendors.Adapter, error) {
		return func(vendors.Account) (vendors.Adapter, error) { return p, nil }
	}
	good := maker(fakeCI{account: account})
	r := checks.NewRegistry(
		vendors.Descriptor{ID: "plane", Layer: vendors.LayerTracker},
		vendors.Descriptor{ID: "ci", Layer: vendors.LayerCI, Make: good},
		vendors.Descriptor{ID: "bigtimer", Layer: vendors.LayerTracker},
		vendors.Descriptor{ID: "github", Layer: vendors.LayerCodeHost},
	)
	for layer, want := range map[vendors.Layer]string{
		vendors.LayerTracker: "plane bigtimer", vendors.LayerCodeHost: "github", vendors.LayerCI: "ci",
	} {
		var ids []string
		for _, d := range r.Descriptors(layer) {
			ids = append(ids, d.ID)
		}
		if got := strings.Join(ids, " "); got != want {
			t.Errorf("%s: %q", layer, got)
		}
	}

	for name, c := range map[string]struct {
		d    vendors.Descriptor
		want string // a part of the error; "": Make works
	}{
		"ok":             {vendors.Descriptor{ID: "ci", Layer: vendors.LayerCI, Make: good}, ""},
		"unknown vendor": {vendors.Descriptor{ID: "other", Layer: vendors.LayerCI, Make: good}, "does not know"},
		"wrong layer":    {vendors.Descriptor{ID: "ci", Name: "CI", Layer: vendors.LayerTracker, Make: good}, "layer"},
		"wrong id": {vendors.Descriptor{ID: "ci", Layer: vendors.LayerCI,
			Make: maker(fakeCI{account: vendors.AccountID{Provider: "ci", ID: "other"}})}, "id of the account"},
		"nil make": {vendors.Descriptor{ID: "ci", Name: "Buildkite", Layer: vendors.LayerCI}, "OverSire has no adapter for Buildkite."},
	} {
		p, err := checks.NewRegistry(c.d).Make(vendors.Account{ID: account})
		switch {
		case c.want == "" && (err != nil || p == nil):
			t.Errorf("%s: %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v", name, err)
		}
	}

	defer func() {
		if recover() == nil {
			t.Error("a repeated id did not panic")
		}
	}()
	checks.NewRegistry(vendors.Descriptor{ID: "ci"}, vendors.Descriptor{ID: "ci"})
}
