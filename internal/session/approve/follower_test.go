package approve_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/approve"
)

type fakeHome struct {
	base, token string
	self        bool
}

func (h fakeHome) MirrorHome() (string, string, bool) { return h.base, h.token, h.self }

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

// follower gives a follower of home over the HTTP adapter, with its store and its file.
func follower(t *testing.T, home fakeHome) (*approve.Follower, *approve.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "approvals.json")
	st := approve.NewStore(path, nil)
	return approve.NewFollower(home, st, peer.NewForwarded(&http.Client{Timeout: 10 * time.Second}), quiet()), st, path
}

func TestPullCopiesHome(t *testing.T) {
	at := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	home := session.DefaultApprovalSettings()
	home.Revision, home.UpdatedAt, home.UpdatedBy, home.AutoApprove = 5, &at, "app@mini", true
	var auth, fwd string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/approvals/settings" {
			http.NotFound(w, r)
			return
		}
		auth, fwd = r.Header.Get("Authorization"), r.Header.Get(app.ForwardedHeader)
		_ = json.NewEncoder(w).Encode(home) // the Pull fails on a cut answer
	}))
	defer srv.Close()
	f, _, path := follower(t, fakeHome{base: srv.URL, token: "tok"})
	if err := f.Pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := approve.Load(path)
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
	f, _, _ := follower(t, fakeHome{base: srv.URL, self: true})
	if err := f.Pull(context.Background()); err != nil || calls.Load() != 0 {
		t.Fatalf("err %v, calls %d", err, calls.Load())
	}
}

// The texts of the errors go to the log.
func TestPullKeepsCopyWhenHomeFails(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	for _, c := range []struct {
		name string
		home http.HandlerFunc // nil: home is down
		want string           // the start of the error
	}{
		{"home is down", nil, `Get "`},
		{"an error answer", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusConflict) }, "home answered 409 Conflict"},
		{"an empty body", func(http.ResponseWriter, *http.Request) {}, "the settings of home are not valid: unexpected end of JSON input"},
		{"a cut body", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"revision":9`)
		}, "the settings of home are not valid: unexpected end of JSON input"},
		{"bad settings", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"revision":9}`) }, "the settings are not valid: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := down.URL
			if c.home != nil {
				srv := httptest.NewServer(c.home)
				defer srv.Close()
				base = srv.URL
			}
			f, st, path := follower(t, fakeHome{base: base, token: "t"})
			kept := session.DefaultApprovalSettings()
			kept.Revision, kept.AutoApprove = 3, true
			if _, err := st.Copy(kept); err != nil {
				t.Fatal(err)
			}
			err := f.Pull(context.Background())
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			if got, err := approve.Load(path); err != nil || got.Revision != 3 || !got.AutoApprove {
				t.Fatalf("copy lost: %+v, %v", got, err)
			}
		})
	}
}
