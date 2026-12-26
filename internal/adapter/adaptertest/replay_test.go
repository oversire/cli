package adaptertest_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/vendors"
)

func TestReplayMiss(t *testing.T) {
	r := adaptertest.NewReplay(t.TempDir(), nil, nil)
	req, _ := http.NewRequest(http.MethodGet, "https://vendor.test/a", nil)
	_, httpErr := r.Do(req)
	_, _, runErr := r.Run(context.Background(), "gh", []string{"api", "a"}, nil)
	if !errors.Is(httpErr, vendors.ErrTransport) || !errors.Is(runErr, vendors.ErrTransport) || len(r.Missing()) != 2 {
		t.Error(httpErr, runErr, r.Missing())
	}
}

// The nth equal call plays its own file, else the last one. The order of the JSON keys does not change the name.
func TestReplayRepeatedCalls(t *testing.T) {
	answers := adaptertest.NewAnswers()
	answers.On(http.MethodPost, "https://vendor.test/a", adaptertest.Answer{Body: "one"}, adaptertest.Answer{Status: 404, Body: "two"})
	dir := t.TempDir()
	call := func(r *adaptertest.Replay, body string) string {
		req, _ := http.NewRequest(http.MethodPost, "https://vendor.test/a", strings.NewReader(body))
		resp, err := r.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		return string(data)
	}
	t.Setenv("OVERSIRE_RECORD", "1")
	rec := adaptertest.NewReplay(dir, answers, nil)
	call(rec, `{"a":1,"b":2}`)
	call(rec, `{"a":1,"b":2}`)
	t.Setenv("OVERSIRE_RECORD", "")
	play := adaptertest.NewReplay(dir, nil, nil)
	got := []string{call(play, `{"b":2,"a":1}`), call(play, `{"a":1,"b":2}`), call(play, `{"a":1,"b":2}`)}
	if strings.Join(got, " ") != "one two two" {
		t.Error(got)
	}
	if n := len(answers.Requests()); n != 2 {
		t.Error(n)
	}
}

// testdata holds a copy of a fixture that the Swift recorder wrote.
func TestReplaySwiftFixture(t *testing.T) {
	r := adaptertest.NewReplay("testdata", nil, nil)
	stdout, _, err := r.Run(context.Background(), "/opt/homebrew/bin/gh", []string{"api", "-i", "-X", "GET", "repos/acme/app/collaborators?per_page=100"}, nil)
	if err != nil || !strings.HasPrefix(string(stdout), "HTTP/2.0 200 OK") {
		t.Error(err, r.Missing())
	}
}
