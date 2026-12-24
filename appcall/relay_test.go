package appcall

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// fakeApp is the notify of the relay. answer runs for each frame.
type fakeApp struct {
	mu     sync.Mutex
	frames []wire.AppCallFrame
	answer func(wire.AppCall)
}

func (a *fakeApp) notify(loopbackOnly bool, msg any) int {
	if !loopbackOnly {
		panic("an app call goes only to loopback clients")
	}
	f := msg.(wire.AppCallFrame)
	a.mu.Lock()
	a.frames = append(a.frames, f)
	a.mu.Unlock()
	if a.answer != nil {
		go a.answer(f.Call)
	}
	return 1
}

func (a *fakeApp) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.frames)
}

func newRelay(app *fakeApp, has bool, wait time.Duration) *Relay {
	r := New(app.notify, func() bool { return has }, wait)
	r.Log = slog.New(slog.DiscardHandler)
	return r
}

func TestDoDeliversResult(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, time.Second)
	app.answer = func(c wire.AppCall) {
		if err := r.Deliver(wire.AppCallResult{ID: c.ID, Status: wire.AppCallOK, Summary: "1 epic.", Data: json.RawMessage(`[1]`)}); err != nil {
			t.Error(err)
		}
	}
	res, err := r.Do(context.Background(), wire.AppCall{Action: "epic.list", Agent: "claude s1"})
	if err != nil || res.Summary != "1 epic." || string(res.Data) != "[1]" {
		t.Fatal(res, err)
	}
	f := app.frames[0]
	if f.Type != "appCall" || f.Call.ID == "" || f.Call.ID != res.ID || string(f.Call.Args) != "{}" || f.Call.Agent != "claude s1" {
		t.Fatal(f)
	}
	b, _ := json.Marshal(f)
	if err := wire.Decode(b, &wire.AppCallFrame{}); err != nil || !strings.HasPrefix(string(b), `{"type":"appCall","call":{"id":"c-`) {
		t.Fatal(string(b), err)
	}
}

func TestNoApp(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, false, time.Second)
	if _, err := r.Do(context.Background(), wire.AppCall{Action: "epic.list"}); !errors.Is(err, ErrNoApp) {
		t.Fatal(err)
	}
	if app.count() != 0 {
		t.Fatal("a frame went out")
	}
}

func TestBusyApp(t *testing.T) {
	r := New(func(bool, any) int { return 0 }, func() bool { return true }, time.Second)
	r.Log = slog.New(slog.DiscardHandler)
	if _, err := r.Do(context.Background(), wire.AppCall{Action: "epic.list"}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
}

func TestTimeout(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, 50*time.Millisecond)
	if _, err := r.Do(context.Background(), wire.AppCall{Action: "epic.list"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	r.mu.Lock()
	n := len(r.pending)
	r.mu.Unlock()
	if n != 0 {
		t.Fatal("the pending entry stays")
	}
	if err := r.Deliver(wire.AppCallResult{ID: app.frames[0].Call.ID, Status: wire.AppCallOK}); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
}

// cliCaller is the paired CLI of the rig: the credential "Bearer cli" on Tailscale.
var cliCaller = server.Caller{DeviceID: "D9", Name: "oversire CLI on mba", Kind: string(wire.DeviceCLI), Machine: "mba"}

// daemonCaller is the daemon of mini of the rig: the credential "Bearer daemon".
var daemonCaller = server.Caller{DeviceID: "D7", Name: "oversire on mini", Kind: string(wire.DeviceDaemon), Machine: "mini"}

// appCaller is an app of another Mac: the credential "Bearer app".
var appCaller = server.Caller{DeviceID: "D2", Name: "OverSire on mba", Kind: string(wire.DeviceApp), Machine: "mba"}

// credentials is the verifier of the rig. "tok" is the group credential that a Forward sends.
var credentials = map[string]server.Caller{"cli": cliCaller, "daemon": daemonCaller, "app": appCaller, "tok": daemonCaller}

// rig serves the routes as the server does: all on loopback, the routes that are not HostOnly on Tailscale.
// On Tailscale, a Member route takes a good credential and answers 401 else. Then the handler of the route
// decides for each caller.
func rig(t *testing.T, r *Relay) (loop, net *httptest.Server) {
	t.Helper()
	loopMux, netMux := http.NewServeMux(), http.NewServeMux()
	for _, rt := range r.Routes() {
		loopMux.HandleFunc(rt.Pattern, func(w http.ResponseWriter, req *http.Request) {
			rt.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
		})
		if rt.Access == server.HostOnly {
			continue
		}
		netMux.HandleFunc(rt.Pattern, func(w http.ResponseWriter, req *http.Request) {
			c, ok := credentials[strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")]
			if !ok {
				server.WriteError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			rt.Handle(w, req.WithContext(server.WithCaller(req.Context(), c)))
		})
	}
	loop, net = httptest.NewServer(loopMux), httptest.NewServer(netMux)
	t.Cleanup(func() { loop.Close(); net.Close() })
	return loop, net
}

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestSecondResultConflict(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, time.Second)
	loop, _ := rig(t, r)
	codes := make(chan int, 2)
	app.answer = func(c wire.AppCall) {
		for range 2 {
			code, _ := post(t, loop.URL+"/v1/app-calls/"+c.ID+"/result", `{"id":"`+c.ID+`","status":"ok","summary":"done"}`)
			codes <- code
		}
	}
	code, body := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.close","args":{"project":"OVERSIRE","epic":"Plan"}}`)
	if code != 200 || !strings.Contains(body, `"summary":"done"`) {
		t.Fatal(code, body)
	}
	if a, b := <-codes, <-codes; a != http.StatusNoContent || b != http.StatusConflict {
		t.Fatal(a, b)
	}
	if code, _ := post(t, loop.URL+"/v1/app-calls/c-none/result", `{"id":"c-none","status":"ok","summary":""}`); code != 404 {
		t.Fatal(code)
	}
	if code, _ := post(t, loop.URL+"/v1/app-calls/c-x/result", `{"id":"c-y","status":"ok","summary":""}`); code != 400 {
		t.Fatal(code)
	}
	if code, _ := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.list","args":[]}`); code != 400 {
		t.Fatal(code)
	}
}

func TestRouteErrors(t *testing.T) {
	loop, _ := rig(t, newRelay(&fakeApp{}, false, time.Second))
	if code, body := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.list"}`); code != 503 || !strings.Contains(body, "Open the OverSire app.") {
		t.Fatal(code, body)
	}
	loop, _ = rig(t, newRelay(&fakeApp{}, true, 20*time.Millisecond))
	if code, body := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.list"}`); code != 504 || !strings.Contains(body, "Try again.") {
		t.Fatal(code, body)
	}
}

func TestResultRouteIsHostOnly(t *testing.T) {
	r := newRelay(&fakeApp{}, true, time.Second)
	want := map[string]server.Access{"POST /v1/app-calls": server.Member, "POST /v1/app-calls/{id}/result": server.HostOnly}
	for _, rt := range r.Routes() {
		if want[rt.Pattern] != rt.Access {
			t.Errorf("%s: access %d", rt.Pattern, rt.Access)
		}
	}
	_, net := rig(t, r)
	// A Member route answers 401 with no credential. The result route is not on Tailscale.
	if code, body := post(t, net.URL+"/v1/app-calls", `{}`); code != http.StatusUnauthorized {
		t.Errorf("POST /v1/app-calls with no credential on Tailscale: %d %s", code, body)
	}
	if code, _ := post(t, net.URL+"/v1/app-calls/c-1/result", `{}`); code != http.StatusNotFound {
		t.Errorf("a result on Tailscale: %d", code)
	}
	if code, _ := postAuth(t, net.URL+"/v1/app-calls/c-1/result", `{"id":"c-1","status":"ok","summary":""}`, "cli"); code != http.StatusNotFound {
		t.Errorf("a result from a paired CLI: %d", code)
	}
}

// postHeaders posts body as JSON with the headers.
func postHeaders(t *testing.T, url, body string, headers map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func postAuth(t *testing.T, url, body, token string) (int, string) {
	t.Helper()
	return postHeaders(t, url, body, map[string]string{"Authorization": "Bearer " + token})
}

// echoClient makes an app that answers each call with its client as the summary.
func echoClient(r *Relay, app *fakeApp) {
	app.answer = func(c wire.AppCall) {
		s := "none"
		if c.Client != nil {
			s = c.Client.Machine + "|" + c.Client.Name + "|" + c.Client.Device
		}
		r.Deliver(wire.AppCallResult{ID: c.ID, Status: wire.AppCallOK, Summary: s})
	}
}

func TestCallFromCLIDeviceCarriesTheClient(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, time.Second)
	echoClient(r, app)
	_, net := rig(t, r)
	code, body := postAuth(t, net.URL+"/v1/app-calls", `{"action":"epic.list","client":{"machine":"mini","name":"fake"}}`, "cli")
	if code != 200 || !strings.Contains(body, `"summary":"mba|oversire CLI on mba|D9"`) {
		t.Fatal(code, body)
	}
}

func TestLoopbackCallDropsAClientOfTheBody(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, time.Second)
	echoClient(r, app)
	loop, _ := rig(t, r)
	code, body := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.list","client":{"machine":"mba","name":"fake","device":"D9"}}`)
	if code != 200 || !strings.Contains(body, `"summary":"none"`) {
		t.Fatal(code, body)
	}
}

func TestCallBodyLimit(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, time.Second)
	app.answer = func(c wire.AppCall) {
		r.Deliver(wire.AppCallResult{ID: c.ID, Status: wire.AppCallOK, Summary: "got " + strconv.Itoa(len(c.Args))})
	}
	loop, _ := rig(t, r)
	body := func(n int) string { return `{"action":"item.attach","args":{"data":"` + strings.Repeat("a", n) + `"}}` }
	if code, out := post(t, loop.URL+"/v1/app-calls", body(2<<20)); code != 200 || !strings.Contains(out, `"summary":"got `) {
		t.Fatal(code, out[:min(len(out), 200)])
	}
	code, out := post(t, loop.URL+"/v1/app-calls", body(17<<20))
	if code != http.StatusRequestEntityTooLarge || !strings.Contains(out, "The call is too large.") {
		t.Fatal(code, out)
	}
	if app.count() != 1 {
		t.Fatalf("%d frames", app.count())
	}
}

func timeoutBody(t *testing.T, call string) (int, string) {
	t.Helper()
	loop, _ := rig(t, newRelay(&fakeApp{}, true, 20*time.Millisecond))
	return post(t, loop.URL+"/v1/app-calls", call)
}

func TestTimeoutMessageForACreate(t *testing.T) {
	code, body := timeoutBody(t, `{"action":"item.create","args":{"project":"SLING","title":"Fix x"}}`)
	if code != 504 || !strings.Contains(body, "The change can be made already") ||
		!strings.Contains(body, `oversire item list --project SLING --text \"Fix x\"`) ||
		strings.Contains(body, "Update the app") {
		t.Fatal(code, body)
	}
}

func TestTimeoutMessageQuotesTheTitle(t *testing.T) {
	_, body := timeoutBody(t, `{"action":"item.create","args":{"project":"SLING","title":"a \"b\" $c\nd"}}`)
	if !strings.Contains(body, `--text \"a \\\"b\\\" \\$c d\"`) {
		t.Fatal(body)
	}
}

func TestTimeoutMessageForARead(t *testing.T) {
	code, body := timeoutBody(t, `{"action":"epic.list"}`)
	if code != 504 || !strings.Contains(body, "Try again.") || strings.Contains(body, "change") {
		t.Fatal(code, body)
	}
}

func TestTimeoutMessageForAnUnknownAction(t *testing.T) {
	code, body := timeoutBody(t, `{"action":"x.y"}`)
	if code != 504 || !strings.Contains(body, "The change can be made already") || !strings.Contains(body, "with: oversire item list.") {
		t.Fatal(code, body)
	}
}

func TestTimeoutMessageWithAKey(t *testing.T) {
	code, body := timeoutBody(t, `{"action":"item.setStatus","args":{"key":"ACME-1","status":"Done"}}`)
	if code != 504 || !strings.Contains(body, "oversire item show ACME-1") {
		t.Fatal(code, body)
	}
}

func TestResultBodyLimit(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, 2*time.Second)
	loop, _ := rig(t, r)
	codes := make(chan int, 1)
	answerWith := func(size int) {
		app.answer = func(c wire.AppCall) {
			body := `{"id":"` + c.ID + `","status":"ok","summary":"` + strings.Repeat("a", size) + `"}`
			code, _ := post(t, loop.URL+"/v1/app-calls/"+c.ID+"/result", body)
			codes <- code
			r.Deliver(wire.AppCallResult{ID: c.ID, Status: wire.AppCallOK, Summary: "small"})
		}
	}
	answerWith(6 << 20)
	post(t, loop.URL+"/v1/app-calls", `{"action":"vendor.run","args":{}}`)
	if code := <-codes; code != http.StatusNoContent {
		t.Fatal(code)
	}
	answerWith(17 << 20)
	post(t, loop.URL+"/v1/app-calls", `{"action":"vendor.run","args":{}}`)
	if code := <-codes; code < 400 || code > 499 {
		t.Fatal(code)
	}
}

type fakeOpener struct {
	mu    sync.Mutex
	calls []wire.AppCall
	run   func()
	err   error
}

func (o *fakeOpener) OpenFor(_ context.Context, c wire.AppCall) error {
	o.mu.Lock()
	o.calls = append(o.calls, c)
	o.mu.Unlock()
	if o.run != nil {
		o.run()
	}
	return o.err
}

func TestNoAppOpensThenDelivers(t *testing.T) {
	app := &fakeApp{}
	var mu sync.Mutex
	has := false
	r := New(app.notify, func() bool { mu.Lock(); defer mu.Unlock(); return has }, time.Second)
	r.Log = slog.New(slog.DiscardHandler)
	r.Opener = &fakeOpener{run: func() { mu.Lock(); has = true; mu.Unlock() }}
	app.answer = func(c wire.AppCall) {
		if err := r.Deliver(wire.AppCallResult{ID: c.ID, Status: wire.AppCallOK, Summary: "done."}); err != nil {
			t.Error(err)
		}
	}
	res, err := r.Do(context.Background(), wire.AppCall{Action: "item.create", Command: "item create"})
	if err != nil || res.Summary != "done." {
		t.Fatal(res, err)
	}
	if app.count() != 1 || app.frames[0].Call.Command != "item create" {
		t.Fatal(app.frames)
	}
}

func TestOpenerNotCalledWithAnApp(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, 20*time.Millisecond)
	o := &fakeOpener{}
	r.Opener = o
	r.Do(context.Background(), wire.AppCall{Action: "epic.list"})
	if len(o.calls) != 0 {
		t.Fatal("the opener ran with an app connected")
	}
}

func TestOpenerErrorIs503(t *testing.T) {
	r := newRelay(&fakeApp{}, false, time.Second)
	// The text of the opener error goes to the CLI with status 503.
	r.Opener = &fakeOpener{err: errors.New("The OverSire app did not connect in 30 s. Open it, then try again.")}
	loop, _ := rig(t, r)
	if code, body := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.list"}`); code != 503 || !strings.Contains(body, "did not connect in 30 s") {
		t.Fatal(code, body)
	}
}

func TestOpenerNotInstalledIs503(t *testing.T) {
	r := newRelay(&fakeApp{}, false, time.Second)
	// No app is at a known path: the opener refuses at once, and the text goes to the CLI with status 503.
	r.Opener = &fakeOpener{err: ErrNotOnMac}
	loop, _ := rig(t, r)
	if code, body := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.list"}`); code != 503 ||
		!strings.Contains(body, "The OverSire app is not on this Mac. Install it, then try again.") {
		t.Fatal(code, body)
	}
}

func TestNoOpenerKeepsNoApp(t *testing.T) {
	r := newRelay(&fakeApp{}, false, time.Second)
	if _, err := r.Do(context.Background(), wire.AppCall{Action: "epic.list"}); err == nil || err.Error() != "Open the OverSire app." {
		t.Fatal(err)
	}
}

// fakeHomeCaller is the home of the relay tests. ok is the answer of Home. reply is nil: the home answers ok.
type fakeHomeCaller struct {
	mu    sync.Mutex
	calls []wire.AppCall
	ok    bool
	reply func(wire.AppCall) (wire.AppCallResult, error)
}

func (h *fakeHomeCaller) Home() (string, bool) { return "mbp", h.ok }

func (h *fakeHomeCaller) Do(_ context.Context, c wire.AppCall) (wire.AppCallResult, error) {
	h.mu.Lock()
	h.calls = append(h.calls, c)
	h.mu.Unlock()
	if h.reply != nil {
		return h.reply(c)
	}
	return wire.AppCallResult{ID: "c-home", Status: wire.AppCallOK, Summary: "from home."}, nil
}

func (h *fakeHomeCaller) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

// workerRelay is the relay of a machine with no app and a route to the home mbp.
func workerRelay(app *fakeApp, opener Opener) (*Relay, *fakeHomeCaller) {
	r := newRelay(app, false, time.Second)
	r.Opener = opener
	home := &fakeHomeCaller{ok: true}
	r.Home = home
	return r, home
}

func TestNoAppSendsTheCallToHome(t *testing.T) {
	// No opener at all (a system that is not macOS), and an opener that refuses the open: both give ErrNoApp.
	for _, opener := range []Opener{nil, &fakeOpener{err: ErrNoApp}} {
		app := &fakeApp{}
		r, home := workerRelay(app, opener)
		res, err := r.Do(context.Background(), wire.AppCall{Action: "epic.list"})
		if err != nil || res.ID != "c-home" || res.Summary != "from home." || home.count() != 1 || home.calls[0].Action != "epic.list" {
			t.Fatal(res, err, home.count())
		}
		if app.count() != 0 {
			t.Fatal("the local app got a frame")
		}
	}
}

func TestNotOnMacSendsTheCallToHome(t *testing.T) {
	app := &fakeApp{}
	r, home := workerRelay(app, &fakeOpener{err: ErrNotOnMac})
	res, err := r.Do(context.Background(), wire.AppCall{Action: "epic.list"})
	if err != nil || res.Summary != "from home." || home.count() != 1 || app.count() != 0 {
		t.Fatal(res, err, home.count(), app.count())
	}
}

func TestAppOnThisMacWinsOverHome(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, time.Second)
	r.Opener = &fakeOpener{err: ErrNoApp}
	home := &fakeHomeCaller{ok: true}
	r.Home = home
	app.answer = func(c wire.AppCall) {
		_ = r.Deliver(wire.AppCallResult{ID: c.ID, Status: wire.AppCallOK, Summary: "local."})
	}
	res, err := r.Do(context.Background(), wire.AppCall{Action: "epic.list"})
	if err != nil || res.Summary != "local." || home.count() != 0 {
		t.Fatal(res, err, home.count())
	}
}

func TestOpenTimeoutStaysHere(t *testing.T) {
	// The app is on this Mac and did not connect in 30 s. The call stays here.
	text := "The OverSire app did not connect in 30 s. Open it, then try again."
	r, home := workerRelay(&fakeApp{}, &fakeOpener{err: errors.New(text)})
	loop, _ := rig(t, r)
	if code, body := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.list"}`); code != 503 || !strings.Contains(body, text) {
		t.Fatal(code, body)
	}
	if home.count() != 0 {
		t.Fatal("the call went to home")
	}
}

func TestThisMacActionStaysHere(t *testing.T) {
	r, home := workerRelay(&fakeApp{}, &fakeOpener{err: ErrNoApp})
	for _, action := range []string{"app.loginItem", "vendorAccount.add", "vendor.install", "vendorAccount.remove"} {
		if _, err := r.Do(context.Background(), wire.AppCall{Action: action}); !errors.Is(err, ErrNoApp) {
			t.Fatal(action, err)
		}
	}
	if home.count() != 0 {
		t.Fatal("an action of this Mac went to home")
	}
}

func TestCallWithAClientNeverGoesHome(t *testing.T) {
	// A forwarded call and a call of a paired CLI have a client. They do not go on: no second hop, no loop.
	r, home := workerRelay(&fakeApp{}, &fakeOpener{err: ErrNoApp})
	call := wire.AppCall{Action: "epic.list", Client: &wire.MemberCaller{Machine: "mini"}}
	if _, err := r.Do(context.Background(), call); !errors.Is(err, ErrNoApp) || home.count() != 0 {
		t.Fatal(err, home.count())
	}
}

func TestOnHomeNoForward(t *testing.T) {
	// On the home there is no route. The answer is ErrNoApp, as before.
	r := newRelay(&fakeApp{}, false, time.Second)
	r.Opener = &fakeOpener{err: ErrNoApp}
	home := &fakeHomeCaller{ok: false}
	r.Home = home
	if _, err := r.Do(context.Background(), wire.AppCall{Action: "epic.list"}); !errors.Is(err, ErrNoApp) || home.count() != 0 {
		t.Fatal(err, home.count())
	}
}

func TestForwardedCallCarriesTheDaemonMachine(t *testing.T) {
	app := &fakeApp{}
	r := newRelay(app, true, time.Second)
	echoClient(r, app)
	_, net := rig(t, r)
	// The client of the body does not count: the credential of the daemon of mini does.
	fwd := map[string]string{"Authorization": "Bearer daemon", server.ForwardedHeader: "1", server.ViaHeader: "cli@mini"}
	code, body := postHeaders(t, net.URL+"/v1/app-calls", `{"action":"epic.list","client":{"machine":"fake","name":"nope"}}`, fwd)
	if code != 200 || !strings.Contains(body, `"summary":"mini|oversire on mini|D7"`) {
		t.Fatal(code, body)
	}
}

func TestForwardedCallWithAWrongViaIs404(t *testing.T) {
	_, net := rig(t, newRelay(&fakeApp{}, true, time.Second))
	for _, h := range []map[string]string{
		{"Authorization": "Bearer daemon", server.ForwardedHeader: "1", server.ViaHeader: "cli@mba"},
		{"Authorization": "Bearer daemon", server.ViaHeader: "cli@mini"},
		{"Authorization": "Bearer app", server.ForwardedHeader: "1", server.ViaHeader: "cli@mba"},
	} {
		if code, _ := postHeaders(t, net.URL+"/v1/app-calls", `{"action":"epic.list"}`, h); code != http.StatusNotFound {
			t.Errorf("%v: %d", h, code)
		}
	}
	if code, _ := postAuth(t, net.URL+"/v1/app-calls", `{"action":"epic.list"}`, "old"); code != http.StatusUnauthorized {
		t.Errorf("a bad credential: %d", code)
	}
}

func TestHomeErrorKeepsItsStatus(t *testing.T) {
	r, home := workerRelay(&fakeApp{}, &fakeOpener{err: ErrNoApp})
	home.reply = func(wire.AppCall) (wire.AppCallResult, error) {
		return wire.AppCallResult{}, &HomeError{Status: 502, Text: "x"}
	}
	loop, _ := rig(t, r)
	if code, body := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.list"}`); code != 502 || strings.TrimSpace(body) != `{"error":"x"}` {
		t.Fatal(code, body)
	}
}

// TestCallRunsOnTheAppOfHome joins the two halves: the relay of a worker with no app, a real Forward, and the relay
// of the home with its app.
func TestCallRunsOnTheAppOfHome(t *testing.T) {
	homeApp := &fakeApp{}
	home := newRelay(homeApp, true, time.Second)
	homeApp.answer = func(c wire.AppCall) {
		s := "none"
		if c.Client != nil {
			s = c.Client.Machine + "|" + c.Client.Name + "|" + c.Client.Device
		}
		_ = home.Deliver(wire.AppCallResult{ID: c.ID, Status: wire.AppCallOK, Summary: s})
	}
	_, homeNet := rig(t, home)

	app := &fakeApp{}
	r := newRelay(app, false, time.Second)
	r.Opener = &fakeOpener{err: ErrNoApp}
	r.Home = NewForward(homeIs{machine: "mini", home: "mbp", base: homeNet.URL, token: "tok"}, http.DefaultClient)
	loop, workerNet := rig(t, r)

	code, body := post(t, loop.URL+"/v1/app-calls", `{"action":"epic.list","agent":"claude s1","client":{"machine":"fake"}}`)
	if code != 200 || !strings.Contains(body, `"summary":"mini|oversire on mini|D7"`) {
		t.Fatal(code, body)
	}
	if app.count() != 0 || homeApp.count() != 1 {
		t.Fatalf("%d frames on this Mac, %d on home", app.count(), homeApp.count())
	}
	if c := homeApp.frames[0].Call; c.Action != "epic.list" || c.Agent != "claude s1" || c.ID == "" || c.Client == nil || c.Client.Machine != "mini" {
		t.Fatal(c)
	}

	// A call that another daemon forwards has a client. It does not go on from here, a member with no app.
	fwd := map[string]string{"Authorization": "Bearer daemon", server.ForwardedHeader: "1", server.ViaHeader: "cli@mini"}
	if code, body := postHeaders(t, workerNet.URL+"/v1/app-calls", `{"action":"epic.list"}`, fwd); code != 503 || !strings.Contains(body, "Open the OverSire app.") {
		t.Fatal(code, body)
	}
	if homeApp.count() != 1 {
		t.Fatal("a call with a client went to home")
	}
}

// localFunc is the local answer of a daemon.
type localFunc func(context.Context, wire.AppCall) (wire.AppCallResult, bool, error)

func (f localFunc) Take(ctx context.Context, c wire.AppCall) (wire.AppCallResult, bool, error) {
	return f(ctx, c)
}

func TestLocalAnswerComesFirst(t *testing.T) {
	takes := localFunc(func(_ context.Context, c wire.AppCall) (wire.AppCallResult, bool, error) {
		return wire.AppCallResult{ID: c.ID, Status: wire.AppCallOK, Summary: "daemon " + string(c.Args)}, true, nil
	})
	declines := localFunc(func(context.Context, wire.AppCall) (wire.AppCallResult, bool, error) {
		return wire.AppCallResult{}, false, nil
	})
	slow := localFunc(func(ctx context.Context, _ wire.AppCall) (wire.AppCallResult, bool, error) {
		<-ctx.Done()
		return wire.AppCallResult{}, true, ctx.Err()
	})
	// afterOpen declines the first ask: no app gave the state yet.
	afterOpen := func() localFunc {
		asked := false
		return func(ctx context.Context, c wire.AppCall) (wire.AppCallResult, bool, error) {
			if !asked {
				asked = true
				return wire.AppCallResult{}, false, nil
			}
			return takes(ctx, c)
		}
	}
	// forward needs 80 s: home opens its app first.
	forward := localFunc(func(ctx context.Context, c wire.AppCall) (wire.AppCallResult, bool, error) {
		if d, ok := ctx.Deadline(); ok && time.Until(d) < 80*time.Second {
			return wire.AppCallResult{}, true, context.DeadlineExceeded
		}
		return takes(ctx, c)
	})
	for _, tc := range []struct {
		name   string
		local  LocalCaller
		app    bool // an app is connected
		opens  bool // the open connects the app
		away   bool // this machine is not home
		hint   string
		status int
		body   string
		sent   int // frames to the app
		home   int
	}{
		{name: "the daemon answers", local: takes, app: true, status: 200, body: `"summary":"daemon {}"`},
		{name: "a declined call goes to the app", local: declines, app: true, status: 200, body: `"summary":"app"`, sent: 1},
		{name: "a declined call of a member goes to home", local: declines, away: true, status: 200, body: "from home.", home: 1},
		{name: "the daemon is too slow", local: slow, app: true, status: 504, body: "The app"},
		{name: "the app opens and the daemon then owns", local: afterOpen(), opens: true, status: 200, body: `"summary":"daemon {}"`},
		{name: "the app opens and takes the lease", local: declines, opens: true, status: 200, body: `"summary":"app"`, sent: 1},
		{name: "no app, with the hint", local: declines, hint: "Run oversire group take-state.", status: 503,
			body: "Open the OverSire app. Run oversire group take-state."},
		{name: "a forward takes 80 s", local: forward, away: true, status: 200, body: `"summary":"daemon {}"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &fakeApp{}
			opener := &fakeOpener{err: ErrNoApp}
			r, home := workerRelay(app, opener)
			has := tc.app
			if tc.opens {
				opener.err, opener.run = nil, func() { has = true }
			}
			home.ok = tc.away
			r.hasApp, r.Local, r.wait = func() bool { return has }, tc.local, 200*time.Millisecond
			r.Hint = func() string { return tc.hint }
			app.answer = func(c wire.AppCall) {
				r.Deliver(wire.AppCallResult{ID: c.ID, Status: wire.AppCallOK, Summary: "app"})
			}
			loop, _ := rig(t, r)
			status, body := post(t, loop.URL+"/v1/app-calls", `{"action":"vendor.list"}`)
			if status != tc.status || !strings.Contains(body, tc.body) || app.count() != tc.sent || home.count() != tc.home {
				t.Fatal(status, body, app.count(), home.count())
			}
			if status == 200 && tc.home == 0 && !strings.Contains(body, `"id":"c-`) {
				t.Fatal("no id", body)
			}
		})
	}
}
