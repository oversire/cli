package verify

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/wire"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestOutboxSendsPendingWhenHomeIsBack(t *testing.T) {
	ctx := context.Background()
	home, _ := testLedger(t)
	srv := serve(t, NewLedgerRoutes(home, ci.NewForward(&fakeGroup{self: "mbp", home: "mbp"}, http.DefaultClient), func() string { return "mbp" }, nil).Routes())
	member, _ := testLedger(t)
	g := &fakeGroup{self: "mba", home: "mbp", homeBase: srv.URL, homeToken: "tok-mba"}
	for _, id := range []string{"a", "b"} {
		r := run(id, "k"+id, wire.VerifyPassed, t0)
		r.Machine, r.Requester = "mba", "mba"
		if err := member.Add(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	o := NewOutbox(member, NewHomeClient(g, "", http.DefaultClient), quiet)
	n, err := o.Flush(ctx)
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if p, _ := member.Pending(ctx, 10); len(p) != 0 {
		t.Fatalf("%d pending", len(p))
	}
	for _, id := range []string{"a", "b"} {
		if _, err := home.Get(ctx, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
}

func TestOutboxKeepsRecordsWhileHomeIsDown(t *testing.T) {
	ctx := context.Background()
	dead := httptest.NewServer(http.NotFoundHandler())
	base := dead.URL
	dead.Close()
	member, _ := testLedger(t)
	member.Add(ctx, run("a", "k", wire.VerifyPassed, t0))
	o := NewOutbox(member, NewHomeClient(&fakeGroup{self: "mba", home: "mbp", homeBase: base}, "", http.DefaultClient), quiet)
	if n, err := o.Flush(ctx); err == nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	if p, _ := member.Pending(ctx, 10); len(p) != 1 {
		t.Fatalf("%d pending", len(p))
	}
}

func TestOutboxDoesNothingOnHome(t *testing.T) {
	l, _ := testLedger(t)
	l.Add(context.Background(), run("a", "k", wire.VerifyPassed, t0))
	o := NewOutbox(l, NewHomeClient(&fakeGroup{self: "mbp", home: "mbp"}, "http://127.0.0.1:1", http.DefaultClient), quiet)
	if n, err := o.Flush(context.Background()); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

func TestOutboxBackoff(t *testing.T) {
	o := NewOutbox(nil, nil, quiet)
	var got []time.Duration
	for range 8 {
		got = append(got, o.step(io.EOF))
	}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, 64 * time.Second, 128 * time.Second, 256 * time.Second}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%v", got)
		}
	}
	if d := o.step(io.EOF); d != outboxMax {
		t.Fatalf("%v", d)
	}
	if d := o.step(io.EOF); d != outboxMax {
		t.Fatalf("%v", d)
	}
	if d := o.step(nil); d != outboxIdle {
		t.Fatalf("%v", d)
	}
	if d := o.step(io.EOF); d != outboxMin {
		t.Fatalf("the backoff did not reset: %v", d)
	}
}
