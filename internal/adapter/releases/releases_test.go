package releases_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/releases"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// status answers each call with code and no body.
func status(code int) *http.Client {
	return &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: code, Body: http.NoBody}, nil
	})}
}

func TestGet(t *testing.T) {
	t.Parallel()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/headers":
			_, _ = io.WriteString(w, r.UserAgent()+" "+r.Header.Get("Cache-Control")+" "+r.Header.Get("Accept"))
		case "/moved":
			http.Redirect(w, r, "/headers", http.StatusFound)
		case "/large":
			_, _ = io.WriteString(w, strings.Repeat("a", 2049))
		case "/cut":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "a")
		}
	}))
	t.Cleanup(s.Close)
	for _, tc := range []struct {
		name, url, accept string
		client            *http.Client
		want, err         string
	}{
		{name: "the headers", url: s.URL + "/headers", accept: "a/b", want: "test/1 no-cache a/b"},
		{name: "a redirect", url: s.URL + "/moved", want: "test/1 no-cache "},
		{name: "an empty body", url: s.URL + "/empty"},
		{name: "a cut body", url: s.URL + "/cut", err: "unexpected EOF"},
		{name: "too large", url: s.URL + "/large", err: "The answer of 127.0.0.1 is larger than 2 KiB. OverSire installs nothing."},
		{name: "a status", url: "https://catalog.trebi.ai/x", client: status(404), err: "catalog.trebi.ai returned 404."},
		{name: "the GitHub rate limit", url: "https://api.github.com/x", client: status(403),
			err: "GitHub allows 60 calls in one hour without a login. Try again later."},
		{name: "a URL that is not valid", url: "::", err: `parse "::": missing protocol scheme`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := tc.client
			if c == nil {
				c = &http.Client{}
			}
			body, err := releases.New(c, "test/1").Get(t.Context(), tc.url, tc.accept, 2048)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if string(body) != tc.want || got != tc.err {
				t.Errorf("%q %q", body, got)
			}
		})
	}
}
