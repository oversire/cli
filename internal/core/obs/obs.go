// Package obs carries the trace of a piece of work, writes one log line for each unit of work and keeps the log of the
// daemon.
package obs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// EnvTrace gives the trace to a child process. It is not TRACEPARENT, because a vendor tool could send that to the
// internet.
const EnvTrace = "OVERSIRE_TRACE"

const header = "Traceparent"

type (
	traceKey  struct{}
	loggerKey struct{}
	workKey   struct{}
)

// NewTrace gives 32 hex characters: the trace-id of a traceparent header.
func NewTrace() string { return random(16) }

func random(n int) string {
	b := make([]byte, n)
	rand.Read(b) // crypto/rand.Read never fails
	return hex.EncodeToString(b)
}

func valid(trace string) bool {
	return len(trace) == 32 && strings.Trim(trace, "0123456789abcdef") == "" && strings.Trim(trace, "0") != ""
}

// WithTrace sets the trace. An empty trace removes it, for example for rows of another machine.
func WithTrace(ctx context.Context, trace string) context.Context {
	return context.WithValue(ctx, traceKey{}, trace)
}

func Trace(ctx context.Context) string {
	t, _ := ctx.Value(traceKey{}).(string)
	return t
}

// EnvironTrace gives the trace that the parent process set, or a new one.
func EnvironTrace() string {
	if t := os.Getenv(EnvTrace); valid(t) {
		return t
	}
	return NewTrace()
}

// Inject sets the traceparent header, when ctx has a trace.
func Inject(ctx context.Context, h http.Header) {
	if t := Trace(ctx); valid(t) {
		h.Set(header, "00-"+t+"-"+random(8)+"-01")
	}
}

// Extract gives the trace of the traceparent header, or "" when it is not valid.
func Extract(h http.Header) string {
	p := strings.Split(h.Get(header), "-")
	if len(p) < 4 || len(p[0]) != 2 || p[0] == "ff" || !valid(p[1]) {
		return ""
	}
	return p[1]
}

// WithLogger sets the logger of the units that start with ctx. The default is slog.Default().
func WithLogger(ctx context.Context, log *slog.Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, log)
}

func logger(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(loggerKey{}).(*slog.Logger); ok && l != nil {
		return l
	}
	return slog.Default()
}

// Work is one unit of work. The methods of a nil Work do nothing.
type Work struct {
	ctx   context.Context //nolint:containedctx // the unit logs with the context that it started with
	start time.Time

	mu         sync.Mutex
	kind, name string
	attrs      []slog.Attr
	read, done bool
	level      *slog.Level
}

// Unit starts a unit of work, and a trace when ctx has none. The caller must call End.
func Unit(ctx context.Context, kind, name string) (context.Context, *Work) {
	if Trace(ctx) == "" {
		ctx = WithTrace(ctx, NewTrace())
	}
	w := &Work{ctx: ctx, start: time.Now(), kind: kind, name: name}
	return context.WithValue(ctx, workKey{}, w), w
}

// Current gives the innermost unit of ctx, or nil.
func Current(ctx context.Context) *Work {
	w, _ := ctx.Value(workKey{}).(*Work)
	return w
}

// Add adds facts to the line. A duration with a key that exists adds up, and shows as milliseconds. Another value
// replaces the old one.
func (w *Work) Add(attrs ...slog.Attr) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, a := range attrs {
		w.put(a)
	}
}

func (w *Work) put(a slog.Attr) {
	for i, old := range w.attrs {
		if old.Key != a.Key {
			continue
		}
		if a.Value.Kind() == slog.KindDuration && old.Value.Kind() == slog.KindDuration {
			a.Value = slog.DurationValue(old.Value.Duration() + a.Value.Duration())
		}
		w.attrs[i] = a
		return
	}
	w.attrs = append(w.attrs, a)
}

// Rename changes the kind and the name, when a deeper layer knows them better.
func (w *Work) Rename(kind, name string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.kind, w.name = kind, name
}

// Kind gives the kind of the unit, or "".
func (w *Work) Kind() string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.kind
}

// Read marks a unit that changes nothing. Its line is at debug when it works.
func (w *Work) Read() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.read = true
}

// Level sets the level of the line, also for a failure.
func (w *Work) Level(l slog.Level) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.level = &l
}

// End writes the line. A second call does nothing.
func (w *Work) End(err error) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return
	}
	w.done = true
	attrs := []slog.Attr{slog.String("name", w.name), slog.String("trace", Trace(w.ctx)), slog.Bool("ok", err == nil),
		slog.Int64("ms", time.Since(w.start).Milliseconds())}
	if err != nil {
		attrs = append(attrs, slog.String("err", err.Error()))
	}
	for _, a := range w.attrs {
		if a.Value.Kind() == slog.KindDuration {
			a.Value = slog.Int64Value(a.Value.Duration().Milliseconds())
		}
		attrs = append(attrs, a)
	}
	logger(w.ctx).LogAttrs(w.ctx, w.lineLevel(err), w.kind, attrs...)
}

func (w *Work) lineLevel(err error) slog.Level {
	switch {
	case w.level != nil:
		return *w.level
	case err != nil:
		return slog.LevelWarn
	case w.read:
		return slog.LevelDebug
	}
	return slog.LevelInfo
}
