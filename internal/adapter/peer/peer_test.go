package peer_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/app"
)

func TestDo(t *testing.T) {
	t.Parallel()
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" || r.URL.Path != "/v1/x" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("answer") {
		case "empty":
			return
		case "none":
			w.WriteHeader(http.StatusNoContent)
			return
		case "cut":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"n":1}`)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"n":1}`)
			return
		}
		_, _ = io.Copy(w, r.Body)
	}))
	t.Cleanup(home.Close)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	type answer struct{ N int }
	for _, tc := range []struct {
		name, method, url string
		in                any
		want              int // of the answer
		code              int // of the RemoteError
		down, bad, unsent bool
	}{
		{name: "a read", method: http.MethodGet, url: home.URL + "/v1/x", want: 1},
		{name: "a body", method: http.MethodPost, url: home.URL + "/v1/x", in: answer{N: 2}, want: 2},
		{name: "no route", method: http.MethodGet, url: home.URL + "/v1/y", code: http.StatusNotFound},
		{name: "no answer", method: http.MethodGet, url: gone.URL, down: true},
		{name: "empty", method: http.MethodGet, url: home.URL + "/v1/x?answer=empty", bad: true},
		{name: "no content", method: http.MethodGet, url: home.URL + "/v1/x?answer=none"},
		{name: "cut", method: http.MethodGet, url: home.URL + "/v1/x?answer=cut", bad: true},
		{name: "a URL that is not valid", method: http.MethodGet, url: "http://[fe80::1%en0]:1/v1/x", unsent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out answer
			err := peer.New(http.DefaultClient).Do(t.Context(), tc.method, tc.url, "token", tc.in, &out)
			code := 0
			if remote, ok := errors.AsType[*app.RemoteError](err); ok {
				code = remote.Code
			}
			failed := tc.code != 0 || tc.down || tc.bad || tc.unsent
			if out.N != tc.want || code != tc.code || errors.Is(err, app.ErrDown) != tc.down ||
				errors.Is(err, app.ErrBadAnswer) != tc.bad || (err != nil) != failed {
				t.Errorf("%+v %v", out, err)
			}
		})
	}
}
