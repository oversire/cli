package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
)

type fakeSockets struct {
	mu      sync.Mutex
	callers []Caller
	screens []Screen
	own     []netip.Addr
	sent    []sentFrame
}

type sentFrame struct {
	to    Caller
	frame fleet.OpenRouteFrame
}

func (f *fakeSockets) Screens() []Screen { return f.screens }

func (f *fakeSockets) SendScreen(id uint64, msg any) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.screens {
		if s.ID == id {
			f.sent = append(f.sent, sentFrame{s.Caller, msg.(fleet.OpenRouteFrame)})
			return true
		}
	}
	return false
}

func (f *fakeSockets) HasCaller(match func(Caller) bool) bool {
	for _, c := range f.callers {
		if match(c) {
			return true
		}
	}
	return false
}

func (f *fakeSockets) IsOwnAddr(a netip.Addr) bool {
	return a.IsLoopback() || len(f.own) > 0 && f.own[0] == a
}

type fakeGroup struct{ g fleet.Group }

func (f fakeGroup) Snapshot() (fleet.Group, bool) { return f.g, true }
func (f fakeGroup) Self() fleet.GroupMember       { return fleet.GroupMember{Machine: "mbp"} }

type fakeEvents struct{ rows []event.Draft }

func (f *fakeEvents) Add(_ context.Context, d event.Draft) {
	f.rows = append(f.rows, d)
}

var (
	mbaV4  = netip.MustParseAddr("100.70.1.2")
	ownV4  = netip.MustParseAddr("100.97.81.23")
	mbaApp = Caller{DeviceID: "D-mba", Name: "OverSire on mba", Kind: string(fleet.DeviceApp), Machine: "mba", Addr: mbaV4}
	mbpApp = Caller{Loopback: true}
)

type rig struct {
	o      *Opener
	s      *fakeSockets
	events *fakeEvents
	now    time.Time
}

// newRig has the daemon mbp with these connected clients. mini is a Mac with no client that opens links.
func newRig(callers ...Caller) *rig {
	r := &rig{now: time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return r.now }
	r.s = &fakeSockets{callers: callers, own: []netip.Addr{ownV4}}
	r.events = &fakeEvents{}
	g := fleet.Group{Name: "My machines", Members: []fleet.GroupMember{{Machine: "mbp"}, {Machine: "mini"}},
		Devices: []fleet.GroupDevice{
			{DeviceID: "D-mba", Kind: fleet.DeviceApp, Machine: "mba"},
			{DeviceID: "D-mini", Kind: fleet.DeviceApp, Machine: "mini"},
		}}
	r.o = NewOpener(r.s, fakeGroup{g}, r.events, clock)
	r.o.Log = slog.New(slog.DiscardHandler)
	return r
}

// both gives the shim of mbp (idle 5 s) and of mba (idle 300 s): mbp has the latest input.
func (r *rig) both() []Screen {
	return []Screen{r.screen(1, mbpApp, 5), r.screen(2, mbaApp, 300)}
}

// screen is a client that told that it opens links, idle seconds after its last input.
func (r *rig) screen(id uint64, c Caller, idle time.Duration) Screen {
	return Screen{ID: id, Caller: c, Links: true, InputAt: r.now.Add(-idle * time.Second)}
}

func TestOpen(t *testing.T) {
	phone := Caller{DeviceID: "D-phone", Name: "Phone", Kind: string(fleet.DeviceWeb)}
	shim := Caller{Loopback: true, Machine: ""}
	old := Caller{DeviceID: "D-mini", Kind: string(fleet.DeviceApp), Machine: "mini"}
	for _, tc := range []struct {
		name    string
		screens func(r *rig) []Screen
		old     bool // an app of mini is connected and does not tell that it opens links
		on      string
		machine string
		how     fleet.OpenHow
		idle    int
		err     error
	}{
		{name: "latest input", screens: (*rig).both, machine: "mbp", how: fleet.OpenByInput, idle: 5},
		{name: "on", screens: (*rig).both, on: "MBA", machine: "mba", how: fleet.OpenOn, idle: 300},
		{name: "a shim before a page", screens: func(r *rig) []Screen {
			return []Screen{r.screen(1, phone, 1), r.screen(2, shim, 90)}
		}, machine: "mbp", how: fleet.OpenByInput, idle: 90},
		{name: "a page", screens: func(r *rig) []Screen { return []Screen{r.screen(1, phone, 1)} },
			machine: "Phone", how: fleet.OpenByInput, idle: 1},
		{name: "a page that does not open links", screens: func(*rig) []Screen {
			return []Screen{{ID: 1, Caller: phone}}
		}, err: errNoApp},
		{name: "no receiver", err: errNoApp},
		{name: "on a Mac with no app", screens: (*rig).both, on: "mini", err: &notRunningError{"mini"}},
		{name: "on an unknown machine", screens: (*rig).both, on: "nowhere", err: errUnknownMachine},
		{name: "on an old app", screens: (*rig).both, old: true, on: "mini", err: &needsUpdateError{"mini"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			if tc.old {
				r = newRig(old)
			}
			if tc.screens != nil {
				r.s.screens = tc.screens(r)
			}
			p, _ := fleet.ParseLinkPath("item/OVERSIRE-400", "")
			res, err := r.o.Open(context.Background(), p, tc.on, fleet.OpenCLI, "")
			if tc.err != nil {
				if err == nil || err.Error() != tc.err.Error() || len(r.s.sent) != 0 || len(r.events.rows) != 0 {
					t.Fatalf("got %+v, %v", res, err)
				}
				return
			}
			if err != nil || res.Machine != tc.machine || res.How != tc.how || *res.Idle != tc.idle || res.Group != "My machines" {
				t.Fatalf("got %+v, %v", res, err)
			}
			if len(r.s.sent) != 1 || r.s.sent[0].frame.Open.ID != res.ID || r.s.sent[0].frame.Open.Daemon != "mbp" || r.s.sent[0].frame.Type != "openRoute" {
				t.Fatalf("sent %+v", r.s.sent)
			}
			row := r.events.rows[0]
			var pl map[string]string
			_ = json.Unmarshal(row.Payload, &pl)
			if row.ID != "link:"+res.ID || row.Kind != fleet.KindLinkOpened || row.Item != "OVERSIRE-400" || row.ActorType != event.ActorHuman ||
				row.Summary != "Opened item/OVERSIRE-400 on "+tc.machine || pl["opened"] != tc.machine || pl["how"] != string(tc.how) {
				t.Fatalf("row %+v %s", row, row.Payload)
			}
		})
	}
}

func TestOpenWithAnAgentWritesAnAgentRow(t *testing.T) {
	r := newRig()
	r.s.screens = r.both()
	p, _ := fleet.ParseLinkPath("item/OVERSIRE-400/changes", "OVERSIRE-402")
	if _, err := r.o.Open(context.Background(), p, "", fleet.OpenCLI, "claude s-1"); err != nil {
		t.Fatal(err)
	}
	row := r.events.rows[0]
	if row.ActorType != event.ActorAgent || row.Actor != "claude s-1" || row.Via != "cli" {
		t.Fatalf("row %+v", row)
	}
	if f := r.s.sent[0].frame.Open; f.Focus != "OVERSIRE-402" || f.Agent != "claude s-1" || f.Source != fleet.OpenCLI {
		t.Fatalf("frame %+v", f)
	}
}

// serve puts the routes on a loopback mux and on a Tailscale mux, as the server does. On Tailscale,
// "Bearer good" is the app of mba. A Public route needs no credential.
func serve(t *testing.T, o *Opener, remote netip.Addr) (loop, tailnet string) {
	t.Helper()
	loopMux, netMux := http.NewServeMux(), http.NewServeMux()
	callers := map[string]Caller{"Bearer good": mbaApp}
	for _, r := range o.Routes() {
		loopMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(WithCaller(req.Context(), Caller{Loopback: true})))
		})
		if r.Access == LoopbackOnly {
			continue
		}
		netMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			req.RemoteAddr = netip.AddrPortFrom(remote, 50000).String()
			c, ok := callers[req.Header.Get("Authorization")]
			if !ok && r.Access != Public {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if ok {
				req = req.WithContext(WithCaller(req.Context(), c))
			}
			r.Handle(w, req)
		})
	}
	l, n := httptest.NewServer(loopMux), httptest.NewServer(netMux)
	t.Cleanup(func() { l.Close(); n.Close() })
	return l.URL, n.URL
}

func send(t *testing.T, method, url, body string, header ...string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func TestGoRedirect(t *testing.T) {
	const to = "/ui/item/OVERSIRE-400/changes?focus=OVERSIRE-402"
	for _, tc := range []struct {
		name   string
		member bool
		from   netip.Addr
		want   func(port string) string
	}{
		{"a browser of the tailnet", false, mbaV4, func(string) string { return to }},
		{"a browser of the home itself", false, ownV4, func(port string) string { return "http://127.0.0.1:" + port + to }},
		{"a member", true, mbaV4, func(string) string { return "http://home:7690" + to }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			if tc.member {
				r.o.Home = func() (string, bool) { return "http://home:7690", false }
			}
			_, tn := serve(t, r.o, tc.from)
			u, _ := url.Parse(tn)
			client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := client.Get(tn + "/go/item/OVERSIRE-400/changes?focus=OVERSIRE-402")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != tc.want(u.Port()) || resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Location"))
			}
			if len(r.s.sent) != 0 || len(r.events.rows) != 1 || r.events.rows[0].Via != "web" ||
				r.events.rows[0].Summary != "Opened item/OVERSIRE-400/changes in a browser" {
				t.Fatalf("sent %+v, rows %+v", r.s.sent, r.events.rows)
			}
		})
	}

	// A bad route goes nowhere. A HEAD and a prefetch write no row, and the rows have a limit.
	r := newRig()
	loop, _ := serve(t, r.o, mbaV4)
	if code, h, body := send(t, "GET", loop+"/go/javascript:alert(1)", ""); code != 400 || h.Get("Location") != "" ||
		!strings.Contains(body, "This is not an OverSire link.") {
		t.Fatalf("bad route: %d %s", code, body)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(method string, header ...string) {
		req, _ := http.NewRequest(method, loop+"/go/home", nil)
		if len(header) == 2 {
			req.Header.Set(header[0], header[1])
		}
		resp, err := client.Do(req)
		if err != nil || resp.StatusCode != http.StatusFound {
			t.Fatalf("%s: %v %v", method, resp, err)
		}
		resp.Body.Close()
	}
	get("HEAD")
	get("GET", "Sec-Purpose", "prefetch")
	if len(r.events.rows) != 0 {
		t.Fatalf("rows %+v", r.events.rows)
	}
	for range goRows + 1 {
		get("GET")
	}
	if len(r.events.rows) != goRows {
		t.Fatalf("%d rows", len(r.events.rows))
	}
}

func TestOpenRouteIsLoopbackOnly(t *testing.T) {
	r := newRig()
	r.s.screens = r.both()
	loop, tn := serve(t, r.o, mbaV4)
	if code, _, _ := send(t, "POST", tn+"/v1/open", `{"path":"item/A-1"}`, "Authorization", "Bearer good"); code != 404 && code != 405 {
		t.Fatalf("tailnet: %d", code)
	}
	code, _, body := send(t, "POST", loop+"/v1/open", `{"path":"item/A-1","on":"mba","agent":"claude s-1"}`)
	var res fleet.OpenResult
	_ = json.Unmarshal([]byte(body), &res)
	if code != 200 || res.Machine != "mba" || res.How != fleet.OpenOn {
		t.Fatalf("%d %s", code, body)
	}
	for body, want := range map[string]int{
		`{"path":"nope"}`:                 400,
		`{"path":"item/A-1","on":"zzz"}`:  404,
		`{"path":"item/A-1","on":"mini"}`: 503,
	} {
		if code, _, b := send(t, "POST", loop+"/v1/open", body); code != want {
			t.Errorf("%s: %d %s", body, code, b)
		}
	}
}
