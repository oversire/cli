package appcall

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// homeIs is a HomeFinder. An empty base means that this machine is home.
type homeIs struct {
	machine, home, base, token string
}

func (h homeIs) MirrorHome() (string, string, bool) { return h.base, h.token, h.base == "" }
func (h homeIs) Info() (string, string)             { return "g", h.home }
func (h homeIs) Self() wire.GroupMember             { return wire.GroupMember{Machine: h.machine} }

// fakeHome is the home daemon of a test. It records each request. answer is nil: the home answers 204.
type fakeHome struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies []string
	answer http.HandlerFunc
}

func (h *fakeHome) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	h.reqs = append(h.reqs, r.Clone(r.Context()))
	h.bodies = append(h.bodies, string(b))
	answer := h.answer
	h.mu.Unlock()
	if answer != nil {
		answer(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *fakeHome) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.reqs)
}

// newForward makes a Forward of mini to the home mbp at base.
func newForward(base string, client *http.Client) *Forward {
	return NewForward(homeIs{machine: "mini", home: "mbp", base: base, token: "tok"}, client)
}

// homeError fails the test when err is not the HomeError with the status and the text.
func homeError(t *testing.T, err error, status int, text string) {
	t.Helper()
	var he *HomeError
	if !errors.As(err, &he) || he.Status != status || he.Text != text {
		t.Fatalf("got %v, want %d %q", err, status, text)
	}
}

func TestForwardPostsTheCallToHome(t *testing.T) {
	home := &fakeHome{answer: func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(wire.AppCallResult{ID: "c-home1", Status: wire.AppCallOK, Summary: "Done."})
	}}
	homeSrv := httptest.NewServer(home)
	t.Cleanup(homeSrv.Close)
	f := newForward(homeSrv.URL, http.DefaultClient)
	// The id and the client of the worker do not go out: home gives the call its own id. The key id is there with
	// no value, as in the body of the CLI.
	call := wire.AppCall{ID: "c-local", Action: "item.comment", Args: json.RawMessage(`{"key":"OVERSIRE-1","body":"Done."}`),
		Agent: "claude s1", Command: "item comment", Client: &wire.MemberCaller{Machine: "x"}}
	res, err := f.Do(context.Background(), call)
	if err != nil || res.ID != "c-home1" || res.Status != wire.AppCallOK || res.Summary != "Done." {
		t.Fatal(res, err)
	}
	if home.count() != 1 {
		t.Fatalf("%d requests at home", home.count())
	}
	r, body := home.reqs[0], home.bodies[0]
	h := r.Header
	if r.Method != http.MethodPost || r.URL.Path != "/v1/app-calls" || h.Get("Content-Type") != "application/json" ||
		h.Get("Authorization") != "Bearer tok" || h.Get(server.ForwardedHeader) != "1" || h.Get(server.ViaHeader) != "cli@mini" ||
		h.Get(server.AgentHeader) != "claude s1" {
		t.Fatal(r.Method, r.URL, h)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(body, err)
	}
	var sent wire.AppCall
	if err := json.Unmarshal([]byte(body), &sent); err != nil || sent.ID != "" || sent.Client != nil || sent.Action != "item.comment" ||
		sent.Agent != "claude s1" || sent.Command != "item comment" || string(sent.Args) != `{"key":"OVERSIRE-1","body":"Done."}` {
		t.Fatal(body, err)
	}
	for _, key := range []string{"id", "action", "args", "agent", "command"} {
		delete(got, key)
	}
	if len(got) != 0 || strings.Contains(body, "client") {
		t.Fatalf("the body has %v", got)
	}
	// A human ran the command: no agent header, and {} for a call with no args.
	call.Agent, call.Args = "", nil
	if _, err := f.Do(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	if h := home.reqs[1].Header; h.Get(server.AgentHeader) != "" || h.Get(server.ViaHeader) != "cli@mini" {
		t.Fatal(h)
	}
	if body := home.bodies[1]; !strings.Contains(body, `"args":{}`) || strings.Contains(body, `"args":null`) {
		t.Fatal(body)
	}
}

func TestForwardHomeOffline(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	_, err := newForward(dead.URL, http.DefaultClient).Do(context.Background(), wire.AppCall{Action: "item.create"})
	homeError(t, err, http.StatusServiceUnavailable, "mbp (home) is offline.")
}

func TestForwardNoRoute(t *testing.T) {
	// A label of 64 characters is not a domain name. The resolver answers "no such host" with no DNS query.
	base := "http://" + strings.Repeat("a", 64) + ".invalid:7690"
	_, err := newForward(base, http.DefaultClient).Do(context.Background(), wire.AppCall{Action: "item.create"})
	homeError(t, err, http.StatusBadGateway, "mini cannot reach mbp (home).")
}

func TestForwardHomeRefusesTheToken(t *testing.T) {
	homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	t.Cleanup(homeSrv.Close)
	_, err := newForward(homeSrv.URL, http.DefaultClient).Do(context.Background(), wire.AppCall{Action: "epic.list"})
	homeError(t, err, http.StatusBadGateway, "mini cannot reach mbp (home).")
}

func TestForwardOldHome(t *testing.T) {
	homeSrv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(homeSrv.Close)
	_, err := newForward(homeSrv.URL, http.DefaultClient).Do(context.Background(), wire.AppCall{Action: "epic.list"})
	homeError(t, err, http.StatusServiceUnavailable,
		"The daemon on mbp (home) does not take the app calls of other machines. Update it there: oversire update")
}

func TestForwardKeepsTheRefusalOfHome(t *testing.T) {
	homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		server.WriteError(w, http.StatusServiceUnavailable, "Open the OverSire app.")
	}))
	t.Cleanup(homeSrv.Close)
	_, err := newForward(homeSrv.URL, http.DefaultClient).Do(context.Background(), wire.AppCall{Action: "epic.list"})
	homeError(t, err, http.StatusServiceUnavailable, "mbp (home): Open the OverSire app.")
}

// hold is a home that holds each request until the client goes away. It reads the body first: the server sees that
// the client went away only after the body.
func hold(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestForwardTimeoutOfAChange(t *testing.T) {
	f := newForward(hold(t).URL, http.DefaultClient)
	f.wait = 20 * time.Millisecond
	_, err := f.Do(context.Background(), wire.AppCall{Action: "item.create", Args: json.RawMessage(`{"project":"SLING","title":"Fix x"}`)})
	homeError(t, err, http.StatusGatewayTimeout,
		`mbp (home) did not answer in time. The change can be made already. Check it before you try again, for example with: oversire item list --project SLING --text "Fix x".`)
	f.wait = 20 * time.Millisecond
	_, err = f.Do(context.Background(), wire.AppCall{Action: "epic.list"})
	homeError(t, err, http.StatusGatewayTimeout, "mbp (home) did not answer in time. Try again.")
}

func TestForwardBadAnswer(t *testing.T) {
	for _, body := range []string{`{"error":"not a result"}`, `{"id":"","status":"ok","summary":""}`, `{"id":"c-1","status":"ok","summary":"","newField":1}`} {
		homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) }))
		t.Cleanup(homeSrv.Close)
		_, err := newForward(homeSrv.URL, http.DefaultClient).Do(context.Background(), wire.AppCall{Action: "epic.list"})
		// A field that this version does not know is fine.
		if strings.Contains(body, "newField") {
			if err != nil {
				t.Fatal(body, err)
			}
			continue
		}
		homeError(t, err, http.StatusBadGateway, "mbp (home) sent an answer that is not valid.")
	}
}

func TestForwardCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The caller goes away when home has the request.
	homeSrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		<-r.Context().Done()
	}))
	t.Cleanup(homeSrv.Close)
	_, err := newForward(homeSrv.URL, http.DefaultClient).Do(ctx, wire.AppCall{Action: "item.create"})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestForwardHomeIsSelf(t *testing.T) {
	f := NewForward(homeIs{machine: "mbp", home: "mbp"}, http.DefaultClient)
	if home, ok := f.Home(); ok || home != "mbp" {
		t.Fatal(home, ok)
	}
	// With no route, Do cannot send the call.
	_, err := f.Do(context.Background(), wire.AppCall{Action: "epic.list"})
	homeError(t, err, http.StatusBadGateway, "mbp cannot reach mbp (home).")
	f = newForward("http://127.0.0.1:1", http.DefaultClient)
	if home, ok := f.Home(); !ok || home != "mbp" {
		t.Fatal(home, ok)
	}
}
