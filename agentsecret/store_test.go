package agentsecret

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/wire"
)

// fakeSecurity is /usr/bin/security for the darwin backend. It keeps each item by service and account and records each argv.
type fakeSecurity struct {
	mu    sync.Mutex
	items map[string]string
	argv  []string
	stdin []string
}

var addCmd = regexp.MustCompile(`-s (\S+) -a "((?:[^"\\]|\\.)*)" -w "([^"]*)"`)

func (f *fakeSecurity) Run(_ context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.items == nil {
		f.items = map[string]string{}
	}
	f.argv = append(f.argv, exe+" "+strings.Join(args, " "))
	f.stdin = append(f.stdin, string(stdin))
	switch {
	case len(args) == 1 && args[0] == "-i":
		m := addCmd.FindStringSubmatch(string(stdin))
		acct := strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[2])
		f.items[m[1]+"/"+acct] = m[3]
	case args[0] == "find-generic-password":
		if v, ok := f.items[args[2]+"/"+args[4]]; ok {
			return []byte(v + "\n"), nil, nil
		}
		return nil, []byte("not found"), os.ErrNotExist
	case args[0] == "delete-generic-password":
		delete(f.items, args[2]+"/"+args[4])
	}
	return nil, nil, nil
}

func noLook(string) (string, error) { return "", os.ErrNotExist }

const tricky = "a \"quoted\" value\nwith a new line\\ and $HOME 'and' `ticks`"

func TestStoreRoundTripsQuotesAndNewLines(t *testing.T) {
	for _, goos := range []string{"", "darwin"} {
		t.Run("goos="+goos, func(t *testing.T) {
			dir := t.TempDir()
			sec := &fakeSecurity{}
			s, err := NewStore(secret.NewKeychain(sec, goos, Service, filepath.Join(dir, "agent-secrets"), noLook), filepath.Join(dir, "agent-secrets.json"), nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Set(context.Background(), "shared", "claude", "ANTHROPIC_AUTH_TOKEN", tricky, nil); err != nil {
				t.Fatal(err)
			}
			if v, ok := s.Value(context.Background(), "shared", "claude", "ANTHROPIC_AUTH_TOKEN"); !ok || v != tricky {
				t.Fatalf("value = %q, %v", v, ok)
			}
			for _, a := range sec.argv {
				if strings.Contains(a, "quoted") || strings.Contains(a, "new line") {
					t.Fatalf("the value is in argv: %s", a)
				}
			}
			index, _ := os.ReadFile(filepath.Join(dir, "agent-secrets.json"))
			if strings.Contains(string(index), "quoted") {
				t.Fatalf("the index holds the value: %s", index)
			}
			// Windows has no Unix file modes.
			if fi, err := os.Stat(filepath.Join(dir, "agent-secrets.json")); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
				t.Fatalf("index mode = %v, %v", fi.Mode(), err)
			}
			// A new Store reads the index again.
			s2, err := NewStore(secret.NewKeychain(sec, goos, Service, filepath.Join(dir, "agent-secrets"), noLook), filepath.Join(dir, "agent-secrets.json"), nil)
			if err != nil {
				t.Fatal(err)
			}
			if v, ok := s2.Value(context.Background(), "shared", "claude", "ANTHROPIC_AUTH_TOKEN"); !ok || v != tricky {
				t.Fatalf("value after reload = %q, %v", v, ok)
			}
		})
	}
}

func TestKeychainServicesKeepTheirOwnValues(t *testing.T) {
	sec, dir, ctx := &fakeSecurity{}, t.TempDir(), context.Background()
	services := []string{Service, "oversire.other"}
	vault := func(service string) *secret.Keychain {
		return secret.NewKeychain(sec, "darwin", service, filepath.Join(dir, service), noLook)
	}
	for _, s := range services {
		if err := vault(s).Set(ctx, "one", "value of "+s); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range services {
		if v, err := vault(s).Get(ctx, "one"); err != nil || v != "value of "+s {
			t.Fatalf("%s: %q, %v", s, v, err)
		}
	}
}

func TestStoreDeleteAndDropAgent(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	s, err := NewStore(secret.NewKeychain(nil, "", Service, dir, noLook), filepath.Join(dir, "index.json"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, k := range []string{"A", "B"} {
		if _, err := s.Set(ctx, "shared", "claude", k, "v"+k, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Set(ctx, "mba", "claude", "A", "local", nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Delete(ctx, "shared", "claude", "A"); !ok || err != nil {
		t.Fatalf("delete = %v, %v", ok, err)
	}
	if ok, _ := s.Delete(ctx, "shared", "claude", "A"); ok {
		t.Fatal("a second delete found the key")
	}
	if _, ok := s.Value(ctx, "shared", "claude", "A"); ok {
		t.Fatal("the deleted value is still there")
	}
	gone, err := s.DropAgent(ctx, "shared", "claude")
	if err != nil || len(gone) != 1 || gone[0].Key != "B" {
		t.Fatalf("drop = %v, %v", gone, err)
	}
	if l := s.List(); len(l) != 1 || l[0].Scope != "mba" || !l[0].SetAt.Equal(now) {
		t.Fatalf("list = %+v", l)
	}
}

// countVault counts the reads of each account.
type countVault struct {
	secret.Vault
	gets map[string]int
}

func (c *countVault) Get(ctx context.Context, account string) (string, error) {
	c.gets[account]++
	return c.Vault.Get(ctx, account)
}

// oldIndex writes the index fixture of the contract as an index from before the token accounts, with the values in the vault.
func oldIndex(t *testing.T) (dir string, v *countVault) {
	t.Helper()
	dir = t.TempDir()
	data, err := os.ReadFile(filepath.Join("..", "contract", "fixtures", "agent-secret-list", "keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	v = &countVault{Vault: secret.NewKeychain(nil, "", Service, filepath.Join(dir, "v"), noLook), gets: map[string]int{}}
	ctx := context.Background()
	for acct, value := range map[string]string{
		"shared/claude/ANTHROPIC_AUTH_TOKEN":        "sk-ant-api-OLD-VALUE",
		"shared/*/GITHUB_TOKEN":                     "ghp-old-value",
		"0A1B2C3D4E5F6071/claude-local/LOCAL_TOKEN": "local-value",
	} {
		if err := v.Set(ctx, acct, value); err != nil {
			t.Fatal(err)
		}
	}
	return dir, v
}

// fixedOrder is Home.harnesses with no agent records.
func fixedOrder(_, _, key string) []string {
	var out []string
	for _, h := range loginHarnesses {
		if loginKey(h, key) {
			out = append(out, string(h))
		}
	}
	return out
}

func TestBackfillOldIndex(t *testing.T) {
	dir, v := oldIndex(t)
	s, err := NewStore(v, filepath.Join(dir, "index.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if n, err := s.Backfill(ctx, fixedOrder); n != 1 || err != nil {
		t.Fatalf("backfill = %d, %v", n, err)
	}
	if n, err := s.Backfill(ctx, fixedOrder); n != 0 || err != nil {
		t.Fatalf("second backfill = %d, %v", n, err)
	}
	if v.gets["shared/claude/ANTHROPIC_AUTH_TOKEN"] != 1 || v.gets["shared/*/GITHUB_TOKEN"] != 0 {
		t.Fatalf("vault reads = %v", v.gets)
	}
	a := s.Accounts()
	want, _ := agentwire.TokenAccount(agentwire.Claude, map[string]string{"ANTHROPIC_AUTH_TOKEN": "sk-ant-api-OLD-VALUE"})
	if len(a) != 1 || a[0].ID != want.ID || a[0].Login != agent.AgentLoginAPIKey || a[0].Key.Key != "ANTHROPIC_AUTH_TOKEN" {
		t.Fatalf("accounts = %+v", a)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "index.json"))
	if strings.Contains(string(data), "OLD-VALUE") {
		t.Fatalf("the index holds the value: %s", data)
	}
	// A new Store reads the account from the index.
	s2, err := NewStore(v, filepath.Join(dir, "index.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if a2 := s2.Accounts(); len(a2) != 1 || a2[0].ID != want.ID {
		t.Fatalf("accounts after reload = %+v", a2)
	}
}

func TestBackfillSkipsAVaultError(t *testing.T) {
	dir, v := oldIndex(t)
	v.Delete(context.Background(), "shared/claude/ANTHROPIC_AUTH_TOKEN")
	s, err := NewStore(v, filepath.Join(dir, "index.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.Backfill(context.Background(), fixedOrder); n != 0 || err != nil {
		t.Fatalf("backfill = %d, %v", n, err)
	}
}

func TestGetAnswerUnchanged(t *testing.T) {
	dir, v := oldIndex(t)
	s, err := NewStore(v, filepath.Join(dir, "index.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Backfill(context.Background(), fixedOrder); n != 1 {
		t.Fatalf("backfill = %d", n)
	}
	h := NewHome(s, groupOf("mini", "mini"), nil, nil, nil)
	f := &homeFixture{home: h, store: s}
	w := f.do(appCaller, "GET", "/v1/agent-secrets", "")
	if w.Code != 200 {
		t.Fatalf("GET = %d %s", w.Code, w.Body)
	}
	var got, want agent.AgentSecretList
	if err := wire.Decode(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("the GET answer is not an AgentSecretList: %v: %s", err, w.Body)
	}
	fixture, _ := os.ReadFile(filepath.Join("..", "contract", "fixtures", "agent-secret-list", "keys.json"))
	if err := wire.Decode(fixture, &want); err != nil {
		t.Fatal(err)
	}
	sortKeys(want.Secrets, func(k agent.AgentSecretKey) agent.AgentSecretKey { return k })
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	if string(a) != string(b) {
		t.Fatalf("GET = %s\nwant %s", a, b)
	}
}
