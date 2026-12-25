package obs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/obs"
)

func TestUnit(t *testing.T) {
	t.Parallel()
	bad := errors.New("no answer")
	for _, c := range []struct {
		name  string
		work  func(w *obs.Work)
		err   error
		level string
	}{
		{"a success", func(*obs.Work) {}, nil, "INFO"},
		{"a read", (*obs.Work).Read, nil, "DEBUG"},
		{"a failed read", (*obs.Work).Read, bad, "WARN"},
		{"a set level wins", func(w *obs.Work) { w.Level(slog.LevelError) }, bad, "ERROR"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
			ctx, w := obs.Unit(obs.WithLogger(context.Background(), log), "request", "GET /v1/items")
			c.work(w)
			obs.Current(ctx).Add(slog.Duration("db_ms", 20*time.Millisecond), slog.Int("status", 100))
			w.Add(slog.Duration("db_ms", 15*time.Millisecond), slog.Int("status", 200))
			w.End(c.err)
			w.End(errors.New("a second end"))
			var line map[string]any
			if err := json.Unmarshal(out.Bytes(), &line); err != nil {
				t.Fatalf("not one line: %s", out.String())
			}
			if line["level"] != c.level || line["msg"] != "request" || line["trace"] != obs.Trace(ctx) ||
				line["ok"] != (c.err == nil) || line["db_ms"] != 35.0 || line["status"] != 200.0 {
				t.Errorf("line: %s", out.String())
			}
		})
	}
	none := obs.Current(context.Background())
	none.Add(slog.Int("a", 1))
	none.Rename("op", "x")
	none.Read()
	none.Level(slog.LevelInfo)
	none.End(nil)
}

func TestTraceHeader(t *testing.T) {
	t.Parallel()
	h := http.Header{}
	ctx := obs.WithTrace(context.Background(), obs.NewTrace())
	obs.Inject(ctx, h)
	if got := obs.Extract(h); got != obs.Trace(ctx) || len(got) != 32 {
		t.Errorf("trace %q, want %q", got, obs.Trace(ctx))
	}
	const id = "4bf92f3577b34da6a3ce929d0e0e4736"
	for value, want := range map[string]string{
		"00-" + id + "-00f067aa0ba902b7-01": id,
		"":                                  "",
		"00-" + id:                          "",
		"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01": "",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01": "",
		"ff-" + id + "-00f067aa0ba902b7-01":                       "",
	} {
		if got := obs.Extract(http.Header{"Traceparent": {value}}); got != want {
			t.Errorf("%q gives %q, want %q", value, got, want)
		}
	}
}
