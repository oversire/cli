package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/wire"
)

const tailIP = "100.64.0.1"

type fakeBrowsers map[string]Caller

func (f fakeBrowsers) Verify(token string) (Caller, bool) {
	c, ok := f[token]
	return c, ok
}

// web is a fixture with a tailnet address, two tailnet names and a paired browser of each level.
type web struct {
	*fixture
	port string
}

func newWeb(t *testing.T) web {
	t.Helper()
	f := newFixture(t, true)
	f.s.nets[netip.MustParseAddr(tailIP)] = &http.Server{}
	f.s.Names = func() []string { return []string{"MBP.tail1.ts.net", "mbp"} }
	paired := func(id string, a wire.WebAccess) Caller {
		return Caller{DeviceID: id, Name: "Safari on iPhone", Machine: "browser", Access: a}
	}
	f.s.Browsers = fakeBrowsers{"full": paired("W1", wire.WebFull), "answer": paired("W2", wire.WebAnswer), "odd": paired("W3", "root")}
	w := web{fixture: f, port: strconv.Itoa(f.s.port)}
	echo := func(rw http.ResponseWriter, r *http.Request) {
		c, _ := CallerFrom(r.Context())
		WriteJSON(rw, 200, map[string]any{"device": c.DeviceID, "via": c.Via(), "access": c.Access,
			"loopback": c.Loopback, "local": c.Local(), "readOnly": c.ReadOnly()})
	}
	f.s.Handle(
		Route{Pattern: "GET /v1/thing", Access: Member, Handle: echo},
		Route{Pattern: "POST /v1/thing", Access: Member, Handle: echo},
		Route{Pattern: "GET /v1/public", Access: Public, Handle: echo},
		Route{Pattern: "POST /v1/web/pair", Access: Public, Handle: echo},
		Route{Pattern: "PUT /v1/picture", Access: Member, Handle: echo, Images: true},
		Route{Pattern: "GET /v1/local", Access: LoopbackOnly, Handle: echo},
		Route{Pattern: "POST /v1/local", Access: LoopbackOnly, Handle: echo},
		Route{Pattern: "POST /v1/host", Access: HostOnly, Handle: echo},
		Route{Pattern: "POST /v1/vendor-data/refresh", Access: HostOnly, Handle: echo},
		Route{Pattern: "DELETE /v1/group/devices/{id}", Access: HostOnly, Handle: echo},
		Route{Pattern: "POST /v1/questions/{id}/answer", Access: Member, Handle: echo},
		Route{Pattern: "POST /v1/questions/{id}/hold", Access: Member, Handle: echo},
		Route{Pattern: "POST /v1/runner-sessions/{id}/answer", Access: Member, Handle: echo},
		Route{Pattern: "POST /v1/runner-sessions/{id}/permission", Access: Member, Handle: echo},
		Route{Pattern: "GET /v1/actions/{id}", Access: Member, Handle: LocalOrForwarded(echo)},
		Route{Pattern: "POST /v1/actions/{id}", Access: Member, Handle: LocalOrForwarded(echo)},
	)
	for _, pattern := range webNever {
		if pattern != "POST /v1/hooks/{harness}" {
			f.s.Handle(Route{Pattern: pattern, Access: Member, Handle: echo})
		}
	}
	return w
}

// loopHeader gives the headers of a browser request on loopback, then more.
func (w web) loopHeader(more ...string) []string {
	return append([]string{"Origin", "http://127.0.0.1:" + w.port, "Sec-Fetch-Site", "same-origin",
		CSRFHeader, "1", "Content-Type", jsonCT}, more...)
}

// tailHeader gives the headers of a browser request on Tailscale with a session token, then more.
func (w web) tailHeader(token string, more ...string) []string {
	h := []string{"Host", tailIP + ":" + w.port, "Origin", "http://" + tailIP + ":" + w.port,
		"Sec-Fetch-Site", "same-origin", CSRFHeader, "1", "Content-Type", jsonCT}
	if token != "" {
		h = append(h, "Cookie", "oversire_"+w.port+"="+token)
	}
	return append(h, more...)
}

// with sets the value of a header pair, or removes the pair when the value is "-".
func with(header []string, name, value string) []string {
	out := []string{}
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] != name {
			out = append(out, header[i], header[i+1])
		}
	}
	if value != "-" {
		out = append(out, name, value)
	}
	return out
}

// expect does a request and checks the status and the headers that each /v1 answer has.
func expect(t *testing.T, name string, code int, method, url, body string, header []string) string {
	t.Helper()
	resp := send(t, method, url, body, header...)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != code {
		t.Errorf("%s: %s %s: %d %s, want %d", name, method, url, resp.StatusCode, b, code)
	}
	if !strings.Contains(url, "/v1/") {
		return string(b)
	}
	for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "Content-Security-Policy": "sandbox", "Cross-Origin-Resource-Policy": "same-origin"} {
		if got := resp.Header.Get(k); got != v {
			t.Errorf("%s: %s is %q", name, k, got)
		}
	}
	for k := range resp.Header {
		if strings.HasPrefix(k, "Access-Control-") {
			t.Errorf("%s: a CORS header %s", name, k)
		}
	}
	return string(b)
}

func TestBrowserRules(t *testing.T) {
	w := newWeb(t)
	f := w.fixture
	loop, tail := f.loop.URL, f.net.URL

	t.Run("cross-origin", func(t *testing.T) {
		for _, method := range []string{"GET", "POST"} {
			for _, side := range []struct {
				url    string
				header []string
			}{{loop, w.loopHeader()}, {tail, w.tailHeader("full")}} {
				url, h := side.url+"/v1/thing", side.header
				for name, header := range map[string][]string{
					"other origin":        with(h, "Origin", "http://evil.example"),
					"null origin":         with(h, "Origin", "null"),
					"other scheme":        with(h, "Origin", "https://127.0.0.1:"+w.port),
					"cross-site":          with(h, "Sec-Fetch-Site", "cross-site"),
					"same-site":           with(h, "Sec-Fetch-Site", "same-site"),
					"site none":           with(with(h, "Sec-Fetch-Site", "none"), CSRFHeader, "-"),
					"no CSRF header":      with(h, CSRFHeader, "-"),
					"wrong CSRF header":   with(h, CSRFHeader, "0"),
					"no origin, no token": with(with(h, "Origin", "-"), CSRFHeader, "-"),
				} {
					expect(t, name, 403, method, url, "{}", header)
				}
			}
		}
		for name, header := range map[string][]string{
			"text body":    with(w.loopHeader(), "Content-Type", "text/plain"),
			"form body":    with(w.loopHeader(), "Content-Type", "application/x-www-form-urlencoded"),
			"no type":      with(w.loopHeader(), "Content-Type", "-"),
			"a picture":    with(w.loopHeader(), "Content-Type", "image/png"),
			"upgrade post": with(w.loopHeader("Upgrade", "websocket"), CSRFHeader, "-"),
		} {
			expect(t, name, 403, "POST", loop+"/v1/thing", "{}", header)
		}
		expect(t, "svg on a picture route", 403, "PUT", loop+"/v1/picture", "<svg/>", with(w.loopHeader(), "Content-Type", "image/svg+xml"))
		expect(t, "preflight", 403, "OPTIONS", loop+"/v1/thing", "", []string{"Origin", "http://evil.example",
			"Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", CSRFHeader})
		for name, header := range map[string]http.Header{
			"socket of another origin": {"Origin": {"http://evil.example"}},
			"socket with no origin":    {"Sec-Fetch-Site": {"same-origin"}},
		} {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(loop, "http")+"/v1/connect", &websocket.DialOptions{HTTPHeader: header})
			if err == nil || resp == nil || resp.StatusCode != 403 {
				t.Errorf("%s: %v %v", name, err, resp)
			}
		}
	})

	t.Run("rebind-loopback", func(t *testing.T) {
		for _, host := range []string{"evil.example:" + w.port, "127.0.0.1:1", tailIP + ":" + w.port, "mbp:" + w.port} {
			header := with(with(w.loopHeader(), "Origin", "http://"+host), "Host", host)
			expect(t, host, 403, "GET", loop+"/v1/thing", "", header)
			expect(t, host, 403, "POST", loop+"/v1/thing", "{}", header)
		}
	})

	t.Run("rebind-tailnet", func(t *testing.T) {
		for _, host := range []string{"evil.example:" + w.port, "100.64.0.2:" + w.port, "127.0.0.1:" + w.port, tailIP + ":1", "mbp"} {
			for _, token := range []string{"", "full"} {
				header := with(with(w.tailHeader(token), "Origin", "http://"+host), "Host", host)
				expect(t, host, 403, "POST", tail+"/v1/web/pair", "{}", header)
				expect(t, host, 403, "GET", tail+"/v1/public", "", header)
			}
		}
		for _, host := range []string{tailIP + ":" + w.port, "mbp:" + w.port, "mbp.tail1.ts.net:" + w.port} {
			header := with(with(w.tailHeader("full"), "Origin", "http://"+host), "Host", host)
			expect(t, host, 200, "GET", tail+"/v1/thing", "", header)
		}
	})

	t.Run("pair-cross-origin", func(t *testing.T) {
		for name, header := range map[string][]string{
			"other origin":   with(w.tailHeader(""), "Origin", "http://evil.example"),
			"no CSRF header": with(w.tailHeader(""), CSRFHeader, "-"),
			"form":           with(w.tailHeader(""), "Content-Type", "text/plain"),
		} {
			expect(t, name, 403, "POST", tail+"/v1/web/pair", "{}", header)
		}
		expect(t, "the page", 200, "POST", tail+"/v1/web/pair", "{}", w.tailHeader(""))
	})

	t.Run("forwarded", func(t *testing.T) {
		f.s.HandleWeb([]string{"/ui/"}, http.HandlerFunc(webHit))
		for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded", "Tailscale-User-Login"} {
			for _, value := range []string{"100.64.0.9", ""} {
				header := []string{name, value, "Content-Type", jsonCT}
				expect(t, name, 403, "GET", loop+"/v1/thing", "", header)
				expect(t, name, 403, "POST", loop+"/v1/thing", "{}", header)
				expect(t, name, 403, "GET", loop+"/v1/whoami", "", header)
				expect(t, name, 403, "GET", loop+"/ui/", "", header)
				expect(t, name, 403, "GET", loop+"/v1/thing", "", w.loopHeader(name, value))
			}
		}
	})

	t.Run("allowed", func(t *testing.T) {
		b := expect(t, "read", 200, "GET", loop+"/v1/thing", "", w.loopHeader())
		if !strings.Contains(b, `"via":"web"`) || !strings.Contains(b, `"access":"full"`) || !strings.Contains(b, `"loopback":true`) {
			t.Errorf("a browser on loopback: %s", b)
		}
		expect(t, "write", 200, "POST", loop+"/v1/thing", "{}", w.loopHeader())
		expect(t, "picture", 200, "PUT", loop+"/v1/picture", "png", with(w.loopHeader(), "Content-Type", "image/png"))
		expect(t, "picture of a CLI", 200, "PUT", loop+"/v1/picture", "jpg", []string{"Content-Type", "image/jpeg"})
		expect(t, "picture of a CLI on another route", 403, "POST", loop+"/v1/thing", "png", []string{"Content-Type", "image/png"})
		expect(t, "typed URL", 200, "GET", loop+"/v1/thing", "", []string{"Sec-Fetch-Site", "none"})
		expect(t, "app", 200, "GET", tail+"/v1/thing", "", []string{"Authorization", "Bearer good"})
		b = expect(t, "CLI", 200, "POST", loop+"/v1/thing", "{}", []string{"Content-Type", jsonCT})
		if !strings.Contains(b, `"via":""`) {
			t.Errorf("a CLI is a browser: %s", b)
		}
		b = expect(t, "paired", 200, "POST", tail+"/v1/thing", "{}", w.tailHeader("full"))
		if !strings.Contains(b, `"device":"W1"`) || !strings.Contains(b, `"via":"web@Safari on iPhone"`) || !strings.Contains(b, `"loopback":false`) {
			t.Errorf("a paired browser: %s", b)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		for url, header := range map[string]http.Header{
			loop: {"Origin": {"http://127.0.0.1:" + w.port}},
			tail: {"Origin": {"http://" + tailIP + ":" + w.port}, "Cookie": {"oversire_" + w.port + "=full"}},
		} {
			opts := &websocket.DialOptions{HTTPHeader: header}
			if url == tail {
				opts.Host = tailIP + ":" + w.port
			}
			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http")+"/v1/connect", opts)
			if err != nil {
				t.Errorf("socket on %s: %v", url, err)
				continue
			}
			conn.CloseNow()
		}
	})
}

func TestWebRights(t *testing.T) {
	w := newWeb(t)
	f := w.fixture
	const (
		read   = 200
		denied = 403
		hidden = 404
	)
	routes := []struct {
		method, path           string
		loopback, full, answer int
	}{
		{"GET", "/v1/thing", read, read, read},
		{"GET", "/v1/public", read, read, read},
		{"GET", "/v1/sessions", read, read, read},
		{"GET", "/v1/actions/item.show", read, read, read},
		{"GET", "/v1/actions/ci.explain", read, read, denied},
		{"GET", "/v1/actions/account.check", read, read, denied},
		{"GET", "/v1/actions/app.refresh", read, read, denied},
		{"POST", "/v1/questions/q1/answer", read, read, read},
		{"POST", "/v1/questions/q1/hold", read, read, read},
		{"POST", "/v1/runner-sessions/s1/answer", read, read, read},
		{"POST", "/v1/runner-sessions/s1/permission", read, read, read},
		{"POST", "/v1/actions/question.answer", read, read, read},
		{"POST", "/v1/actions/question.dismiss", read, read, denied},
		{"POST", "/v1/actions/question.answerRemote", read, read, denied},
		{"POST", "/v1/thing", read, read, denied},
		{"POST", "/v1/ack", read, read, denied},
		{"PUT", "/v1/picture", read, read, denied},
		{"GET", "/v1/local", read, read, denied},
		{"POST", "/v1/local", read, read, denied},
		{"POST", "/v1/vendor-data/refresh", read, read, hidden},
		{"DELETE", "/v1/group/devices/D1", read, read, hidden},
		{"POST", "/v1/host", read, hidden, hidden},
	}
	levels := []struct {
		name, url string
		header    []string
		code      func(i int) int
	}{
		{"loopback", f.loop.URL, w.loopHeader(), func(i int) int { return routes[i].loopback }},
		{"full", f.net.URL, w.tailHeader("full"), func(i int) int { return routes[i].full }},
		{"answer", f.net.URL, w.tailHeader("answer"), func(i int) int { return routes[i].answer }},
		{"unknown level", f.net.URL, w.tailHeader("odd"), func(i int) int { return routes[i].answer }},
	}
	for _, level := range levels {
		t.Run(level.name, func(t *testing.T) {
			for i, r := range routes {
				code := level.code(i)
				b := expect(t, r.path, code, r.method, level.url+r.path, `{"seq":1}`, level.header)
				if code == denied && !strings.Contains(b, "This browser can only read and answer.") {
					t.Errorf("%s: %s", r.path, b)
				}
			}
			for _, pattern := range webNever {
				method, path, _ := strings.Cut(pattern, " ")
				path = strings.NewReplacer("{id}", "x", "{name}", "x", "{harness}", "claude").Replace(path)
				expect(t, pattern, hidden, method, level.url+path, "{}", level.header)
			}
		})
	}

	t.Run("renew", func(t *testing.T) {
		if !slices.Contains(webNever, "POST /v1/group/renew") {
			t.Fatal("a browser can renew its credential")
		}
		expect(t, "renew", 404, "POST", f.net.URL+"/v1/group/renew", "{}", w.tailHeader("full"))
	})

	t.Run("session", func(t *testing.T) {
		tail := f.net.URL
		expect(t, "unknown token", 401, "GET", tail+"/v1/thing", "", w.tailHeader("no"))
		expect(t, "unknown token", 401, "POST", tail+"/v1/local", "{}", w.tailHeader("no"))
		expect(t, "unknown token", 404, "POST", tail+"/v1/host", "{}", w.tailHeader("no"))
		expect(t, "unknown token", 404, "POST", tail+"/v1/vendor-data/refresh", "{}", w.tailHeader("no"))
		expect(t, "no token", 401, "GET", tail+"/v1/thing", "", w.tailHeader(""))
		expect(t, "no token", 404, "POST", tail+"/v1/local", "{}", w.tailHeader(""))
		expect(t, "no token", 404, "POST", tail+"/v1/vendor-data/refresh", "{}", w.tailHeader(""))
		expect(t, "cookie of another port", 401, "GET", tail+"/v1/thing", "", w.tailHeader("", "Cookie", "oversire_1=full"))
		expect(t, "cookie with no rules", 403, "GET", tail+"/v1/thing", "", []string{"Host", tailIP + ":" + w.port, "Cookie", "oversire_" + w.port + "=full"})
		// A request with a credential ignores the cookie.
		b := expect(t, "bearer and cookie", 200, "GET", tail+"/v1/thing", "", []string{"Authorization", "Bearer good", "Cookie", "oversire_" + w.port + "=answer"})
		if !strings.Contains(b, `"device":"D1"`) {
			t.Errorf("bearer and cookie: %s", b)
		}
		expect(t, "bad bearer and cookie", 401, "GET", tail+"/v1/thing", "", w.tailHeader("full", "Authorization", "Bearer wrong"))
		var d wire.DaemonInfo
		json.Unmarshal([]byte(expect(t, "whoami", 200, "GET", tail+"/v1/whoami", "", w.tailHeader("answer"))), &d)
		if d.Device != "W2" {
			t.Errorf("whoami: %+v", d)
		}
		f.v.mu.Lock()
		seen := slices.Contains(f.v.seen, "W2")
		f.v.mu.Unlock()
		if !seen {
			t.Error("the browser is not seen")
		}
		f.s.Browsers = nil
		expect(t, "no sessions", 401, "GET", tail+"/v1/thing", "", w.tailHeader("full"))
	})
}

func TestWebIsNotTheApp(t *testing.T) {
	w := newWeb(t)
	f := w.fixture
	browser := dial(t, f.loop.URL, http.Header{"Origin": {"http://127.0.0.1:" + w.port}, "Sec-Fetch-Site": {"same-origin"}})
	waitClients(t, f.s, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if f.s.HasClient(true) || f.s.Deliver(true, map[string]string{"type": "appCall"}) != 0 || f.s.WaitClient(ctx, true) {
		t.Fatal("a browser tab counts as the app of this Mac")
	}
	if !f.s.HasClient(false) {
		t.Fatal("the browser has no socket")
	}
	f.s.Notify(false, map[string]string{"type": "poke"})
	if m := read(t, browser); m != `{"type":"poke"}` {
		t.Fatal(m)
	}
	app := dial(t, f.loop.URL, nil)
	waitClients(t, f.s, 2)
	if !f.s.HasClient(true) || f.s.Deliver(true, map[string]string{"type": "appCall"}) != 1 {
		t.Fatal("no app")
	}
	if m := read(t, app); m != `{"type":"appCall"}` {
		t.Fatal(m)
	}
}
