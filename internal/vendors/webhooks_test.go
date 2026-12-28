package vendors_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

const (
	hookHub  = "https://cloud.test"
	newURL   = hookHub + "/hooks/github/r1"
	oldURL   = hookHub + "/webhook"
	planeURL = hookHub + "/hooks/plane/r1.acme"
)

// planeHooks is a tracker with webhooks.
type planeHooks struct {
	*providertest.FakeTracker
	hooks []provider.Webhook
	made  int
}

func (p *planeHooks) Webhooks(context.Context) ([]provider.Webhook, error) {
	return slices.Clone(p.hooks), nil
}

func (p *planeHooks) RegisterWebhook(_ context.Context, url string) (provider.Webhook, error) {
	p.made++
	h := provider.Webhook{ID: "p" + strconv.Itoa(p.made+1), URL: url, Active: true}
	p.hooks = append(p.hooks, h)
	h.Secret = "secret-of-the-plane-hook"
	return h, nil
}

func (p *planeHooks) UnregisterWebhook(_ context.Context, id string) error {
	p.hooks = slices.DeleteFunc(p.hooks, func(h provider.Webhook) bool { return h.ID == id })
	return nil
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type hookRows struct{ drafts []wire.EventDraft }

func (h *hookRows) Write(_ context.Context, d wire.EventDraft) error {
	h.drafts = append(h.drafts, d)
	return nil
}

// hooksRig is a home machine, its cloud and its vendors, all in memory.
type hooksRig struct {
	t *testing.T

	mu          sync.Mutex
	writes      []string // the changes at the cloud
	cloudHooks  map[string]int
	cloudPlane  map[string]string
	otherRepos  []string // of a second device
	otherOrgs   []string
	refuseStore bool // the cloud keeps no Plane secret

	code    *providertest.FakeCodeHost
	plane   *planeHooks
	plan    vendors.HookPlan
	unknown bool
	unset   bool
	owns    bool
	rows    hookRows
	account *vendors.Cloud
	hooks   *vendors.Hooks
	acts    *webserver.ActionBook
}

func (r *hooksRig) Accounts() []wire.AccountID {
	return []wire.AccountID{{Provider: "plane", ID: "acme"}, {Provider: "bigtimer", ID: "big"},
		{Provider: provider.BuiltinID, ID: provider.BuiltinAccount}}
}

func (r *hooksRig) Layer(wire.AccountID) provider.Layer { return provider.LayerTracker }

func (r *hooksRig) Provider(_ context.Context, id wire.AccountID) (provider.Provider, error) {
	switch id.Provider {
	case "github":
		return r.code, nil
	case "plane":
		return r.plane, nil
	}
	return providertest.NewFakeTracker(), nil
}

func (r *hooksRig) health() map[string]any {
	hooks, plane := []map[string]any{}, []map[string]any{}
	for _, repo := range slices.Sorted(maps.Keys(r.cloudHooks)) {
		hooks = append(hooks, map[string]any{"repo": repo, "hookId": r.cloudHooks[repo], "lastDelivery": nil})
	}
	for _, ws := range slices.Sorted(maps.Keys(r.cloudPlane)) {
		plane = append(plane, map[string]any{"workspace": ws, "hookId": r.cloudPlane[ws], "lastDelivery": nil})
	}
	return map[string]any{"hooks": hooks, "planeHooks": plane, "devices": []map[string]any{
		{"id": "A", "repos": []string{}, "orgs": []string{}},
		{"id": "B", "repos": r.otherRepos, "orgs": r.otherOrgs}}}
}

func (r *hooksRig) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	body, _ := io.ReadAll(req.Body)
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	write := func() { r.writes = append(r.writes, strings.TrimSpace(req.Method+" "+req.URL.Path+" "+string(body))) }
	var in struct {
		HookID json.RawMessage `json:"hookId"`
		Repos  []string        `json:"repos"`
		Orgs   []string        `json:"orgs"`
	}
	_ = json.Unmarshal(body, &in)
	repo, isRepo := strings.CutPrefix(req.URL.Path, "/v1/hooks/")
	ws, isPlane := strings.CutPrefix(req.URL.Path, "/v1/plane-hooks/")
	switch {
	case req.URL.Path == "/":
		reply(map[string]string{"app": "oversire-cloud", "version": "5"})
	case req.URL.Path == "/pair":
		reply(wire.PairResult{Token: "token-a", DeviceID: "A", Role: wire.DeviceRoleClient, Account: "acct", HookRoute: "r1"})
	case req.URL.Path == "/v1/whoami":
		reply(wire.WhoAmI{DeviceID: "A", Role: wire.DeviceRoleClient, Account: "acct", HookRoute: "r1"})
	case req.URL.Path == "/v1/webhook-secret":
		reply(map[string]string{"secret": "secret-of-the-account"})
	case req.URL.Path == "/v1/health":
		reply(r.health())
	case req.URL.Path == "/v1/devices/self":
		r.writes = append(r.writes, fmt.Sprintf("register %v %v", in.Repos, in.Orgs))
	case req.URL.Path == "/v1/config":
		write()
	case isRepo && req.Method == http.MethodPut:
		write()
		r.cloudHooks[repo], _ = strconv.Atoi(string(in.HookID))
	case isRepo:
		write()
		delete(r.cloudHooks, repo)
	case isPlane && req.Method == http.MethodPut:
		if r.refuseStore {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		// The secret is in the body: the row of the test keeps the id only.
		r.writes = append(r.writes, "PUT "+req.URL.Path+" "+string(in.HookID))
		_ = json.Unmarshal(in.HookID, new(string))
		id, _ := strconv.Unquote(string(in.HookID))
		r.cloudPlane[ws] = id
	case isPlane:
		write()
		delete(r.cloudPlane, ws)
	default:
		http.NotFound(w, req)
	}
}

// newHooksRig gives a home with the sign-in file, or with no sign-in when file is "".
func newHooksRig(t *testing.T, file string) *hooksRig {
	r := &hooksRig{t: t, cloudHooks: map[string]int{}, cloudPlane: map[string]string{}, owns: true,
		code:  providertest.NewFakeCodeHost(),
		plane: &planeHooks{FakeTracker: providertest.NewFakeTracker()},
	}
	dir := t.TempDir()
	vault := secret.NewKeychain(nil, "", "oversire.cloud", filepath.Join(dir, "v"), func(string) (string, error) { return "", exec.ErrNotFound })
	_, db := usagetest.OpenCore(t, time.Now)
	if file != "" {
		if err := os.WriteFile(filepath.Join(dir, "cloud.json"), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := vault.Set(context.Background(), "A", "token-a"); err != nil {
			t.Fatal(err)
		}
	}
	if err := vendors.MoveState(t.Context(), dir, db); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.DiscardHandler)
	var err error
	r.account, err = vendors.NewCloud(t.Context(), vendors.CloudOptions{
		DB: db, Vault: vault, Name: "mbp", Human: "me@example.com", Rows: &r.rows, Now: time.Now, Log: quiet,
		Hub: hub.Caller{HTTP: &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
			if req.Body == nil {
				req.Body = http.NoBody
			}
			rec := httptest.NewRecorder()
			r.serve(rec, req)
			return rec.Result(), nil
		})}},
		Home:   func() (bool, string) { return true, "mbp" },
		Tracks: func() ([]string, []string) { r.mu.Lock(); defer r.mu.Unlock(); return r.plan.Repos, r.plan.Workspaces },
		Status: func() vendors.CloudLive {
			health, _ := json.Marshal(r.health())
			return vendors.CloudLive{State: "live", Health: health}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.hooks = vendors.NewHooks(vendors.HooksOptions{Cloud: r.account, Vendors: r, Now: time.Now, Log: quiet,
		Owns:  func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.owns },
		Unset: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.unset },
		Plan:  func() (vendors.HookPlan, bool) { r.mu.Lock(); defer r.mu.Unlock(); return r.plan, !r.unknown },
	})
	r.acts = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: quiet})
	r.acts.Add(webserver.CloudActions(r.account)...)
	r.acts.Add(webserver.HookActions(r.account, r.hooks)...)
	return r
}

// signed gives the file of a sign-in. hooked "" is the file of a hand-over.
func signed(on bool, hooked string) string {
	if hooked != "" {
		hooked = `,"hooked":` + hooked
	}
	return fmt.Sprintf(`{"v":1,"hub":%q,"device":"A","hookRoute":"r1","on":%v%s}`, hookHub, on, hooked)
}

// set changes what the hooks read: the plan, unknown, unset and owns.
func (r *hooksRig) set(change func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change()
}

// follow changes the plan and waits for the run.
func (r *hooksRig) follow(repos []string, workspaces ...string) {
	r.set(func() { r.plan = vendors.HookPlan{Repos: repos, Workspaces: workspaces} })
	r.hooks.Changed()
	time.Sleep(6 * time.Second)
	synctest.Wait()
}

func (r *hooksRig) call(id, args, agent string) wire.AppCallResult {
	res, err := r.acts.Command(context.Background(), event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}, id, wire.ActionRequest{Args: json.RawMessage(args), Agent: agent})
	if err != nil {
		r.t.Fatal(id, err)
	}
	return res
}

// list gives the rows of an answer as "target state detail".
func (r *hooksRig) list(res wire.AppCallResult) []string {
	var d struct{ Hooks []vendors.HookRow }
	if res.Status != wire.AppCallOK || json.Unmarshal(res.Data, &d) != nil {
		r.t.Fatal(res.Status, res.Summary)
	}
	var out []string
	for _, h := range d.Hooks {
		out = append(out, strings.TrimSpace(h.Target+" "+h.State+" "+h.Detail))
	}
	return out
}

// want compares the changes at the cloud and the hooks at the vendors since the start.
func (r *hooksRig) want(writes []string, vendors string) {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.writes, writes) {
		r.t.Errorf("cloud: %q", r.writes)
	}
	var got []string
	names := strings.NewReplacer(newURL, "new", oldURL, "old", planeURL, "new")
	for _, repo := range slices.Sorted(maps.Keys(r.code.Hooks)) {
		for _, h := range r.code.Hooks[repo] {
			got = append(got, repo+"="+h.ID+":"+names.Replace(h.URL))
		}
	}
	for _, h := range r.plane.hooks {
		got = append(got, "plane="+h.ID+":"+names.Replace(h.URL))
	}
	if s := strings.Join(got, " "); s != vendors {
		r.t.Errorf("vendors: %q", s)
	}
}

func hookAt(id, url string, last int) provider.RepoWebhook {
	return provider.RepoWebhook{ID: id, URL: url, Active: true, LastStatus: last}
}

// The cloud cannot reach the store of the home, so it gets nothing of the built-in tracker.
func TestNoWorkSetForBuiltin(t *testing.T) {
	r := newHooksRig(t, signed(true, `{}`))
	if got := r.list(r.call("cloud.hooks", `{}`, "")); !slices.Equal(got, []string{"big pollingOnly polls only"}) {
		t.Error(got)
	}
}

func TestHooks(t *testing.T) {
	app, both := []string{"acme/app"}, []string{"acme/app", "acme/web"}
	const (
		none       = `{}`
		hasApp     = `{"repos":["acme/app"]}`
		hasBoth    = `{"repos":["acme/app","acme/web"]}`
		hasPlane   = `{"workspaces":["acme"]}`
		putApp     = `PUT /v1/hooks/acme/app {"hookId":1}`
		registered = "register [acme/app] []"
	)
	// left sets up a repo with a hook that the cloud knows.
	left := func(r *hooksRig) {
		r.code.Hooks["acme/web"], r.cloudHooks["acme/web"] = []provider.RepoWebhook{hookAt("7", newURL, 200)}, 7
	}
	for _, tc := range []struct {
		name string
		file string // the sign-in; "": none
		run  func(r *hooksRig)
	}{
		{"a new repo gets a hook, one time", signed(true, none), func(r *hooksRig) {
			r.follow(app)
			r.follow(app)
			r.want([]string{registered, putApp}, "acme/app=1:new")
			if r.code.Secrets["acme/app"] != "secret-of-the-account" {
				r.t.Error(r.code.Secrets)
			}
		}},
		{"many changes in 5 s make one run", signed(true, none), func(r *hooksRig) {
			for _, repos := range [][]string{app, both, app} {
				r.set(func() { r.plan = vendors.HookPlan{Repos: repos} })
				r.hooks.Changed()
				time.Sleep(time.Second)
			}
			time.Sleep(6 * time.Second)
			r.want([]string{registered, putApp}, "acme/app=1:new")
		}},
		{"a repo that left loses its hook", signed(true, hasBoth), func(r *hooksRig) {
			left(r)
			r.follow(app)
			r.want([]string{registered, "DELETE /v1/hooks/acme/web"}, "")
		}},
		{"another machine follows the repo that left", signed(true, hasBoth), func(r *hooksRig) {
			left(r)
			r.otherRepos = []string{"Acme/Web"}
			r.follow(app)
			r.want([]string{registered}, "acme/web=7:new")
		}},
		{"a workspace that left loses its hook", signed(true, hasPlane), func(r *hooksRig) {
			r.plane.hooks, r.cloudPlane["acme"] = []provider.Webhook{{ID: "p1", URL: planeURL, Active: true}}, "p1"
			r.follow(nil)
			r.want([]string{"register [] []", "DELETE /v1/plane-hooks/acme"}, "")
		}},
		{"a Plane account that goes loses its hook, also when another machine uses it", signed(true, hasPlane), func(r *hooksRig) {
			r.plane.hooks, r.cloudPlane["acme"] = []provider.Webhook{{ID: "p1", URL: planeURL, Active: true}}, "p1"
			r.otherOrgs = []string{"plane:acme"}
			if err := r.hooks.Forget(context.Background(), "acme"); err != nil {
				r.t.Error(err)
			}
			r.want([]string{"DELETE /v1/plane-hooks/acme"}, "")
		}},
		{"a hook at the old address: one hook stays", signed(true, none), func(r *hooksRig) {
			r.code.Hooks["acme/app"] = []provider.RepoWebhook{hookAt("8", oldURL, 200), hookAt("9", newURL, 200)}
			r.follow(app)
			r.want([]string{registered, `PUT /v1/hooks/acme/app {"hookId":9}`}, "acme/app=9:new")
		}},
		{"a hook only at the old address moves", signed(true, none), func(r *hooksRig) {
			r.code.Hooks["acme/app"] = []provider.RepoWebhook{hookAt("8", oldURL, 200)}
			r.follow(app)
			r.want([]string{registered, `PUT /v1/hooks/acme/app {"hookId":8}`}, "acme/app=8:new")
		}},
		{"no admin access", signed(true, none), func(r *hooksRig) {
			r.code.NoAdmin["acme/app"] = true
			r.follow(app)
			res := r.call("cloud.hooks", `{}`, "")
			if got := r.list(res); !slices.Equal(got, []string{"acme/app pollingOnly No admin access", "big pollingOnly polls only"}) ||
				!strings.Contains(string(res.Data), "gh auth refresh -s admin:repo_hook") {
				r.t.Error(got, string(res.Data))
			}
			r.want([]string{registered}, "")
		}},
		{"a wrong secret, then a repair", signed(true, hasApp), func(r *hooksRig) {
			r.set(func() { r.plan = vendors.HookPlan{Repos: app} })
			r.code.Hooks["acme/app"], r.cloudHooks["acme/app"] = []provider.RepoWebhook{hookAt("1", newURL, 401)}, 1
			if got := r.list(r.call("cloud.hooks", `{}`, "")); got[0] != "acme/app error Secret mismatch (401)" {
				r.t.Error(got)
			}
			if res := r.call("cloud.repairHooks", `{}`, "claude s1"); res.Status != wire.AppCallNotAllowed {
				r.t.Error("an agent repaired", res.Summary)
			}
			if res := r.call("cloud.repairHooks", `{"targets":["acme/other"]}`, ""); res.Summary != "You do not follow acme/other." {
				r.t.Error(res.Summary)
			}
			for _, id := range []string{"cloud.repairHooks", "cloud.hooks"} { // the answer of the repair stays 60 s
				if got := r.list(r.call(id, `{}`, "")); got[0] != "acme/app waiting" {
					r.t.Error(id, got)
				}
			}
			r.want([]string{putApp}, "acme/app=1:new")
		}},
		{"Plane with no secret in the cloud, and Big Timer", signed(true, hasPlane), func(r *hooksRig) {
			r.set(func() { r.plan = vendors.HookPlan{Workspaces: []string{"acme"}} })
			r.plane.hooks = []provider.Webhook{{ID: "p1", URL: planeURL, Active: true}}
			if got := r.list(r.call("cloud.hooks", `{}`, "")); !slices.Equal(got,
				[]string{"acme error The relay has no secret. Repair it.", "big pollingOnly polls only"}) {
				r.t.Error(got)
			}
			// The second repair finds a good hook and keeps it.
			for range 2 {
				if got := r.list(r.call("cloud.repairHooks", `{"targets":["ACME"]}`, "")); got[0] != "acme waiting" {
					r.t.Error(got)
				}
			}
			r.want([]string{`PUT /v1/plane-hooks/acme "p2"`}, "plane=p2:new")
		}},
		{"the cloud does not save the Plane secret", signed(true, none), func(r *hooksRig) {
			r.refuseStore = true
			r.set(func() { r.plan = vendors.HookPlan{Workspaces: []string{"acme"}} })
			if got := r.list(r.call("cloud.repairHooks", `{}`, "")); got[0] != "acme error The relay did not save the secret" {
				r.t.Error(got)
			}
			r.want(nil, "")
		}},
		{"not the owner", signed(true, none), func(r *hooksRig) {
			r.set(func() { r.owns = false })
			r.follow(app)
			r.want(nil, "")
		}},
		{"live updates off", signed(false, none), func(r *hooksRig) {
			r.follow(app)
			r.want(nil, "")
		}},
		// A bad settings file, a lost catalog and an owner with no list all give an unknown plan.
		{"an unknown plan removes no hook", signed(true, hasBoth), func(r *hooksRig) {
			left(r)
			r.set(func() { r.unknown = true })
			r.follow(nil)
			if res := r.call("cloud.repairHooks", `{}`, ""); res.Status != wire.AppCallNotAllowed {
				r.t.Error(res.Summary)
			}
			r.set(func() { r.unknown = false })
			r.follow(both)
			r.want(nil, "acme/web=7:new")
		}},
		{"the first plan after a hand-over makes no hook", signed(true, ""), func(r *hooksRig) {
			r.follow(app)
			r.want(nil, "")
			r.follow(both)
			r.want([]string{"register [acme/app acme/web] []", `PUT /v1/hooks/acme/web {"hookId":1}`}, "acme/web=1:new")
		}},
		{"a login to another account makes no hook and gives the number", "", func(r *hooksRig) {
			r.set(func() { r.plan = vendors.HookPlan{Repos: both} })
			const text = "2 of your repos and workspaces have no webhook for this account. Run oversire cloud hooks repair."
			if res := r.call("cloud.login", `{"url":"`+hookHub+`","credential":"ABCD-EFGH"}`, ""); !strings.HasSuffix(res.Summary, " "+text) {
				r.t.Error(res.Summary)
			}
			r.follow(both)
			r.want([]string{"register [acme/app acme/web] []"}, "")
			if res := r.call("cloud.status", `{}`, ""); !strings.Contains(string(res.Data), `"missingHooks":2,"missingText":"`+text) {
				r.t.Error(string(res.Data))
			}
			// The same account again: the plan stays, and nothing is new.
			r.call("cloud.logout", `{}`, "")
			if res := r.call("cloud.login", `{"url":"`+hookHub+`","credential":"ABCD-EFGH"}`, ""); strings.Contains(res.Summary, "webhook") {
				r.t.Error(res.Summary)
			}
		}},
		{"a login with no settings, then the first repo gets a hook", "", func(r *hooksRig) {
			r.set(func() { r.unknown, r.unset = true, true })
			if res := r.call("cloud.login", `{"url":"`+hookHub+`","credential":"ABCD-EFGH"}`, ""); strings.Contains(res.Summary, "webhook") {
				r.t.Error(res.Summary)
			}
			r.set(func() { r.unknown = false })
			r.follow(app)
			r.want([]string{"register [] []", registered, putApp}, "acme/app=1:new")
		}},
		{"the retention", signed(true, none), func(r *hooksRig) {
			for args, want := range map[string]wire.AppCallStatus{`{"hours":0}`: wire.AppCallNotAllowed, `{"hours":721}`: wire.AppCallNotAllowed} {
				if res := r.call("cloud.setRetention", args, ""); res.Status != want {
					r.t.Error(args, res.Summary)
				}
			}
			if res := r.call("cloud.setRetention", `{"hours":48}`, "claude s1"); res.Status != wire.AppCallOK {
				r.t.Error(res.Summary)
			}
			r.want([]string{`PUT /v1/config {"retentionHours":48}`}, "")
			if d := r.rows.drafts; len(d) != 1 || d[0].Kind != wire.KindSettingsChanged || d[0].ActorType != wire.ActorAgent ||
				!strings.Contains(string(d[0].Payload), `"keys":["retentionHours"]`) {
				r.t.Error(d)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newHooksRig(t, tc.file)
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { r.hooks.Run(ctx); close(done) }()
				defer func() { cancel(); <-done }()
				// The run of the start sees an empty plan.
				r.set(func() { r.unknown = true })
				time.Sleep(6 * time.Second)
				r.set(func() { r.unknown = false })
				tc.run(r)
			})
		})
	}
}
