package verify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/wire"
)

type seenReq struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (s *seenReq) handler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r.Clone(r.Context()))
		s.mu.Unlock()
		h.ServeHTTP(w, r)
	})
}

func claimServer(t *testing.T, s *seenReq) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(s.handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(wire.VerifyClaimAnswer{State: wire.VerifyClaimClaimed, Run: &wire.VerifyRun{ID: "vr_1"}})
	})))
	t.Cleanup(srv.Close)
	return srv
}

func TestHomeClientSelfUsesLocal(t *testing.T) {
	var s seenReq
	local := claimServer(t, &s)
	h := NewHomeClient(&fakeGroup{self: "mbp", home: "mbp", homeBase: "http://127.0.0.1:1"}, local.URL, http.DefaultClient)
	a, err := h.Claim(context.Background(), wire.VerifyClaim{Key: "k", Machine: "mbp"})
	if err != nil || a.Run == nil || a.Run.ID != "vr_1" {
		t.Fatalf("%v %+v", err, a)
	}
	r := s.reqs[0]
	if r.Header.Get("Authorization") != "" || r.Header.Get(ci.ForwardedHeader) != "" || r.URL.Path != "/v1/verify/ledger/claim" {
		t.Fatalf("%s %v", r.URL, r.Header)
	}
}

func TestHomeClientMemberSendsTokenAndForwarded(t *testing.T) {
	var s seenReq
	home := claimServer(t, &s)
	h := NewHomeClient(&fakeGroup{self: "mba", home: "mbp", homeBase: home.URL, homeToken: "tok"}, "http://127.0.0.1:1", http.DefaultClient)
	if _, err := h.Claim(context.Background(), wire.VerifyClaim{Key: "k", Machine: "mba"}); err != nil {
		t.Fatal(err)
	}
	r := s.reqs[0]
	if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get(ci.ForwardedHeader) != "1" {
		t.Fatalf("%v", r.Header)
	}
}

func TestHomeClientOffline(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	base := dead.URL
	dead.Close()
	h := NewHomeClient(&fakeGroup{self: "mba", home: "mbp", homeBase: base, homeToken: "tok"}, "", http.DefaultClient)
	_, err := h.Claim(context.Background(), wire.VerifyClaim{Key: "k", Machine: "mba"})
	if err == nil || !Offline(err) || !strings.Contains(err.Error(), "mbp (home)") {
		t.Fatalf("%v", err)
	}
}

func TestHomeClientStatusErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":"Only the machine of the run can write it."}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	h := NewHomeClient(&fakeGroup{self: "mba", home: "mbp", homeBase: srv.URL, homeToken: "tok"}, "", http.DefaultClient)
	err := h.Put(context.Background(), wire.VerifyRun{ID: "a"})
	if err == nil || Offline(err) || homeGone(err) || !strings.Contains(err.Error(), "Only the machine") {
		t.Fatalf("%v", err)
	}
	if _, err := h.Get(context.Background(), "a", 0); !homeGone(err) || Offline(err) {
		t.Fatalf("%v", err)
	}
}

// A home answer with no body, or with a cut body that holds the full value, is good.
func TestHomeClientAnswers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("repo") {
		case "empty":
		case "cut":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"next":"n"}`)
		case "half":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"next":`)
		default:
			_, _ = io.WriteString(w, "<html>")
		}
	}))
	t.Cleanup(srv.Close)
	for _, c := range []struct{ name, base, next, fail string }{
		{name: "empty", base: srv.URL},
		{name: "cut", base: srv.URL, next: "n"},
		{name: "half", base: srv.URL, fail: "The answer is not valid."},
		{name: "html", base: srv.URL, fail: "The answer is not valid."},
		{name: "bad URL", base: "http://[fe80::1%en0]:1", fail: "mbp (home) is offline."},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := NewHomeClient(&fakeGroup{self: "mba", home: "mbp", homeBase: c.base, homeToken: "tok"}, "", http.DefaultClient)
			p, err := h.List(context.Background(), ListQuery{Repo: c.name})
			text := ""
			if err != nil {
				text = err.Error()
			}
			if p.Next != c.next || text != c.fail || Offline(err) != (c.name == "bad URL") {
				t.Fatalf("%q %v", p.Next, err)
			}
		})
	}
}
