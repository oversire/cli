package logbook

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	defaultLines = 200
	maxLines     = 2000
	maxTraceRows = 1000
)

var traceStart = regexp.MustCompile(`^[0-9a-f]{6,32}$`)

// Routes gives the log routes. The log holds titles and texts of the user, so only full access reads it.
// fixed tells that the env sets the level. save keeps the level of the setting.
func (b *Book) Routes(fixed bool, save func(level string) error) []server.Route {
	level := func() string {
		switch l := b.Level(); {
		case l <= slog.LevelDebug:
			return "debug"
		case l <= slog.LevelInfo:
			return "info"
		case l <= slog.LevelWarn:
			return "warn"
		}
		return "error"
	}
	read := func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f := Filter{Level: slog.LevelDebug, Query: q.Get("q"), Source: q.Get("source"), Trace: q.Get("trace"), Limit: defaultLines}
		if f.Trace != "" && !traceStart.MatchString(f.Trace) {
			server.WriteError(w, http.StatusBadRequest, "Give trace as 6 to 32 hex characters.")
			return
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
			server.WriteError(w, http.StatusBadRequest, "Give level as debug, info, warn or error, before as a time and limit as a number.")
			return
		}
		f.Limit = min(f.Limit, maxLines)
		lines, more, err := b.Read(f)
		if err != nil {
			server.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		server.WriteJSON(w, http.StatusOK, wire.LogsPage{Lines: lines, Level: level(), Fixed: fixed, More: more})
	}
	wipe := func(w http.ResponseWriter, _ *http.Request) {
		if err := b.Clear(); err != nil {
			server.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		server.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
	set := func(w http.ResponseWriter, r *http.Request) {
		var in wire.LogsSettings
		if !server.Decode(w, r, 1<<10, "", &in) {
			return
		}
		var l slog.Level
		if in.Level != "debug" && in.Level != "info" || l.UnmarshalText([]byte(in.Level)) != nil {
			server.WriteError(w, http.StatusBadRequest, "The level is debug or info.")
			return
		}
		if err := save(in.Level); err != nil {
			server.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if !fixed {
			b.SetLevel(l)
		}
		server.WriteJSON(w, http.StatusOK, wire.LogsPage{Lines: []wire.LogLine{}, Level: level(), Fixed: fixed})
	}
	return []server.Route{
		{Pattern: "GET /v1/logs", Access: server.LoopbackOnly, Handle: read},
		{Pattern: "DELETE /v1/logs", Access: server.LoopbackOnly, Handle: wipe},
		{Pattern: "PUT /v1/logs/settings", Access: server.LoopbackOnly, Handle: set},
	}
}

type traceEvents interface {
	ByTrace(ctx context.Context, prefix string, limit int) ([]event.Row, error)
}

// TraceRoute gives GET /v1/traces/{trace}: the events and the log lines of one trace. Only full access reads it,
// as the log.
func (b *Book) TraceRoute(events traceEvents) server.Route {
	return server.Route{Pattern: "GET /v1/traces/{trace}", Access: server.LoopbackOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
		prefix := r.PathValue("trace")
		if !traceStart.MatchString(prefix) {
			server.WriteError(w, http.StatusBadRequest, "Give trace as 6 to 32 hex characters.")
			return
		}
		page, err := b.tracePage(r.Context(), events, prefix)
		if err != nil {
			server.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		server.WriteJSON(w, http.StatusOK, page)
	}}
}

func (b *Book) tracePage(ctx context.Context, events traceEvents, prefix string) (wire.TracePage, error) {
	rows, err := events.ByTrace(ctx, prefix, maxTraceRows)
	if err != nil {
		return wire.TracePage{}, err
	}
	lines, more, err := b.Read(Filter{Level: slog.LevelDebug, Trace: prefix, Limit: maxTraceRows})
	if err != nil {
		return wire.TracePage{}, err
	}
	type hit struct {
		trace string
		row   wire.TraceRow
	}
	hits := make([]hit, 0, len(rows)+len(lines))
	for _, e := range rows {
		source, _, _ := strings.Cut(e.ID, ":")
		text := e.Kind
		if !e.Private && e.Summary != "" {
			text += ": " + e.Summary
		}
		hits = append(hits, hit{e.Trace, wire.TraceRow{At: e.At, Signal: "event", Source: source, Text: text, Item: e.Item, Cause: e.Cause}})
	}
	for _, l := range lines {
		row := wire.TraceRow{At: l.At, Signal: "log", Source: l.Attrs["source"], Item: l.Attrs["item"]}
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
		hits = append(hits, hit{l.Attrs["trace"], row})
	}
	slices.SortStableFunc(hits, func(x, y hit) int { return x.row.At.Compare(y.row.At) })

	page := wire.TracePage{Rows: []wire.TraceRow{}, More: more || len(rows) == maxTraceRows}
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
