package logbook

import (
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	defaultLines = 200
	maxLines     = 2000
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
