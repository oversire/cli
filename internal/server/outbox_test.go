//nolint:errcheck // a test ignores a failed write; it sees what arrives
package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage"
)

// flaky fails the first n requests.
type flaky struct {
	mu   sync.Mutex
	n    int
	next http.RoundTripper
	got  []string
}

func (f *flaky) Do(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r.Header.Get("Authorization"))
	if f.n > 0 {
		f.n--
		return nil, errors.New("down")
	}
	return f.next.RoundTrip(r)
}

// oldHome refuses the fields that a daemon before trace and cause does not know.
type oldHome struct{ refused int }

func (h *oldHome) Do(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(body, []byte(`"trace"`)) || bytes.Contains(body, []byte(`"cause"`)) {
		h.refused++
		return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`unknown field "trace"`))}, nil
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return http.DefaultTransport.RoundTrip(r)
}

// openData gives the events of the data folder dir. stop closes the files, as a stop of the daemon does.
func openData(t *testing.T, dir string) (s *usage.Events, stop func()) {
	t.Helper()
	ctx := context.Background()
	core, err := store.Open(ctx, filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	telemetry, err := store.Open(ctx, filepath.Join(dir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	stop = func() {
		core.Close()
		telemetry.Close()
	}
	t.Cleanup(stop)
	if s, err = usage.NewEvents(ctx, core, telemetry, func() time.Time { return rowT0.Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	return s, stop
}

// The rows of a member come to the home one time, also after a restart of each daemon.
func TestOutboxSendsOnceAfterAFailure(t *testing.T) {
	ctx := context.Background()
	homeData, memberData := t.TempDir(), t.TempDir()
	homeStore, stopHome := openData(t, homeData)
	member, stopMember := openData(t, memberData)
	srv := serveEvents(t, homeStore)
	client := &flaky{n: 1, next: http.DefaultTransport}
	h := &fakeHome{base: srv.URL, token: "tok"}
	o := server.NewEventOutbox(member, h, client, nil)
	at := hookDraft("hook:1", "turn.ended", "X-1")
	member.Append(ctx, []event.Draft{at, hookDraft("hook:2", "wait.started", "X-1")})
	if p, _ := member.Log().UplinkPending(ctx); p != 2 {
		t.Fatalf("pending %d", p)
	}
	if _, err := o.Flush(ctx); err == nil {
		t.Fatal("no error when the home is down")
	}
	stopMember()
	member, stopMember = openData(t, memberData)
	o = server.NewEventOutbox(member, h, client, nil)
	if n, err := o.Flush(ctx); n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := o.Flush(ctx); n != 0 {
		t.Fatalf("again %d", n)
	}
	stopMember()
	stopHome()
	homeStore, _ = openData(t, homeData)
	member, _ = openData(t, memberData)
	h.base = serveEvents(t, homeStore).URL
	o = server.NewEventOutbox(member, h, client, nil)
	if n, err := o.Flush(ctx); n != 0 || err != nil {
		t.Fatalf("after a restart %d %v", n, err)
	}
	// A second send of the same rows is a no-op on the home.
	body, _ := json.Marshal(event.EventAppend{Events: []event.Draft{at}})
	resp, err := http.Post(h.base+"/v1/events", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("second send: %v %v", resp, err)
	}
	resp.Body.Close()
	page, _ := homeStore.Log().Records(ctx, event.Query{})
	if pageIDs(page) != "hook:1 hook:2" || !page.Events[0].At.Equal(rowT0) {
		t.Fatalf("%+v", page)
	}
	if client.got[0] != "Bearer tok" {
		t.Fatalf("%v", client.got)
	}
	// The home itself does not queue.
	h.self = true
	homeStore.Usage().QueueWhen(o.Member)
	member.Append(ctx, []event.Draft{hookDraft("hook:3", "turn.ended", "X-1")})
	member.Usage().AppendUsage(ctx, []usage.TokenUsage{urow("claude:m1", rowT0)})
	if p, _ := member.Usage().PendingUsage(ctx); p != 0 {
		t.Fatalf("home pending %d", p)
	}
}

func TestOutboxDropsTheTraceForAnOldHome(t *testing.T) {
	ctx := context.Background()
	member, main := openEvents(t), openEvents(t)
	client := &oldHome{}
	o := server.NewEventOutbox(member, &fakeHome{base: serveEvents(t, main).URL, token: "tok"}, client, nil)
	for _, id := range []string{"hook:1", "hook:2"} {
		d := hookDraft(id, "turn.ended", "X-1")
		d.Trace, d.Cause = rowTrace, "hook:0"
		member.Append(ctx, []event.Draft{d})
		if n, err := o.Flush(ctx); n != 1 || err != nil {
			t.Fatalf("%s: %d %v", id, n, err)
		}
	}
	if p, _ := member.Log().UplinkPending(ctx); p != 0 || client.refused != 1 {
		t.Fatalf("pending %d, refused %d", p, client.refused)
	}
	if got := rowTraces(t, main); got != "hook:1=/ hook:2=/" {
		t.Fatalf("%s", got)
	}
}

func TestOutboxFlushSendsUsage(t *testing.T) {
	ctx := context.Background()
	homeStore, member := openEvents(t), openEvents(t)
	srv := serveEventsAs(t, homeStore, daemonCaller)
	o := server.NewEventOutbox(member, &fakeHome{base: srv.URL, token: "tok"}, nil, nil)
	member.Append(ctx, []event.Draft{hookDraft("hook:1", "turn.ended", "X-1")})
	var rows []usage.TokenUsage
	for i := range 3 {
		rows = append(rows, urow(fmt.Sprintf("claude:m%d", i), rowT0.Add(time.Duration(i)*time.Second)))
	}
	member.Usage().AppendUsage(ctx, rows)
	n, err := o.Flush(ctx)
	if n != 4 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if p, _ := member.Usage().PendingUsage(ctx); p != 0 {
		t.Fatalf("pending %d", p)
	}
	page, _ := homeStore.Usage().UsageTail(ctx, 0, 0)
	if len(page.Rows) != 3 || page.Rows[0].ID != "claude:m0" || page.Rows[2].ID != "claude:m2" {
		t.Fatalf("%+v", page)
	}
	if ev, _ := homeStore.Log().Records(ctx, event.Query{}); len(ev.Events) != 1 {
		t.Fatalf("events %+v", ev)
	}
	if n, _ := homeStore.Usage().PendingUsage(ctx); n != 0 {
		t.Fatalf("home outbox %d", n)
	}
}

func TestOutboxUsageKeepsRowsOnError(t *testing.T) {
	ctx := context.Background()
	homeStore, member := openEvents(t), openEvents(t)
	good := serveEventsAs(t, homeStore, daemonCaller)
	fail := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, good.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	h := &fakeHome{base: srv.URL, token: "tok"}
	o := server.NewEventOutbox(member, h, nil, nil)
	member.Usage().AppendUsage(ctx, []usage.TokenUsage{urow("claude:m1", rowT0), urow("claude:m2", rowT0)})
	if _, err := o.Flush(ctx); err == nil {
		t.Fatal("no error on a 500")
	}
	if n, _ := member.Usage().PendingUsage(ctx); n != 2 {
		t.Fatalf("pending %d", n)
	}
	h.base, fail = good.URL, false
	if n, err := o.Flush(ctx); n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := member.Usage().PendingUsage(ctx); n != 0 {
		t.Fatalf("pending %d", n)
	}
}

func TestOutboxFlushSendsSpans(t *testing.T) {
	ctx := context.Background()
	homeStore, member := openEvents(t), openEvents(t)
	var order []string
	inner := serveEventsAs(t, homeStore, daemonCaller)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		order = append(order, r.URL.Path)
		http.Redirect(w, r, inner.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	o := server.NewEventOutbox(member, &fakeHome{base: srv.URL, token: "tok"}, nil, nil)
	member.Usage().AppendSpans(ctx, []usage.AgentSpan{srow("claude:t1", 0, time.Second), srow("claude:t2", time.Second, 2*time.Second)})
	member.Usage().AppendUsage(ctx, []usage.TokenUsage{urow("claude:m1", rowT0)})
	member.Append(ctx, []event.Draft{hookDraft("hook:1", "turn.ended", "X-1")})
	n, err := o.Flush(ctx)
	if n != 4 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if strings.Join(order, " ") != "/v1/events /v1/usage/rows /v1/spans/rows" {
		t.Fatalf("order %v", order)
	}
	if p, _ := member.Usage().PendingSpans(ctx); p != 0 {
		t.Fatalf("pending %d", p)
	}
	page, _ := homeStore.Usage().SpansTail(ctx, 0, 0)
	if spanIDs(page.Rows) != "claude:t1,claude:t2" {
		t.Fatalf("%+v", page)
	}
	if n, _ := homeStore.Usage().PendingSpans(ctx); n != 0 {
		t.Fatalf("home outbox %d", n)
	}
}

func TestOutboxSpansKeepRowsOnError(t *testing.T) {
	ctx := context.Background()
	homeStore, member := openEvents(t), openEvents(t)
	good := serveEventsAs(t, homeStore, daemonCaller)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	h := &fakeHome{base: srv.URL, token: "tok"}
	o := server.NewEventOutbox(member, h, nil, nil)
	member.Usage().AppendSpans(ctx, []usage.AgentSpan{srow("claude:t1", 0, time.Second), srow("claude:t2", 0, time.Second)})
	if _, err := o.Flush(ctx); err == nil {
		t.Fatal("no error on a 500")
	}
	if n, _ := member.Usage().PendingSpans(ctx); n != 2 {
		t.Fatalf("pending %d", n)
	}
	h.base = good.URL
	if n, err := o.Flush(ctx); n != 2 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := member.Usage().PendingSpans(ctx); n != 0 {
		t.Fatalf("pending %d", n)
	}
	// On home the flush clears the outbox.
	member.Usage().AppendSpans(ctx, []usage.AgentSpan{srow("claude:t3", 0, time.Second)})
	h.self = true
	if _, err := o.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := member.Usage().PendingSpans(ctx); n != 0 {
		t.Fatalf("home kept %d", n)
	}
}
