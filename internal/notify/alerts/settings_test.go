package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/vendors"
)

func (f *fakeRows) Write(ctx context.Context, d event.Draft) error {
	_, err := f.Append(ctx, []event.Draft{d})
	return err
}

// memCreds is the config and the secret store in memory.
type memCreds struct{ hub, device, token string }

func (m *memCreds) Load(context.Context) (string, string, string, bool) {
	return m.hub, m.device, m.token, m.device != ""
}

func (m *memCreds) Save(_ context.Context, hub string, r vendors.PairResult) error {
	m.hub, m.device, m.token = hub, r.DeviceID, r.Token
	return nil
}

// cloudHub is the cloud of the sign-in (vendors.Hub). It counts the reporter codes.
type cloudHub struct {
	mu    sync.Mutex
	state AlertsState
	codes int
}

func (c *cloudHub) Do(_ context.Context, _, _, _, path string, _, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var answer any
	switch path {
	case "/v1/alerts":
		answer = c.state
	case "/v1/pairing":
		c.codes++
		answer = map[string]string{"code": "REPORT99"}
	}
	if out == nil {
		return nil
	}
	b, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

type linkRig struct {
	*rig
	cloud *cloudHub
	s     *Settings
	pairs atomic.Int32
	now   time.Time
}

// newLinkRig makes the settings of a home daemon that reports, with a sign-in.
func newLinkRig(t *testing.T) *linkRig {
	t.Helper()
	g := &linkRig{rig: newRig(t), cloud: &cloudHub{}, now: time.Date(2026, 12, 10, 14, 20, 20, 0, time.UTC)}
	b, err := os.ReadFile("../../../contract/fixtures/alerts-state/paid.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &g.cloud.state); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	db, err := store.Open(t.Context(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	account, err := vendors.NewCloud(t.Context(), vendors.CloudOptions{
		DB:    db,
		Vault: secret.NewKeychain(nil, "", "oversire.cloud", filepath.Join(dir, "v"), func(string) (string, error) { return "", exec.ErrNotFound }),
		Hub:   g.cloud, Name: "mbp", Human: "me@example.com", Home: func() (bool, string) { return true, "mbp" },
		Tracks: func() ([]string, []string) { return nil, nil }, Status: func() vendors.CloudLive { return vendors.CloudLive{} },
		Rows: g.rows, Now: time.Now, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := account.Take(context.Background(), vendors.CloudHandover{Hub: "https://cloud.test", Device: "A", Token: "account-token", On: true}); err != nil {
		t.Fatal(err)
	}
	pair := func(_ context.Context, _, code, _ string) (vendors.PairResult, error) {
		g.pairs.Add(1)
		return vendors.PairResult{Token: "r-token-" + code, DeviceID: "NEW1", Role: "reporter"}, nil
	}
	g.s = NewSettings(SettingsOptions{Cloud: account, Link: NewPairing(g.r, &memCreds{}, pair, g.dial), Reporter: g.r,
		Now: func() time.Time { return g.now }, Name: "mbp"})
	return g
}

// dial gives the hub of the rig for each credential.
func (g *linkRig) dial(string, string) Hub { return g.hub }

// show runs alerts.show and gives its data as JSON.
func (g *linkRig) show(t *testing.T) string {
	t.Helper()
	acts := g.s.Actions()
	i := slices.IndexFunc(acts, func(a app.Action) bool { return a.ID == "alerts.show" })
	ans, err := acts[i].Run(context.Background(), app.Call{Who: event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(ans.Data)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// With the alerts on, a read links a daemon that does not report.
func TestSettingsLink(t *testing.T) {
	refused := func(g *linkRig) {
		g.hub.err = ErrUnauthorized
		g.r.Tick(context.Background())
	}
	unpaired := func(g *linkRig) { g.r.hub = nil }
	noReporter := func(g *linkRig) { g.cloud.state.Reporter = nil }
	for _, tc := range []struct {
		name string
		set  []func(*linkRig)
		link bool
	}{
		{name: "no reporter in the cloud and no credential", set: []func(*linkRig){noReporter, unpaired}, link: true},
		{name: "a daemon with no credential", set: []func(*linkRig){unpaired}, link: true},
		{name: "a refused reporter gets a new code", set: []func(*linkRig){refused}, link: true},
		{name: "a daemon that reports with its runner credential", set: []func(*linkRig){noReporter}},
		{name: "a cloud with a reporter and a daemon that starts"},
		{name: "alerts off", set: []func(*linkRig){unpaired, func(g *linkRig) { g.cloud.state.Settings.Enabled = false }}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newLinkRig(t)
			for _, set := range tc.set {
				set(g)
			}
			g.show(t)
			if !tc.link {
				if !g.s.linked.IsZero() {
					t.Fatal("a link try")
				}
				return
			}
			g.until(t, func() bool { return g.r.Status().State == AlertsReporting && g.pairs.Load() == 1 })
			// One try in 10 minutes.
			g.r.hub = nil
			g.now = g.now.Add(linkEvery - time.Second)
			g.show(t)
			if n := g.codes(); n != 1 {
				t.Fatal("codes", n)
			}
			g.now = g.now.Add(time.Second)
			g.show(t)
			g.until(t, func() bool { return g.codes() == 2 })
		})
	}
}

// An error of the link shows in the alert state of the daemon, not as an error of the command.
func TestSettingsLinkError(t *testing.T) {
	g := newLinkRig(t)
	g.r.hub = nil
	g.s.o.Link = NewPairing(g.r, &memCreds{}, func(context.Context, string, string, string) (vendors.PairResult, error) {
		return vendors.PairResult{}, fmt.Errorf("The hub answered 410: expired")
	}, g.dial)
	g.show(t)
	const want = "The cloud refused the code of mbp: The hub answered 410: expired"
	g.until(t, func() bool { return g.r.Status().Error == want })
	if data := g.show(t); !strings.Contains(data, `"error":"`+want+`"`) {
		t.Fatal(data)
	}
}

func (g *linkRig) codes() int {
	g.cloud.mu.Lock()
	defer g.cloud.mu.Unlock()
	return g.cloud.codes
}

func (g *linkRig) until(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no change in 5 s")
		}
	}
}
