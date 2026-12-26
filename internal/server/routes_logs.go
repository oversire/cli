package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
)

const (
	defaultLines = 200
	maxLines     = 2000
	maxTraceRows = 1000
)

var traceStart = regexp.MustCompile(`^[0-9a-f]{6,32}$`)

// The answer of GET /v1/logs. lines has the oldest first.
//
//contract:logs
type LogsPage struct {
	Lines []obs.LogLine `json:"lines"`
	// The level that the daemon writes.
	Level string `json:"level" contract:"enum=debug|info|warn|error type=string"`
	// OVERSIRE_LOG_LEVEL is set, so it wins over the setting.
	Fixed bool `json:"fixed,omitempty"`
	// There are older lines.
	More bool `json:"more,omitempty"`
}

// The body of PUT /v1/logs/settings.
//
//contract:logs
type LogsSettings struct {
	Level string `json:"level" contract:"enum=debug|info type=string"` // debug or info
}

// One event or one log line of a trace.
//
//contract:logs
type TraceRow struct {
	At time.Time `json:"at" contract:"format=date-time"`
	// web is a report of a page of the browser.
	Signal string `json:"signal" contract:"enum=event|log|web type=string"` // event, log or web
	Source string `json:"source"`
	// A private event gives only its kind.
	Text string `json:"text"`
	Item string `json:"item,omitempty"`
	// The id of the event that started the work.
	Cause string `json:"cause,omitempty"`
}

// The answer of GET /v1/traces/{trace}. rows has the oldest first.
//
//contract:logs
type TracePage struct {
	// The newest trace that fits the characters, or empty when no trace fits.
	Trace string     `json:"trace"` // the newest trace that fits, or "" when no trace fits
	Rows  []TraceRow `json:"rows"`
	// The other traces that fit the characters.
	Others []string `json:"others,omitempty"`
	// The trace has more rows.
	More bool `json:"more,omitempty"`
}

// LogRoutes gives the log routes. The log holds titles and texts of the user, so only full access reads it.
// fixed tells that the env sets the level. save keeps the level of the setting.
func LogRoutes(b *obs.Book, fixed bool, save func(level string) error) []Route {
	h := logRoutes{book: b, fixed: fixed, save: save}
	return []Route{
		{Pattern: "GET /v1/logs", Access: LoopbackOnly, Handle: h.read},
		{Pattern: "DELETE /v1/logs", Access: LoopbackOnly, Handle: h.wipe},
		{Pattern: "PUT /v1/logs/settings", Access: LoopbackOnly, Handle: h.set},
	}
}

type logRoutes struct {
	book  *obs.Book
	fixed bool
	save  func(level string) error
}

func (h logRoutes) level() string {
	switch l := h.book.Level(); {
	case l <= slog.LevelDebug:
		return "debug"
	case l <= slog.LevelInfo:
		return "info"
	case l <= slog.LevelWarn:
		return "warn"
	}
	return "error"
}

// logFilter reads the query of GET /v1/logs. bad is the text of the refusal.
func logFilter(q url.Values) (f obs.Filter, bad string) {
	f = obs.Filter{Level: slog.LevelDebug, Query: q.Get("q"), Source: q.Get("source"), Trace: q.Get("trace"), Limit: defaultLines}
	if f.Trace != "" && !traceStart.MatchString(f.Trace) {
		return f, "Give trace as 6 to 32 hex characters."
	}
	var err error
	if v := q.Get("level"); v != "" {
		err = f.Level.UnmarshalText([]byte(v))
	}
	if v := q.Get("before"); v != "" && err == nil {
		f.Before, err = time.Parse(time.RFC3339Nano, v)
	}
	if v := q.Get("limit"); v != "" && err == nil {
		f.Limit, err = strconv.Atoi(v)
	}
	if err != nil || f.Limit < 1 {
		return f, "Give level as debug, info, warn or error, before as a time and limit as a number."
	}
	f.Limit = min(f.Limit, maxLines)
	return f, ""
}

func (h logRoutes) read(w http.ResponseWriter, r *http.Request) {
	f, bad := logFilter(r.URL.Query())
	if bad != "" {
		WriteError(w, http.StatusBadRequest, bad)
		return
	}
	lines, more, err := h.book.Read(f)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, LogsPage{Lines: lines, Level: h.level(), Fixed: h.fixed, More: more})
}

func (h logRoutes) wipe(w http.ResponseWriter, _ *http.Request) {
	if err := h.book.Clear(); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h logRoutes) set(w http.ResponseWriter, r *http.Request) {
	var in LogsSettings
	if !Decode(w, r, 1<<10, "", &in) {
		return
	}
	var l slog.Level
	if in.Level != "debug" && in.Level != "info" || l.UnmarshalText([]byte(in.Level)) != nil {
		WriteError(w, http.StatusBadRequest, "The level is debug or info.")
		return
	}
	if err := h.save(in.Level); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !h.fixed {
		h.book.SetLevel(l)
	}
	WriteJSON(w, http.StatusOK, LogsPage{Lines: []obs.LogLine{}, Level: h.level(), Fixed: h.fixed})
}

type traceEvents interface {
	ByTrace(ctx context.Context, prefix string, limit int) ([]event.Row, error)
}

// TraceRoute gives GET /v1/traces/{trace}: the events and the log lines of one trace. Only full access reads it,
// as the log.
func TraceRoute(b *obs.Book, events traceEvents) Route {
	return Route{Pattern: "GET /v1/traces/{trace}", Access: LoopbackOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
		prefix := r.PathValue("trace")
		if !traceStart.MatchString(prefix) {
			WriteError(w, http.StatusBadRequest, "Give trace as 6 to 32 hex characters.")
			return
		}
		page, err := tracePage(r.Context(), b, events, prefix)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		WriteJSON(w, http.StatusOK, page)
	}}
}

// traceHit is one row and its trace.
type traceHit struct {
	trace string
	row   TraceRow
}

func eventHit(e event.Row) traceHit {
	source, _, _ := strings.Cut(e.ID, ":")
	text := e.Kind
	if !e.Private && e.Summary != "" {
		text += ": " + e.Summary
	}
	return traceHit{e.Trace, TraceRow{At: e.At, Signal: "event", Source: source, Text: text, Item: e.Item, Cause: e.Cause}}
}

func lineHit(l obs.LogLine) traceHit {
	row := TraceRow{At: l.At, Signal: "log", Source: l.Attrs["source"], Item: l.Attrs["item"]}
	if row.Source == "" {
		row.Source = "daemon"
	}
	if row.Source == "web" {
		row.Signal = "web"
		// A page can send a report a long time after the failure.
		if at, err := time.Parse(time.RFC3339Nano, l.Attrs["at"]); err == nil {
			row.At = at
		}
	}
	parts := []string{l.Message}
	for _, key := range []string{"name", "kind", "call", "err"} {
		if v := l.Attrs[key]; v != "" {
			parts = append(parts, v)
		}
	}
	row.Text = strings.Join(parts, " ")
	return traceHit{l.Attrs["trace"], row}
}

func tracePage(ctx context.Context, b *obs.Book, events traceEvents, prefix string) (TracePage, error) {
	rows, err := events.ByTrace(ctx, prefix, maxTraceRows)
	if err != nil {
		return TracePage{}, err
	}
	lines, more, err := b.Read(obs.Filter{Level: slog.LevelDebug, Trace: prefix, Limit: maxTraceRows})
	if err != nil {
		return TracePage{}, err
	}
	hits := make([]traceHit, 0, len(rows)+len(lines))
	for _, e := range rows {
		hits = append(hits, eventHit(e))
	}
	for _, l := range lines {
		hits = append(hits, lineHit(l))
	}
	slices.SortStableFunc(hits, func(x, y traceHit) int { return x.row.At.Compare(y.row.At) })

	page := TracePage{Rows: []TraceRow{}, More: more || len(rows) == maxTraceRows}
	if len(hits) > 0 {
		page.Trace = hits[len(hits)-1].trace
	}
	for _, h := range hits {
		switch {
		case h.trace == page.Trace:
			page.Rows = append(page.Rows, h.row)
		case !slices.Contains(page.Others, h.trace):
			page.Others = append(page.Others, h.trace)
		}
	}
	if len(page.Rows) > maxTraceRows {
		page.Rows, page.More = page.Rows[:maxTraceRows], true
	}
	return page, nil
}
