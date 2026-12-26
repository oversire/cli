package bigtimer_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/bigtimer"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

const host = "https://bt.example"

// fixed makes an adapter over recorded answers.
func fixed(t *testing.T, a *providertest.Answers, c *clock) *adapterType {
	t.Helper()
	p, err := bigtimer.Descriptor(provider.Env{HTTP: a, Now: c.now}).Make(
		provider.Account{Values: map[string]string{"server": host}, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return &adapterType{p.(full), p}
}

func TestMake(t *testing.T) {
	for _, c := range []struct {
		server, token string
		account, url  string
		code          string // of an error
	}{
		{server: " https://Time.Example.COM ", account: "time.example.com", url: "https://Time.Example.COM/v1/me"},
		{server: "https://time.example.com:8443/big/?x=1#top", account: "time.example.com:8443", url: "https://time.example.com:8443/big/v1/me"},
		{server: "http://localhost:8080", account: "localhost:8080", url: "http://localhost:8080/v1/me"},
		{server: "http://127.0.0.1", account: "127.0.0.1", url: "http://127.0.0.1/v1/me"},
		{server: "http://nas.local/", account: "nas.local", url: "http://nas.local/v1/me"},
		{server: "http://time.example.com", code: "A server that is not local needs an https URL."},
		{server: "ftp://time.example.com", code: "The server URL is not valid."},
		{server: "time.example.com", code: "The server URL is not valid."},
		{server: "https://", code: "The server URL is not valid."},
		{server: "", code: "The server URL is not valid."},
		{server: host, token: "none", code: provider.ErrUnauthorized.Error()},
	} {
		answers := providertest.NewAnswers()
		key := token
		if c.token == "none" {
			key = ""
		}
		p, err := bigtimer.Descriptor(provider.Env{HTTP: answers, Now: time.Now}).Make(
			provider.Account{ID: wire.AccountID{Provider: "bigtimer", ID: "trial-7"}, Values: map[string]string{"server": c.server}, Token: key})
		if len(answers.Requests()) != 0 {
			t.Errorf("%q: Make sent a request", c.server)
		}
		if c.code != "" {
			if err == nil || err.Error() != c.code {
				t.Errorf("%q: %v", c.server, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", c.server, err)
			continue
		}
		if got := p.Account(); got != (wire.AccountID{Provider: "bigtimer", ID: c.account}) {
			t.Errorf("%q: account %v", c.server, got)
		}
		_, _ = p.Probe(context.Background())
		if got := answers.Requests()[0].URL.String(); got != c.url {
			t.Errorf("%q: url %s", c.server, got)
		}
	}
}

func TestDescriptor(t *testing.T) {
	d := bigtimer.Descriptor(provider.Env{})
	for _, c := range []struct{ os, arch, want string }{
		{"linux", "arm64", "big-timer-cli_1.2.3_linux_arm64.tar.gz"},
		{"darwin", "amd64", "big-timer-cli_1.2.3_darwin_amd64.tar.gz"},
	} {
		if got := strings.NewReplacer("{version}", "1.2.3", "{os}", c.os, "{arch}", c.arch).Replace(d.CLI.Release.Asset); got != c.want {
			t.Error(got)
		}
	}
	for _, f := range d.Fields {
		if f.Key == d.CLI.HostField {
			return
		}
	}
	t.Errorf("no field %q", d.CLI.HostField)
}

func TestErrors(t *testing.T) {
	ctx := context.Background()
	projects := func(a *adapterType) error { _, err := a.Projects(ctx); return err }
	item := func(a *adapterType) error { _, err := a.Item(ctx, wire.ItemRef{ID: "x"}); return err }
	relate := func(a *adapterType) error { _, err := a.Relations(ctx, wire.ItemRef{ID: "x"}); return err }
	probe := func(a *adapterType) error { _, err := a.Probe(ctx); return err }
	urls := []string{host + "/v1/me", host + "/v1/projects?limit=500", host + "/v1/issues/x", host + "/v1/issues/x/relations"}
	type row struct {
		name   string
		call   func(*adapterType) error
		answer providertest.Answer
		kind   error
		code   string
		text   string
	}
	validation := func(call func(*adapterType) error, field, server, want string) row {
		return row{field + " " + server, call, providertest.Answer{Status: 400, Body: `{"code":"validation","errors":{"` + field + `":"` + server + `"}}`},
			provider.ErrVendor, "validation", "Big Timer: " + want}
	}
	rows := []row{
		{"401", projects, providertest.Answer{Status: 401}, provider.ErrUnauthorized, "", ""},
		{"403", projects, providertest.Answer{Status: 403}, provider.ErrForbidden, "", ""},
		{"read-only token", probe, providertest.Answer{Body: `{"token":{"scopes":["read"]}}`}, provider.ErrForbidden, "", ""},
		{"404", item, providertest.Answer{Status: 404}, provider.ErrNotFound, "", ""},
		{"429", projects, providertest.Answer{Status: 429, Header: http.Header{"Retry-After": {"7"}}}, provider.ErrRateLimited, "", ""},
		{"maintenance", projects, providertest.Answer{Status: 503, Header: http.Header{"Retry-After": {"30"}}, Body: `{"code":"maintenance","detail":"Back soon."}`},
			provider.ErrRateLimited, "maintenance", "Back soon."},
		{"503 with no wait", projects, providertest.Answer{Status: 503}, provider.ErrVendor, "503", "Service Unavailable"},
		{"redirect", projects, providertest.Answer{Status: 301, Header: http.Header{"Location": {"https://new.example/v1/projects"}}},
			provider.ErrVendor, "301", "Big Timer moved to https://new.example. Set it as the server."},
		{"other", projects, providertest.Answer{Status: 500, Body: `{"code":"boom","detail":"Bad ` + token + strings.Repeat("x", 300) + `"}`},
			provider.ErrVendor, "boom", "Bad ***" + strings.Repeat("x", 153)},
		{"not a problem", projects, providertest.Answer{Status: 418, Body: "<html>" + token}, provider.ErrVendor, "418", "I'm a teapot"},
		{"wrong body", projects, providertest.Answer{Body: "<html>"}, provider.ErrDecoding, "", ""},

		validation(item, "parent_uuid", "is a sub-item; a sub-item cannot have sub-items", "a sub-item cannot have sub-items."),
		validation(item, "parent_uuid", "the issue has sub-items, so it cannot be a sub-item", "an item with sub-items cannot become a sub-item."),
		validation(item, "parent_uuid", "belongs to another project", "a sub-item must be in the project of its parent."),
		validation(item, "parent_uuid", "cannot be the issue itself", "an item cannot be its own parent."),
		validation(item, "parent_uuid", "is an epic", "an epic is not a parent. Put the item in the epic."),
		validation(item, "parent_uuid", "an epic cannot be a sub-item", "an epic cannot be a sub-item."),
		validation(item, "parent_uuid", "is odd", "the parent is not valid (is odd)."),
		validation(relate, "issue", "cannot link an issue to itself", "an item cannot relate to itself."),
		validation(relate, "issue", "the link makes a cycle: A-1, A-2.", "the link makes a cycle: A-1, A-2."),
		validation(relate, "issue", "is in another workspace", "the items are in two workspaces."),
		validation(relate, "kind", "the other issue is a duplicate of this issue already", "the other item is a duplicate of this item already."),
		validation(relate, "kind", "the issue is a duplicate of another issue already", "the item is a duplicate of another item already."),
		validation(relate, "from", "is odd", "the relation is not valid (from: is odd)."),
		validation(item, "epic_uuid", "a sub-item uses the epic of its parent", "a sub-item uses the epic of its parent."),
		validation(item, "epic_uuid", "an epic cannot be in an epic", "an epic cannot be in an epic."),
		validation(item, "epic_uuid", "belongs to another project", "an epic must be in the project of its items."),
		validation(item, "epic_uuid", "is not an epic", "the item is not an epic."),
		validation(item, "epic_uuid", "is odd", "the epic is not valid (is odd)."),
		validation(item, "kind", "is fixed", "the kind of an item is fixed after create."),
		validation(item, "health", "only an update on an epic has a health", "only an update on an epic has a health."),
		validation(item, "health", "must be on_track", "the health must be on_track, at_risk or off_track."),
		validation(item, "epic", "is not an epic", "the item is not an epic."),
	}
	for _, c := range rows {
		answers := providertest.NewAnswers()
		for _, u := range urls {
			answers.On("GET", u, c.answer)
		}
		err := c.call(fixed(t, answers, &clock{}))
		var e *provider.Error
		if !errors.Is(err, c.kind) || !errors.As(err, &e) || e.Code != c.code || c.text != "" && e.Message != c.text ||
			strings.Contains(err.Error(), token) {
			t.Errorf("%s: %#v", c.name, err)
		}
		if c.name == "429" && e.RetryAfter != 7*time.Second || c.name == "maintenance" && e.RetryAfter != 30*time.Second {
			t.Errorf("%s: wait %v", c.name, e.RetryAfter)
		}
	}

	a := fixed(t, providertest.NewAnswers(), &clock{})
	if err := projects(a); !errors.Is(err, provider.ErrTransport) {
		t.Errorf("no answer: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	real := adapter(t, newServer(t).URL, token, &clock{})
	if _, err := real.Projects(canceled); !errors.Is(err, context.Canceled) || errors.Is(err, provider.ErrTransport) {
		t.Errorf("cancel: %v", err)
	}
}

func TestRedirect(t *testing.T) {
	second := newServer(t)
	first := httptest.NewServer(http.RedirectHandler(second.URL+"/v1/projects", http.StatusFound))
	defer first.Close()
	_, err := adapter(t, first.URL, token, &clock{}).Projects(context.Background())
	if want := "Big Timer moved to " + second.URL + ". Set it as the server."; err == nil || err.Error() != want {
		t.Error(err)
	}
	if got := second.calls(); len(got) != 0 {
		t.Error("the second server got", got)
	}
}

func TestRefusedToken(t *testing.T) {
	ctx, s, c := context.Background(), newServer(t), &clock{at: time.Unix(1_790_000_000, 0)}
	a := adapter(t, s.URL, "btk_bad", c)
	if _, err := a.Probe(ctx); !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatal(err)
	}
	s.calls()
	c.at = c.at.Add(59 * time.Second)
	_, err := a.Projects(ctx)
	feed := a.LiveFeed(ctx, "", func(provider.LiveSignal) {})
	if !errors.Is(err, provider.ErrUnauthorized) || !errors.Is(feed, provider.ErrUnauthorized) || len(s.calls()) != 0 {
		t.Error("in the pause:", err, feed)
	}
	c.at = c.at.Add(2 * time.Second)
	_, _ = a.Projects(ctx)
	if got := s.calls(); len(got) != 1 {
		t.Error("after the pause:", got)
	}
}
