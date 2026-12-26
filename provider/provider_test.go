package provider_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/bigtimer"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// fakeCI has the CI layer. The methods that it does not set panic.
type fakeCI struct {
	provider.CIProvider
	account wire.AccountID
	flags   []provider.Capability
}

func (f fakeCI) ID() string                   { return f.account.Provider }
func (f fakeCI) Account() wire.AccountID      { return f.account }
func (f fakeCI) Flags() []provider.Capability { return f.flags }

type fakeLabels struct {
	fakeCI
	provider.LabelManager
}

func TestFlags(t *testing.T) {
	ok := fakeCI{flags: []provider.Capability{provider.CapRerun}}
	if err := provider.CheckFlags(ok); err != nil {
		t.Error(err)
	}
	bad := fakeLabels{fakeCI: fakeCI{flags: []provider.Capability{provider.CapLabels}}}
	if err := provider.CheckFlags(bad); err == nil {
		t.Error("a flag with an interface passed")
	}
}

// The adapter test cannot see the interfaces that are only here.
func TestBigTimerCapabilities(t *testing.T) {
	p, err := bigtimer.Descriptor(bigtimer.Env{}).Make(
		provider.Account{Values: map[string]string{"server": "https://bt.example"}, Token: "btk_good"})
	if err != nil {
		t.Fatal(err)
	}
	want := "dates epicHealth epics estimate itemKeys itemSearch liveFeed relations subItems timeline"
	var got []string
	for _, c := range provider.Capabilities(p) {
		got = append(got, string(c))
	}
	if strings.Join(got, " ") != want {
		t.Error(got)
	}
}

func TestStatusError(t *testing.T) {
	for _, c := range []struct {
		status int
		retry  string
		kind   error
		after  time.Duration
		code   string
	}{
		{status: 200},
		{status: 304},
		{status: 401, kind: provider.ErrUnauthorized},
		{status: 403, kind: provider.ErrForbidden},
		{status: 404, kind: provider.ErrNotFound},
		{status: 429, kind: provider.ErrRateLimited},
		{status: 429, retry: "30", kind: provider.ErrRateLimited, after: 30 * time.Second},
		{status: 500, kind: provider.ErrVendor, code: "500"},
	} {
		h := http.Header{}
		if c.retry != "" {
			h.Set("Retry-After", c.retry)
		}
		err := provider.StatusError(c.status, h, "boom")
		if c.kind == nil {
			if err != nil {
				t.Errorf("%d: %v", c.status, err)
			}
			continue
		}
		var e *provider.Error
		if !errors.Is(err, c.kind) || !errors.As(err, &e) || e.RetryAfter != c.after || provider.Code(err) != c.code {
			t.Errorf("%d %q: %#v", c.status, c.retry, err)
		}
	}
}

func TestRegistry(t *testing.T) {
	account := wire.AccountID{Provider: "ci", ID: "acme"}
	maker := func(p provider.Provider) func(provider.Account) (provider.Provider, error) {
		return func(provider.Account) (provider.Provider, error) { return p, nil }
	}
	good := maker(fakeCI{account: account})
	r := provider.NewRegistry(
		provider.Descriptor{ID: "plane", Layer: provider.LayerTracker},
		provider.Descriptor{ID: "ci", Layer: provider.LayerCI, Make: good},
		provider.Descriptor{ID: "bigtimer", Layer: provider.LayerTracker},
		provider.Descriptor{ID: "github", Layer: provider.LayerCodeHost},
	)
	for layer, want := range map[provider.Layer]string{
		provider.LayerTracker: "plane bigtimer", provider.LayerCodeHost: "github", provider.LayerCI: "ci",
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
		d    provider.Descriptor
		want string // a part of the error; "": Make works
	}{
		"ok":             {provider.Descriptor{ID: "ci", Layer: provider.LayerCI, Make: good}, ""},
		"unknown vendor": {provider.Descriptor{ID: "other", Layer: provider.LayerCI, Make: good}, "does not know"},
		"wrong layer":    {provider.Descriptor{ID: "ci", Name: "CI", Layer: provider.LayerTracker, Make: good}, "layer"},
		"wrong id": {provider.Descriptor{ID: "ci", Layer: provider.LayerCI,
			Make: maker(fakeCI{account: wire.AccountID{Provider: "ci", ID: "other"}})}, "id of the account"},
		"nil make": {provider.Descriptor{ID: "ci", Name: "Buildkite", Layer: provider.LayerCI}, "OverSire has no adapter for Buildkite."},
	} {
		p, err := provider.NewRegistry(c.d).Make(provider.Account{ID: account})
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
	provider.NewRegistry(provider.Descriptor{ID: "ci"}, provider.Descriptor{ID: "ci"})
}

func TestAccountPrintsNoToken(t *testing.T) {
	a := provider.Account{ID: wire.AccountID{Provider: "plane", ID: "ocral"}, Token: "s3cret"}
	var line bytes.Buffer
	slog.New(slog.NewTextHandler(&line, nil)).Info("login", "account", a)
	for name, out := range map[string]string{
		"%v": fmt.Sprintf("%v", a), "%+v": fmt.Sprintf("%+v", a), "slog": line.String(),
	} {
		if strings.Contains(out, "s3cret") || !strings.Contains(out, "plane:ocral") {
			t.Errorf("%s: %s", name, out)
		}
	}
}

func TestStatusCategory(t *testing.T) {
	for _, c := range []struct {
		group, name string
		want        provider.StatusCategory
	}{
		{"backlog", "Blocked", provider.StatusTodo},
		{"unstarted", "In review", provider.StatusTodo},
		{"started", "Blocked", provider.StatusBlocked},
		{"started", "In Review", provider.StatusReview},
		{"started", "Done soon", provider.StatusProgress},
		{"completed", "Blocked", provider.StatusDone},
		{"cancelled", "Dropped", provider.StatusDone},
		{"", "Shipped", provider.StatusDone},
		{"", "Closed", provider.StatusDone},
		{"", "Blocked", provider.StatusBlocked},
		{"", "Review", provider.StatusReview},
		{"", "Doing", provider.StatusProgress},
		{"", "In Progress", provider.StatusProgress},
		{"", "Idea", provider.StatusTodo},
	} {
		if got := (provider.StatusOption{Group: c.group, Name: c.name}).Category(); got != c.want {
			t.Errorf("%q %q: %s", c.group, c.name, got)
		}
	}
}

func TestNewActivityEntry(t *testing.T) {
	e := provider.NewActivityEntry("acme/4", "1", provider.ItemChange{Kind: "added"}, "", "", time.Unix(10, 0))
	if e.ID != "acme/4|1|Added|10" || e.Text != "Added" || !e.Unread {
		t.Errorf("%+v", e)
	}
}

func TestItemChange(t *testing.T) {
	last := &provider.Comment{ID: "c", Author: "grace", CreatedAt: time.Unix(0, 0).UTC()}
	comment := `{"id":"c","author":"grace","createdAt":"1970-01-01T00:00:00Z","url":""}`
	for _, c := range []struct {
		change     provider.ItemChange
		json, text string
	}{
		{provider.ItemChange{Kind: "added"}, `{"added":{}}`, "Added"},
		{provider.ItemChange{Kind: "removed"}, `{"removed":{}}`, "Removed"},
		{provider.ItemChange{Kind: "closed"}, `{"closed":{}}`, "Closed"},
		{provider.ItemChange{Kind: "reopened"}, `{"reopened":{}}`, "Reopened"},
		{provider.ItemChange{Kind: "mention"}, `{"mention":{}}`, "Mentioned you"},
		{provider.ItemChange{Kind: "status", From: "Todo", To: "Done"}, `{"status":{"from":"Todo","to":"Done"}}`, "Status: Todo → Done"},
		{provider.ItemChange{Kind: "status", From: "Done", To: "Done"}, `{"status":{"from":"Done","to":"Done"}}`, "Status: Done (set again)"},
		{provider.ItemChange{Kind: "field", Name: "Title", To: "x"}, `{"field":{"name":"Title","to":"x"}}`, "Title: none → x"},
		{provider.ItemChange{Kind: "assigned", User: "ann"}, `{"assigned":{"_0":"ann"}}`, "Assigned ann"},
		{provider.ItemChange{Kind: "unassigned", User: "ann"}, `{"unassigned":{"_0":"ann"}}`, "Unassigned ann"},
		{provider.ItemChange{Kind: "comments", New: 1, Last: last}, `{"comments":{"new":1,"last":` + comment + `}}`, "New comment by grace"},
		{provider.ItemChange{Kind: "comments", New: 3, Last: last}, `{"comments":{"new":3,"last":` + comment + `}}`, "3 new comments"},
		{provider.ItemChange{Kind: "away", Items: 1}, `{"away":{"items":1}}`, "1 item changed while you were away"},
		{provider.ItemChange{Kind: "away", Items: 12}, `{"away":{"items":12}}`, "12 items changed while you were away"},
	} {
		got, err := json.Marshal(c.change)
		if err != nil || string(got) != c.json {
			t.Errorf("%s: %s %v", c.json, got, err)
		}
		var back provider.ItemChange
		if err := json.Unmarshal([]byte(c.json), &back); err != nil {
			t.Fatal(err)
		}
		if again, _ := json.Marshal(back); back.Kind != c.change.Kind || !slices.Equal(again, got) {
			t.Errorf("%s: decoded %+v", c.json, back)
		}
		if text := c.change.Text(); text != c.text {
			t.Errorf("%s: %q", c.json, text)
		}
	}
}
