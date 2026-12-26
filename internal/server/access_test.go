package server

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oversire/cli/internal/core/obs"
)

func logged(t *testing.T, h http.Handler, method, target string, header map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	s := &Server{Log: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	r := httptest.NewRequest(method, target, nil)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	s.accessLog("loopback", h).ServeHTTP(httptest.NewRecorder(), r)
	return buf.String()
}

func TestAccessLogAFailureHasTheErrorAndTheRequestID(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, http.StatusBadRequest, "wire: order needs id, runner and suggestion")
	})
	line := logged(t, h, "POST", "/v1/orders?token=querysecret", map[string]string{RequestID: "0a1b2c3d", "Authorization": "Bearer sekret"})
	for _, want := range []string{"level=WARN", "method=POST", "path=/v1/orders", "status=400", "id=0a1b2c3d", `err="wire: order needs id, runner and suggestion"`, "via=loopback"} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %q", want, line)
		}
	}
	if strings.Contains(line, "querysecret") || strings.Contains(line, "sekret") {
		t.Errorf("a query or a header in %q", line)
	}
}

func TestAccessLogLevels(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("{}")) })
	boom := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "orca: exit 1\nmore", http.StatusBadGateway)
	})
	held := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusConflict) })
	read := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { obs.Current(r.Context()).Read() })
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(slowRequest) })
	for _, c := range []struct {
		h              http.Handler
		method, target string
		level          string
	}{
		{ok, "GET", "/v1/sessions", "level=DEBUG"},
		{ok, "POST", "/v1/orders", "level=INFO"},
		{ok, "POST", "/v1/hooks/claude", "level=DEBUG"},
		{ok, "POST", "/v1/ack", "level=DEBUG"},
		{boom, "GET", "/v1/workspaces", "level=ERROR"},
		{held, "POST", "/v1/leases/automations", "level=DEBUG"},
		{held, "POST", "/v1/orders", "level=WARN"},
		{read, "POST", "/v1/artifacts/a1/feedback/wait", "level=DEBUG"}, // an action of the kind read and a wait
		{slow, "GET", "/v1/workspaces", "level=DEBUG"},
	} {
		line := logged(t, c.h, c.method, c.target, nil)
		if !strings.Contains(line, c.level) {
			t.Errorf("%s %s: want %s in %q", c.method, c.target, c.level, line)
		}
	}
	if line := logged(t, boom, "GET", "/v1/workspaces", nil); !strings.Contains(line, `err="orca: exit 1 more"`) {
		t.Errorf("no error text in %q", line)
	}
}

func TestAccessLogMarksASlowRequest(t *testing.T) {
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(slowRequest) })
	if line := logged(t, slow, "GET", "/v1/workspaces", nil); !strings.Contains(line, "slow=true") {
		t.Errorf("want slow in %q", line)
	}
	if line := logged(t, slow, "GET", "/v1/sessions/s1/stream", nil); strings.Contains(line, "slow=true") {
		t.Errorf("want no slow in %q", line)
	}
}

func TestAccessLogTrace(t *testing.T) {
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	for value, kept := range map[string]bool{"00-" + trace + "-00f067aa0ba902b7-01": true, "00-" + trace: false, "": false} {
		line := logged(t, ok, "GET", "/v1/sessions", map[string]string{"Traceparent": value})
		if strings.Contains(line, "trace="+trace) != kept || !regexp.MustCompile(`trace=[0-9a-f]{32} `).MatchString(line) {
			t.Errorf("%q: %q", value, line)
		}
	}
}

func TestAccessLogHasTheCallerOfTheAccessRule(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { setCaller(r.Context(), "mba") })
	if line := logged(t, h, "GET", "/v1/sessions", nil); !strings.Contains(line, "caller=mba") {
		t.Errorf("no caller in %q", line)
	}
}

func TestAccessLogAnswersTheRequestID(t *testing.T) {
	s := &Server{Log: slog.New(slog.DiscardHandler)}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/v1/health", nil)
	r.Header.Set(RequestID, "ff00ff00")
	s.accessLog("tailnet", http.NotFoundHandler()).ServeHTTP(w, r)
	if got := w.Header().Get(RequestID); got != "ff00ff00" {
		t.Errorf("got %q", got)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestAccessLogAWebSocketOpensAndCloses(t *testing.T) {
	f := newFixture(t, true)
	var buf syncBuf
	f.s.Log = slog.New(slog.NewTextHandler(&buf, nil))
	conn := dial(t, f.net.URL, http.Header{"Authorization": {"Bearer good"}, RequestID: {"abcd1234"}})
	waitClients(t, f.s, 1)
	conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(buf.String(), "websocket close") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	line := buf.String()
	for _, want := range []string{"msg=\"websocket open\"", "msg=\"websocket close\"", "via=tailnet", "path=/v1/connect", "id=abcd1234"} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %q", want, line)
		}
	}
	if strings.Contains(line, "caller=tailnet") {
		t.Errorf("no device name in %q", line)
	}
}
