package vendors

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/proc"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/actions"
	"github.com/oversire/cli/provider/bigtimer"
	"github.com/oversire/cli/provider/github"
	"github.com/oversire/cli/provider/plane"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

// fakeTracker is the fake tracker with the account that a real adapter gives.
type fakeTracker struct {
	*providertest.FakeTracker
	account wire.AccountID
}

func (f fakeTracker) ID() string              { return f.account.Provider }
func (f fakeTracker) Account() wire.AccountID { return f.account }

// deskWorld is a home daemon with no app, fake trackers and a fake gh.
type deskWorld struct {
	*env
	desk  *Desk
	rows  *fakeRows
	probe error    // the answer of each tracker probe
	made  []string // the token of each tracker adapter
	gh    *providertest.Answers
}

func newDesk(t *testing.T) *deskWorld {
	t.Helper()
	w := &deskWorld{env: newEnv(t), rows: &fakeRows{}, gh: providertest.NewAnswers()}
	w.appHere = false
	w.gh.On("GET", "user", providertest.Answer{Body: `{"id":1,"login":"ada","name":"Ada"}`})
	fake := func(d provider.Descriptor) provider.Descriptor {
		real := d.Make
		d.Make = func(a provider.Account, env provider.Env) (provider.Provider, error) {
			p, err := real(a, env)
			if err != nil {
				return nil, err
			}
			w.made = append(w.made, a.Token)
			f := providertest.NewFakeTracker()
			f.Err = w.probe
			return fakeTracker{f, p.Account()}, nil
		}
		return d
	}
	log := slog.New(slog.NewTextHandler(&w.log, nil))
	w.desk = NewDesk(DeskOptions{
		Accounts:  w.a,
		Providers: provider.NewRegistry(fake(plane.Descriptor()), fake(bigtimer.Descriptor()), github.Descriptor(), actions.Descriptor()),
		Env: provider.Env{HTTP: http.DefaultClient, Runner: providertest.GH(w.gh), Gates: provider.NewGates(provider.GatesOptions{}),
			Now: time.Now, Log: log},
		AppHere: func() bool { return w.appHere }, Rows: w.rows, Machine: "mba", Now: time.Now, Log: log,
	})
	return w
}

func deskCall(action string, args any) wire.AppCall {
	b, _ := json.Marshal(args)
	return wire.AppCall{ID: "c-1", Action: "vendorAccount." + action, Args: b}
}

func addCall(vendor, token string, values map[string]string, replace bool) wire.AppCall {
	return deskCall("add", wire.VendorAccountAddArgs{Provider: vendor, Values: values, Token: token, Replace: replace})
}

func oneCall(action, account string) wire.AppCall {
	return deskCall(action, map[string]string{"account": account})
}

var acme = map[string]string{"workspace": "acme"}

// take wants an answer of the daemon.
func (w *deskWorld) take(c wire.AppCall) wire.AppCallResult {
	w.t.Helper()
	res, handled, err := w.desk.Take(context.Background(), c)
	if !handled || err != nil || res.ID != c.ID {
		w.t.Fatal(handled, err, res)
	}
	return res
}

func (w *deskWorld) ok(c wire.AppCall) wire.AppCallResult {
	w.t.Helper()
	res := w.take(c)
	if res.Status != wire.AppCallOK {
		w.t.Fatal(res.Status, res.Summary)
	}
	return res
}

func TestDeskDecides(t *testing.T) {
	appRow := func(w *deskWorld) {
		w.appHere = true
		w.sync(list(acct("plane:app", "1", "t")))
	}
	daemonAccount := func(w *deskWorld) {
		w.ok(addCall("plane", "t", acme, false))
		appRow(w)
	}
	remote := func(c wire.AppCall) wire.AppCall { c.Client = &wire.MemberCaller{Machine: "mbp"}; return c }
	agent := func(c wire.AppCall) wire.AppCall { c.Agent = "claude s1"; return c }
	for _, tc := range []struct {
		name    string
		setup   func(*deskWorld)
		call    wire.AppCall
		app     bool   // the desk declines
		refusal string // of a notAllowed answer
		stale   bool   // the copy is not current after the call
	}{
		{name: "an other action", call: wire.AppCall{ID: "c-1", Action: "vendor.list"}, app: true},
		{name: "not home", setup: func(w *deskWorld) { w.home = false }, call: deskCall("list", nil), app: true},
		{name: "a list with no current copy", setup: func(w *deskWorld) { w.appHere = true }, call: deskCall("list", nil), app: true, stale: true},
		{name: "a check with no current copy", setup: func(w *deskWorld) { w.appHere = true }, call: oneCall("check", "x"), app: true, stale: true},
		{name: "an agent adds", setup: appRow, call: agent(addCall("plane", "t", acme, false)),
			refusal: "An agent cannot run vendorAccount.add. Ask the user to run it."},
		{name: "a remove from an other machine", setup: appRow, call: remote(oneCall("remove", "app")),
			refusal: "vendorAccount.remove runs only from a CLI on mba."},
		{name: "an add with an app", setup: appRow, call: addCall("plane", "t", acme, false), app: true, stale: true},
		{name: "a remove of an app account", setup: appRow, call: oneCall("remove", "plane:app"), app: true, stale: true},
		{name: "a remove of an unknown account", setup: appRow, call: oneCall("remove", "nope"), app: true, stale: true},
		{name: "a remove of a daemon account", setup: daemonAccount, call: oneCall("remove", "acme")},
		{name: "a list from an other machine", setup: appRow, call: remote(agent(deskCall("list", nil)))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDesk(t)
			if tc.setup != nil {
				tc.setup(w)
			}
			res, handled, err := w.desk.Take(context.Background(), tc.call)
			if err != nil || handled == tc.app {
				t.Fatal(handled, err, res)
			}
			if tc.refusal != "" && (res.Status != wire.AppCallNotAllowed || res.Summary != tc.refusal) {
				t.Error(res.Status, res.Summary)
			}
			if handled && tc.refusal == "" && res.Status != wire.AppCallOK {
				t.Error(res.Status, res.Summary)
			}
			if w.a.Current() == tc.stale {
				t.Error("current", !tc.stale)
			}
			if tc.stale {
				w.sync(list())
				if !w.a.Current() {
					t.Error("not current after a list")
				}
			}
		})
	}
}

func TestAdd(t *testing.T) {
	const follow = " accounts follow the repo picker. Add or remove them in Settings › Accounts and sync."
	bt := map[string]string{"server": "https://bt.example.com:8443/"}
	for _, tc := range []struct {
		name    string
		exists  bool // plane:acme is there, with the token "old"
		call    wire.AppCall
		probe   error
		status  wire.AppCallStatus
		summary string
		token   string // of plane:acme after the call
	}{
		{name: "good", call: addCall(" Plane ", " tok ", acme, false), status: wire.AppCallOK, summary: "Account plane:acme added. Connected as Me.", token: "tok"},
		{name: "a server with a slash", call: addCall("bigtimer", "tok", bt, false), status: wire.AppCallOK,
			summary: "Account bigtimer:bt.example.com:8443 added. Connected as Me."},
		{name: "replace", exists: true, call: addCall("plane", "new", acme, true), status: wire.AppCallOK,
			summary: "Account plane:acme saved. Connected as Me.", token: "new"},
		{name: "exists", exists: true, call: addCall("plane", "new", acme, false),
			summary: "OverSire has the account plane:acme already. To change it, run oversire vendor account add with --replace.", token: "old"},
		{name: "replace with no account", call: addCall("plane", "new", acme, true),
			summary: "OverSire has no account plane:acme. Run oversire vendor account ls."},
		{name: "a failed probe", call: addCall("plane", "tok", acme, false), probe: provider.ErrUnauthorized, status: wire.AppCallFailed,
			summary: "The token is not valid. Nothing was saved."},
		{name: "a failed probe of a replace", exists: true, call: addCall("plane", "new", acme, true), probe: provider.ErrUnauthorized,
			status: wire.AppCallFailed, summary: "The token is not valid. Nothing was saved.", token: "old"},
		{name: "a bad server", call: addCall("bigtimer", "tok", map[string]string{"server": "http://bt.example.com"}, false),
			status: wire.AppCallFailed, summary: "A server that is not local needs an https URL. Nothing was saved."},
		{name: "a new host and a token of spaces", exists: true,
			call:    addCall("plane", "  ", map[string]string{"workspace": "acme", "host": "https://other.example.com"}, true),
			summary: "Fill in API token.", token: "old"},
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
			if tc.exists {
				w.ok(addCall("plane", "old", acme, false))
			}
			before := len(w.rows.all())
			w.probe, w.made = tc.probe, nil
			res := w.take(tc.call)
			if tc.status == "" {
				tc.status = wire.AppCallNotAllowed
			}
			if res.Status != tc.status || res.Summary != tc.summary {
				t.Errorf("%s %q", res.Status, res.Summary)
			}
			if got := w.token("plane:acme"); got != tc.token {
				t.Errorf("token %q, want %q", got, tc.token)
			}
			wrote := len(w.rows.all()) - before
			if ok := res.Status == wire.AppCallOK; ok != (wrote == 1) {
				t.Error("rows", wrote)
			}
			if strings.HasPrefix(tc.summary, "Fill in") && len(w.made) != 0 {
				t.Error("a probe with no token")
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
	if row.Kind != wire.KindAccountChanged || row.ID != "account:mba:c-1" || row.ActorType != wire.ActorHuman || row.Via != "cli" ||
		!reflect.DeepEqual(payload, want) {
		t.Errorf("%+v %v", row, payload)
	}
	w.open() // the record is in the index file, as one of the daemon
	saved := []Record{{Account: wire.AccountID{Provider: "plane", ID: "acme"}, Origin: FromDaemon, HasToken: true,
		Values: map[string]string{"workspace": "acme", "host": "https://plane.example.com"}}}
	if got := w.a.List(); !reflect.DeepEqual(got, saved) {
		t.Errorf("%+v", got)
	}
}

func TestAddHidesTheToken(t *testing.T) {
	const marker = "marker-7f3a9c"
	for _, tc := range []struct {
		name  string
		call  wire.AppCall
		setup func(*deskWorld)
	}{
		{name: "good", call: addCall("plane", marker, acme, false)},
		{name: "a failed probe", call: addCall("plane", marker, acme, false), setup: func(w *deskWorld) { w.probe = provider.ErrForbidden }},
		{name: "the vault fails", call: addCall("plane", marker, acme, false),
			setup: func(w *deskWorld) { w.vault.fail = provider.Vendor("x", marker) }},
		{name: "a bad value", call: wire.AppCall{ID: "c-1", Action: "vendorAccount.add",
			Args: json.RawMessage(`{"provider":"plane","values":{"workspace":["` + marker + `"]},"token":"` + marker + `"}`)}},
		{name: "a bad token type", call: wire.AppCall{ID: "c-1", Action: "vendorAccount.add",
			Args: json.RawMessage(`{"provider":"plane","token":["` + marker + `"]}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDesk(t)
			if tc.setup != nil {
				tc.setup(w)
			}
			res := w.take(tc.call)
			answer, _ := json.Marshal(res)
			rows, _ := json.Marshal(w.rows.all())
			index, _ := os.ReadFile(w.path)
			for where, text := range map[string]string{"result": string(answer), "rows": string(rows), "index": string(index), "log": w.log.String()} {
				if strings.Contains(text, marker) {
					t.Errorf("the token is in the %s: %s", where, text)
				}
			}
		})
	}
}

func TestDeskCheck(t *testing.T) {
	synced := func(w *deskWorld) {
		w.sync(list(acct("plane:acme", "1", "tok"), acct("bigtimer:acme", "1", "tok"),
			wire.VendorAccountSecret{Account: wire.AccountID{Provider: "github-actions", ID: "oversire"}, Values: map[string]string{"owner": "oversire"}},
			wire.VendorAccountSecret{Account: wire.AccountID{Provider: "plane", ID: "bare"}, Values: map[string]string{"workspace": "bare"}}))
	}
	for _, tc := range []struct {
		name, account string
		probe         error
		status        wire.AppCallStatus
		summary       string
		state         []string // state, user, problem of the account
	}{
		{name: "good", account: "PLANE:ACME", status: wire.AppCallOK, summary: "Account plane:acme is ok. Connected as Me.",
			state: []string{"ok", "Me", ""}},
		{name: "refused by the vendor", account: "plane:acme", probe: provider.ErrUnauthorized, status: wire.AppCallFailed,
			summary: "Account plane:acme failed: The token is not valid.", state: []string{"failed", "", "The token is not valid"}},
		{name: "no token", account: "bare", status: wire.AppCallFailed, summary: "Account bare failed: The account has no token.",
			state: []string{"failed", "", "The account has no token."}},
		{name: "unknown", account: "nope", status: wire.AppCallNotAllowed, summary: "OverSire has no account nope. Run oversire vendor account ls."},
		{name: "two accounts", account: "acme", status: wire.AppCallNotAllowed,
			summary: "acme is bigtimer:acme or plane:acme. Give <provider>:<id>."},
		{name: "github actions", account: "github-actions:oversire", status: wire.AppCallOK,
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
			state, user, problem := w.desk.State(wire.AccountID{Provider: provider, ID: id})
			if got := []string{state, user, problem}; !reflect.DeepEqual(got, tc.state) {
				t.Errorf("%q", got)
			}
		})
	}
}

func TestDeskList(t *testing.T) {
	w := newDesk(t)
	in := list(secretRow("plane:acme", "tok", map[string]string{"workspace": "acme"}),
		secretRow("bigtimer:bt.example.com", "", map[string]string{"server": "https://bt.example.com"}),
		secretRow("github:flarco", "", map[string]string{"owner": "flarco"}))
	in.Projects = &[]wire.VendorProjectLink{link("SLING", "plane:acme"), link("OVERSIRE", "plane:acme")}
	w.sync(in)
	res := w.ok(deskCall("list", nil))
	row := func(id, name, layer, auth, secret string, values map[string]string, projects ...string) wire.VendorAccountRow {
		vendor, _, _ := strings.Cut(id, ":")
		return wire.VendorAccountRow{ID: id, Provider: vendor, DisplayName: name, Layer: layer, Values: values, Auth: []string{auth},
			Secret: secret, State: "notChecked", Projects: append([]string{}, projects...)}
	}
	want := []wire.VendorAccountRow{
		row("bigtimer:bt.example.com", "Big Timer", "tracker", "token", "missing", map[string]string{"server": "https://bt.example.com"}),
		row("github:flarco", "GitHub", "codeHost", "cli:gh", "gh", map[string]string{"owner": "flarco"}),
		row("plane:acme", "Plane", "tracker", "token", "set", map[string]string{"workspace": "acme"}, "OVERSIRE", "SLING"),
	}
	if got := data[[]wire.VendorAccountRow](t, res); res.Summary != "3 vendor accounts." || !reflect.DeepEqual(got, want) {
		t.Errorf("%s %+v", res.Summary, got)
	}
}

func TestDeskRemove(t *testing.T) {
	w := newDesk(t)
	w.ok(addCall("plane", "tok", acme, false))
	w.sync(list(secretRow("github:flarco", "", map[string]string{"owner": "flarco"})))
	if res := w.take(oneCall("remove", "flarco")); res.Status != wire.AppCallNotAllowed || !strings.Contains(res.Summary, "repo picker") {
		t.Error(res)
	}
	res := w.ok(oneCall("remove", "acme"))
	if res.Summary != "Account plane:acme removed." || data[wire.VendorAccountRow](t, res).ID != "plane:acme" {
		t.Error(res.Summary, string(res.Data))
	}
	w.open()
	if len(w.a.List()) != 1 || len(w.vault.values) != 0 {
		t.Error("the account or its token is there", w.a.List(), len(w.vault.values))
	}
	row := w.rows.all()[1]
	if row.Kind != wire.KindAccountRemoved || string(row.Payload) != `{"account":"plane:acme","provider":"plane","scope":"vendor"}` {
		t.Error(row.Kind, string(row.Payload))
	}
}

func TestProviderFollowsTheToken(t *testing.T) {
	w := newDesk(t)
	id := wire.AccountID{Provider: "plane", ID: "acme"}
	get := func() provider.Provider {
		p, err := w.desk.Provider(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	values := map[string]string{"workspace": "acme"}
	w.sync(list(secretRow("plane:acme", "one", values)))
	first := get()
	if get() != first {
		t.Error("a new instance with no change")
	}
	w.sync(list(secretRow("plane:acme", "two", values)))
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
	w.desk.o.Providers = provider.NewRegistry(plane.Descriptor(), bigtimer.Descriptor(), github.Descriptor(), actions.Descriptor())
	w.desk.o.Env.Runner = proc.Local{}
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
	w.sync(list(secretRow("github-actions:oversire", "", map[string]string{"owner": "oversire"})))
	w.ok(oneCall("check", "github-actions:oversire"))
}

func TestAccountHooks(t *testing.T) {
	w := newDesk(t)
	var changed [][]string
	var checked []string
	w.a.o.OnChange = func(ids []wire.AccountID) {
		names := []string{}
		for _, id := range ids {
			names = append(names, id.Provider+":"+id.ID)
		}
		changed = append(changed, names)
	}
	w.desk.o.OnCheck = func(id wire.AccountID) { checked = append(checked, id.Provider+":"+id.ID) }
	w.desk.o.Live = func(id wire.AccountID) string { return "live " + id.ID }
	for _, c := range []struct {
		name string
		row  wire.VendorAccountSecret
		want []string
	}{
		{"a new account", secretRow("plane:acme", "one", acme), []string{"plane:acme"}},
		{"a new token", secretRow("plane:acme", "two", acme), []string{"plane:acme"}},
		{"the same list", secretRow("plane:acme", "two", acme), []string{}},
		{"a refused row", secretRow("plane:acme", "", map[string]string{"workspace": "other"}), []string{}},
	} {
		changed = nil
		w.sync(list(c.row))
		if !reflect.DeepEqual(changed, [][]string{c.want}) {
			t.Errorf("%s: %q", c.name, changed)
		}
	}
	w.sync(list(secretRow("plane:acme", "two", acme)))
	w.ok(oneCall("check", "plane:acme"))
	w.probe = provider.ErrUnauthorized
	w.sync(list(secretRow("plane:acme", "three", acme))) // a new adapter gets the error
	w.take(oneCall("check", "plane:acme"))
	if !reflect.DeepEqual(checked, []string{"plane:acme"}) {
		t.Error("checked", checked)
	}
	if rows := data[[]wire.VendorAccountRow](t, w.ok(deskCall("list", nil))); len(rows) != 1 || rows[0].Live != "live acme" {
		t.Errorf("%+v", rows)
	}
	changed = nil
	w.ok(oneCall("remove", "plane:acme"))
	if !reflect.DeepEqual(changed, [][]string{{"plane:acme"}}) {
		t.Error("remove", changed)
	}
}
