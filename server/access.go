package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/obs"
)

// RequestID is the header that the app sends on each request. The app log and the daemon log both show it.
const RequestID = "X-Request-Id"

// slowRequest is the time after which the line of a request has the fact slow (OVERSIRE-427).
const slowRequest = time.Second

// accessLog writes one line for each request: the method, the path, the status, the time, the caller, the request id
// and the trace. A failure has the error text. A read that works and a routine write are at level debug. No headers,
// bodies or query.
func (s *Server) accessLog(via string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		facts := []slog.Attr{slog.String("method", r.Method), slog.String("path", r.URL.Path), slog.String("via", via)}
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && via != "loopback" {
			facts = append(facts, slog.String("remote", host))
		}
		if id := r.Header.Get(RequestID); id != "" {
			w.Header().Set(RequestID, id)
			facts = append(facts, slog.String("id", id))
		}
		ctx := obs.WithLogger(obs.WithTrace(r.Context(), obs.Extract(r.Header)), s.Log)
		ctx, line := obs.Unit(ctx, "request", r.Method+" "+r.URL.Path)
		line.Add(facts...)
		n := &note{caller: via}
		socket := func(msg string) {
			s.Log.LogAttrs(ctx, slog.LevelInfo, msg, append(slices.Clip(facts), slog.String("caller", n.caller),
				slog.String("trace", obs.Trace(ctx)), slog.Int64("ms", time.Since(start).Milliseconds()))...)
		}
		rec := &recorder{ResponseWriter: w, onHijack: func() { socket("websocket open") }}
		next.ServeHTTP(rec, r.WithContext(context.WithValue(ctx, noteKey{}, n)))

		if rec.hijacked {
			socket("websocket close")
			return
		}
		code := rec.code()
		line.Add(slog.String("caller", n.caller), slog.Int("bytes", rec.bytes))
		// An action that answers has its own status in the line.
		if line.Kind() != "op" || code != http.StatusOK {
			line.Add(slog.Int("status", code))
		}
		if time.Since(start) >= slowRequest && !stream(r.URL.Path) {
			line.Add(slog.Bool("slow", true))
		}
		var failed error
		switch {
		case code == http.StatusConflict && strings.HasPrefix(r.URL.Path, "/v1/leases/"):
			// The lease has another holder. The renew of the other app gets this answer every 30 s.
			line.Read()
		case code >= 400:
			failed = errors.New(rec.errText())
			if code >= 500 {
				line.Level(slog.LevelError)
			}
		case !writes(r.Method) || routine(r.URL.Path):
			line.Read()
		}
		line.End(failed)
	})
}

// MarkRead marks the work of ctx as a read for the log: it changes nothing.
func MarkRead(ctx context.Context) { obs.Current(ctx).Read() }

// routine tells a write that comes many times a minute: an agent hook, an event ack, a lease renew or a report of
// a page.
func routine(path string) bool {
	return path == "/v1/ack" || path == "/v1/web-reports" || strings.HasPrefix(path, "/v1/hooks/") || strings.HasPrefix(path, "/v1/leases/")
}

// stream tells a request that stays open by design: the live view of a session.
func stream(path string) bool { return strings.HasSuffix(path, "/stream") }

// note carries the caller from the access rule back to the access log.
type note struct{ caller string }

type noteKey struct{}

func setCaller(ctx context.Context, name string) {
	if n, ok := ctx.Value(noteKey{}).(*note); ok && name != "" {
		n.caller = name
	}
}

// recorder keeps the status, the size and the start of an error body. A WebSocket can still take the connection.
type recorder struct {
	http.ResponseWriter
	status   int
	bytes    int
	body     []byte
	hijacked bool
	onHijack func()
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.status >= 400 && len(r.body) < 1024 {
		r.body = append(r.body, b[:min(len(b), 1024-len(r.body))]...)
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("server: the connection cannot be hijacked")
	}
	r.hijacked = true
	r.onHijack()
	return h.Hijack()
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) code() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}

// errText is the error of a JSON error body, else the start of the body.
func (r *recorder) errText() string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(r.body, &e) == nil && e.Error != "" {
		return e.Error
	}
	t := strings.Join(strings.Fields(string(r.body)), " ")
	if len(t) > 300 {
		t = t[:299] + "…"
	}
	return t
}
