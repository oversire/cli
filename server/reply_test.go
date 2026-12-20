package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func TestWriteJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSON(rec, http.StatusCreated, struct {
		A int `json:"a"`
	}{1})
	if rec.Code != 201 || rec.Header().Get("Content-Type") != "application/json" || rec.Body.String() != "{\"a\":1}\n" {
		t.Fatalf("%d %v %q", rec.Code, rec.Header(), rec.Body.String())
	}
}

func TestWriteError(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, http.StatusBadRequest, "a <b>")
	if rec.Code != 400 || rec.Body.String() != "{\"error\":\"a \\u003cb\\u003e\"}\n" {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestReadJSON(t *testing.T) {
	type body struct {
		A string `json:"a"`
	}
	for _, c := range []struct {
		name, in string
		limit    int64
		err      error
		bad      bool
	}{
		{"good", `{"a":"x"}`, 100, nil, false},
		{"unknown field", `{"b":"x"}`, 100, nil, true},
		{"data after", `{"a":"x"} {}`, 100, nil, true},
		{"bad json", `{"a":`, 100, nil, true},
		{"at the limit", `{"a":"x"}`, 9, nil, false},
		{"over the limit", `{"a":"x"}`, 8, ErrTooLarge, true},
	} {
		var v body
		err := ReadJSON(httptest.NewRequest("POST", "/", strings.NewReader(c.in)), c.limit, &v)
		switch {
		case c.err != nil && !errors.Is(err, c.err):
			t.Errorf("%s: %v", c.name, err)
		case c.err == nil && (err != nil) != c.bad:
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestDecode(t *testing.T) {
	rec := httptest.NewRecorder()
	var v struct{}
	if Decode(rec, httptest.NewRequest("POST", "/", strings.NewReader(`{`)), 100, "bad json: ", &v) {
		t.Fatal("true")
	}
	if rec.Code != 400 || !strings.HasPrefix(rec.Body.String(), `{"error":"bad json: `) {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestRefusalStatus(t *testing.T) {
	for _, c := range []struct {
		k      RefusalKind
		status int
		name   string
	}{
		{NotFound, 404, "notFound"}, {Conflict, 409, "conflict"}, {Invalid, 400, "invalid"}, {Unavailable, 503, "unavailable"}, {0, 500, "RefusalKind(0)"},
	} {
		if s := (&Refusal{Kind: c.k}).Status(); s != c.status {
			t.Errorf("%s: status %d", c.name, s)
		}
		if c.k.String() != c.name {
			t.Errorf("%s: %q", c.name, c.k)
		}
	}
}

// TestRefusalUnavailable (OVERSIRE-1000): the Unavailable kind answers 503 with the text of the refusal.
func TestRefusalUnavailable(t *testing.T) {
	err := Refuse(Unavailable, "An export is running. Try again in a minute.")
	rec := httptest.NewRecorder()
	Fail(rec, err)
	if rec.Code != 503 || strings.TrimSpace(rec.Body.String()) != `{"error":"An export is running. Try again in a minute."}` {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	if !Unavailable.Of(err) || Invalid.Of(err) {
		t.Fatalf("the kind of %v", err)
	}
}

func TestFail(t *testing.T) {
	r := Refuse(Conflict, "no %s", "way")
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{r, 409, `{"error":"no way"}`},
		{fmt.Errorf("x: %w", r), 409, `{"error":"no way"}`},
		{errors.New("boom"), 500, `{"error":"boom"}`},
	} {
		rec := httptest.NewRecorder()
		Fail(rec, c.err)
		if rec.Code != c.code || strings.TrimSpace(rec.Body.String()) != c.body {
			t.Errorf("%v: %d %q", c.err, rec.Code, rec.Body.String())
		}
	}
}

func TestCallerIsDaemon(t *testing.T) {
	for _, c := range []struct {
		c    Caller
		want bool
	}{
		{Caller{Kind: "daemon", DeviceID: "D"}, true},
		{Caller{Kind: "app", DeviceID: "D"}, false},
		{Caller{Loopback: true}, false},
		{Caller{}, false},
	} {
		if c.c.IsDaemon() != c.want {
			t.Errorf("%+v", c.c)
		}
	}
}

func TestRefuseDaemon(t *testing.T) {
	called := false
	h := RefuseDaemon("no daemon", func(http.ResponseWriter, *http.Request) { called = true })
	for _, c := range []struct {
		name   string
		caller *Caller
		want   bool
	}{
		{"daemon", &Caller{Kind: "daemon", DeviceID: "D"}, false},
		{"app", &Caller{Kind: "app", DeviceID: "D"}, true},
		{"loopback", &Caller{Loopback: true}, true},
		{"none", nil, true},
	} {
		called = false
		req := httptest.NewRequest("POST", "/", nil)
		if c.caller != nil {
			req = req.WithContext(WithCaller(req.Context(), *c.caller))
		}
		rec := httptest.NewRecorder()
		h(rec, req)
		if called != c.want {
			t.Errorf("%s: called %v", c.name, called)
		}
		if !c.want && (rec.Code != 403 || !strings.Contains(rec.Body.String(), "no daemon")) {
			t.Errorf("%s: %d %q", c.name, rec.Code, rec.Body.String())
		}
	}
}

func TestHumanOnlyRefusesAgentHeader(t *testing.T) {
	ran := 0
	h := HumanOnly("only a person", func(w http.ResponseWriter, _ *http.Request) { ran++ })
	req := httptest.NewRequest("DELETE", "/", nil)
	req.Header.Set(AgentHeader, "claude/s1")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != 403 || ran != 0 || rec.Body.String() != "{\"error\":\"only a person\"}\n" {
		t.Fatalf("%d %q ran %d", rec.Code, rec.Body.String(), ran)
	}
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest("DELETE", "/", nil))
	if ran != 1 {
		t.Fatalf("the handler did not run: %d", rec.Code)
	}
}

func TestRefuseDaemonUnlessForwarded(t *testing.T) {
	daemon := Caller{DeviceID: "d1", Kind: string(wire.DeviceDaemon), Machine: "mba"}
	for _, c := range []struct {
		name   string
		caller Caller
		header map[string]string
		pass   bool
	}{
		{"daemon, no header", daemon, nil, false},
		{"daemon, forwarded, no via", daemon, map[string]string{ForwardedHeader: "1"}, false},
		{"daemon, via of another machine", daemon, map[string]string{ForwardedHeader: "1", ViaHeader: "cli@mini"}, false},
		{"daemon, via without forward", daemon, map[string]string{ViaHeader: "cli@mba"}, false},
		{"daemon, via of an app", daemon, map[string]string{ForwardedHeader: "1", ViaHeader: "app@mba"}, false},
		{"daemon, its own machine", daemon, map[string]string{ForwardedHeader: "1", ViaHeader: "cli@mba"}, true},
		{"app", Caller{DeviceID: "d2", Kind: string(wire.DeviceApp), Machine: "mbp"}, nil, true},
		{"loopback", Caller{Loopback: true}, nil, true},
	} {
		ran := false
		h := RefuseDaemonUnlessForwarded("no", func(http.ResponseWriter, *http.Request) { ran = true })
		req := httptest.NewRequest("PUT", "/", nil)
		for k, v := range c.header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h(rec, req.WithContext(WithCaller(req.Context(), c.caller)))
		if ran != c.pass || (!c.pass && rec.Code != 403) {
			t.Errorf("%s: ran %v, code %d", c.name, ran, rec.Code)
		}
	}
}

// TestLocalOrForwarded: loopback, a paired CLI, and a daemon that forwards the call of its CLI pass. Each other
// caller gets 404, as on a LoopbackOnly route.
func TestLocalOrForwarded(t *testing.T) {
	daemon := Caller{DeviceID: "D7", Name: "oversire on mini", Kind: string(wire.DeviceDaemon), Machine: "mini"}
	cli := Caller{DeviceID: "D3", Name: "oversire CLI on mba", Kind: string(wire.DeviceCLI), Machine: "mba"}
	app := Caller{DeviceID: "D2", Name: "OverSire on mba", Kind: string(wire.DeviceApp), Machine: "mba"}
	forwarded := map[string]string{ForwardedHeader: "1", ViaHeader: "cli@mini"}
	for _, c := range []struct {
		name   string
		caller *Caller
		header map[string]string
		pass   bool
	}{
		{"loopback", &Caller{Loopback: true}, nil, true},
		{"paired CLI", &cli, nil, true},
		{"daemon that forwards", &daemon, forwarded, true},
		{"no caller", nil, nil, false},
		{"daemon with no via", &daemon, nil, false},
		{"daemon with the via of another machine", &daemon, map[string]string{ForwardedHeader: "1", ViaHeader: "cli@mba"}, false},
		{"daemon with a via and no forwarded header", &daemon, map[string]string{ViaHeader: "cli@mini"}, false},
		{"app", &app, forwarded, false},
	} {
		ran := false
		h := LocalOrForwarded(func(http.ResponseWriter, *http.Request) { ran = true })
		req := httptest.NewRequest("POST", "/", nil)
		for k, v := range c.header {
			req.Header.Set(k, v)
		}
		if c.caller != nil {
			req = req.WithContext(WithCaller(req.Context(), *c.caller))
		}
		rec := httptest.NewRecorder()
		h(rec, req)
		if ran != c.pass || (!c.pass && rec.Code != http.StatusNotFound) {
			t.Errorf("%s: ran %v, code %d", c.name, ran, rec.Code)
		}
	}
}

func TestWhoCalls(t *testing.T) {
	daemon := Caller{DeviceID: "d1", Kind: string(wire.DeviceDaemon), Machine: "mba"}
	for _, c := range []struct {
		name   string
		caller Caller
		header map[string]string
		want   Who
	}{
		{"cli", Caller{Loopback: true}, nil, Who{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}},
		{"cli of an agent", Caller{Loopback: true}, map[string]string{AgentHeader: "claude/s1"},
			Who{Type: wire.ActorAgent, Name: "claude/s1", Via: "cli", Machine: "mbp"}},
		{"app", Caller{DeviceID: "d2", Kind: string(wire.DeviceApp), Machine: "mini"}, nil, Who{Type: wire.ActorHuman, Via: "app@mini", Machine: "mini"}},
		{"forwarded cli", daemon, map[string]string{ForwardedHeader: "1", ViaHeader: "cli@mba"}, Who{Type: wire.ActorHuman, Via: "cli@mba", Machine: "mba"}},
		{"forwarded with a false via", daemon, map[string]string{ForwardedHeader: "1", ViaHeader: "cli@mini"}, Who{Type: wire.ActorHuman, Via: "app@mba", Machine: "mba"}},
	} {
		req := httptest.NewRequest("PUT", "/", nil)
		for k, v := range c.header {
			req.Header.Set(k, v)
		}
		if got := WhoCalls(req.WithContext(WithCaller(req.Context(), c.caller)), "mbp"); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestWhoCallsNamesTheCLIClient(t *testing.T) {
	cli := Caller{DeviceID: "d3", Name: "oversire CLI on mba", Kind: string(wire.DeviceCLI), Machine: "mba"}
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set(AgentHeader, "claude/s9")
	got := WhoCalls(req.WithContext(WithCaller(req.Context(), cli)), "mbp")
	want := Who{Type: wire.ActorAgent, Name: "claude/s9", Via: "cli@mba", Machine: "mba"}
	if got != want {
		t.Fatalf("%+v, want %+v", got, want)
	}
	if !cli.Local() || cli.Loopback || !cli.Trusted() || cli.CLIVia() != "cli@mba" {
		t.Fatalf("cli caller: %+v", cli)
	}
	app := Caller{DeviceID: "d2", Kind: string(wire.DeviceApp), Machine: "mini"}
	if app.Local() || app.CLIVia() != "" {
		t.Fatal("an app is not local")
	}
}
