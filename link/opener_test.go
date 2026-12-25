package link

import (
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

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

type fakeSockets struct {
	mu      sync.Mutex
	callers []server.Caller
	screens []server.Screen
	own     []netip.Addr
	sent    []sentFrame
}

type sentFrame struct {
	to    server.Caller
	frame wire.OpenRouteFrame
}

func (f *fakeSockets) DeliverTo(match func(server.Caller) bool, msg any) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.callers {
		if match(c) {
			f.sent = append(f.sent, sentFrame{c, msg.(wire.OpenRouteFrame)})
			n++
		}
	}
	return n
}

func (f *fakeSockets) Screens() []server.Screen { return f.screens }

func (f *fakeSockets) SendScreen(id uint64, msg any) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.screens {
		if s.ID == id {
			f.sent = append(f.sent, sentFrame{s.Caller, msg.(wire.OpenRouteFrame)})
			return true
		}
	}
	return false
}

func (f *fakeSockets) HasCaller(match func(server.Caller) bool) bool {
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

type fakeGroup struct{ g wire.Group }

func (f fakeGroup) Snapshot() (wire.Group, bool) { return f.g, true }
func (f fakeGroup) Self() wire.GroupMember       { return wire.GroupMember{Machine: "mbp"} }

type fakeEvents struct{ rows []wire.EventDraft }

func (f *fakeEvents) AddFor(_ wire.DaemonSession, d wire.EventDraft) { f.rows = append(f.rows, d) }

var (
	mbaV4  = netip.MustParseAddr("100.70.1.2")
	ownV4  = netip.MustParseAddr("100.97.81.23")
	mbaApp = server.Caller{DeviceID: "D-mba", Name: "OverSire on mba", Kind: string(wire.DeviceApp), Machine: "mba", Addr: mbaV4}
	mbpApp = server.Caller{Loopback: true}
)

type rig struct {
	o      *Opener
	s      *fakeSockets
	book   *Book
	events *fakeEvents
	now    time.Time
}

// newRig has the daemon mbp, its own app (loopback) and the app of mba on the tailnet. mini is a Mac with no app open.
func newRig(callers ...server.Caller) *rig {
	r := &rig{now: time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return r.now }
	r.s = &fakeSockets{callers: callers, own: []netip.Addr{ownV4}}
	r.book = NewBook(clock)
	r.events = &fakeEvents{}
	g := wire.Group{Name: "My machines", Members: []wire.GroupMember{{Machine: "mbp"}, {Machine: "mini"}},
		Devices: []wire.GroupDevice{
			{DeviceID: "D-mba", Kind: wire.DeviceApp, Machine: "mba"},
			{DeviceID: "D-mini", Kind: wire.DeviceApp, Machine: "mini"},
		}}
	r.o = NewOpener(r.s, r.book, fakeGroup{g}, r.events, clock)
	r.o.Log = discard
	return r
}

// both reports mbp (idle 5 s) and mba (idle 300 s): mbp has the latest input.
func (r *rig) both() {
	r.book.Report(mbpApp, "mbp", 5*time.Second)
	r.book.Report(mbaApp, "mbp", 300*time.Second)
}

func TestBookReport(t *testing.T) {
	r := newRig()
	r.both()
	all := r.book.All()
	if len(all) != 2 || all[0].Machine != "mbp" || !all[0].Loopback || all[1].Machine != "mba" || all[1].Addr != mbaV4 {
		t.Fatalf("got %+v", all)
	}
	r.book.Report(mbaApp, "mbp", 0)
	if all = r.book.All(); all[0].Machine != "mba" || len(all) != 2 {
		t.Fatalf("a new report did not move mba first: %+v", all)
	}
	if !all[0].Match(mbaApp) || all[0].Match(mbpApp) || all[1].Match(mbaApp) {
		t.Fatal("match")
	}
	// A browser tab on the Mac of the daemon is not its app.
	tab := server.Caller{Loopback: true, Kind: string(wire.DeviceWeb)}
	if all[1].Match(tab) || !all[1].Match(mbpApp) {
		t.Fatal("a browser matches an app presence")
	}
	daemon := mbaApp
	daemon.Kind = string(wire.DeviceDaemon)
	if all[0].Match(daemon) {
		t.Fatal("a daemon matches an app presence")
	}
}

// screen is a client that told that it opens links, idle seconds after its last input.
func (r *rig) screen(id uint64, c server.Caller, idle time.Duration) server.Screen {
	return server.Screen{ID: id, Caller: c, Links: true, InputAt: r.now.Add(-idle * time.Second)}
}

func TestOpen(t *testing.T) {
	phone := server.Caller{DeviceID: "D-phone", Name: "Phone", Kind: string(wire.DeviceWeb)}
	shim := server.Caller{Loopback: true, Machine: ""}
	old := server.Caller{DeviceID: "D-mini", Kind: string(wire.DeviceApp), Machine: "mini"}
	for _, tc := range []struct {
		name    string
		apps    []server.Caller // connected apps that send their presence: mbp (idle 5 s) and mba (idle 300 s)
		screens func(r *rig) []server.Screen
		on      string
		machine string
		how     wire.OpenHow
		idle    int
		err     error
	}{
		{name: "latest input", apps: []server.Caller{mbpApp, mbaApp}, machine: "mbp", how: wire.OpenByInput, idle: 5},
		{name: "no socket", apps: []server.Caller{mbaApp}, machine: "mba", how: wire.OpenByInput, idle: 300},
		{name: "on", apps: []server.Caller{mbpApp, mbaApp}, on: "MBA", machine: "mba", how: wire.OpenOn, idle: 300},
		{name: "a shim before a page", screens: func(r *rig) []server.Screen {
			return []server.Screen{r.screen(1, phone, 1), r.screen(2, shim, 90)}
		}, machine: "mbp", how: wire.OpenByInput, idle: 90},
		{name: "a page", screens: func(r *rig) []server.Screen { return []server.Screen{r.screen(1, phone, 1)} },
			machine: "Phone", how: wire.OpenByInput, idle: 1},
		{name: "a page that does not open links", screens: func(*rig) []server.Screen {
			return []server.Screen{{ID: 1, Caller: phone}}
		}, err: ErrNoApp},
		{name: "no receiver", err: ErrNoApp},
		{name: "on a Mac with no app", apps: []server.Caller{mbpApp}, on: "mini", err: &NotRunningError{"mini"}},
		{name: "on an unknown machine", apps: []server.Caller{mbpApp}, on: "nowhere", err: ErrUnknownMachine},
		{name: "on an app with no presence", apps: []server.Caller{mbpApp, old}, on: "mini", err: &NeedsUpdateError{"mini"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(tc.apps...)
			r.both()
			if tc.screens != nil {
				r.s.screens = tc.screens(r)
			}
			if tc.apps == nil {
				r.book = NewBook(time.Now)
			}
			p, _ := ParsePath("item/OVERSIRE-400", "")
			res, err := r.o.Open(p, tc.on, wire.OpenCLI, "")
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
			if row.ID != "link:"+res.ID || row.Kind != wire.KindLinkOpened || row.Item != "OVERSIRE-400" || row.ActorType != wire.ActorHuman ||
				row.Summary != "Opened item/OVERSIRE-400 on "+tc.machine || pl["opened"] != tc.machine || pl["how"] != string(tc.how) {
				t.Fatalf("row %+v %s", row, row.Payload)
			}
		})
	}
}

func TestOpenWithAnAgentWritesAnAgentRow(t *testing.T) {
	r := newRig(mbpApp)
	r.both()
	p, _ := ParsePath("item/OVERSIRE-400/changes", "OVERSIRE-402")
	if _, err := r.o.Open(p, "", wire.OpenCLI, "claude s-1"); err != nil {
		t.Fatal(err)
	}
	row := r.events.rows[0]
	if row.ActorType != wire.ActorAgent || row.Actor != "claude s-1" || row.Via != "cli" {
		t.Fatalf("row %+v", row)
	}
	if f := r.s.sent[0].frame.Open; f.Focus != "OVERSIRE-402" || f.Agent != "claude s-1" || f.Source != wire.OpenCLI {
		t.Fatalf("frame %+v", f)
	}
}

// serve puts the routes on a loopback mux and on a Tailscale mux, as the server does. On Tailscale,
// "Bearer good" is the app of mba and "Bearer peer" is a daemon. A Public route needs no credential.
func serve(t *testing.T, o *Opener, remote netip.Addr) (loop, tailnet string) {
	t.Helper()
	loopMux, netMux := http.NewServeMux(), http.NewServeMux()
	callers := map[string]server.Caller{
		"Bearer good": mbaApp,
		"Bearer peer": {DeviceID: "D2", Name: "mini", Kind: string(wire.DeviceDaemon), Machine: "mini"},
		"Bearer cli":  {DeviceID: "D3", Name: "oversire CLI on mba", Kind: string(wire.DeviceCLI), Machine: "mba"},
	}
	for _, r := range o.Routes() {
		loopMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
		})
		if r.Access == server.LoopbackOnly {
			continue
		}
		netMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			req.RemoteAddr = netip.AddrPortFrom(remote, 50000).String()
			c, ok := callers[req.Header.Get("Authorization")]
			if !ok && r.Access != server.Public {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if ok {
				req = req.WithContext(server.WithCaller(req.Context(), c))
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

func TestPresenceRoute(t *testing.T) {
	r := newRig()
	loop, tn := serve(t, r.o, mbaV4)
	if code, _, _ := send(t, "POST", tn+"/v1/presence", `{"idle":14}`, "Authorization", "Bearer good"); code != 204 {
		t.Fatalf("app: %d", code)
	}
	if code, _, _ := send(t, "POST", loop+"/v1/presence", `{"idle":3}`); code != 204 {
		t.Fatalf("loopback: %d", code)
	}
	all := r.book.All()
	if len(all) != 2 || all[0].Machine != "mbp" || all[1].Machine != "mba" || all[1].InputAt != r.now.Add(-14*time.Second) || all[1].Addr != mbaV4 {
		t.Fatalf("book %+v", all)
	}
	if code, _, _ := send(t, "POST", tn+"/v1/presence", `{"idle":1}`, "Authorization", "Bearer peer"); code != 403 {
		t.Fatalf("daemon: %d", code)
	}
	if code, _, _ := send(t, "POST", tn+"/v1/presence", `{"idle":-1}`, "Authorization", "Bearer good"); code != 400 {
		t.Fatalf("negative: %d", code)
	}
	if code, _, _ := send(t, "POST", tn+"/v1/presence", `{"idle":1}`); code != 401 {
		t.Fatalf("no credential: %d", code)
	}
}

func TestOpenRouteIsLoopbackOnly(t *testing.T) {
	r := newRig(mbpApp, mbaApp)
	r.both()
	loop, tn := serve(t, r.o, mbaV4)
	if code, _, _ := send(t, "POST", tn+"/v1/open", `{"path":"item/A-1"}`, "Authorization", "Bearer good"); code != 404 && code != 405 {
		t.Fatalf("tailnet: %d", code)
	}
	code, _, body := send(t, "POST", loop+"/v1/open", `{"path":"item/A-1","on":"mba","agent":"claude s-1"}`)
	var res wire.OpenResult
	_ = json.Unmarshal([]byte(body), &res)
	if code != 200 || res.Machine != "mba" || res.How != wire.OpenOn {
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

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestPresenceRefusesACLICredential(t *testing.T) {
	r := newRig()
	_, tn := serve(t, r.o, mbaV4)
	if code, _, body := send(t, "POST", tn+"/v1/presence", `{"idle":1}`, "Authorization", "Bearer cli"); code != 403 || !strings.Contains(body, "Only an app sends its presence.") {
		t.Fatalf("cli: %d %s", code, body)
	}
	if len(r.book.All()) != 0 {
		t.Fatalf("book %+v", r.book.All())
	}
}
