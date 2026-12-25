package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// The limits of the reports of the pages. A longer text is cut.
const (
	MaxReportBody    = 64 << 10 // the most bytes that a browser sends with keepalive
	maxReports       = 20       // of one call
	reportsPerMinute = 60       // of one browser
	maxMessage       = 500
	maxStack         = 4000
	maxSteps         = 20
	maxShort         = 200 // a step, and each other text
)

var (
	ErrBadReport = errors.New("the report is not valid")
	ErrTooMany   = errors.New("too many reports")
)

// WebReport is one failure of a page: the WebReport of web.json.
type WebReport struct {
	Kind    string    `json:"kind"`
	Part    string    `json:"part,omitempty"`
	Message string    `json:"message"`
	Stack   string    `json:"stack,omitempty"`
	Route   string    `json:"route,omitempty"` // the pattern of the page
	Trace   string    `json:"trace,omitempty"`
	Count   int       `json:"count"`
	Status  int       `json:"status,omitempty"`
	Call    string    `json:"call,omitempty"`   // "<METHOD> <path>"
	Before  []string  `json:"before,omitempty"` // the last steps, the newest last
	At      time.Time `json:"at"`
}

// WebReports is one call of a tab: the WebReports of web.json.
type WebReports struct {
	Tab     string      `json:"tab"`
	Build   string      `json:"build,omitempty"`
	Reports []WebReport `json:"reports"`
	Refused int         `json:"refused,omitempty"` // calls that the daemon refused
	Dropped int         `json:"dropped,omitempty"` // reports over the limit of the tab
}

// ReportBook writes the reports of the pages to the log of the daemon. The handler of the log masks the secrets.
type ReportBook struct {
	log     *slog.Logger
	pattern func(method, path string) string // the route of a call, or empty
	now     func() time.Time

	mu    sync.Mutex
	rates map[string]*reportRate
}

type reportRate struct {
	since   time.Time
	count   int
	refused int  // the reports that no line told yet
	told    bool // this minute has its line
}

// NewReportBook makes the book. pattern gives the route of a call, so that no ID of a path goes into the log.
func NewReportBook(log *slog.Logger, pattern func(method, path string) string, now func() time.Time) *ReportBook {
	return &ReportBook{log: log, pattern: pattern, now: now, rates: map[string]*reportRate{}}
}

// Add writes one line for each report of the browser from. Errors: ErrTooMany, ErrBadReport.
func (b *ReportBook) Add(ctx context.Context, from string, in WebReports) error {
	if len(in.Reports) > maxReports {
		return fmt.Errorf("%w: more than %d reports", ErrBadReport, maxReports)
	}
	for _, r := range in.Reports {
		if _, ok := reportLevel(r.Kind); !ok {
			return fmt.Errorf("%w: unknown kind", ErrBadReport)
		}
	}
	if !b.take(ctx, from, len(in.Reports)) {
		return ErrTooMany
	}
	for _, r := range in.Reports {
		level, _ := reportLevel(r.Kind)
		attrs := []slog.Attr{slog.String("source", "web"), slog.String("kind", r.Kind), slog.String("err", cut(r.Message, maxMessage)),
			slog.Int("count", max(r.Count, 1)), slog.String("from", from), slog.String("tab", cut(in.Tab, maxShort)), slog.String("at", r.At.UTC().Format(time.RFC3339Nano))}
		add := func(key, value string, limit int) {
			if value != "" {
				attrs = append(attrs, slog.String(key, cut(value, limit)))
			}
		}
		add("trace", r.Trace, 32)
		add("part", r.Part, maxShort)
		add("page", r.Route, maxShort)
		add("build", in.Build, maxShort)
		if r.Call != "" {
			add("call", b.route(r.Call), maxShort)
		}
		if r.Status != 0 {
			attrs = append(attrs, slog.Int("status", r.Status))
		}
		add("stack", r.Stack, maxStack)
		steps := slices.Clone(r.Before[max(0, len(r.Before)-maxSteps):])
		for i, s := range steps {
			steps[i] = cut(b.step(s), maxShort)
		}
		add("before", strings.Join(steps, "; "), maxSteps*(maxShort+2))
		b.log.LogAttrs(ctx, level, "web", attrs...)
	}
	if in.Refused > 0 || in.Dropped > 0 {
		b.log.DebugContext(ctx, "web: not reported", "source", "web", "from", from, "refused", in.Refused, "dropped", in.Dropped)
	}
	return nil
}

// take counts n reports of from. False: they are over the limit of the minute.
func (b *ReportBook) take(ctx context.Context, from string, n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	r := b.rates[from]
	if r == nil {
		r = &reportRate{since: now}
		b.rates[from] = r
	}
	if now.Sub(r.since) >= time.Minute {
		r.since, r.count, r.told = now, 0, false
	}
	if r.count+n <= reportsPerMinute {
		r.count += n
		return true
	}
	r.refused += n
	if !r.told {
		b.log.WarnContext(ctx, "web: reports over the limit", "source", "web", "from", from, "refused", r.refused)
		r.refused, r.told = 0, true
	}
	return false
}

// route gives the route pattern of a call "<METHOD> <path>". An unknown one gives "<METHOD> unknown".
func (b *ReportBook) route(call string) string {
	method, path, _ := strings.Cut(call, " ")
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return "unknown"
	}
	if u, err := url.ParseRequestURI(path); err == nil {
		if p := b.pattern(method, u.Path); p != "" {
			return p
		}
	}
	return method + " unknown"
}

// step changes the path of a call step "<METHOD> <path> <status>" into its route. Each other step stays.
func (b *ReportBook) step(text string) string {
	f := strings.Fields(text)
	if len(f) < 2 || !strings.HasPrefix(f[1], "/") {
		return text
	}
	return strings.Join(append([]string{b.route(f[0] + " " + f[1])}, f[2:]...), " ")
}

// reportLevel gives the level of the line of a kind. A call has its own error line in the daemon.
func reportLevel(kind string) (slog.Level, bool) {
	switch kind {
	case "render", "error", "promise":
		return slog.LevelError, true
	case "call":
		return slog.LevelWarn, true
	case "network", "preload":
		return slog.LevelInfo, true
	}
	return 0, false
}

func cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	if r := []rune(s); len(r) > limit {
		return string(r[:limit])
	}
	return s
}
