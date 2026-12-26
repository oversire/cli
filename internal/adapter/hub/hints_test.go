//nolint:errcheck // a fake ignores a failed write; the test sees what arrives
package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/vendors"
)

// pipes is a listener on net.Pipe, so that the sockets work with the clock of synctest.
type pipes struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (p *pipes) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}
func (p *pipes) Close() error   { p.once.Do(func() { close(p.done) }); return nil }
func (p *pipes) Addr() net.Addr { return &net.TCPAddr{} }

func (p *pipes) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	p.conns <- server
	return client, nil
}

func TestHints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const token = "secret-token"
		var (
			mu     sync.Mutex
			seen   []string
			sock   *websocket.Conn
			status int
			pages  = map[string]vendors.EventsPage{}
		)
		note := func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, fmt.Sprintf(format, args...))
		}
		// took gives what happened since the call before.
		took := func(want ...string) {
			t.Helper()
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(seen, want) {
				t.Fatalf("got %q, want %q", seen, want)
			}
			seen = nil
		}
		page := func(after string, next int64, ids ...string) {
			mu.Lock()
			defer mu.Unlock()
			p := vendors.EventsPage{Next: next, Head: next}
			for _, id := range ids {
				p.Events = append(p.Events, vendors.ProviderEvent{ID: id})
			}
			pages[after] = p
		}
		ln := &pipes{conns: make(chan net.Conn), done: make(chan struct{})}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("no token", r.URL.Path)
			}
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/connect":
				mu.Lock()
				code := status
				mu.Unlock()
				note("connect")
				if code != 0 {
					w.WriteHeader(code)
					return
				}
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				mu.Lock()
				sock = c
				mu.Unlock()
				for {
					if _, _, err := c.Read(context.Background()); err != nil {
						return
					}
				}
			case "GET /v1/health":
				note("health")
				io.WriteString(w, `{"hooks":[{"repo":"o/r"}]}`)
			case "GET /v1/events":
				after := r.URL.Query().Get("after")
				note("events %s", after)
				mu.Lock()
				p, ok := pages[after]
				mu.Unlock()
				if !ok {
					fmt.Sscan(after, &p.Next)
				}
				json.NewEncoder(w).Encode(p)
			case "POST /v1/ack":
				body, _ := io.ReadAll(r.Body)
				note("ack %s", body)
			}
		})}
		go srv.Serve(ln)
		defer srv.Close()

		var log bytes.Buffer
		var h *Hints
		h = NewHints(HintsConfig{
			Hub: "http://hub.test/", Token: token, Now: time.Now, Log: slog.New(slog.NewTextHandler(&log, nil)),
			HTTP: &http.Client{Transport: &http.Transport{DialContext: ln.dial, DisableKeepAlives: true}},
			Got: func(events []vendors.ProviderEvent) {
				if events == nil {
					note("got all")
					return
				}
				for _, e := range events {
					note("got %s", e.ID)
				}
			},
			Hooked: func(repos []string) { note("hooked %v live=%t", repos, h.Live()) },
			Stored: func() { note("stored") },
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); _ = h.Run(ctx) }()
		defer func() { cancel(); <-done }()

		send := func(frame string) {
			mu.Lock()
			c := sock
			mu.Unlock()
			if err := c.Write(t.Context(), websocket.MessageText, []byte(frame)); err != nil {
				t.Fatal(err)
			}
		}
		poke := func() { send(`{"type":"poke","head":1}`) }
		drop := func() {
			mu.Lock()
			c := sock
			mu.Unlock()
			c.CloseNow()
		}
		up := []string{"connect", "stored", "health", "hooked [o/r] live=true"}

		took(append(up, "events 0")...)
		page("0", 1, "a")
		poke()
		took("events 0", "got a", `ack {"seq":1}`)

		send(`{"type":"store","head":2}`)
		took("stored")

		mu.Lock()
		pages["1"] = vendors.EventsPage{Next: 9, Truncated: true}
		mu.Unlock()
		poke()
		took("events 1", "got all", `ack {"seq":9}`)

		time.Sleep(hooksEvery)
		took("health", "hooked [o/r] live=true")

		page("9", 10, "b")
		drop()
		took("hooked [o/r] live=false")
		time.Sleep(2 * time.Second)
		took(append(up, "events 9", "got b", `ack {"seq":10}`)...)

		mu.Lock()
		status = http.StatusForbidden
		mu.Unlock()
		time.Sleep(2 * time.Minute) // the socket was up long enough for a short wait
		drop()
		synctest.Wait()
		time.Sleep(3 * time.Second)
		took("hooked [o/r] live=false", "connect")
		time.Sleep(refusedWait - time.Minute)
		took()
		time.Sleep(time.Minute)
		took("connect")

		if strings.Contains(log.String(), token) || !strings.Contains(log.String(), "hints:") {
			t.Fatal(log.String())
		}
	})
}
