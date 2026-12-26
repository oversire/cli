package ci_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

func homeServer(t *testing.T, s *seen) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(s.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/ci/wait":
			if r.URL.Query().Get("repo") == "o/x" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"OverSire does not track o/x."}`))
				return
			}
			_ = json.NewEncoder(w).Encode(checks.CIRollup{Repo: "o/r", State: checks.CIRunning, Rev: "r1"})
		case "/v1/ci/watches":
			_ = json.NewEncoder(w).Encode(checks.CIWatchAnswer{Done: false, Notify: "queued"})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"OverSire does not track o/x."}`))
		}
	})))
	t.Cleanup(srv.Close)
	return srv
}

func TestHomeClientSelf(t *testing.T) {
	var s seen
	local := homeServer(t, &s)
	h := ci.NewHomeClient(homeIs{machine: "mbp", home: "mbp"}, local.URL, peer.New(http.DefaultClient), nil)
	r, err := h.Wait(context.Background(), ci.WaitQuery{Repo: "o/r", Ref: "main", Since: "r0", Timeout: 30 * time.Second, Settle: time.Minute, Until: checks.CIUntilRun,
		Started: time.Unix(100, 0), Workflows: []string{"CI"}})
	if err != nil || r.Rev != "r1" {
		t.Fatalf("%v %+v", err, r)
	}
	if _, err := h.AddWatch(context.Background(), checks.CIWatchRequest{Repo: "o/r", Ref: "main"}); err != nil {
		t.Fatal(err)
	}
	if len(s.reqs) != 2 {
		t.Fatalf("%d requests", len(s.reqs))
	}
	w := s.reqs[0]
	q := w.URL.Query()
	if w.Header.Get("Authorization") != "" || w.Header.Get(app.ForwardedHeader) != "" || q.Get("repo") != "o/r" || q.Get("ref") != "main" || q.Get("since") != "r0" ||
		q.Get("timeout") != "30" || q.Get("settle") != "60" || q.Get("started") != "100" || q.Get("until") != "run" || q.Has("failFast") || q.Get("workflow") != "CI" {
		t.Fatalf("%s %v", w.URL, w.Header)
	}
	if p := s.reqs[1]; p.Method != "POST" || p.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%s %v", p.Method, p.Header)
	}
}

func TestHomeClientForward(t *testing.T) {
	var s seen
	home := homeServer(t, &s)
	h := ci.NewHomeClient(homeIs{machine: "mba", home: "mbp", base: home.URL, token: "tok"}, "http://127.0.0.1:1", nil, peer.NewForwarded(http.DefaultClient))
	if _, err := h.AddWatch(context.Background(), checks.CIWatchRequest{Repo: "o/r", Ref: "main"}); err != nil {
		t.Fatal(err)
	}
	r := s.reqs[0]
	if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get(app.ForwardedHeader) != "1" || r.URL.Path != "/v1/ci/watches" {
		t.Fatalf("%s %v", r.URL, r.Header)
	}
}

func TestHomeClientErrors(t *testing.T) {
	var s seen
	home := homeServer(t, &s)
	h := ci.NewHomeClient(homeIs{machine: "mba", home: "mbp", base: home.URL, token: "tok"}, "", nil, peer.NewForwarded(http.DefaultClient))
	var he *checks.HomeError
	if _, err := h.Wait(context.Background(), ci.WaitQuery{Repo: "o/x", Ref: "main"}); !errors.As(err, &he) || he.Status != 404 || he.Text != "OverSire does not track o/x." {
		t.Fatalf("%v", err)
	}
	off := ci.NewHomeClient(homeIs{machine: "mba", home: "mbp", base: "http://127.0.0.1:1", token: "tok"}, "", nil, peer.NewForwarded(http.DefaultClient))
	if _, err := off.Wait(context.Background(), ci.WaitQuery{Repo: "o/r", Ref: "main"}); !errors.As(err, &he) || he.Status != 0 || he.Text != "mbp (home) is offline." {
		t.Fatalf("%v", err)
	}
}

// homeIs is the group of a test. An empty base means that this machine is home.
type homeIs struct {
	machine, home, base, token string
}

func (h homeIs) MirrorHome() (string, string, bool) { return h.base, h.token, h.base == "" }
func (h homeIs) Info() (string, string)             { return "g", h.home }
func (h homeIs) Self() fleet.GroupMember            { return fleet.GroupMember{Machine: h.machine} }

// seen records the requests that a server gets.
type seen struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (s *seen) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r.Clone(r.Context()))
		s.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}
