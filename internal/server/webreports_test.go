package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWebReports(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	pattern := func(method, path string) string {
		if path == "/v1/items/X-1" {
			return method + " /v1/items/{key}"
		}
		return ""
	}
	book := NewReportBook(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), pattern,
		func() time.Time { return now })
	lines := func() (out []map[string]any) {
		for d := json.NewDecoder(&buf); d.More(); {
			var line map[string]any
			if err := d.Decode(&line); err != nil {
				t.Fatal(err)
			}
			out = append(out, line)
		}
		return out
	}
	add := func(from string, reports ...WebReport) error {
		return book.Add(t.Context(), from, WebReports{Tab: "t1", Reports: reports})
	}

	for kind, level := range map[string]string{"render": "ERROR", "error": "ERROR", "promise": "ERROR", "call": "WARN", "network": "INFO", "preload": "INFO"} {
		if err := add("levels", WebReport{Kind: kind, Message: "m"}); err != nil {
			t.Fatal(err)
		}
		l := lines()[0]
		if l["level"] != level || l["msg"] != "web" || l["source"] != "web" || l["count"] != 1.0 {
			t.Errorf("%s: %v", kind, l)
		}
	}

	steps := []string{"go item/:key", "GET /v1/items/X-1 200", "POST /v1/secret/abc 403", "BREW /v1/pot 418", strings.Repeat("s", 300)}
	for i := range 20 {
		steps = append(steps, fmt.Sprintf("event k%d", i))
	}
	long := WebReport{Kind: "call", Message: strings.Repeat("é", 600), Stack: strings.Repeat("s", 5000), Trace: "abc", Count: 3, Status: 500,
		Call: "GET /v1/items/X-1", Before: slices.Clone(steps[:5])}
	if err := add("long", long, WebReport{Kind: "call", Message: "m", Call: "GET /v1/nope/1", Before: steps}); err != nil {
		t.Fatal(err)
	}
	got := lines()
	first := got[0]
	if first["err"] != strings.Repeat("é", 500) || len(first["stack"].(string)) != 4000 || first["trace"] != "abc" || first["count"] != 3.0 ||
		first["call"] != "GET /v1/items/{key}" {
		t.Errorf("cut: %v", first)
	}
	want := "go item/:key; GET /v1/items/{key} 200; POST unknown 403; unknown 418; " + strings.Repeat("s", 200)
	if first["before"] != want {
		t.Errorf("steps: %q", first["before"])
	}
	if before := got[1]["before"].(string); got[1]["call"] != "GET unknown" || !strings.HasPrefix(before, "event k0;") || !strings.HasSuffix(before, "event k19") {
		t.Errorf("unknown path or the newest steps: %v", got[1])
	}

	if err := add("bad", WebReport{Kind: "boom"}); !errors.Is(err, ErrBadReport) {
		t.Error(err)
	}
	if err := add("bad", make([]WebReport, 21)...); !errors.Is(err, ErrBadReport) {
		t.Error(err)
	}

	batch := slices.Repeat([]WebReport{{Kind: "network", Message: "m"}}, 20)
	for range 3 {
		if err := add("fast", batch...); err != nil {
			t.Fatal(err)
		}
	}
	lines()
	for range 2 {
		if err := add("fast", batch[0]); !errors.Is(err, ErrTooMany) {
			t.Fatal(err)
		}
	}
	if l := lines(); len(l) != 1 || l[0]["refused"] != 1.0 || l[0]["level"] != "WARN" {
		t.Errorf("one line for a minute: %v", l)
	}
	if err := add("slow", batch[0]); err != nil {
		t.Error("a different browser:", err)
	}
	now = now.Add(time.Minute)
	lines()
	if err := book.Add(t.Context(), "fast", WebReports{Refused: 2, Dropped: 5}); err != nil {
		t.Fatal(err)
	}
	if l := lines(); len(l) != 1 || l[0]["level"] != "DEBUG" || l[0]["refused"] != 2.0 || l[0]["dropped"] != 5.0 {
		t.Errorf("counts: %v", l)
	}
	for range 3 {
		if err := add("fast", batch...); err != nil {
			t.Fatal("a new minute:", err)
		}
	}
}
