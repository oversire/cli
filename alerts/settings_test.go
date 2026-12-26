package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const webhook = "https://discord.com/api/webhooks/1/s3cret"

// alertsCloud answers the alert routes of the cloud. It starts with the state of the paid fixture.
type alertsCloud struct {
	mu      sync.Mutex
	state   wire.AlertsState
	status  int    // a status other than 2xx for each route but GET /v1/alerts
	get     int    // the same for GET /v1/alerts
	errText string // the {error} of a refusal
	test    string // the answer of a test
	calls   []string
	codes   int
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../contract/fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *alertsCloud) serve(t *testing.T) *httptest.Server {
	history, channel := fixture(t, "alert-history-page/week.json"), fixture(t, "alert-channel/active.json")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/v1/pairing" {
			f.codes++
			fmt.Fprint(w, `{"code":"REPORT99"}`)
			return
		}
		read := r.Method == http.MethodGet && r.URL.Path == "/v1/alerts"
		status := f.status
		if read {
			status = f.get
		} else {
			f.calls = append(f.calls, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
		}
		if status != 0 {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]string{"error": f.errText})
			return
		}
		switch {
		case read:
			json.NewEncoder(w).Encode(f.state)
		case r.URL.Path == "/v1/alerts/settings":
			json.Unmarshal(body, &f.state.Settings)
			json.NewEncoder(w).Encode(f.state)
		case r.URL.Path == "/v1/alerts/history":
			w.Write(history)
		case r.URL.Path == "/v1/alerts/channels":
			w.WriteHeader(http.StatusCreated)
			w.Write(channel)
		case strings.HasSuffix(r.URL.Path, "/test"):
			fmt.Fprint(w, f.test)
		default:
			fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type settingsRig struct {
	*rig
	cloud *alertsCloud
	s     *Settings
	acts  *action.Book
	log   *bytes.Buffer
	pairs atomic.Int32
	now   time.Time
}

type lockedWriter struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// newSettingsRig makes the settings of a home daemon that reports, with a sign-in when signedIn is true.
func newSettingsRig(t *testing.T, signedIn bool) *settingsRig {
	t.Helper()
	g := &settingsRig{rig: newRig(t), cloud: &alertsCloud{test: string(fixture(t, "alert-test-result/ok.json"))}, log: &bytes.Buffer{},
		now: time.Date(2026, 12, 10, 14, 20, 20, 0, time.UTC)}
	if err := json.Unmarshal(fixture(t, "alerts-state/paid.json"), &g.cloud.state); err != nil {
		t.Fatal(err)
	}
	srv := g.cloud.serve(t)
	log := slog.New(slog.NewTextHandler(&lockedWriter{b: g.log}, nil))
	dir := t.TempDir()
	account, err := vendors.NewCloud(vendors.CloudOptions{
		Path:  filepath.Join(dir, "cloud.json"),
		Vault: secret.NewKeychain(nil, "", "oversire.cloud", filepath.Join(dir, "v"), func(string) (string, error) { return "", exec.ErrNotFound }),
		Hub:   hub.Caller{HTTP: srv.Client()}, Name: "mbp", Human: "me@example.com", Home: func() (bool, string) { return true, "mbp" },
		Tracks: func() ([]string, []string) { return nil, nil }, Status: func() vendors.CloudLive { return vendors.CloudLive{} },
		Rows: g.rows, Now: time.Now, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if signedIn {
		if _, err := account.Take(context.Background(), wire.CloudHandover{Hub: srv.URL, Device: "A", Token: "account-token", On: true}); err != nil {
			t.Fatal(err)
		}
	}
	pair := func(_ context.Context, _, code, _ string) (wire.PairResult, error) {
		g.pairs.Add(1)
		return wire.PairResult{Token: "r-token-" + code, DeviceID: "NEW1", Role: "reporter"}, nil
	}
	g.s = NewSettings(SettingsOptions{Cloud: account, Link: NewPairing(g.r, &memCreds{}, pair), Reporter: g.r,
		Now: func() time.Time { return g.now }, Name: "mbp"})
	g.acts = action.NewBook(action.Options{Machine: "mbp", Log: log})
	g.acts.Add(g.s.Actions()...)
	return g
}

func (g *settingsRig) run(t *testing.T, id, args, agent string) wire.AppCallResult {
	t.Helper()
	res, err := g.acts.Command(context.Background(), server.Who{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}, id, wire.ActionRequest{Args: json.RawMessage(args), Agent: agent})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// written gives the rows of the events table, one line for each.
func (g *settingsRig) written(t *testing.T) []string {
	t.Helper()
	page, err := g.rows.Tail(context.Background(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range page.Events {
		if e.Kind == wire.KindAccountChanged || e.Kind == wire.KindSettingsChanged && e.Via == "" {
			continue
		}
		out = append(out, fmt.Sprintf("%s %s %s: %s %s", e.Kind, e.ActorType, e.Actor, e.Summary, e.Payload))
	}
	return out
}

func TestSettings(t *testing.T) {
	const (
		ok     = wire.AppCallOK
		failed = wire.AppCallFailed
		no     = wire.AppCallNotAllowed
		agent  = "claude s1"
		paid   = "Cloud alerts are in the paid plans. Your plan: Free."
	)
	free := func(c *alertsCloud) { c.state.Access, c.state.Plan = "plan", "free" }
	empty := func(c *alertsCloud) { c.state.Channels, c.state.Settings.Enabled = []wire.AlertChannel{}, false }
	refuse := func(status int, text string) func(*alertsCloud) {
		return func(c *alertsCloud) { c.status, c.errText = status, text }
	}
	add := `{"kind":"discord","name":" Agents ","url":"` + webhook + `"}`
	added := `POST /v1/alerts/channels {"kind":"discord","name":"Agents","url":"` + webhook + `"}`
	for _, tc := range []struct {
		name, id, args, agent string
		cloud                 func(*alertsCloud)
		signedOut             bool
		status                wire.AppCallStatus
		summary               string
		data                  string   // a part of the data
		calls                 []string // without GET /v1/alerts
		rows                  []string // a part of each row
	}{
		{name: "show", id: "alerts.show", status: ok,
			summary: "Cloud alerts on: Sends through OverSire cloud · Pro plan · 2 machines report their waits · last report from mbp 20 s ago",
			data:    `"statusLine":"Sends through OverSire cloud`},
		{name: "show for an agent with a free plan", id: "alerts.show", agent: agent, cloud: free, status: ok, summary: paid, data: `"access":"plan"`},
		{name: "show with no sign-in", id: "alerts.show", signedOut: true, status: no,
			summary: "This machine is not connected to the cloud. Run oversire cloud login."},
		{name: "show with a refused token", id: "alerts.show", cloud: func(c *alertsCloud) { c.get = 401 }, status: failed,
			summary: "The cloud refused the device token of this Mac. Connect it again in Settings › Accounts and sync."},
		{name: "show on an old cloud", id: "alerts.show", cloud: func(c *alertsCloud) { c.get = 404 }, status: failed,
			summary: "This cloud has no alerts. Update the cloud."},
		{name: "show with a cloud error", id: "alerts.show", cloud: func(c *alertsCloud) { c.get = 500 }, status: failed, summary: "Cloud answered HTTP 500"},
		{name: "history", id: "alerts.history", args: `{"days":3}`, agent: agent, status: ok, summary: "4 alerts in 3 days.", data: `"turnQuestion"`,
			calls: []string{"GET /v1/alerts/history?days=3"}},
		{name: "history of a week", id: "alerts.history", status: ok, summary: "4 alerts in 7 days.", calls: []string{"GET /v1/alerts/history?days=7"}},
		{name: "history of too many days", id: "alerts.history", args: `{"days":8}`, status: no, summary: "Give 1 to 7 days."},
		{name: "history with a free plan", id: "alerts.history", cloud: free, status: no, summary: paid},
		{name: "set by an agent", id: "alerts.set", args: `{"delayMin":15,"requests":[]}`, agent: agent, status: ok,
			summary: "Cloud alerts saved: on, after 15 min.", data: `"delayMin":15`,
			calls: []string{`PUT /v1/alerts/settings {"delayMin":15,"requests":[]}`},
			rows:  []string{`settings.changed agent claude s1: Cloud alerts settings changed from mbp {"from":"mbp","keys":["delayMin","requests"],"section":"cloudAlerts"}`}},
		{name: "set with no change", id: "alerts.set", args: `{"delayMin":5,"enabled":true,"includeText":true}`, status: ok,
			summary: "Cloud alerts saved: on, after 5 min.", calls: []string{`PUT /v1/alerts/settings {"enabled":true,"delayMin":5,"includeText":true}`}},
		{name: "set nothing", id: "alerts.set", args: `{}`, status: no, summary: "Give a field to change: enabled, delayMin, requests or includeText."},
		{name: "set no delay", id: "alerts.set", args: `{"delayMin":0}`, status: no, summary: "Give a delay of 1 to 1440 minutes."},
		{name: "set an unknown request", id: "alerts.set", args: `{"requests":["frob"]}`, status: no,
			summary: "Unknown request frob. Use permission, question, plan, turnQuestion or verifyQueue."},
		{name: "set a bad type", id: "alerts.set", args: `{"delayMin":"x"}`, status: no, summary: "The args of the call are not valid."},
		{name: "set with a free plan", id: "alerts.set", args: `{"enabled":true}`, cloud: free, status: no, summary: paid},
		{name: "set that the cloud refuses", id: "alerts.set", args: `{"enabled":true}`, cloud: refuse(402, "Cloud alerts need a paid plan."), status: failed,
			summary: "Cloud alerts need a paid plan.", calls: []string{`PUT /v1/alerts/settings {"enabled":true}`}},
		{name: "add the first channel", id: "alerts.channelAdd", args: add, cloud: empty, status: ok, summary: "Channel Agents added.", data: `"ch_7f3a91"`,
			calls: []string{added, `PUT /v1/alerts/settings {"enabled":true}`},
			rows: []string{`alert.channel_added human me@example.com: Discord alert channel Agents added {"channel":"ch_7f3a91","kind":"discord","name":"Agents"}`,
				`settings.changed human me@example.com: Cloud alerts settings changed from mbp {"from":"mbp","keys":["enabled"],"section":"cloudAlerts"}`}},
		{name: "add a channel", id: "alerts.channelAdd", args: add, status: ok, summary: "Channel Agents added.", calls: []string{added},
			rows: []string{"alert.channel_added"}},
		{name: "add a channel that the cloud refuses", id: "alerts.channelAdd", args: add, cloud: refuse(400, "not a Discord URL: "+webhook), status: failed,
			summary: "not a Discord URL: [url]", calls: []string{added}},
		{name: "add by an agent", id: "alerts.channelAdd", args: add, agent: agent, status: no,
			summary: "An agent cannot run alerts.channelAdd. Ask the user to run it."},
		{name: "add with no kind", id: "alerts.channelAdd", args: `{}`, status: no, summary: "Give the kind, for example discord."},
		{name: "add with no name", id: "alerts.channelAdd", args: `{"kind":"discord"}`, status: no, summary: "Give the name of the channel."},
		{name: "add with no URL", id: "alerts.channelAdd", args: `{"kind":"discord","name":"a"}`, status: no, summary: "Give the webhook URL."},
		{name: "test a channel", id: "alerts.channelTest", args: `{"id":"ch_7f3a91"}`, status: ok, summary: "Discord got the test message.", data: `"status":204`,
			calls: []string{"POST /v1/alerts/channels/ch_7f3a91/test"},
			rows:  []string{`alert.channel_tested human me@example.com: Discord alert test sent {"channel":"ch_7f3a91","kind":"discord","ok":true,"status":204}`}},
		{name: "test a URL that fails", id: "alerts.channelTest", args: `{"kind":"discord","url":"` + webhook + `"}`,
			cloud:  func(c *alertsCloud) { c.test = `{"ok":false,"message":"no answer from ` + webhook + `"}` },
			status: failed, summary: "no answer from [url]", calls: []string{`POST /v1/alerts/channels/test {"kind":"discord","url":"` + webhook + `"}`},
			rows: []string{`alert.channel_tested human me@example.com: Discord alert test failed {"kind":"discord","ok":false}`}},
		{name: "test of a kind that is not available", id: "alerts.channelTest", args: `{"kind":"slack","url":"` + webhook + `"}`,
			cloud: refuse(409, "Slack channels are not available yet."), status: failed, summary: "Slack channels are not available yet.",
			data: `"status":409`, calls: []string{`POST /v1/alerts/channels/test {"kind":"slack","url":"` + webhook + `"}`},
			rows: []string{`Slack alert test failed {"kind":"slack","ok":false,"status":409}`}},
		{name: "test nothing", id: "alerts.channelTest", args: `{"kind":"discord"}`, status: no, summary: "Give the channel id, or the kind and the url."},
		{name: "test by an agent", id: "alerts.channelTest", args: `{"id":"x"}`, agent: agent, status: no, summary: "An agent cannot run alerts.channelTest."},
		{name: "remove a channel", id: "alerts.channelRemove", args: `{"id":"ch_7f3a91"}`, status: ok, summary: "Channel ch_7f3a91 removed.",
			calls: []string{"DELETE /v1/alerts/channels/ch_7f3a91"},
			rows:  []string{`alert.channel_removed human me@example.com: Discord alert channel Agents removed {"channel":"ch_7f3a91","kind":"discord","name":"Agents"}`}},
		{name: "remove nothing", id: "alerts.channelRemove", args: `{}`, status: no, summary: "Give the channel id."},
		{name: "remove by an agent", id: "alerts.channelRemove", args: `{"id":"x"}`, agent: agent, status: no, summary: "An agent cannot run alerts.channelRemove."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newSettingsRig(t, !tc.signedOut)
			if tc.cloud != nil {
				tc.cloud(g.cloud)
			}
			res := g.run(t, tc.id, tc.args, tc.agent)
			if res.Status != tc.status || !strings.HasPrefix(res.Summary, tc.summary) || !strings.Contains(string(res.Data), tc.data) {
				t.Errorf("%s %q %s", res.Status, res.Summary, res.Data)
			}
			if !slices.Equal(g.cloud.calls, tc.calls) {
				t.Errorf("calls %q", g.cloud.calls)
			}
			rows := g.written(t)
			if len(rows) != len(tc.rows) {
				t.Fatalf("rows %q", rows)
			}
			for i, want := range tc.rows {
				if !strings.Contains(rows[i], want) {
					t.Errorf("row %q lacks %q", rows[i], want)
				}
			}
			for _, text := range []string{res.Summary, string(res.Data), strings.Join(rows, "\n"), g.log.String()} {
				if strings.Contains(text, "s3cret") {
					t.Errorf("the URL is in %q", text)
				}
			}
		})
	}
}

// With the alerts on, a read links a daemon that does not report.
func TestSettingsLink(t *testing.T) {
	refused := func(g *settingsRig) {
		g.hub.err = ErrUnauthorized
		g.r.Tick(context.Background())
	}
	unpaired := func(g *settingsRig) { g.r.hub = nil }
	noReporter := func(g *settingsRig) { g.cloud.state.Reporter = nil }
	for _, tc := range []struct {
		name string
		set  []func(*settingsRig)
		link bool
	}{
		{name: "no reporter in the cloud and no credential", set: []func(*settingsRig){noReporter, unpaired}, link: true},
		{name: "a daemon with no credential", set: []func(*settingsRig){unpaired}, link: true},
		{name: "a refused reporter gets a new code", set: []func(*settingsRig){refused}, link: true},
		{name: "a daemon that reports with its runner credential", set: []func(*settingsRig){noReporter}},
		{name: "a cloud with a reporter and a daemon that starts"},
		{name: "alerts off", set: []func(*settingsRig){unpaired, func(g *settingsRig) { g.cloud.state.Settings.Enabled = false }}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newSettingsRig(t, true)
			for _, set := range tc.set {
				set(g)
			}
			g.run(t, "alerts.show", "", "")
			if !tc.link {
				if !g.s.linked.IsZero() {
					t.Fatal("a link try")
				}
				return
			}
			g.until(t, func() bool { return g.r.Status().State == wire.AlertsReporting && g.pairs.Load() == 1 })
			// One try in 10 minutes.
			g.r.hub = nil
			g.now = g.now.Add(linkEvery - time.Second)
			g.run(t, "alerts.show", "", "")
			if n := g.codes(); n != 1 {
				t.Fatal("codes", n)
			}
			g.now = g.now.Add(time.Second)
			g.run(t, "alerts.show", "", "")
			g.until(t, func() bool { return g.codes() == 2 })
		})
	}
}

// An error of the link shows in the alert state of the daemon, not as an error of the command.
func TestSettingsLinkError(t *testing.T) {
	g := newSettingsRig(t, true)
	g.r.hub = nil
	g.s.o.Link = NewPairing(g.r, &memCreds{}, func(context.Context, string, string, string) (wire.PairResult, error) {
		return wire.PairResult{}, fmt.Errorf("The hub answered 410: expired")
	})
	if res := g.run(t, "alerts.show", "", ""); res.Status != wire.AppCallOK {
		t.Fatal(res)
	}
	const want = "The cloud refused the code of mbp: The hub answered 410: expired"
	g.until(t, func() bool { return g.r.Status().Error == want })
	if res := g.run(t, "alerts.show", "", ""); !strings.Contains(string(res.Data), `"error":"`+want+`"`) {
		t.Fatal(string(res.Data))
	}
}

func (g *settingsRig) codes() int {
	g.cloud.mu.Lock()
	defer g.cloud.mu.Unlock()
	return g.cloud.codes
}

func (g *settingsRig) until(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no change in 5 s")
		}
	}
}
