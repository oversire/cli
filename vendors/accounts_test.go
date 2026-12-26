package vendors

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

// env is one home daemon.
type env struct {
	t       *testing.T
	path    string
	vault   *fakeVault
	home    bool
	plan    Plan
	log     bytes.Buffer
	a       *Accounts
	builtin []wire.AccountID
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
		Home: func() bool { return e.home }, Plan: func() Plan { return e.plan }, Builtin: e.builtin,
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

// read gives the answer of GET /v1/vendor-accounts.
func (e *env) read() string {
	w := httptest.NewRecorder()
	e.mux().ServeHTTP(w, httptest.NewRequest("GET", "/v1/vendor-accounts", nil))
	return w.Body.String()
}

func (e *env) save(name, value, token string) {
	e.t.Helper()
	e.seed(acct(name, value, token))
}

// rows gives "<name> <value> <origin> <hasToken>" for each account.
func (e *env) rows() (rows []string) {
	for _, r := range e.a.List() {
		rows = append(rows, fmt.Sprintf("%s %s %s %v", r.Name(), r.Values["v"], r.Origin, r.HasToken))
	}
	return rows
}

// seed puts tracker accounts in the store. A row with no token is an account of an older index with no token.
func (e *env) seed(rows ...tokenRow) {
	e.t.Helper()
	for _, s := range rows {
		switch {
		case repoVendor(s.account.Provider): // the plan gives them
		case s.token != "":
			if err := e.a.Save(context.Background(), s.account, s.values, s.token); err != nil {
				e.t.Fatal(err)
			}
		default:
			e.a.mu.Lock()
			next := e.a.cloneLocked()
			rec := Record{Account: s.account, Values: s.values, Origin: FromDaemon}
			next.Accounts[rec.Name()] = row{Record: rec}
			err := e.a.writeLocked(next)
			e.a.mu.Unlock()
			if err != nil {
				e.t.Fatal(err)
			}
		}
	}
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

// tokenRow is one account with its token.
type tokenRow struct {
	account wire.AccountID
	values  map[string]string
	token   string
}

// acct makes a secret. name is <provider>:<id>.
func acct(name, value, token string) tokenRow {
	provider, id, _ := strings.Cut(name, ":")
	return tokenRow{wire.AccountID{Provider: provider, ID: id}, map[string]string{"v": value}, token}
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

func TestSaveHidesTheToken(t *testing.T) {
	const marker = "MARKER-7f3a"
	e := newEnv(t)
	e.save("plane:a", "1", marker)
	e.vault.fail = errors.New("security: " + marker)
	s := acct("plane:a", "1", marker+"-new")
	err := e.a.Save(context.Background(), s.account, s.values, s.token)
	if err == nil {
		t.Fatal("no error")
	}
	index, readErr := os.ReadFile(e.path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for where, text := range map[string]string{"error": err.Error(), "read": e.read(), "log": e.log.String(), "index": string(index)} {
		if strings.Contains(text, marker) {
			t.Errorf("%s holds the marker: %s", where, text)
		}
	}
	if fi, err := os.Stat(e.path); err != nil || fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Error("index mode", fi.Mode(), err)
	}
}
