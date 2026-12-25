package server_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/server"
)

// traceRows stands in for the event log.
type traceRows []event.Row

func (rows *traceRows) ByTrace(_ context.Context, prefix string, _ int) ([]event.Row, error) {
	var out []event.Row
	for _, r := range *rows {
		if strings.HasPrefix(r.Trace, prefix) {
			out = append(out, r)
		}
	}
	return out, nil
}

func TestLogRoutes(t *testing.T) {
	var stderr strings.Builder
	book := obs.NewBook(&stderr, &slog.LevelVar{})
	dir := t.TempDir()
	t.Cleanup(book.Close)
	if err := book.Keep(dir); err != nil {
		t.Fatal(err)
	}
	saved := ""
	rows := &traceRows{}
	mux := http.NewServeMux()
	routes := server.LogRoutes(book, false, func(level string) error { saved = level; return nil })
	for _, r := range append(routes, server.TraceRoute(book, rows)) {
		// The log holds texts of the user.
		if r.Access != server.LoopbackOnly {
			t.Error(r.Pattern, r.Access)
		}
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	call := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	page := func(query string) server.LogsPage {
		t.Helper()
		code, body := call(http.MethodGet, "/v1/logs"+query, "")
		var p server.LogsPage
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

	// A trace has its events, log lines and web reports in the order of time. A web report has the time of the page.
	const other = "4bf92f0000000000000000000000000a"
	start := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	draft := event.Row{Kind: "session.started", Trace: trace}
	first, private, older := draft, draft, draft
	first.ID, first.At, first.Summary, first.Item = "github:run/1", start, "Test failed", "OVERSIRE-12"
	private.ID, private.At, private.Summary, private.Private, private.Cause = "claude:turn/1", start.Add(2*time.Minute), "my secret plan", true, "github:run/1"
	older.ID, older.At, older.Trace = "github:run/0", start.Add(-time.Minute), other
	*rows = traceRows{first, private, older}
	slog.New(book).Info("web", "source", "web", "kind", "render", "err", "rows is undefined", "trace", trace,
		"at", start.Add(time.Minute).Format(time.RFC3339Nano))
	trail := func(prefix string) server.TracePage {
		t.Helper()
		code, body := call(http.MethodGet, "/v1/traces/"+prefix, "")
		var p server.TracePage
		if code != http.StatusOK || json.Unmarshal([]byte(body), &p) != nil {
			t.Fatal(code, body)
		}
		return p
	}
	got := trail("4bf92f")
	var text []string
	for _, r := range got.Rows {
		text = append(text, r.Signal+" "+r.Source+" "+r.Text+" "+r.Item+r.Cause)
	}
	want := []string{
		"event github session.started: Test failed OVERSIRE-12",
		"web web web render rows is undefined ",
		"event claude session.started github:run/1",
		"log poll traced ",
	}
	if got.Trace != trace || !slices.Equal(got.Others, []string{other}) || !slices.Equal(text, want) {
		t.Fatalf("%s %v %q", got.Trace, got.Others, text)
	}
	if none := trail("aaaaaa"); none.Trace != "" || len(none.Rows) != 0 {
		t.Fatalf("%+v", none)
	}
	if code, _ := call(http.MethodGet, "/v1/traces/4bf92", ""); code != http.StatusBadRequest {
		t.Fatal(code)
	}

	if code, _ := call(http.MethodDelete, "/v1/logs", ""); code != http.StatusOK || len(page("").Lines) != 0 {
		t.Fatal(code)
	}
}
