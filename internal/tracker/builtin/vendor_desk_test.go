package builtin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/adapter/bigtimer"
	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/adapter/github/actions"
	"github.com/oversire/cli/internal/adapter/plane"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet/fleettest"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/tracker/builtin"
	"github.com/oversire/cli/internal/vendors"
)

// fakeTracker is the fake tracker with the account that a real adapter gives.
type fakeTracker struct {
	*adaptertest.FakeTracker
	account vendors.AccountID
}

func (f fakeTracker) ID() string                 { return f.account.Provider }
func (f fakeTracker) Account() vendors.AccountID { return f.account }

// fakeVault is the secret store of the machine.
type fakeVault struct {
	values map[string]string
	fail   error // the answer of Set
}

func (v *fakeVault) Set(_ context.Context, account, value string) error {
	if v.fail != nil {
		return v.fail
	}
	v.values[account] = value
	return nil
}

func (v *fakeVault) Get(_ context.Context, account string) (string, error) {
	if s, ok := v.values[account]; ok {
		return s, nil
	}
	return "", errors.New("no value")
}

func (v *fakeVault) Delete(_ context.Context, account string) { delete(v.values, account) }

// oldHome answers TakeHome with its records, so the store gets accounts with no token.
type oldHome struct{ records []vendors.Record }

func (h *oldHome) Do(_ context.Context, _, _, _ string, _, out any) error {
	b, err := json.Marshal(h.records)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// env is one home daemon.
type env struct {
	t        *testing.T
	db       *store.DB
	vault    *fakeVault
	plan     vendors.Plan
	log      bytes.Buffer
	a        *vendors.Accounts
	old      oldHome
	builtin  []vendors.AccountID
	onChange func([]vendors.AccountID)
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := fleettest.DB(t, t.TempDir())
	e := &env{t: t, db: db, vault: &fakeVault{values: map[string]string{}}}
	e.open()
	return e
}

// open makes the store again from core.db, as a daemon start does.
func (e *env) open() {
	e.t.Helper()
	a, err := vendors.NewAccounts(e.t.Context(), vendors.Options{
		Vault: e.vault, DB: e.db, Log: slog.New(slog.NewTextHandler(&e.log, nil)), Peers: &e.old, Builtin: e.builtin,
		Home: func() bool { return true }, Plan: func() vendors.Plan { return e.plan },
		OnChange: func(ids []vendors.AccountID) {
			if e.onChange != nil {
				e.onChange(ids)
			}
		},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.a = a
}

// tokenRow is one account with its token.
type tokenRow struct {
	account vendors.AccountID
	values  map[string]string
	token   string
}

func secretRow(name, token string, values map[string]string) tokenRow {
	provider, id, _ := strings.Cut(name, ":")
	return tokenRow{vendors.AccountID{Provider: provider, ID: id}, values, token}
}

func acct(name, value, token string) tokenRow {
	return secretRow(name, token, map[string]string{"v": value})
}

// seed puts tracker accounts in the store. A row with no token is an account of an old home.
func (e *env) seed(rows ...tokenRow) {
	e.t.Helper()
	for _, s := range rows {
		switch {
		case s.account.Provider == "github" || s.account.Provider == "github-actions": // the plan gives them
		case s.token != "":
			if err := e.a.Save(context.Background(), s.account, s.values, s.token); err != nil {
				e.t.Fatal(err)
			}
		default:
			e.old.records = []vendors.Record{{Account: s.account, Values: s.values, Origin: vendors.FromDaemon}}
			if _, _, err := e.a.TakeHome(context.Background(), "", ""); err != nil {
				e.t.Fatal(err)
			}
		}
	}
}

func (e *env) token(name string) string {
	e.t.Helper()
	provider, id, _ := strings.Cut(name, ":")
	v, err := e.a.Token(context.Background(), vendors.AccountID{Provider: provider, ID: id})
	if err != nil && !errors.Is(err, vendors.ErrNoToken) {
		e.t.Fatal(err)
	}
	return v
}

// deskWorld is the home daemon mba with fake trackers and a fake gh.
type deskWorld struct {
	*env
	providers *vendors.Registry
	onCheck   func(vendors.AccountID)
	live      func(vendors.AccountID) string
	desk      *vendors.Desk
	book      *webserver.ActionBook
	rows      *fakeRows
	probe     error    // the answer of each tracker probe
	made      []string // the token of each tracker adapter
	gh        *adaptertest.Answers
	forget    error    // the answer of Forget
	steps     []string // the calls of Forget and Dropped, with the token state at the call
}

var deskTime = time.UnixMilli(1_700_000_000_000)

func newDesk(t *testing.T) *deskWorld {
	t.Helper()
	w := &deskWorld{env: newEnv(t), rows: &fakeRows{}, gh: adaptertest.NewAnswers()}
	w.gh.On("GET", "user", adaptertest.Answer{Body: `{"id":1,"login":"ada","name":"Ada"}`})
	fake := func(d vendors.Descriptor) vendors.Descriptor {
		real := d.Make
		d.Make = func(a vendors.Account) (vendors.Adapter, error) {
			p, err := real(a)
			if err != nil {
				return nil, err
			}
			w.made = append(w.made, a.Token)
			f := adaptertest.NewFakeTracker()
			f.Err = w.probe
			return fakeTracker{f, p.Account()}, nil
		}
		return d
	}
	log := slog.New(slog.NewTextHandler(&w.log, nil))
	gates := vendors.NewGates(vendors.GatesOptions{})
	gh := github.Env{Runner: adaptertest.GH(w.gh), Gates: gates, Now: time.Now, Log: log}
	w.openDesk(vendors.NewRegistry(fake(plane.Descriptor(plane.Env{HTTP: http.DefaultClient, Gates: gates, Now: time.Now, Log: log})), fake(bigtimer.Descriptor(bigtimer.Env{HTTP: http.DefaultClient, Now: time.Now})), github.Descriptor(gh),
		actions.Descriptor(gh), fake(builtin.Descriptor(nil, nil))))
	return w
}

// openDesk makes the desk and its action table on the accounts of now.
func (w *deskWorld) openDesk(providers *vendors.Registry) {
	w.providers = providers
	log := slog.New(slog.NewTextHandler(&w.log, nil))
	step := func(name, account string) {
		_, token := w.vault.values[account]
		w.steps = append(w.steps, fmt.Sprintf("%s %s %v", name, account, token))
	}
	w.desk = vendors.NewDesk(vendors.DeskOptions{
		Accounts: w.a, Providers: providers, Rows: w.rows, Machine: "mba", Now: func() time.Time { return deskTime }, Log: log,
		Forget: func(_ context.Context, workspace string) error {
			step("forget", "plane:"+workspace)
			return w.forget
		},
		Dropped: func(_ context.Context, _ event.Actor, id vendors.AccountID) error {
			step("dropped", id.Provider+":"+id.ID)
			return nil
		},
		OnCheck: func(id vendors.AccountID) {
			if w.onCheck != nil {
				w.onCheck(id)
			}
		},
		Live: func(id vendors.AccountID) string {
			if w.live != nil {
				return w.live(id)
			}
			return ""
		},
	})
	w.book = webserver.NewActionBook(webserver.ActionOptions{Machine: "mba", Log: log})
	w.book.Add(webserver.VendorAccountActions(w.desk)...)
}

// vcall is one action call of a CLI on the machine from.
type vcall struct {
	from, action string
	args         json.RawMessage
	agent        string
}

func (c vcall) send(ctx context.Context, book *webserver.ActionBook) (coreapp.AppCallResult, error) {
	via := "cli"
	if c.from != "mba" {
		via = "cli@" + c.from
	}
	return book.Command(ctx, event.Actor{Type: event.ActorHuman, Via: via, Machine: c.from}, c.action,
		coreapp.ActionRequest{Args: c.args, Agent: c.agent})
}

func deskCall(action string, args any) vcall {
	b, _ := json.Marshal(args)
	return humanCall("vendorAccount."+action, b)
}

// humanCall is the call of a person at the CLI of mba.
func humanCall(action string, args json.RawMessage) vcall {
	return vcall{from: "mba", action: action, args: args}
}

func addCall(vendor, token string, values map[string]string, replace bool) vcall {
	return deskCall("add", vendors.VendorAccountAddArgs{Provider: vendor, Values: values, Token: token, Replace: replace})
}

// editCall is the save of the account form: it names the account that it changes.
func editCall(replacing, token string, values map[string]string) vcall {
	return deskCall("add", vendors.VendorAccountAddArgs{Provider: "plane", Values: values, Token: token, Replacing: replacing})
}

func oneCall(action, account string) vcall {
	return deskCall(action, map[string]string{"account": account})
}

var acme = map[string]string{"workspace": "acme"}

// take wants an answer of the daemon.
func (w *deskWorld) take(c vcall) coreapp.AppCallResult {
	w.t.Helper()
	res, err := c.send(context.Background(), w.book)
	if err != nil {
		w.t.Fatal(err, res)
	}
	return res
}

func (w *deskWorld) ok(c vcall) coreapp.AppCallResult {
	w.t.Helper()
	res := w.take(c)
	if res.Status != coreapp.AppCallOK {
		w.t.Fatal(res.Status, res.Summary)
	}
	return res
}

func TestDeskAccess(t *testing.T) {
	remote := func(c vcall) vcall { c.from = "mbp"; return c }
	agent := func(c vcall) vcall { c.agent = "claude s1"; return c }
	for _, tc := range []struct {
		name    string
		call    vcall
		refusal string // of a notAllowed answer
	}{
		{name: "an add", call: addCall("plane", "t", map[string]string{"workspace": "two"}, false)},
		{name: "an agent adds", call: agent(addCall("plane", "t", acme, false)),
			refusal: "An agent cannot run vendorAccount.add. Ask the user to run it."},
		{name: "a remove from an other machine", call: remote(oneCall("remove", "app")),
			refusal: "vendorAccount.remove runs only from a CLI on mba."},
		{name: "a remove", call: oneCall("remove", "plane:app")},
		{name: "a list from an other machine", call: remote(agent(deskCall("list", nil)))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDesk(t)
			w.seed(acct("plane:app", "1", "t"))
			res := w.take(tc.call)
			want := coreapp.AppCallOK
			if tc.refusal != "" {
				want = coreapp.AppCallNotAllowed
			}
			if res.Status != want || tc.refusal != "" && res.Summary != tc.refusal {
				t.Error(res.Status, res.Summary)
			}
		})
	}
}

func TestAdd(t *testing.T) {
	const follow = " accounts follow the repo picker. Add or remove them in Settings › Accounts and sync."
	bt := map[string]string{"server": "https://bt.example.com:8443/"}
	other := map[string]string{"workspace": "other"}
	exists := func(w *deskWorld) { w.ok(addCall("plane", "old", acme, false)) }
	two := func(w *deskWorld) { exists(w); w.ok(addCall("plane", "theirs", other, false)) }
	for _, tc := range []struct {
		name    string
		setup   func(*deskWorld)
		call    vcall
		probe   error
		status  coreapp.AppCallStatus
		summary string
		token   string // of plane:acme after the call
		moved   string // of plane:other after the call
		rows    int    // the rows of a good call; 0 is 1
	}{
		{name: "good", call: addCall(" Plane ", " tok ", acme, false), status: coreapp.AppCallOK, summary: "Account plane:acme added. Connected as Me.", token: "tok"},
		{name: "a server with a slash", call: addCall("bigtimer", "tok", bt, false), status: coreapp.AppCallOK,
			summary: "Account bigtimer:bt.example.com:8443 added. Connected as Me."},
		{name: "replace", setup: exists, call: addCall("plane", "new", acme, true), status: coreapp.AppCallOK,
			summary: "Account plane:acme saved. Connected as Me.", token: "new"},
		{name: "replace with a token of spaces", setup: exists, status: coreapp.AppCallOK,
			call:    addCall("plane", "  ", map[string]string{"workspace": "acme", "host": "https://other.example.com"}, true),
			summary: "Account plane:acme saved. Connected as Me.", token: "old"},
		{name: "edit with no token", setup: exists, call: editCall("plane:acme", "", acme), status: coreapp.AppCallOK,
			summary: "Account plane:acme saved. Connected as Me.", token: "old"},
		{name: "edit with another workspace", setup: exists, call: editCall("plane:acme", "", other), status: coreapp.AppCallOK,
			summary: "Account plane:other saved. Connected as Me.", moved: "old", rows: 2},
		{name: "edit to a workspace that exists", setup: two, call: editCall("plane:acme", "", other),
			summary: "OverSire has the account plane:other already. To change it, run oversire vendor account add with --replace.",
			token:   "old", moved: "theirs"},
		{name: "edit of an unknown account", call: editCall("plane:nope", "tok", acme),
			summary: "OverSire has no account plane:nope. Run oversire vendor account ls."},
		{name: "edit of an account of another vendor", setup: func(w *deskWorld) { w.ok(addCall("bigtimer", "tok", bt, false)) },
			call: editCall("bigtimer:bt.example.com:8443", "", acme), summary: "bigtimer:bt.example.com:8443 is not an account of Plane."},
		{name: "replace with no stored token", setup: func(w *deskWorld) { w.seed(secretRow("plane:acme", "", acme)) },
			call: addCall("plane", "", acme, true), summary: "Fill in API token."},
		{name: "exists", setup: exists, call: addCall("plane", "new", acme, false),
			summary: "OverSire has the account plane:acme already. To change it, run oversire vendor account add with --replace.", token: "old"},
		{name: "replace with no account", call: addCall("plane", "new", acme, true),
			summary: "OverSire has no account plane:acme. Run oversire vendor account ls."},
		{name: "a failed probe", call: addCall("plane", "tok", acme, false), probe: vendors.ErrUnauthorized, status: coreapp.AppCallFailed,
			summary: "The token is not valid. Nothing was saved."},
		{name: "a failed probe of a replace", setup: exists, call: addCall("plane", "new", acme, true), probe: vendors.ErrUnauthorized,
			status: coreapp.AppCallFailed, summary: "The token is not valid. Nothing was saved.", token: "old"},
		{name: "a bad server", call: addCall("bigtimer", "tok", map[string]string{"server": "http://bt.example.com"}, false),
			status: coreapp.AppCallFailed, summary: "A server that is not local needs an https URL. Nothing was saved."},
		{name: "no field", call: addCall("plane", "", nil, false), summary: "Fill in Workspace, API token."},
		{name: "a bad URL", call: addCall("bigtimer", "tok", map[string]string{"server": "ftp://x"}, false),
			summary: "Server URL must start with https:// or http://"},
		{name: "an unknown field", call: addCall("plane", "tok", map[string]string{"workspace": "acme", "token": "x"}, false),
			summary: "The provider has no field token. Give workspace, host."},
		{name: "no provider", call: addCall(" ", "tok", nil, false), summary: "Give the provider, for example plane."},
		{name: "an unknown provider", call: addCall("Jira", "tok", nil, false), summary: "OverSire has no provider jira. Give plane or bigtimer."},
		{name: "github", call: addCall("github", "tok", nil, false), summary: "GitHub" + follow},
		{name: "github actions", call: addCall("github-actions", "tok", nil, false), summary: "GitHub Actions" + follow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDesk(t)
			if tc.setup != nil {
				tc.setup(w)
			}
			before := len(w.rows.all())
			w.probe, w.made = tc.probe, nil
			res := w.take(tc.call)
			if tc.status == "" {
				tc.status = coreapp.AppCallNotAllowed
			}
			if res.Status != tc.status || res.Summary != tc.summary {
				t.Errorf("%s %q", res.Status, res.Summary)
			}
			if got, moved := w.token("plane:acme"), w.token("plane:other"); got != tc.token || moved != tc.moved {
				t.Errorf("tokens %q %q, want %q %q", got, moved, tc.token, tc.moved)
			}
			rows := 0
			if res.Status == coreapp.AppCallOK {
				rows = max(1, tc.rows)
			}
			if wrote := len(w.rows.all()) - before; wrote != rows {
				t.Error("rows", wrote)
			}
			if tc.setup == nil && strings.HasPrefix(tc.summary, "Fill in") && len(w.made) != 0 {
				t.Error("an adapter with no token")
			}
		})
	}
}

func TestAddRowAndSavedValues(t *testing.T) {
	w := newDesk(t)
	w.ok(addCall("plane", "tok", map[string]string{"workspace": " acme ", "host": "https://plane.example.com/"}, false))
	row := w.rows.all()[0]
	var payload map[string]any
	if err := json.Unmarshal(row.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"scope": "vendor", "account": "plane:acme", "provider": "plane", "action": "created", "secret": true,
		"fields": []any{"host", "workspace"}}
	if row.Kind != vendors.KindAccountChanged || row.ID != "account:mba:1700000000000" || row.ActorType != event.ActorHuman || row.Via != "cli" ||
		!reflect.DeepEqual(payload, want) {
		t.Errorf("%+v %v", row, payload)
	}
	// A save with no token keeps the token.
	w.ok(editCall("plane:acme", "", map[string]string{"workspace": "acme", "host": "https://plane.example.com"}))
	if row = w.rows.all()[1]; row.Via != "cli" || string(row.Payload) != `{"account":"plane:acme","action":"saved","provider":"plane","scope":"vendor"}` {
		t.Error(row.Via, string(row.Payload))
	}
	w.open() // the record is in the index file, as one of the daemon
	saved := []vendors.Record{{Account: vendors.AccountID{Provider: "plane", ID: "acme"}, Origin: vendors.FromDaemon, HasToken: true,
		Values: map[string]string{"workspace": "acme", "host": "https://plane.example.com"}}}
	if got := w.a.List(); !reflect.DeepEqual(got, saved) {
		t.Errorf("%+v", got)
	}
}

func TestAddHidesTheToken(t *testing.T) {
	const marker = "marker-7f3a9c"
	for _, tc := range []struct {
		name  string
		call  vcall
		setup func(*deskWorld)
	}{
		{name: "good", call: addCall("plane", marker, acme, false)},
		{name: "a failed probe", call: addCall("plane", marker, acme, false), setup: func(w *deskWorld) { w.probe = vendors.ErrForbidden }},
		{name: "the vault fails", call: addCall("plane", marker, acme, false),
			setup: func(w *deskWorld) { w.vault.fail = vendors.Vendor("x", marker) }},
		{name: "a bad value", call: humanCall("vendorAccount.add",
			json.RawMessage(`{"provider":"plane","values":{"workspace":["`+marker+`"]},"token":"`+marker+`"}`))},
		{name: "a bad token type", call: humanCall("vendorAccount.add",
			json.RawMessage(`{"provider":"plane","token":["`+marker+`"]}`))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDesk(t)
			if tc.setup != nil {
				tc.setup(w)
			}
			res := w.take(tc.call)
			answer, _ := json.Marshal(res)
			rows, _ := json.Marshal(w.rows.all())
			index, _ := w.db.Docs("vendors.accounts").All(t.Context())
			for where, text := range map[string]string{"result": string(answer), "rows": string(rows), "database": fmt.Sprintf("%s", index), "log": w.log.String()} {
				if strings.Contains(text, marker) {
					t.Errorf("the token is in the %s: %s", where, text)
				}
			}
		})
	}
}

func TestDeskCheck(t *testing.T) {
	synced := func(w *deskWorld) {
		w.plan.Owners = map[string][]string{"oversire": nil}
		w.seed(acct("plane:acme", "1", "tok"), acct("bigtimer:acme", "1", "tok"),
			secretRow("plane:bare", "", map[string]string{"workspace": "bare"}))
	}
	for _, tc := range []struct {
		name, account string
		probe         error
		status        coreapp.AppCallStatus
		summary       string
		state         []string // state, user, problem of the account
	}{
		{name: "good", account: "PLANE:ACME", status: coreapp.AppCallOK, summary: "Account plane:acme is ok. Connected as Me.",
			state: []string{"ok", "Me", ""}},
		{name: "refused by the vendor", account: "plane:acme", probe: vendors.ErrUnauthorized, status: coreapp.AppCallFailed,
			summary: "Account plane:acme failed: The token is not valid.", state: []string{"failed", "", "The token is not valid"}},
		{name: "no token", account: "bare", status: coreapp.AppCallFailed, summary: "Account bare failed: The account has no token.",
			state: []string{"failed", "", "The account has no token."}},
		{name: "unknown", account: "nope", status: coreapp.AppCallNotAllowed, summary: "OverSire has no account nope. Run oversire vendor account ls."},
		{name: "two accounts", account: "acme", status: coreapp.AppCallNotAllowed,
			summary: "acme is bigtimer:acme or plane:acme. Give <provider>:<id>."},
		{name: "github actions", account: "github-actions:oversire", status: coreapp.AppCallOK,
			summary: "Account github-actions:oversire is ok. Connected as Ada.", state: []string{"ok", "Ada", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDesk(t)
			synced(w)
			w.probe = tc.probe
			res := w.take(oneCall("check", tc.account))
			if res.Status != tc.status || res.Summary != tc.summary {
				t.Errorf("%s %q", res.Status, res.Summary)
			}
			if len(w.rows.all()) != 0 {
				t.Error("a check wrote a row")
			}
			if tc.state == nil {
				return
			}
			provider, id, _ := strings.Cut(strings.ToLower(tc.account), ":")
			if id == "" {
				provider, id = "plane", provider
			}
			state, user, problem := w.desk.State(vendors.AccountID{Provider: provider, ID: id})
			if got := []string{state, user, problem}; !reflect.DeepEqual(got, tc.state) {
				t.Errorf("%q", got)
			}
		})
	}
}

func TestDeskList(t *testing.T) {
	w := newDesk(t)
	w.seed(secretRow("plane:acme", "tok", map[string]string{"workspace": "acme"}),
		secretRow("bigtimer:bt.example.com", "", map[string]string{"server": "https://bt.example.com"}))
	w.plan = vendors.Plan{Owners: map[string][]string{"flarco": {"flarco/a"}},
		Links: []vendors.VendorProjectLink{link("SLING", "plane:acme"), link("OVERSIRE", "plane:acme")}}
	res := w.ok(deskCall("list", nil))
	row := func(id, name, layer, auth, secret string, values map[string]string, projects ...string) vendors.VendorAccountRow {
		vendor, _, _ := strings.Cut(id, ":")
		return vendors.VendorAccountRow{ID: id, Provider: vendor, DisplayName: name, Layer: layer, Values: values, Auth: strings.Fields(auth),
			Secret: secret, State: "notChecked", Projects: append([]string{}, projects...)}
	}
	want := []vendors.VendorAccountRow{
		row("bigtimer:bt.example.com", "Big Timer", "tracker", "token", "missing", map[string]string{"server": "https://bt.example.com"}),
		row("github-actions:flarco", "GitHub Actions", "ci", "cli:gh token", "gh", map[string]string{"owner": "flarco", "repos": "flarco/a"}),
		row("github:flarco", "GitHub", "codeHost", "cli:gh", "gh", map[string]string{"owner": "flarco", "repos": "flarco/a"}),
		row("plane:acme", "Plane", "tracker", "token", "set", map[string]string{"workspace": "acme"}, "OVERSIRE", "SLING"),
	}
	if got := data[[]vendors.VendorAccountRow](t, res); res.Summary != "4 vendor accounts." || !reflect.DeepEqual(got, want) {
		t.Errorf("%s %+v", res.Summary, got)
	}
}

func TestDeskRemove(t *testing.T) {
	w := newDesk(t)
	w.ok(addCall("plane", "tok", acme, false))
	w.plan.Owners = map[string][]string{"flarco": nil}
	if res := w.take(oneCall("remove", "github:flarco")); res.Status != coreapp.AppCallNotAllowed || !strings.Contains(res.Summary, "repo picker") {
		t.Error(res)
	}
	// A webhook that stays does not stop the removal.
	w.forget = errors.New("no cloud")
	res := w.ok(oneCall("remove", "acme"))
	if res.Summary != "Account plane:acme removed." || data[vendors.VendorAccountRow](t, res).ID != "plane:acme" {
		t.Error(res.Summary, string(res.Data))
	}
	// The webhook goes while the token is there, and the picks go after it.
	if want := []string{"forget plane:acme true", "dropped plane:acme false"}; !slices.Equal(w.steps, want) {
		t.Errorf("%q", w.steps)
	}
	w.open()
	if len(w.a.Stored()) != 0 || len(w.vault.values) != 0 {
		t.Error("the account or its token is there", w.a.List(), len(w.vault.values))
	}
	row := w.rows.all()[1]
	if row.Kind != vendors.KindAccountRemoved || string(row.Payload) != `{"account":"plane:acme","provider":"plane","scope":"vendor"}` {
		t.Error(row.Kind, string(row.Payload))
	}
	// Big Timer has no webhook.
	w.steps = nil
	w.ok(addCall("bigtimer", "tok", map[string]string{"server": "https://bt.example.com"}, false))
	w.ok(oneCall("remove", "bt.example.com"))
	if want := []string{"dropped bigtimer:bt.example.com false"}; !slices.Equal(w.steps, want) {
		t.Errorf("%q", w.steps)
	}
}

// The account of the built-in tracker exists with no saved account and no token.
func TestDeskBuiltinNoToken(t *testing.T) {
	w := newDesk(t)
	w.builtin = w.providers.Builtin()
	w.open()
	w.openDesk(w.providers)
	id := vendors.AccountID{Provider: "oversire", ID: "home"}
	if _, err := w.desk.Provider(context.Background(), id); err != nil || !slices.Contains(w.desk.Accounts(), id) {
		t.Fatal(err, w.desk.Accounts())
	}
	rows := data[[]vendors.VendorAccountRow](t, w.ok(deskCall("list", nil)))
	if len(rows) != 1 || rows[0].Secret != "none" || !slices.Equal(rows[0].Auth, []string{"builtin"}) {
		t.Fatalf("%+v", rows)
	}
	const refusal = "OverSire is a part of the daemon. Its account always exists, with no token."
	for _, c := range []vcall{addCall("oversire", "t", nil, false), oneCall("remove", "oversire:home")} {
		if res := w.take(c); res.Status != coreapp.AppCallNotAllowed || res.Summary != refusal {
			t.Error(c.action, res.Status, res.Summary)
		}
	}
	// A new home has its own one: the move does not copy it.
	if len(w.a.Stored()) != 0 || len(w.vault.values) != 0 {
		t.Error(w.a.Stored(), len(w.vault.values))
	}
}

func TestProviderFollowsTheToken(t *testing.T) {
	w := newDesk(t)
	id := vendors.AccountID{Provider: "plane", ID: "acme"}
	get := func() vendors.Adapter {
		p, err := w.desk.Provider(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	values := map[string]string{"workspace": "acme"}
	w.seed(secretRow("plane:acme", "one", values))
	first := get()
	if get() != first {
		t.Error("a new instance with no change")
	}
	w.seed(secretRow("plane:acme", "two", values))
	if get() == first || w.made[len(w.made)-1] != "two" {
		t.Error("the instance has the old token", w.made)
	}
}

// The probe of the three vendors with real logins: add for the trackers, check for GitHub Actions with gh.
func TestDeskLive(t *testing.T) {
	if os.Getenv("OVERSIRE_LIVE") != "1" {
		t.Skip("set OVERSIRE_LIVE=1")
	}
	w := newDesk(t)
	log := slog.New(slog.NewTextHandler(&w.log, nil))
	gates := vendors.NewGates(vendors.GatesOptions{})
	gh := github.Env{Runner: proc.Local{}, Gates: gates, Now: time.Now, Log: log}
	w.openDesk(vendors.NewRegistry(plane.Descriptor(plane.Env{HTTP: http.DefaultClient, Gates: gates, Now: time.Now, Log: log}), bigtimer.Descriptor(bigtimer.Env{HTTP: http.DefaultClient, Now: time.Now}), github.Descriptor(gh), actions.Descriptor(gh)))
	for vendor, login := range map[string]struct {
		token  string
		values map[string]string
	}{
		"plane":    {os.Getenv("PLANE_TOKEN_ocral"), map[string]string{"workspace": "ocral"}},
		"bigtimer": {os.Getenv("BIGTIMER_TOKEN"), map[string]string{"server": os.Getenv("BIGTIMER_SERVER")}},
	} {
		if login.token == "" {
			t.Log("no token for", vendor)
			continue
		}
		w.ok(addCall(vendor, login.token, login.values, false))
	}
	w.plan.Owners = map[string][]string{"oversire": nil}
	w.ok(oneCall("check", "github-actions:oversire"))
}

func TestAccountHooks(t *testing.T) {
	w := newDesk(t)
	var changed [][]string
	var checked []string
	w.onChange = func(ids []vendors.AccountID) {
		names := []string{}
		for _, id := range ids {
			names = append(names, id.Provider+":"+id.ID)
		}
		changed = append(changed, names)
	}
	w.onCheck = func(id vendors.AccountID) { checked = append(checked, id.Provider+":"+id.ID) }
	w.live = func(id vendors.AccountID) string { return "live " + id.ID }
	for _, token := range []string{"one", "two"} {
		changed = nil
		w.seed(secretRow("plane:acme", token, acme))
		if !reflect.DeepEqual(changed, [][]string{{"plane:acme"}}) {
			t.Errorf("%s: %q", token, changed)
		}
	}
	w.ok(oneCall("check", "plane:acme"))
	w.probe = vendors.ErrUnauthorized
	w.seed(secretRow("plane:acme", "three", acme)) // a new adapter gets the error
	w.take(oneCall("check", "plane:acme"))
	if !reflect.DeepEqual(checked, []string{"plane:acme"}) {
		t.Error("checked", checked)
	}
	if rows := data[[]vendors.VendorAccountRow](t, w.ok(deskCall("list", nil))); len(rows) != 1 || rows[0].Live != "live acme" {
		t.Errorf("%+v", rows)
	}
	changed = nil
	w.ok(oneCall("remove", "plane:acme"))
	if !reflect.DeepEqual(changed, [][]string{{"plane:acme"}}) {
		t.Error("remove", changed)
	}
}
