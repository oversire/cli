package fleet_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// The home sends a shared page to each member: at the start, after a change, and again after a failed send.
func TestShare(t *testing.T) {
	clock := newClock()
	a, b, c := newNode(t, "a", clock), newNode(t, "b", clock), newNode(t, "c", clock)
	join(t, a, b)
	join(t, a, c)
	rounds(t.Context(), 2, a, b, c)

	var mu sync.Mutex
	got, page, down := map[string]string{}, "one", true
	for _, n := range []*node{a, b, c} {
		n.netMux.HandleFunc("PUT /v1/page", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if n == c && down {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			body, _ := io.ReadAll(r.Body)
			got[n.name] = strings.Trim(string(body), `"`)
		})
	}
	has := func(name, want string) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return got[name] == want }
	}
	current := func() any { mu.Lock(); defer mu.Unlock(); return page }
	changed := a.syncer.Share("/v1/page", current)
	b.syncer.Share("/v1/page", current)
	a.syncer.SetEvery(20 * time.Millisecond)
	a.syncer.SetShareAfter(time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = a.syncer.Run(ctx) }()

	waitFor(t, "b at the start", has("b", "one"))
	mu.Lock()
	down = false
	mu.Unlock()
	waitFor(t, "c after it answers again", has("c", "one"))
	mu.Lock()
	page = "two"
	mu.Unlock()
	changed()
	waitFor(t, "b after a change", has("b", "two"))
	waitFor(t, "c after a change", has("c", "two"))

	b.syncer.Deliver(t.Context()) // b is not the home
	if !has("a", "")() {
		t.Fatal("a member sent the page")
	}
}
