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

// env is one daemon with a Mac app that is home.
type env struct {
	t             *testing.T
	path          string
	vault         *fakeVault
	joins         uint64
	appHere, home bool
	log           bytes.Buffer
	a             *Accounts
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, path: filepath.Join(t.TempDir(), "vendor-accounts.json"), vault: &fakeVault{values: map[string]string{}}, appHere: true, home: true}
	e.open()
	return e
}

// open makes the store again from its index file, as a daemon start does.
func (e *env) open() {
	e.t.Helper()
	a, err := NewAccounts(Options{
		Vault: e.vault, Path: e.path, Log: slog.New(slog.NewTextHandler(&e.log, nil)),
		Joins: func() uint64 { return e.joins }, AppHere: func() bool { return e.appHere }, Home: func() bool { return e.home },
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.a = a
}

func (e *env) put(body string) (int, string) {
	mux := http.NewServeMux()
	for _, r := range e.a.Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("PUT", "/v1/vendor-accounts", strings.NewReader(body)))
	return w.Code, w.Body.String()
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
	links := []wire.VendorProjectLink{{Identifier: "X", Account: wire.AccountID{Provider: "plane", ID: "a"}}}
	withLinks := func(l []wire.VendorProjectLink) wire.VendorAccountsSync {
		s := list()
		s.Projects = &l
		return s
	}
	cases := []struct {
		name        string
		index       string // the index file at the start
		keepDeleted bool
		lists       []wire.VendorAccountsSync
		rows        []string          // "<name> <value> <origin> <hasToken>"
		tokens      map[string]string // "" means ErrNoToken
		refused     []string          // of the last list
		writes      int               // vault writes of the last list
		links       string            // "" means not known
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
		{name: "a GitHub account with no token", lists: []wire.VendorAccountsSync{list(acct("github:h", "1", ""))},
			rows: []string{"github:h 1 app false"}},
		{name: "a GitHub account with a token does not stop the others",
			lists: []wire.VendorAccountsSync{list(acct("github:h", "1", "t1"), acct("github-actions:h", "1", "t1"), acct("plane:a", "1", "t2"))},
			rows:  []string{"plane:a 1 app true"}, tokens: map[string]string{"github:h": ""},
			refused: []string{"github:h noTokenAllowed", "github-actions:h noTokenAllowed"}, writes: 1},
		{name: "absent projects keep the links", lists: []wire.VendorAccountsSync{withLinks(links), list()}, links: "X plane:a"},
		{name: "empty projects clear the links", lists: []wire.VendorAccountsSync{withLinks(links), withLinks([]wire.VendorProjectLink{})}, links: "none"},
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
			var rows, refused []string
			for _, r := range e.a.List() {
				rows = append(rows, fmt.Sprintf("%s %s %s %v", r.Name(), r.Values["v"], r.Origin, r.HasToken))
			}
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
			var got string
			if l, known := e.a.Projects(); known {
				got = "none"
				if len(l) > 0 {
					got = l[0].Identifier + " " + l[0].Account.Provider + ":" + l[0].Account.ID
				}
			}
			if got != c.links {
				t.Errorf("links %q, want %q", got, c.links)
			}
		})
	}
}

func TestCurrent(t *testing.T) {
	one := func(token string) wire.VendorAccountsSync { return list(acct("plane:a", "1", token)) }
	role := func(e *env, home bool) { e.home = home; e.a.GroupChanged() }
	cases := []struct {
		name string
		do   func(e *env)
		want bool
	}{
		{"no app here", func(e *env) { e.appHere = false }, true},
		{"an app and no list", func(*env) {}, false},
		{"a list after the last join", func(e *env) { e.joins = 1; e.sync(one("t")) }, true},
		{"a join after the last list", func(e *env) { e.sync(one("t")); e.joins++ }, false},
		{"a start with a stored list and no join", func(e *env) { e.joins = 1; e.sync(one("t")); e.joins = 0; e.open() }, true},
		{"Expect after a list", func(e *env) { e.sync(one("t")); e.a.Expect() }, false},
		{"a list after Expect", func(e *env) { e.a.Expect(); e.sync(one("t")) }, true},
		{"Expect in the middle of a list", func(e *env) { e.vault.onSet = e.a.Expect; e.sync(one("t")) }, false},
		{"a join in the middle of a list", func(e *env) { e.vault.onSet = func() { e.joins++ }; e.sync(one("t")) }, false},
		{"the home role goes away and comes back", func(e *env) { e.sync(one("t")); role(e, false); role(e, true) }, false},
		{"a list before a late GroupChanged", func(e *env) { e.sync(one("t")); role(e, false); e.home = true; e.sync(one("t")); e.a.GroupChanged() }, true},
		{"a start after the role went away", func(e *env) { e.sync(one("t")); role(e, false); e.home = true; e.open() }, false},
		{"a start on a member", func(e *env) { e.sync(one("t")); e.home = false; e.open(); e.home = true; e.open() }, false},
		{"a list that the vault did not keep", func(e *env) {
			e.sync(one("t"))
			e.vault.fail = errors.New("locked")
			e.put(`{"accounts":[{"account":{"provider":"plane","id":"a"},"values":{"v":"1"},"token":"u"}]}`)
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			c.do(e)
			if got := e.a.Current(); got != c.want {
				t.Errorf("current %v, want %v", got, c.want)
			}
		})
	}
}

func TestSyncNotHome(t *testing.T) {
	e := newEnv(t)
	e.home = false
	code, answer := e.put(`{"accounts":[{"account":{"provider":"plane","id":"a"},"values":{},"token":"t"}]}`)
	if code != 409 || !strings.Contains(answer, ErrNotHome.Error()) {
		t.Fatal(code, answer)
	}
	if _, err := os.Stat(e.path); !errors.Is(err, fs.ErrNotExist) || len(e.vault.values) != 0 || len(e.a.List()) != 0 {
		t.Fatal("a member stored the list", err, e.vault.values, e.a.List())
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
	put(200, "noTokenAllowed", row("github", "1", marker))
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
	texts := map[string]string{"answers": strings.Join(answers, ""), "log": e.log.String(), "index": string(index), "print": fmt.Sprint(in) + fmt.Sprintf("%+v", in)}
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
func TestRouteAccess(t *testing.T) {
	for _, r := range newEnv(t).a.Routes() {
		if r.Access != server.HostOnly {
			t.Error(r.Pattern, "is not HostOnly")
		}
	}
}
