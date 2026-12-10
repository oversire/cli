package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oversire/cli/wire"
)

const pushURL = "git@github.com:o/r.git"

// pushCLI gives a cli whose git knows the tree of each sha, and a daemon that answers covered with a.
func pushCLI(t *testing.T, stdin string, a wire.VerifyPushCheckAnswer) (*cli, *strings.Builder, *atomic.Int32) {
	t.Helper()
	c, _, _ := testCLI(t, stdin)
	errOut := &strings.Builder{}
	c.errOut, c.wd = errOut, t.TempDir()
	c.git = func(_ context.Context, _ string, args ...string) (string, error) {
		return "tree-" + strings.TrimSuffix(args[len(args)-1], "^{tree}"), nil
	}
	calls := &atomic.Int32{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/verify/covered", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("repo") != "o/r" || !strings.HasPrefix(r.URL.Query().Get("tree"), "tree-") {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(a)
	})
	mux.HandleFunc("GET /v1/verify/settings", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(wire.VerifyRepoSettings{Repo: "o/r", PushCheck: a.Mode, Jobs: []wire.VerifyJobCover{{Job: "lint", Commands: []string{"cli:make lint"}}}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
	return c, errOut, calls
}

const pushLine = "refs/heads/main 1111111111111111111111111111111111111111 refs/heads/main 2222222222222222222222222222222222222222\n"

func TestPushCheckCovered(t *testing.T) {
	c, errOut, calls := pushCLI(t, pushLine, wire.VerifyPushCheckAnswer{Mode: wire.PushCheckBlock, Covered: true})
	if err := c.verify(context.Background(), []string{"push-check", "origin", pushURL}); err != nil || errOut.Len() != 0 || calls.Load() != 1 {
		t.Fatalf("%v %q %d", err, errOut, calls.Load())
	}
}

func TestPushCheckWarn(t *testing.T) {
	c, errOut, _ := pushCLI(t, pushLine, wire.VerifyPushCheckAnswer{Mode: wire.PushCheckWarn, Missing: []string{"lint"}})
	if err := c.verify(context.Background(), []string{"push-check", "origin", pushURL}); err != nil {
		t.Fatal(err)
	}
	want := "OverSire Verify: no full pass for 1111111 (main) on this tree. Jobs with no pass: lint. Run: oversire verify --full -- make lint (in cli).\n"
	if errOut.String() != want {
		t.Fatalf("%q", errOut)
	}
}

func TestPushCheckBlock(t *testing.T) {
	c, errOut, _ := pushCLI(t, pushLine, wire.VerifyPushCheckAnswer{Mode: wire.PushCheckBlock})
	err := c.verify(context.Background(), []string{"push-check", "origin", pushURL})
	if vExit(t, err) != 1 || !strings.Contains(errOut.String(), "To push anyway: OVERSIRE_VERIFY=off git push, or git push --no-verify.") {
		t.Fatalf("%v %q", err, errOut)
	}
	if !strings.Contains(errOut.String(), "Run: oversire verify --full -- <command>.") {
		t.Fatalf("%q", errOut)
	}
}

func TestPushCheckNoDaemon(t *testing.T) {
	c, errOut, _ := pushCLI(t, pushLine, wire.VerifyPushCheckAnswer{})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	setDaemonPort(t, c, port)
	if err := c.verify(context.Background(), []string{"push-check", "origin", pushURL}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(errOut.String(), "\n") != 1 || !strings.Contains(errOut.String(), "does not answer") {
		t.Fatalf("%q", errOut)
	}
}

func TestPushCheckEscape(t *testing.T) {
	c, errOut, calls := pushCLI(t, pushLine, wire.VerifyPushCheckAnswer{Mode: wire.PushCheckBlock})
	c.getenv = func(k string) string {
		if k == "OVERSIRE_VERIFY" {
			return "off"
		}
		return ""
	}
	if err := c.verify(context.Background(), []string{"push-check", "origin", pushURL}); err != nil || calls.Load() != 0 || errOut.Len() != 0 {
		t.Fatalf("%v %d %q", err, calls.Load(), errOut)
	}
}

func TestPushCheckDeleteRef(t *testing.T) {
	del := "(delete) 0000000000000000000000000000000000000000 refs/heads/old 2222222222222222222222222222222222222222\n"
	c, errOut, calls := pushCLI(t, del, wire.VerifyPushCheckAnswer{Mode: wire.PushCheckBlock})
	if err := c.verify(context.Background(), []string{"push-check", "origin", pushURL}); err != nil || calls.Load() != 0 || errOut.Len() != 0 {
		t.Fatalf("%v %d %q", err, calls.Load(), errOut)
	}
}

func TestVerifyRepoCoverFlags(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var put wire.VerifyRepoSettings
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/verify/settings", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(wire.VerifyRepoSettings{Repo: r.URL.Query().Get("repo"), PushCheck: wire.PushCheckWarn, Jobs: []wire.VerifyJobCover{{Job: "old", Commands: []string{"make"}}}})
	})
	mux.HandleFunc("PUT /v1/verify/settings", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&put)
		_ = json.NewEncoder(w).Encode(put)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
	args := []string{"repo", "--repo", "o/r", "--cover", "test=go test ./...", "--cover", "lint=cli:make lint", "--uncover", "old", "--push-check", "block"}
	if err := c.verify(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if put.Repo != "o/r" || put.PushCheck != wire.PushCheckBlock || len(put.Jobs) != 2 ||
		put.Jobs[0].Job != "test" || put.Jobs[0].Commands[0] != "go test ./..." || put.Jobs[1].Commands[0] != "cli:make lint" {
		t.Fatalf("%+v", put)
	}
	if !strings.Contains(out.String(), "cover lint: cli:make lint") {
		t.Fatal(out.String())
	}
	if err := c.verify(context.Background(), []string{"repo", "--repo", "o/r", "--cover", "nocommand"}); vExit(t, err) != exitVerifyUsage {
		t.Fatal(err)
	}
}

func TestVerifyRepoPrepare(t *testing.T) {
	c, out, _ := testCLI(t, "")
	stored := wire.VerifyRepoSettings{PushCheck: wire.PushCheckWarn, Jobs: []wire.VerifyJobCover{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/verify/settings", func(w http.ResponseWriter, r *http.Request) {
		s := stored
		s.Repo = r.URL.Query().Get("repo")
		_ = json.NewEncoder(w).Encode(s)
	})
	mux.HandleFunc("PUT /v1/verify/settings", func(w http.ResponseWriter, r *http.Request) {
		stored = wire.VerifyRepoSettings{}
		_ = json.NewDecoder(r.Body).Decode(&stored)
		_ = json.NewEncoder(w).Encode(stored)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
	if err := c.verify(context.Background(), []string{"repo", "--repo", "o/r", "--prepare", "npm run build"}); err != nil {
		t.Fatal(err)
	}
	if stored.Prepare != "npm run build" || !strings.Contains(out.String(), "prepare npm run build") {
		t.Fatalf("%+v %q", stored, out.String())
	}
	// A change of another setting keeps the command.
	if err := c.verify(context.Background(), []string{"repo", "--repo", "o/r", "--push-check", "block"}); err != nil || stored.Prepare != "npm run build" {
		t.Fatalf("%v %+v", err, stored)
	}
	if err := c.verify(context.Background(), []string{"repo", "--repo", "o/r", "--prepare", "none"}); err != nil || stored.Prepare != "" {
		t.Fatalf("%v %+v", err, stored)
	}
	if err := c.verify(context.Background(), []string{"repo", "--repo", "o/r", "--prepare", " "}); vExit(t, err) != exitVerifyUsage {
		t.Fatal(err)
	}
}

func TestVerifyRepoLinks(t *testing.T) {
	c, out, _ := testCLI(t, "")
	stored := wire.VerifyRepoSettings{PushCheck: wire.PushCheckWarn, Jobs: []wire.VerifyJobCover{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/verify/settings", func(w http.ResponseWriter, r *http.Request) {
		s := stored
		s.Repo = r.URL.Query().Get("repo")
		_ = json.NewEncoder(w).Encode(s)
	})
	mux.HandleFunc("PUT /v1/verify/settings", func(w http.ResponseWriter, r *http.Request) {
		var s wire.VerifyRepoSettings
		_ = json.NewDecoder(r.Body).Decode(&s)
		for _, l := range s.Links {
			if l == "bad" {
				http.Error(w, `{"error":"The link \"bad\" is not owner/name or a path such as ../name."}`, http.StatusBadRequest)
				return
			}
		}
		stored = s
		_ = json.NewEncoder(w).Encode(stored)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
	run := func(args ...string) error {
		return c.verify(context.Background(), append([]string{"repo", "--repo", "o/r"}, args...))
	}
	if err := run("--link", "../oversire", "--link", "o/n"); err != nil || len(stored.Links) != 2 || stored.Links[0] != "../oversire" || stored.Links[1] != "o/n" {
		t.Fatalf("%v %+v", err, stored)
	}
	if !strings.Contains(out.String(), "links ../oversire, o/n") {
		t.Fatal(out.String())
	}
	if err := run("--push-check", "block"); err != nil || len(stored.Links) != 2 {
		t.Fatalf("%v %+v", err, stored)
	}
	if err := run("--link", "none"); err != nil || len(stored.Links) != 0 {
		t.Fatalf("%v %+v", err, stored)
	}
	if err := run("--link", "o/n", "--link", "none"); vExit(t, err) != exitVerifyUsage {
		t.Fatal(err)
	}
	stored.Links = []string{"o/keep"}
	if err := run("--link", "bad"); err == nil || !strings.Contains(err.Error(), "is not owner/name") || stored.Links[0] != "o/keep" {
		t.Fatalf("%v %+v", err, stored)
	}
}

func TestVerifyRepoPins(t *testing.T) {
	c, out, _ := testCLI(t, "")
	stored := wire.VerifyRepoSettings{PushCheck: wire.PushCheckWarn, Jobs: []wire.VerifyJobCover{}, Pins: []string{"node@20.1.0"}}
	puts := 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/verify/settings", func(w http.ResponseWriter, r *http.Request) {
		s := stored
		s.Repo = r.URL.Query().Get("repo")
		_ = json.NewEncoder(w).Encode(s)
	})
	mux.HandleFunc("PUT /v1/verify/settings", func(w http.ResponseWriter, r *http.Request) {
		puts++
		stored = wire.VerifyRepoSettings{}
		_ = json.NewDecoder(r.Body).Decode(&stored)
		_ = json.NewEncoder(w).Encode(stored)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
	run := func(args ...string) error {
		return c.verify(context.Background(), append([]string{"repo", "--repo", "o/r"}, args...))
	}
	if err := run(); err != nil || !strings.Contains(out.String(), "pins node@20.1.0") {
		t.Fatalf("%v %q", err, out.String())
	}
	out.Reset()
	if err := run("--pin", "golangci-lint@2.14.0", "--pin", "node@22.19.0"); err != nil || !slices.Equal(stored.Pins, []string{"golangci-lint@2.14.0", "node@22.19.0"}) {
		t.Fatalf("%v %+v", err, stored)
	}
	if !strings.Contains(out.String(), "pins golangci-lint@2.14.0, node@22.19.0") {
		t.Fatal(out.String())
	}
	if err := run("--unpin", "node"); err != nil || !slices.Equal(stored.Pins, []string{"golangci-lint@2.14.0"}) {
		t.Fatalf("%v %+v", err, stored)
	}
	if err := run("--pin", "none", "--pin", "x@1.2.3"); err != nil || !slices.Equal(stored.Pins, []string{"x@1.2.3"}) {
		t.Fatalf("%v %+v", err, stored)
	}
	if err := run("--pin", "none"); err != nil || stored.Pins != nil {
		t.Fatalf("%v %+v", err, stored)
	}
	puts = 0
	stored.Pins = []string{"node@20.1.0"}
	if err := run("--pin", "node@22"); vExit(t, err) != exitVerifyUsage || puts != 0 {
		t.Fatalf("%v puts %d", err, puts)
	}
}

func TestApplyPins(t *testing.T) {
	for name, tc := range map[string]struct {
		have, pins, unpins, want []string
	}{
		"add":             {nil, []string{"a@1.0.0"}, nil, []string{"a@1.0.0"}},
		"replace":         {[]string{"a@1.0.0"}, []string{"a@2.0.0"}, nil, []string{"a@2.0.0"}},
		"none":            {[]string{"a@1.0.0"}, []string{"none"}, nil, nil},
		"none then add":   {[]string{"a@1.0.0"}, []string{"none", "b@1.0.0"}, nil, []string{"b@1.0.0"}},
		"unpin":           {[]string{"a@1.0.0", "b@1.0.0"}, nil, []string{"a"}, []string{"b@1.0.0"}},
		"unpin unknown":   {[]string{"a@1.0.0"}, nil, []string{"z"}, []string{"a@1.0.0"}},
		"unpin after pin": {nil, []string{"a@1.0.0"}, []string{"a"}, nil},
		"sort":            {[]string{"z@1.0.0"}, []string{"m@1.0.0", "a@1.0.0"}, nil, []string{"a@1.0.0", "m@1.0.0", "z@1.0.0"}},
		"scoped name":     {nil, []string{"npm:@biomejs/biome@1.9.4"}, nil, []string{"npm:@biomejs/biome@1.9.4"}},
		"unpin scoped":    {[]string{"npm:@biomejs/biome@1.9.4"}, nil, []string{"npm:@biomejs/biome"}, nil},
	} {
		got, err := applyPins(tc.have, tc.pins, tc.unpins)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if _, err := applyPins(nil, []string{"node@22"}, nil); err == nil || !strings.Contains(err.Error(), "needs an exact version") {
		t.Fatal(err)
	}
}
