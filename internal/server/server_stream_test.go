package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify/notices"
)

// streamDial opens /v1/stream and reads the hello frame.
func streamDial(t *testing.T, base string, header http.Header) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/v1/stream", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if m := read(t, conn); !strings.HasPrefix(m, `{"t":"hello","version":"test",`) {
		t.Fatal(m)
	}
	return conn
}

func TestStreamRights(t *testing.T) {
	w := newWeb(t)
	w.v.callers["member"] = Caller{DeviceID: "D3", Name: "mini daemon", Kind: string(fleet.DeviceDaemon), Machine: "mini"}
	url := func(base string) string { return "ws" + strings.TrimPrefix(base, "http") + "/v1/stream" }
	dialStream := func(base, host string, header http.Header) (int, *websocket.Conn) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, resp, err := websocket.Dial(ctx, url(base), &websocket.DialOptions{Host: host, HTTPHeader: header})
		if resp == nil {
			t.Fatal(err)
		}
		return resp.StatusCode, conn
	}
	if code, _ := dialStream(w.loop.URL, "", nil); code != http.StatusServiceUnavailable {
		t.Fatal("no stream:", code)
	}
	w.s.Stream = NewTestStream(t)
	host := tailIP + ":" + w.port
	cookie := func(token, origin string) http.Header {
		return http.Header{"Origin": {origin}, "Cookie": {"oversire_" + w.port + "=" + token}}
	}
	bearer := func(token string) http.Header { return http.Header{"Authorization": {"Bearer " + token}} }
	own := "http://" + host
	for _, c := range []struct {
		name, base, host string
		header           http.Header
		want             int
	}{
		{name: "browser on loopback", base: w.loop.URL, header: http.Header{"Origin": {w.loop.URL}}, want: 101},
		{name: "browser with full access", base: w.net.URL, host: host, header: cookie("full", own), want: 101},
		{name: "browser that reads and answers", base: w.net.URL, host: host, header: cookie("answer", own), want: 101},
		{name: "paired CLI", base: w.net.URL, header: bearer("cli"), want: 101},
		{name: "daemon of a member", base: w.net.URL, header: bearer("member"), want: 101},
		{name: "no credential over Tailscale", base: w.net.URL, want: 401},
		{name: "program on loopback", base: w.loop.URL, want: 101},
		{name: "other origin on loopback", base: w.loop.URL, header: http.Header{"Origin": {"http://example.com"}}, want: 403},
		{name: "other origin over Tailscale", base: w.net.URL, host: host, header: cookie("full", "http://example.com"), want: 403},
	} {
		if code, _ := dialStream(c.base, c.host, c.header); code != c.want {
			t.Errorf("%s: %d, want %d", c.name, code, c.want)
		}
	}
}

func TestStreamScreens(t *testing.T) {
	f := newFixture(t, true)
	f.s.Stream = NewTestStream(t)
	shown := make(chan Screen, 4)
	f.s.OnScreen(func(s Screen) { shown <- s })
	page := streamDial(t, f.loop.URL, http.Header{"Origin": {f.loop.URL}})
	waitClients(t, f.s, 1)
	// A socket that told nothing is no open screen, as "events tail".
	every := func(Caller) bool { return true }
	write := func(c *websocket.Conn, m string) {
		t.Helper()
		if err := c.Write(context.Background(), websocket.MessageText, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	write(page, `{"sub":[]}`)
	write(page, "ping")
	if m := read(t, page); m != `{"t":"pong","seq":0}` {
		t.Fatal(m)
	}
	if f.s.HasCaller(every) || len(f.s.Screens()) != 0 {
		t.Fatal("a stream with no client message counts")
	}
	write(page, `{"type":"client","notices":true,"links":true,"idle":1}`)
	if s := <-shown; !s.Stream || !s.Notices {
		t.Fatalf("%+v", s)
	}
	if !f.s.HasCaller(every) {
		t.Fatal("no caller")
	}
	shim := dial(t, f.net.URL, http.Header{"Authorization": {"Bearer good"}})
	write(shim, `{"type":"client","notices":true,"links":true,"idle":600}`)
	<-shown
	screens := f.s.Screens()
	if len(screens) != 2 || screens[0].Stream || !screens[1].Stream {
		t.Fatalf("the shim is not first: %+v", screens)
	}
	// The page gets a notice and a link as client frames, and no frame of the shim.
	f.s.NotifyShim(map[string]string{"type": "old"})
	if m := read(t, shim); m != `{"type":"old"}` {
		t.Fatal(m)
	}
	for _, msg := range []any{
		notices.NoticeRemovedFrame{Type: notices.FrameNoticeRemoved, IDs: []string{"n1"}},
		fleet.OpenRouteFrame{Type: fleet.FrameOpenRoute, Open: fleet.OpenRoute{ID: "o1"}},
	} {
		if !f.s.SendScreen(screens[1].ID, msg) {
			t.Fatal("not sent")
		}
	}
	if m := read(t, page); m != `{"t":"client","type":"noticeRemoved","ids":["n1"]}` {
		t.Fatal(m)
	}
	if m := read(t, page); !strings.HasPrefix(m, `{"t":"client","type":"openRoute","open":{"id":"o1",`) {
		t.Fatal(m)
	}
}
