package logbook_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/eventlog"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/logbook"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/wire"
)

type answerBrowser struct{}

func (answerBrowser) Verify(token string) (server.Caller, bool) {
	return server.Caller{DeviceID: "web1", Access: wire.WebAnswer}, token == "t"
}

func TestLogRoutes(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	off := false
	info := func() wire.DaemonInfo { return wire.DaemonInfo{Machine: "mbp", Contract: wire.DaemonContract} }
	events := eventlog.New(1)
	srv := server.NewServer(config.ServeConfig{Port: port, Tailscale: &off}, info, nil, events, sessions.NewBook("mbp", "", events, nil), nil)
	srv.Log = slog.New(slog.DiscardHandler)
	srv.Names, srv.Browsers = func() []string { return []string{"mbp"} }, answerBrowser{}

	var stderr strings.Builder
	book := logbook.New(&stderr, &slog.LevelVar{})
	dir := t.TempDir()
	t.Cleanup(book.Close)
	if err := book.Keep(dir); err != nil {
		t.Fatal(err)
	}
	saved := ""
	srv.Handle(book.Routes(false, func(level string) error { saved = level; return nil })...)
	done := make(chan struct{})
	go func() { _ = srv.Run(t.Context()); close(done) }()
	t.Cleanup(func() { <-done })

	call := func(method, path, body string) (int, string) {
		t.Helper()
		var resp *http.Response
		for range 100 {
			req, _ := http.NewRequest(method, "http://"+ln.Addr().String()+path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if resp, err = http.DefaultClient.Do(req); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	page := func(query string) wire.LogsPage {
		t.Helper()
		code, body := call(http.MethodGet, "/v1/logs"+query, "")
		var p wire.LogsPage
		if code != http.StatusOK || json.Unmarshal([]byte(body), &p) != nil {
			t.Fatal(code, body)
		}
		return p
	}

	log := slog.New(book).With("password", "hunter2").WithGroup("call")
	log.Info("push with ghp_0123456789abcdefghij0123456789abcdef failed", "authorization", "Bearer abc.def.ghi",
		"url", "https://acme:s3cret@example.com/x?code=ABCD1234", "tries", 3)
	log.Debug("not written")

	file, err := os.ReadFile(filepath.Join(dir, "daemon.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	p := page("")
	answer, _ := json.Marshal(p)
	for name, text := range map[string]string{"file": string(file), "answer": string(answer), "stderr": stderr.String()} {
		for _, secret := range []string{"ghp_0123", "hunter2", "abc.def", "s3cret", "ABCD1234", "not written"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s has %q: %s", name, secret, text)
			}
		}
	}
	if len(p.Lines) != 1 || p.Level != "info" || p.Lines[0].Attrs["call.tries"] != "3" || !strings.Contains(p.Lines[0].Message, "failed") {
		t.Fatalf("%+v", p)
	}
	if st, err := os.Stat(filepath.Join(dir, "daemon.jsonl")); err != nil || st.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatal(st.Mode(), err)
	}

	if code, body := call(http.MethodPut, "/v1/logs/settings", `{"level":"debug"}`); code != http.StatusOK || saved != "debug" {
		t.Fatal(code, body, saved)
	}
	log.Debug("now written")
	for query, want := range map[string]int{"": 2, "?level=info": 1, "?q=NOW": 1, "?q=tries%3D3": 1, "?limit=1": 1, "?before=2000-01-01T00:00:00Z": 0} {
		if got := page(query); len(got.Lines) != want {
			t.Errorf("%q: %+v", query, got)
		}
	}
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	// The trace of the context goes into the line.
	slog.New(book).InfoContext(obs.WithTrace(t.Context(), trace), "traced", "source", "poll", "token", "hunter2")
	for query, want := range map[string]int{"?source=poll": 1, "?source=pol": 0, "?trace=4bf92f": 1, "?trace=" + trace: 1, "?trace=aaaaaa": 0} {
		got := page(query).Lines
		if len(got) != want || want == 1 && (got[0].Attrs["trace"] != trace || got[0].Attrs["token"] == "hunter2") {
			t.Errorf("%q: %+v", query, got)
		}
	}
	for _, bad := range []string{"?level=loud", "?limit=0", "?before=yesterday", "?trace=4bf92", "?trace=4BF92F"} {
		if code, _ := call(http.MethodGet, "/v1/logs"+bad, ""); code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, code)
		}
	}

	// A browser with the level "Read and answer" does not read the log.
	r := httptest.NewRequest(http.MethodGet, "http://mbp:7443/v1/logs", nil)
	r.Header.Set("X-Forwarded-For", "100.64.0.2")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set(server.CSRFHeader, "1")
	r.Header.Set("Cookie", "__Secure-oversire_"+strconv.Itoa(port)+"=t")
	w := httptest.NewRecorder()
	srv.Proxied().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "read and answer") {
		t.Fatal(w.Code, w.Body)
	}

	if code, _ := call(http.MethodDelete, "/v1/logs", ""); code != http.StatusOK || len(page("").Lines) != 0 {
		t.Fatal(code)
	}
}
