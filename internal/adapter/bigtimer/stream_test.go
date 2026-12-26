package bigtimer_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

func TestLiveFeed(t *testing.T) {
	status := func(code int, header http.Header, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			for k, v := range header {
				w.Header()[k] = v
			}
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	for _, c := range []struct {
		name   string
		lastID string
		chunks []string // the stream ends after them
		answer http.HandlerFunc
		want   []string // "kind id"
		check  func(err error) bool
	}{
		{name: "each signal", chunks: []string{"retry: 3000\n\n", ": keep-alive\n\n", "event: changes\nid: 7\ndata: {}\n\n",
			"event: resync\nid: 8\n\n", "event: presence\nid: 9\ndata: x\n\n"},
			want: []string{"alive ", "alive ", "changed 7", "resync 8", "alive 9"}},
		{name: "small pieces", lastID: "7", chunks: []string{"eve", "nt: chan", "ges\r\nid", ": 12\ndata: {", "}\n", "\n"}, want: []string{"changed 12"}},
		{name: "a cut event", chunks: []string{"event: changes\nid: 5\n"}},
		{name: "another content type", answer: status(200, http.Header{"Content-Type": {"text/html"}}, "<html>"),
			check: func(err error) bool { return vendors.Code(err) == "not_a_stream" }},
		{name: "maintenance", answer: status(503, http.Header{"Retry-After": {"20"}}, `{"code":"maintenance"}`),
			check: func(err error) bool {
				var e *vendors.Error
				return errors.As(err, &e) && e.Kind == vendors.ErrRateLimited && e.RetryAfter == 20*time.Second
			}},
	} {
		s := newServer(t)
		if c.answer != nil {
			s.fixed["GET /v1/stream"] = c.answer
		}
		a := adapter(t, s.URL, token, &clock{})
		var got []string
		done := make(chan error, 1)
		go func() {
			done <- a.LiveFeed(context.Background(), c.lastID, func(sig vendors.LiveSignal) { got = append(got, string(sig.Kind)+" "+sig.ID) })
		}()
		if c.answer == nil {
			for _, chunk := range append(c.chunks, "") {
				s.stream <- chunk
			}
		}
		err := <-done
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q", c.name, got)
		}
		if c.check == nil {
			c.check = func(err error) bool { return errors.Is(err, vendors.ErrTransport) }
		}
		if !c.check(err) {
			t.Errorf("%s: %v", c.name, err)
		}
		h := s.requests[0].header
		if h.Get("Last-Event-ID") != c.lastID || h.Get("Accept") != "text/event-stream" || h.Get("Accept-Encoding") != "identity" || h.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %v", c.name, h)
		}
	}

	// A cancel ends the call and closes the connection.
	s := newServer(t)
	a := adapter(t, s.URL, token, &clock{})
	ctx, cancel := context.WithCancel(context.Background())
	alive, done := make(chan struct{}, 1), make(chan error, 1)
	go func() { done <- a.LiveFeed(ctx, "", func(vendors.LiveSignal) { alive <- struct{}{} }) }()
	s.stream <- ": keep-alive\n"
	<-alive
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	select {
	case <-s.closed:
	case <-time.After(5 * time.Second):
		t.Error("the connection stays open")
	}
	if a.LiveFeedTimeout() != time.Minute {
		t.Error(a.LiveFeedTimeout())
	}
}
