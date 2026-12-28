package providertest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
)

// rpcTracker is a small HTTP tracker with the base interface only. Each method is one POST.
type rpcTracker struct {
	base, token string
	http        provider.HTTP
}

type rpcArgs struct {
	Project session.ProjectRef
	Item    session.ItemRef
	Since   time.Time
	Limit   int
	Cursor  provider.Cursor
	Draft   provider.ItemDraft
	Patch   source.ItemPatch
	Text    string
}

func rpc[T any](ctx context.Context, t rpcTracker, method string, args rpcArgs) (out T, err error) {
	body, err := json.Marshal(args)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base+"/"+method, strings.NewReader(string(body)))
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+t.token)
	resp, err := t.http.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if err := vendors.StatusError(resp.StatusCode, vendors.RetryAfter(resp.Header.Get("Retry-After")), ""); err != nil {
		return out, err
	}
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

func (t rpcTracker) ID() string                   { return "fake-tracker" }
func (t rpcTracker) Account() vendors.AccountID   { return providertest.NewFakeTracker().Account() }
func (t rpcTracker) Flags() []provider.Capability { return nil }
func (t rpcTracker) PollPolicy() provider.PollPolicy {
	return providertest.NewFakeTracker().PollPolicy()
}

func (t rpcTracker) Probe(ctx context.Context) (provider.Identity, error) {
	return rpc[provider.Identity](ctx, t, "probe", rpcArgs{})
}
func (t rpcTracker) Poll(ctx context.Context, c provider.Cursor) (provider.EventPage, error) {
	return rpc[provider.EventPage](ctx, t, "poll", rpcArgs{Cursor: c})
}
func (t rpcTracker) Projects(ctx context.Context) ([]provider.Project, error) {
	return rpc[[]provider.Project](ctx, t, "projects", rpcArgs{})
}
func (t rpcTracker) Statuses(ctx context.Context, p session.ProjectRef) ([]provider.StatusOption, error) {
	return rpc[[]provider.StatusOption](ctx, t, "statuses", rpcArgs{Project: p})
}
func (t rpcTracker) Items(ctx context.Context, p session.ProjectRef, since time.Time, limit int) ([]provider.Item, error) {
	return rpc[[]provider.Item](ctx, t, "items", rpcArgs{Project: p, Since: since, Limit: limit})
}
func (t rpcTracker) Index(ctx context.Context, p session.ProjectRef) ([]provider.ItemStub, error) {
	return rpc[[]provider.ItemStub](ctx, t, "index", rpcArgs{Project: p})
}
func (t rpcTracker) Item(ctx context.Context, i session.ItemRef) (provider.Item, error) {
	return rpc[provider.Item](ctx, t, "item", rpcArgs{Item: i})
}
func (t rpcTracker) Comments(ctx context.Context, i session.ItemRef) ([]provider.Comment, error) {
	return rpc[[]provider.Comment](ctx, t, "comments", rpcArgs{Item: i})
}
func (t rpcTracker) Create(ctx context.Context, p session.ProjectRef, d provider.ItemDraft) (session.ItemRef, error) {
	return rpc[session.ItemRef](ctx, t, "create", rpcArgs{Project: p, Draft: d})
}
func (t rpcTracker) Update(ctx context.Context, i session.ItemRef, p source.ItemPatch) error {
	_, err := rpc[any](ctx, t, "update", rpcArgs{Item: i, Patch: p})
	return err
}
func (t rpcTracker) Comment(ctx context.Context, i session.ItemRef, text string) error {
	_, err := rpc[any](ctx, t, "comment", rpcArgs{Item: i, Text: text})
	return err
}

const token = "plane_api_abc123"

// serve answers the calls of rpcTracker from a fake. Its answers hold a secret field and the token.
func serve(t *testing.T) *httptest.Server {
	f := providertest.NewFakeTracker()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var a rpcArgs
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			t.Error(err)
		}
		ctx := r.Context()
		var out any
		var err error
		switch r.URL.Path[1:] {
		case "probe":
			out, err = f.Probe(ctx)
		case "poll":
			out, err = f.Poll(ctx, a.Cursor)
		case "projects":
			out, err = f.Projects(ctx)
		case "statuses":
			out, err = f.Statuses(ctx, a.Project)
		case "items":
			out, err = f.Items(ctx, a.Project, a.Since, a.Limit)
		case "index":
			out, err = f.Index(ctx, a.Project)
		case "item":
			out, err = f.Item(ctx, a.Item)
		case "comments":
			out, err = f.Comments(ctx, a.Item)
		case "create":
			out, err = f.Create(ctx, a.Project, a.Draft)
		case "update":
			err = f.Update(ctx, a.Item, a.Patch)
		case "comment":
			err = f.Comment(ctx, a.Item, a.Text)
		}
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Set-Cookie", "session="+token)
		w.Header().Set("X-Api-Key", token)
		w.Header().Set("X-Echo", r.Header.Get("Authorization"))
		body, _ := json.Marshal(out)
		if r.URL.Path == "/probe" {
			body = append(body[:len(body)-1], `,"apiToken":"hidden-value","note":"`+token+`"}`...)
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s
}

func suites(t *testing.T, base string, normal, refused *providertest.Replay) {
	t.Helper()
	ctx := context.Background()
	mk := func(s providertest.Scenario) (provider.Provider, error) {
		if s == providertest.Unauthorized {
			return rpcTracker{base: base, token: "wrong", http: refused}, nil
		}
		return rpcTracker{base: base, token: token, http: normal}, nil
	}
	if err := providertest.Provider(ctx, mk); err != nil {
		t.Errorf("Provider:\n%v", err)
	}
	if err := providertest.Tracker(ctx, rpcTracker{base: base, token: token, http: normal}); err != nil {
		t.Errorf("Tracker:\n%v", err)
	}
	for _, r := range []*providertest.Replay{normal, refused} {
		if m := r.Missing(); len(m) > 0 {
			t.Error("missing", m)
		}
	}
}

func TestReplay(t *testing.T) {
	dir, refused := t.TempDir(), t.TempDir()
	server := serve(t)
	t.Setenv("OVERSIRE_RECORD", "1")
	suites(t, server.URL, providertest.NewReplay(dir, http.DefaultClient, nil), providertest.NewReplay(refused, http.DefaultClient, nil))
	server.Close()
	t.Setenv("OVERSIRE_RECORD", "")
	suites(t, server.URL, providertest.NewReplay(dir, nil, nil), providertest.NewReplay(refused, nil, nil))
}

type fakeRunner struct {
	stdout string
	err    error
}

func (f fakeRunner) Run(context.Context, string, []string, []byte) ([]byte, []byte, error) {
	return []byte(f.stdout), []byte("bearer abc.def"), f.err
}

func TestReplayRedacts(t *testing.T) {
	dir := t.TempDir()
	server := serve(t)
	t.Setenv("OVERSIRE_RECORD", "1")
	rec := providertest.NewReplay(dir, http.DefaultClient, fakeRunner{stdout: `{"password":"hidden-value","t":"ghp_012345678901234567890"}`, err: providertest.ExitError(1)})
	if _, err := (rpcTracker{base: server.URL, token: token, http: rec}).Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rec.Run(context.Background(), "gh", []string{"api", "-H", "Authorization: Bearer " + token}, nil); err != providertest.ExitError(1) {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(files) != 2 {
		t.Fatal(files)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{token, "hidden-value", "ghp_", "abc.def"} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s holds %s:\n%s", f, secret, data)
			}
		}
	}
}
