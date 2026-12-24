package vendors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// fakeVault is the secret store of the machine.
type fakeVault struct {
	values      map[string]string
	sets        int
	keepDeleted bool  // Delete fails with no error
	fail        error // the answer of Set
	onSet       func()
}

func (v *fakeVault) Set(_ context.Context, account, value string) error {
	if v.onSet != nil {
		v.onSet()
	}
	if v.fail != nil {
		return v.fail
	}
	v.sets++
	v.values[account] = value
	return nil
}

func (v *fakeVault) Get(_ context.Context, account string) (string, error) {
	if s, ok := v.values[account]; ok {
		return s, nil
	}
	return "", errors.New("no value")
}

func (v *fakeVault) Delete(_ context.Context, account string) {
	if !v.keepDeleted {
		delete(v.values, account)
	}
}

// env is one home daemon. owns starts false: an app of release 1 has the automations lease.
type env struct {
	t          *testing.T
	path       string
	vault      *fakeVault
	home, owns bool
	plan       Plan
	log        bytes.Buffer
	a          *Accounts
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, path: filepath.Join(t.TempDir(), "vendor-accounts.json"), vault: &fakeVault{values: map[string]string{}}, home: true}
	e.open()
	return e
}

// open makes the store again from its index file, as a daemon start does.
func (e *env) open() {
	e.t.Helper()
	a, err := NewAccounts(Options{
		Vault: e.vault, Path: e.path, Log: slog.New(slog.NewTextHandler(&e.log, nil)),
		Home: func() bool { return e.home }, Owns: func() bool { return e.owns }, Plan: func() Plan { return e.plan },
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.a = a
}

func (e *env) mux() *http.ServeMux {
	mux := http.NewServeMux()
	for _, r := range e.a.Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	return mux
}

func (e *env) call(method, body string) (int, string) {
	w := httptest.NewRecorder()
	e.mux().ServeHTTP(w, httptest.NewRequest(method, "/v1/vendor-accounts", strings.NewReader(body)))
	return w.Code, w.Body.String()
}

func (e *env) put(body string) (int, string) { return e.call("PUT", body) }

func (e *env) save(name, value, token string) {
	e.t.Helper()
	s := acct(name, value, token)
	if err := e.a.Save(context.Background(), s.Account, s.Values, token); err != nil {
		e.t.Fatal(err)
	}
}

// rows gives "<name> <value> <origin> <hasToken>" for each account.
func (e *env) rows() (rows []string) {
	for _, r := range e.a.List() {
		rows = append(rows, fmt.Sprintf("%s %s %s %v", r.Name(), r.Values["v"], r.Origin, r.HasToken))
	}
	return rows
}

// sync puts a list and wants status 200.
func (e *env) sync(list wire.VendorAccountsSync) wire.VendorAccountsSyncResult {
	e.t.Helper()
	body, err := json.Marshal(list)
	if err != nil {
		e.t.Fatal(err)
	}
	code, answer := e.put(string(body))
	var res wire.VendorAccountsSyncResult
	if err := wire.Decode([]byte(answer), &res); code != 200 || err != nil {
		e.t.Fatalf("%d %s (%v)", code, answer, err)
	}
	return res
}

func (e *env) token(name string) string {
	e.t.Helper()
	provider, id, _ := strings.Cut(name, ":")
	v, err := e.a.Token(context.Background(), wire.AccountID{Provider: provider, ID: id})
	if err != nil && !errors.Is(err, ErrNoToken) {
		e.t.Fatal(err)
	}
	return v
}

// acct is one row of a list. name is <provider>:<id>.
func acct(name, value, token string) wire.VendorAccountSecret {
	provider, id, _ := strings.Cut(name, ":")
	return wire.VendorAccountSecret{Account: wire.AccountID{Provider: provider, ID: id}, Values: map[string]string{"v": value}, Token: token}
}

func list(rows ...wire.VendorAccountSecret) wire.VendorAccountsSync {
	return wire.VendorAccountsSync{Accounts: append([]wire.VendorAccountSecret{}, rows...)}
}

// daemonRow is an index file with one account that the daemon added.
const daemonRow = `{"accounts":{"plane:d":{"account":{"provider":"plane","id":"d"},"values":{"v":"1"},"origin":"daemon","hasToken":true}}}`

func TestSync(t *testing.T) {
	cases := []struct {
		name        string
		index       string // the index file at the start
		keepDeleted bool
		lists       []wire.VendorAccountsSync
		rows        []string          // "<name> <value> <origin> <hasToken>"
		tokens      map[string]string // "" means ErrNoToken
		refused     []string          // of the last list
		writes      int               // vault writes of the last list
	}{
		{name: "a new account", lists: []wire.VendorAccountsSync{list(acct("plane:a", "1", "t1"))},
			rows: []string{"plane:a 1 app true"}, tokens: map[string]string{"plane:a": "t1"}, writes: 1},
		{name: "a changed token", lists: []wire.VendorAccountsSync{list(acct("plane:a", "1", "t1")), list(acct("plane:a", "1", "t2"))},
			rows: []string{"plane:a 1 app true"}, tokens: map[string]string{"plane:a": "t2"}, writes: 1},
		{name: "an equal list", lists: []wire.VendorAccountsSync{list(acct("plane:a", "1", "t1")), list(acct("plane:a", "1", "t1"))},
			rows: []string{"plane:a 1 app true"}, tokens: map[string]string{"plane:a": "t1"}},
		{name: "an absent account of the app goes away",
			lists: []wire.VendorAccountsSync{list(acct("plane:a", "1", "t1"), acct("plane:b", "1", "t2")), list(acct("plane:b", "1", ""))},
			rows:  []string{"plane:b 1 app true"}, tokens: map[string]string{"plane:a": "", "plane:b": "t2"}},
		{name: "an absent account of the daemon stays", index: daemonRow, lists: []wire.VendorAccountsSync{list()},
			rows: []string{"plane:d 1 daemon true"}},
		{name: "an account of the daemon that the app has too", index: daemonRow, lists: []wire.VendorAccountsSync{list(acct("plane:d", "1", ""))},
			rows: []string{"plane:d 1 app true"}},
		{name: "no token for a stored account", lists: []wire.VendorAccountsSync{list(acct("plane:a", "1", "t1")), list(acct("plane:a", "1", ""))},
			rows: []string{"plane:a 1 app true"}, tokens: map[string]string{"plane:a": "t1"}},
		{name: "changed values with a token", lists: []wire.VendorAccountsSync{list(acct("plane:a", "1", "t1")), list(acct("plane:a", "2", "t2"))},
			rows: []string{"plane:a 2 app true"}, tokens: map[string]string{"plane:a": "t2"}, writes: 1},
		{name: "changed values with no token", lists: []wire.VendorAccountsSync{list(acct("plane:a", "1", "t1")), list(acct("plane:a", "2", ""))},
			rows: []string{"plane:a 1 app true"}, tokens: map[string]string{"plane:a": ""}, refused: []string{"plane:a needsToken"}},
		{name: "a correct row after a refusal",
			lists: []wire.VendorAccountsSync{list(acct("plane:a", "1", "t1")), list(acct("plane:a", "2", "")), list(acct("plane:a", "2", "t2"))},
			rows:  []string{"plane:a 2 app true"}, tokens: map[string]string{"plane:a": "t2"}, writes: 1},
		{name: "a removed account comes back with no token", keepDeleted: true,
			lists: []wire.VendorAccountsSync{list(acct("plane:a", "1", "t1")), list(), list(acct("plane:a", "1", ""))},
			rows:  []string{"plane:a 1 app false"}, tokens: map[string]string{"plane:a": ""}},
		{name: "the GitHub accounts of the list do not count",
			lists: []wire.VendorAccountsSync{list(acct("github:h", "1", "t1"), acct("github-actions:h", "1", ""), acct("plane:a", "1", "t2"))},
			rows:  []string{"plane:a 1 app true"}, tokens: map[string]string{"github:h": ""}, writes: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.vault.keepDeleted = c.keepDeleted
			if c.index != "" {
				if err := os.WriteFile(e.path, []byte(c.index), 0o600); err != nil {
					t.Fatal(err)
				}
				e.open()
			}
			var res wire.VendorAccountsSyncResult
			var writes int
			for _, l := range c.lists {
				before := e.vault.sets
				res = e.sync(l)
				writes = e.vault.sets - before
			}
			// A daemon start reads the same store.
			e.open()
			rows := e.rows()
			var refused []string
			for _, r := range res.Refused {
				refused = append(refused, r.Account.Provider+":"+r.Account.ID+" "+r.Reason)
			}
			if !slices.Equal(rows, c.rows) || res.Accounts != len(c.rows) {
				t.Errorf("rows %q, count %d, want %q", rows, res.Accounts, c.rows)
			}
			if !slices.Equal(refused, c.refused) {
				t.Errorf("refused %q, want %q", refused, c.refused)
			}
			if writes != c.writes {
				t.Errorf("vault writes %d, want %d", writes, c.writes)
			}
			for name, want := range c.tokens {
				if got := e.token(name); got != want {
					t.Errorf("token of %s: %q, want %q", name, got, want)
				}
			}
		})
	}
}

func TestCurrent(t *testing.T) {
	cases := []struct {
		name string
		do   func(e *env)
		want bool
	}{
		{"a home with no file", func(*env) {}, true},
		{"a home that moved away and came back", func(e *env) {
			e.save("plane:a", "1", "t")
			e.home = false
			e.open()
			e.home = true
		}, true},
		{"a machine that is not home", func(e *env) { e.home = false }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			c.do(e)
			if got := e.a.Current(); got != c.want {
				t.Errorf("current %v, want %v", got, c.want)
			}
			if len(e.a.List()) > 0 && e.token("plane:a") != "t" {
				t.Error("the home lost its token")
			}
		})
	}
}

// An app of release 1 sends its list after a roll back.
func TestSyncRefused(t *testing.T) {
	for _, c := range []struct {
		name       string
		home, owns bool
		code       int
		want       error
	}{
		{"not home", false, false, 409, ErrNotHome},
		// Not 409: the app sends the list again after it takes the lease.
		{"the daemon owns the accounts", true, true, 503, errOwns},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.home, e.owns = c.home, c.owns
			code, answer := e.put(`{"accounts":[{"account":{"provider":"plane","id":"a"},"values":{},"token":"t"}]}`)
			if code != c.code || !strings.Contains(answer, c.want.Error()) {
				t.Fatal(code, answer)
			}
			if _, err := os.Stat(e.path); !errors.Is(err, fs.ErrNotExist) || len(e.vault.values) != 0 || len(e.a.List()) != 0 {
				t.Fatal("the daemon stored the list", err, e.vault.values, e.a.List())
			}
		})
	}
}

// The GitHub accounts follow the owners of the plan, not the file.
func TestListFollowsThePlan(t *testing.T) {
	e := newEnv(t)
	old := `{"listed":true,"projects":[],"accounts":{"github:old":{"account":{"provider":"github","id":"old"},"values":{},"origin":"app"},
		"plane:a":{"account":{"provider":"plane","id":"a"},"values":{"v":"1"},"origin":"app","hasToken":true}}}`
	if err := os.WriteFile(e.path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	e.open()
	for _, c := range []struct {
		owners map[string][]string
		want   []string
	}{
		{map[string][]string{"acme": {"acme/a", "acme/b"}, "new": nil}, []string{"github-actions:acme acme/a,acme/b",
			"github-actions:new ", "github:acme acme/a,acme/b", "github:new ", "plane:a "}},
		{nil, []string{"plane:a "}},
	} {
		e.plan.Owners = c.owners
		var got []string
		for _, r := range e.a.List() {
			got = append(got, r.Name()+" "+r.Values["repos"])
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%v: %q, want %q", c.owners, got, c.want)
		}
	}
}

func TestTakeHome(t *testing.T) {
	old := newEnv(t)
	old.save("plane:same", "1", "theirs")
	old.save("plane:moved", "2", "theirs")
	old.save("plane:new", "1", "theirs")
	serve := func(h http.Handler) string {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s.URL
	}
	current := serve(old.mux())
	// A daemon of release 1 has only the PUT.
	release1 := http.NewServeMux()
	release1.HandleFunc("PUT /v1/vendor-accounts", func(http.ResponseWriter, *http.Request) {})
	gone := httptest.NewServer(release1)
	gone.Close()

	mine := []string{"plane:moved 1 daemon true", "plane:only 1 daemon true", "plane:same 1 daemon true"}
	for _, c := range []struct {
		name    string
		base    string
		records int
		offline bool
		rows    []string
		moved   string // the token of plane:moved
	}{
		{"takes the accounts with no token", current, 3, false,
			[]string{"plane:moved 2 daemon false", "plane:new 1 daemon false", "plane:only 1 daemon true", "plane:same 1 daemon true"}, ""},
		{"an old daemon has no list", serve(release1), 0, false, mine, "mine"},
		{"the old home does not answer", gone.URL, 0, true, mine, "mine"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			for _, name := range []string{"plane:moved", "plane:only", "plane:same"} {
				e.save(name, "1", "mine")
			}
			records, offline, err := e.a.TakeHome(context.Background(), c.base, "group")
			if err != nil || records != c.records || offline != c.offline {
				t.Fatal(records, offline, err)
			}
			e.open()
			if got := e.rows(); !slices.Equal(got, c.rows) {
				t.Errorf("rows %q, want %q", got, c.rows)
			}
			if got := e.token("plane:moved"); got != c.moved || e.token("plane:same") != "mine" {
				t.Errorf("tokens %q %q", got, e.token("plane:same"))
			}
		})
	}
}

func TestSyncHidesTheToken(t *testing.T) {
	const marker = "MARKER-7f3a"
	e := newEnv(t)
	var answers []string
	put := func(wantCode int, wantText, body string) {
		t.Helper()
		code, answer := e.put(body)
		if code != wantCode || !strings.Contains(answer, wantText) {
			t.Errorf("%s: %d %s", body, code, answer)
		}
		answers = append(answers, answer)
	}
	row := func(provider, value, token string) string {
		return `{"accounts":[{"account":{"provider":"` + provider + `","id":"a"},"values":{"v":"` + value + `"},"token":"` + token + `"}]}`
	}
	put(200, `"refused":[]`, row("plane", "1", marker))
	put(200, "needsToken", `{"accounts":[{"account":{"provider":"plane","id":"a"},"values":{"v":"2"}}]}`)
	put(200, `"refused":[]`, row("github", "1", marker))
	const invalid = "The account list is not valid."
	for _, body := range []string{
		`{"accounts":[],"` + marker + `":1}`,
		`{"accounts":[{"account":{"provider":"plane","id":"a"},"values":{},"token":90817263}]}`,
		`{}`,
		`{"accounts":[{"account":{"provider":"plane","id":""},"values":{}}]}`,
		row("plane", strings.Repeat("x", maxSyncBody), marker),
	} {
		put(400, invalid, body)
	}
	e.vault.fail = errors.New("security: " + marker)
	put(500, "plane:a", row("plane", "3", marker+"-new"))

	var in wire.VendorAccountsSync
	if err := wire.Decode([]byte(row("plane", "1", marker)), &in); err != nil {
		t.Fatal(err)
	}
	slog.New(slog.NewTextHandler(&e.log, nil)).Info("row", "row", in.Accounts[0])
	index, err := os.ReadFile(e.path)
	if err != nil {
		t.Fatal(err)
	}
	_, read := e.call("GET", "")
	texts := map[string]string{"answers": strings.Join(answers, ""), "read": read, "log": e.log.String(), "index": string(index),
		"print": fmt.Sprint(in) + fmt.Sprintf("%+v", in)}
	for where, text := range texts {
		if strings.Contains(text, marker) || strings.Contains(text, "90817263") {
			t.Errorf("%s holds the marker: %s", where, text)
		}
	}
	if fi, err := os.Stat(e.path); err != nil || fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Error("index mode", fi.Mode(), err)
	}
}

// The server gives 404 for a HostOnly route on the Tailscale listener (cli/server TestHostOnlyRoutesAre404OnTailnet).
// A new home reads the accounts over Tailscale.
func TestRouteAccess(t *testing.T) {
	want := map[string]server.Access{"PUT /v1/vendor-accounts": server.HostOnly, "GET /v1/vendor-accounts": server.Member}
	for _, r := range newEnv(t).a.Routes() {
		if r.Access != want[r.Pattern] {
			t.Error(r.Pattern, r.Access)
		}
	}
}
