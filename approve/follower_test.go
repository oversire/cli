package approve

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/wire"
)

type fakeHome struct {
	base, token string
	self        bool
}

func (h fakeHome) MirrorHome() (string, string, bool) { return h.base, h.token, h.self }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestPullCopiesHome(t *testing.T) {
	home := wire.DefaultApprovalSettings()
	home.Revision, home.UpdatedAt, home.UpdatedBy, home.AutoApprove = 5, &t0, "app@mini", true
	var auth, fwd string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/approvals/settings" {
			http.NotFound(w, r)
			return
		}
		auth, fwd = r.Header.Get("Authorization"), r.Header.Get(app.ForwardedHeader)
		json.NewEncoder(w).Encode(home)
	}))
	defer srv.Close()
	st, path := newStore(t)
	f := NewFollower(fakeHome{base: srv.URL, token: "tok"}, st, nil, quiet())
	if err := f.Pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got.Revision != 5 || !got.AutoApprove || got.UpdatedBy != "app@mini" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if auth != "Bearer tok" || fwd == "" {
		t.Fatalf("auth %q, forwarded %q", auth, fwd)
	}
}

func TestPullSkipsOnHome(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	st, _ := newStore(t)
	f := NewFollower(fakeHome{base: srv.URL, self: true}, st, nil, quiet())
	if err := f.Pull(context.Background()); err != nil || calls.Load() != 0 {
		t.Fatalf("err %v, calls %d", err, calls.Load())
	}
}

func TestPullKeepsCopyWhenHomeIsDown(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	st, path := newStore(t)
	kept := wire.DefaultApprovalSettings()
	kept.Revision, kept.AutoApprove = 3, true
	if _, err := st.Copy(kept); err != nil {
		t.Fatal(err)
	}
	f := NewFollower(fakeHome{base: base, token: "t"}, st, nil, quiet())
	if err := f.Pull(context.Background()); err == nil {
		t.Fatal("a pull of a closed home must fail")
	}
	if got, err := Load(path); err != nil || got.Revision != 3 || !got.AutoApprove {
		t.Fatalf("copy lost: %+v, %v", got, err)
	}
	// An error answer keeps the copy too.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusConflict) }))
	defer bad.Close()
	f = NewFollower(fakeHome{base: bad.URL, token: "t"}, st, nil, quiet())
	if err := f.Pull(context.Background()); err == nil {
		t.Fatal("a 409 must fail")
	}
	if got, _ := Load(path); got.Revision != 3 {
		t.Fatalf("copy lost: %+v", got)
	}
}
