package fleet_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/fleet"

	webserver "github.com/oversire/cli/internal/server"
)

// fakeSecrets is the keychain of a test.
type fakeSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func newSecrets() *fakeSecrets { return &fakeSecrets{m: map[string]string{}} }

func (f *fakeSecrets) Set(_ context.Context, account, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[account] = value
	return nil
}

func (f *fakeSecrets) Get(_ context.Context, account string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[account]
	if !ok {
		return "", errors.New("no secret")
	}
	return v, nil
}

func (f *fakeSecrets) Delete(_ context.Context, account string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, account)
}

// fakeClock is a clock that a test moves.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func member(name string) fleet.GroupMember {
	return fleet.GroupMember{Machine: name, Host: name, Addrs: []string{"100.64.0.1"}, Port: 7690, Roles: []string{"serve"}}
}

func newTestStore(t *testing.T, clock *fakeClock, self string) (*fleet.Roster, *fakeSecrets) {
	t.Helper()
	sec := newSecrets()
	s := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), sec, peer.New(http.DefaultClient), clock.Now)
	if err := s.EnsureCreated(member(self)); err != nil {
		t.Fatal(err)
	}
	return s, sec
}

func TestCreate(t *testing.T) {
	clock := newClock()
	s, sec := newTestStore(t, clock, "mbp")
	g, ok := s.Snapshot()
	if !ok || len(g.ID) != 16 || g.Home != "mbp" || g.Name != fleet.DefaultName || g.Version != 1 || len(g.Members) != 1 || len(g.Devices) != 1 {
		t.Fatalf("%+v", g)
	}
	if d := g.Devices[0]; d.Kind != fleet.DeviceDaemon || d.Machine != "mbp" || len(d.DeviceID) != 16 {
		t.Fatalf("%+v", d)
	}
	key, _, err := fleet.DecodeKeys(sec.m[fleet.SecretAccount])
	if err != nil || len(key) != 32 {
		t.Fatal("no secret in the keychain", err)
	}
	// The file has mode 0600 and no secret.
	st, err := os.Stat(s.Path())
	if err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Fatal(st, err)
	}
	b, _ := os.ReadFile(s.Path())
	if strings.Contains(string(b), sec.m[fleet.SecretAccount]) {
		t.Fatal("secret in group.json")
	}

	// A second store loads the same group. EnsureCreated keeps it.
	s2 := fleet.NewRoster(s.Path(), sec, peer.New(http.DefaultClient), clock.Now)
	if err := s2.Load(); err != nil {
		t.Fatal(err)
	}
	if err := s2.EnsureCreated(member("mbp")); err != nil {
		t.Fatal(err)
	}
	g2, _ := s2.Snapshot()
	if g2.ID != g.ID || g2.Version != g.Version {
		t.Fatalf("%+v", g2)
	}
	if id, home := s2.Info(); id != g.ID || home != "mbp" {
		t.Fatal(id, home)
	}
	// A new address increases the version.
	m := member("mbp")
	m.Addrs = []string{"100.64.0.9"}
	_ = s2.EnsureCreated(m)
	if g3, _ := s2.Snapshot(); g3.Version != g.Version+1 || g3.Members[0].Addrs[0] != "100.64.0.9" {
		t.Fatalf("%+v", g3)
	}
	// A new CLI version also increases it, so the roster sync sends it to the members.
	m.Version = "0.2.2"
	_ = s2.EnsureCreated(m)
	if g4, _ := s2.Snapshot(); g4.Version != g.Version+2 || g4.Members[0].Version != "0.2.2" {
		t.Fatalf("%+v", g4)
	}

	// Without the secret, the group is not loaded and a new one is made.
	sec.Delete(context.Background(), fleet.SecretAccount)
	s3 := fleet.NewRoster(s.Path(), sec, peer.New(http.DefaultClient), clock.Now)
	_ = s3.Load()
	if _, ok := s3.Snapshot(); ok {
		t.Fatal("loaded without the secret")
	}
}

func TestCredential(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	other, _ := newTestStore(t, clock, "mba")

	cred, err := s.Issue(fleet.GroupDevice{Name: "OverSire on mbp", Kind: fleet.DeviceApp})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cred.Token, "osd1.") || strings.Count(cred.Token, ".") != 2 {
		t.Fatal(cred.Token)
	}
	c, ok := webserver.Devices{DeviceRoster: s}.Verify(cred.Token)
	if !ok || c.DeviceID != cred.DeviceID || c.Kind != "app" || c.Machine != "mbp" || c.Name != "OverSire on mbp" || c.Loopback {
		t.Fatalf("%+v %v", c, ok)
	}
	// The same app gets the same device again.
	again, _ := s.Issue(fleet.GroupDevice{Name: "OverSire on mbp", Kind: fleet.DeviceApp})
	if again != cred {
		t.Fatalf("%+v", again)
	}

	// A credential of another group.
	ocred, _ := other.Issue(fleet.GroupDevice{Name: "x"})
	if _, ok := s.Verify(ocred.Token); ok {
		t.Fatal("other group accepted")
	}
	// A bad HMAC.
	parts := strings.Split(cred.Token, ".")
	bad := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if _, ok := s.Verify(bad); ok {
		t.Fatal("bad hmac accepted")
	}
	// A changed payload with the old HMAC.
	var p fleet.Payload
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(raw, &p)
	p.K = "daemon"
	nb, _ := json.Marshal(p)
	if _, ok := s.Verify("osd1." + base64.RawURLEncoding.EncodeToString(nb) + "." + parts[2]); ok {
		t.Fatal("changed payload accepted")
	}
	for _, junk := range []string{"", "osd1.", "osd2." + parts[1] + "." + parts[2], "osd1.!!.??", cred.Token + "x"} {
		if _, ok := s.Verify(junk); ok {
			t.Fatal("junk accepted:", junk)
		}
	}

	// Revoked.
	if err := s.Remove(cred.DeviceID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Verify(cred.Token); ok {
		t.Fatal("revoked accepted")
	}
	select {
	case id := <-s.Revoked():
		if id != cred.DeviceID {
			t.Fatal(id)
		}
	default:
		t.Fatal("no revoked id")
	}
}

func TestRotate(t *testing.T) {
	clock := newClock()
	s, sec := newTestStore(t, clock, "mbp")
	cred, _ := s.Issue(fleet.GroupDevice{Name: "app"})
	if err := s.Rotate(); err != nil {
		t.Fatal(err)
	}
	if _, prev, _ := fleet.DecodeKeys(sec.m[fleet.SecretAccount]); prev == nil {
		t.Fatal("no old secret kept")
	}
	fresh, _ := s.Credential(cred.DeviceID)
	if fresh.Token == cred.Token {
		t.Fatal("same token after rotate")
	}
	if _, ok := s.Verify(cred.Token); !ok {
		t.Fatal("old token refused in the grace time")
	}
	clock.Add(fleet.RotateGrace + time.Second)
	if _, ok := s.Verify(cred.Token); ok {
		t.Fatal("old token accepted after the grace time")
	}
	if _, ok := s.Verify(fresh.Token); !ok {
		t.Fatal("new token refused")
	}
}

func TestRemoveAndHome(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	res, err := s.Admit(fleet.JoinRequest{Machine: "mba", Host: "mba", Kind: fleet.DeviceDaemon, Nonce: "n"})
	if err != nil || res.Secret == "" {
		t.Fatal(err)
	}
	app, _ := s.Admit(fleet.JoinRequest{Machine: "mini", Kind: fleet.DeviceApp, Nonce: "n"})
	if app.Secret != "" {
		t.Fatal("an app got the secret")
	}
	if err := s.SetHome("mba"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHome("nope"); !errors.Is(err, fleet.ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.Remove("mbp"); !errors.Is(err, fleet.ErrSelf) {
		t.Fatal(err)
	}
	clock.Add(time.Minute)
	if err := s.Remove("mba"); err != nil {
		t.Fatal(err)
	}
	g, _ := s.Snapshot()
	if g.Home != "mbp" || len(g.Members) != 1 || len(g.Removed) != 1 || len(g.Revoked) != 1 {
		t.Fatalf("%+v", g)
	}
	if _, ok := s.Verify(res.Credential.Token); ok {
		t.Fatal("removed machine accepted")
	}
	if _, ok := s.Verify(app.Credential.Token); !ok {
		t.Fatal("app refused")
	}
	if err := s.Remove("nothing"); !errors.Is(err, fleet.ErrNotFound) {
		t.Fatal(err)
	}
	// The machine joins again later.
	clock.Add(time.Minute)
	res2, _ := s.Admit(fleet.JoinRequest{Machine: "mba", Host: "mba", Kind: fleet.DeviceDaemon, Nonce: "n"})
	if res2.Credential.DeviceID == res.Credential.DeviceID {
		t.Fatal("same device id after removal")
	}
	if _, ok := s.Verify(res2.Credential.Token); !ok {
		t.Fatal("rejoined machine refused")
	}
	if g, _ := s.Snapshot(); len(g.Members) != 2 {
		t.Fatalf("%+v", g)
	}
}

// The contract fixtures decode, and normalize keeps their content.
func TestFixtures(t *testing.T) {
	for _, f := range []string{"two-members", "with-revoked"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "contract", "fixtures", "group", f+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var g fleet.Group
		if err := json.Unmarshal(b, &g); err != nil {
			t.Fatal(err)
		}
		n := fleet.Normalize(g, time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC))
		if !fleet.SameContent(n, g) {
			t.Fatalf("%s: normalize changed the content", f)
		}
	}
}

func TestSelfName(t *testing.T) {
	s, _ := newTestStore(t, newClock(), "mbp.local")
	if got := fleet.SelfName(s.Path()); got != "mbp.local" {
		t.Fatalf("got %q", got)
	}
	if got := fleet.SelfName(filepath.Join(t.TempDir(), "none.json")); got != "" {
		t.Fatalf("got %q with no file", got)
	}
}

func TestMirrorHomeWithCloud(t *testing.T) {
	s, _ := newTestStore(t, newClock(), "mbp")
	if base, _, self := s.MirrorHome(); base != "" || !self {
		t.Fatalf("home is this machine: %q %v", base, self)
	}
	if _, err := s.Admit(fleet.JoinRequest{Machine: "mba", Host: "mba", Addrs: []string{"100.64.0.2"}, Port: 7690, Kind: fleet.DeviceDaemon, Nonce: "n"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHome("mba"); err != nil {
		t.Fatal(err)
	}
	base, token, self := s.MirrorHome()
	if base != "http://100.64.0.2:7690" || token == "" || self {
		t.Fatalf("%q %q %v", base, token, self)
	}
	g, _ := s.Snapshot()
	g.Cloud, g.Version = &fleet.GroupCloud{Hub: "hub.example", Account: "acct"}, g.Version+1
	if _, err := s.Merge("mba", g); err != nil {
		t.Fatal(err)
	}
	if _, _, self := s.HomeEndpoint(); !self {
		t.Fatal("HomeEndpoint with a cloud is not self")
	}
	if b, _, self := s.MirrorHome(); b != base || self {
		t.Fatalf("MirrorHome with a cloud: %q %v", b, self)
	}
}

func TestMemberEndpoint(t *testing.T) {
	s, _ := newTestStore(t, newClock(), "mbp")
	if _, err := s.Admit(fleet.JoinRequest{Machine: "mini", Host: "mini", Addrs: []string{"100.64.0.5"}, Port: 7691, Kind: fleet.DeviceDaemon, Nonce: "n"}); err != nil {
		t.Fatal(err)
	}
	base, token, ok := s.MemberEndpoint("mini")
	if !ok || base != "http://100.64.0.5:7691" || token == "" || token != s.Tokens()[0] {
		t.Fatalf("%q %q %v", base, token, ok)
	}
	for _, m := range []string{"mbp", "nope", ""} {
		if _, _, ok := s.MemberEndpoint(m); ok {
			t.Fatalf("%q gave an endpoint", m)
		}
	}
	if got := s.Members(); len(got) != 2 {
		t.Fatalf("members %+v", got)
	}
}

func TestSetSelfAddrs(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	before, _ := s.Snapshot()
	<-s.Changed()

	if changed, err := s.SetSelfAddrs(nil); changed || err != nil {
		t.Fatal("empty list:", changed, err)
	}
	if changed, err := s.SetSelfAddrs([]string{"100.64.0.1"}); changed || err != nil {
		t.Fatal("same list:", changed, err)
	}
	select {
	case <-s.Changed():
		t.Fatal("a signal without a change")
	default:
	}

	clock.Add(time.Minute)
	changed, err := s.SetSelfAddrs([]string{"fd7a::1", "100.97.81.23"})
	if !changed || err != nil {
		t.Fatal(changed, err)
	}
	g, _ := s.Snapshot()
	want := []string{"100.97.81.23", "fd7a::1"}
	if g.Version != before.Version+1 || !slices.Equal(g.Members[0].Addrs, want) || !slices.Equal(s.Self().Addrs, want) {
		t.Fatalf("%+v", g)
	}
	if !g.Members[0].JoinedAt.Equal(before.Members[0].JoinedAt) {
		t.Fatal("JoinedAt changed")
	}
	select {
	case <-s.Changed():
	default:
		t.Fatal("no signal")
	}

	// The same addresses in another order change nothing.
	if changed, err := s.SetSelfAddrs([]string{"100.97.81.23", "fd7a::1"}); changed || err != nil {
		t.Fatal("same list again:", changed, err)
	}
	if g2, _ := s.Snapshot(); g2.Version != g.Version {
		t.Fatal("the version rose")
	}

	empty := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), newSecrets(), peer.New(http.DefaultClient), clock.Now)
	if changed, err := empty.SetSelfAddrs([]string{"100.1.1.1"}); changed || err != nil {
		t.Fatal("no group:", changed, err)
	}
}

func TestEnsureCreatedOrdersTheSelfAddrs(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	self := member("mbp")
	self.Addrs = []string{"fd7a::1", "100.64.0.1"}
	if err := s.EnsureCreated(self); err != nil {
		t.Fatal(err)
	}
	g, _ := s.Snapshot()
	v := g.Version
	if err := s.EnsureCreated(self); err != nil {
		t.Fatal(err)
	}
	if g, _ = s.Snapshot(); g.Version != v || !slices.Equal(g.Members[0].Addrs, []string{"100.64.0.1", "fd7a::1"}) {
		t.Fatalf("%+v", g)
	}
}

func TestRoleOfMachines(t *testing.T) {
	s, _ := newTestStore(t, newClock(), "mbp")
	if _, err := s.Admit(fleet.JoinRequest{Machine: "mini", Host: "mini", Kind: fleet.DeviceDaemon, Nonce: "n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Admit(fleet.JoinRequest{Machine: "mba", Kind: fleet.DeviceCLI, Nonce: "n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Issue(fleet.GroupDevice{Machine: "tablet"}); err != nil {
		t.Fatal(err)
	}
	g, _ := s.Snapshot()
	for machine, want := range map[string]string{"mbp": "home", "mini": "worker", "mba": "client", "tablet": "client", "nope": "", "": ""} {
		if got := fleet.Role(g, machine); got != want {
			t.Errorf("%s: got %q, want %q", machine, got, want)
		}
	}
}

func TestSetHomeRaisesTheEpoch(t *testing.T) {
	clock := newClock()
	s, sec := newTestStore(t, clock, "mbp")
	if _, err := s.Admit(fleet.JoinRequest{Machine: "mini", Host: "mini", Kind: fleet.DeviceDaemon, Nonce: "n"}); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Snapshot()
	var called []string
	s.OnChange(func() { called = append(called, "first") })
	s.OnChange(func() { called = append(called, "second") })
	if err := s.SetHome("mini"); err != nil {
		t.Fatal(err)
	}
	g, _ := s.Snapshot()
	if g.Home != "mini" || g.HomeEpoch != before.HomeEpoch+1 {
		t.Fatalf("%+v", g)
	}
	if !slices.Equal(called, []string{"first", "second"}) {
		t.Fatalf("a change ran %v", called)
	}
	// A call for the current home changes nothing.
	if err := s.SetHome("mini"); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Snapshot(); again.Version != g.Version || again.HomeEpoch != g.HomeEpoch {
		t.Fatalf("the same home changed the roster: %+v", again)
	}
	// The epoch is in group.json.
	s2 := fleet.NewRoster(s.Path(), sec, peer.New(http.DefaultClient), clock.Now)
	if err := s2.Load(); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := s2.Snapshot(); loaded.HomeEpoch != g.HomeEpoch || loaded.Home != "mini" {
		t.Fatalf("loaded %+v", loaded)
	}
}

func TestStoreRecoverHome(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	if _, err := s.Admit(fleet.JoinRequest{Machine: "mini", Host: "mini", Kind: fleet.DeviceDaemon, Nonce: "n"}); err != nil {
		t.Fatal(err)
	}
	// Only the home can be replaced, and only by a member.
	if err := s.RecoverHome("mini", "mbp"); !errors.Is(err, fleet.ErrNotHome) {
		t.Fatal(err)
	}
	if g, _ := s.Snapshot(); g.Home != "mbp" || g.HomeEpoch != 0 {
		t.Fatalf("the roster changed: %+v", g)
	}
	if err := s.RecoverHome("mbp", "nope"); !errors.Is(err, fleet.ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.RecoverHome("mbp", "mini"); err != nil {
		t.Fatal(err)
	}
	if g, _ := s.Snapshot(); g.Home != "mini" || g.HomeEpoch != 1 {
		t.Fatalf("%+v", g)
	}
	empty := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), newSecrets(), peer.New(http.DefaultClient), clock.Now)
	if err := empty.RecoverHome("mbp", "mini"); !errors.Is(err, fleet.ErrNoGroup) {
		t.Fatal(err)
	}
}
