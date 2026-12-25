package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxLinks = 2000
	maxBody  = 4 << 20
)

// Routes serves the events table: POST /v1/events, POST /v1/events/links, GET /v1/items/{key}/events, GET /v1/events/rows.
// Each new row also goes to the WebSocket clients as the frame {type: event}.
type Routes struct {
	store    *Store
	client   Doer
	log      *slog.Logger
	home     UsageHome
	accounts AccountLinks
	coster   UsageCoster
	machine  string // this daemon, for server.WhoCalls
	human    string // the user of this machine, the actor of a human tie row
}

// NewRoutes makes the routes. notify sends a frame to the WebSocket clients (server.Server.Notify).
func NewRoutes(store *Store, notify func(any), log *slog.Logger) *Routes {
	if log == nil {
		log = slog.Default()
	}
	if notify != nil {
		store.Subscribe(func(rows []wire.Event) {
			for _, e := range rows {
				notify(wire.NewEventFrame(e))
			}
		})
	}
	return &Routes{store: store, client: &http.Client{Timeout: 30 * time.Second}, log: log}
}

func (r *Routes) Routes() []server.Route {
	routes := []server.Route{
		{Pattern: "POST /v1/events", Access: server.Member, Handle: r.append},
		{Pattern: "POST /v1/events/links", Access: server.Member, Handle: r.links},
		{Pattern: "GET /v1/items/{key}/events", Access: server.Member, Handle: r.item},
		{Pattern: "GET /v1/events/rows", Access: server.Member, Handle: r.rows},
	}
	routes = append(routes, r.usageRoutes()...)
	routes = append(routes, r.spanRoutes()...)
	routes = append(routes, r.timeRoutes()...)
	return append(routes, r.tieRoutes()...)
}

func (r *Routes) append(w http.ResponseWriter, req *http.Request) {
	var body wire.EventAppend
	if !server.Decode(w, req, maxBody, "", &body) {
		return
	}
	if len(body.Events) > MaxAppend {
		server.WriteError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("at most %d events", MaxAppend))
		return
	}
	for i, d := range body.Events {
		if _, err := Normalize(d); err != nil {
			server.WriteError(w, http.StatusBadRequest, fmt.Sprintf("events[%d]: %v", i, err))
			return
		}
	}
	ctx := req.Context()
	// The rows of another daemon keep their own trace, or none.
	if caller, _ := server.CallerFrom(ctx); caller.IsDaemon() {
		ctx = obs.WithTrace(ctx, "")
	}
	rows, err := r.store.Append(ctx, body.Events)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	head, _ := r.store.Head(req.Context())
	server.WriteJSON(w, http.StatusOK, wire.EventAppendResult{Accepted: len(rows), Head: head})
}

func (r *Routes) links(w http.ResponseWriter, req *http.Request) {
	var body wire.ItemLinks
	if !server.Decode(w, req, maxBody, "", &body) {
		return
	}
	if len(body.Links) > maxLinks {
		server.WriteError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("at most %d links", maxLinks))
		return
	}
	n, err := r.store.SetLinks(req.Context(), body.Links)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, map[string]int{"updated": n})
}

func (r *Routes) item(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	after, limit, ok := cursor(w, q.Get("after"), q.Get("limit"))
	if !ok {
		return
	}
	kinds := kindList(q.Get("kinds"))
	tree := q.Get("tree")
	page, err := r.store.Query(req.Context(), wire.EventQuery{Item: req.PathValue("key"), Tree: tree == "1" || tree == "true",
		After: after, Kinds: kinds, Limit: limit})
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// rows lists all rows in seq order. `project` keeps the rows of one project, with no regard to case. `since` (RFC 3339)
// keeps the rows from that time. `trace` gives the rows of one trace and takes no other filter.
func (r *Routes) rows(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	if q.Has("trace") {
		r.trace(w, req)
		return
	}
	newest := q.Get("newest") == "1"
	from := q.Get("after")
	if newest {
		from = q.Get("before")
	}
	after, limit, ok := cursor(w, from, q.Get("limit"))
	if !ok {
		return
	}
	query := event.Query{Project: q.Get("project"), Kinds: kindList(q.Get("kinds")), Newest: newest, Limit: limit}
	if newest {
		query.Before = after
	} else {
		query.After = after
	}
	if s := q.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			server.WriteError(w, http.StatusBadRequest, "since must be an RFC 3339 time")
			return
		}
		query.Since = t
	}
	page, err := r.store.page(req.Context(), query)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// trace gives the rows of a trace, oldest first. The answer has no next page.
func (r *Routes) trace(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	for _, other := range []string{"after", "before", "newest", "project", "since", "kinds"} {
		if q.Has(other) {
			server.WriteError(w, http.StatusBadRequest, "trace does not combine with "+other)
			return
		}
	}
	_, limit, ok := cursor(w, "", q.Get("limit"))
	if !ok {
		return
	}
	rows, err := r.store.log.ByTrace(req.Context(), q.Get("trace"), limit)
	if errors.Is(err, event.ErrBadTrace) {
		server.WriteError(w, http.StatusBadRequest, "trace must be 6 to 32 hex characters")
		return
	}
	var head int64
	if err == nil {
		head, err = r.store.Head(req.Context())
	}
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, wire.EventPage{Events: toWireRows(rows), Head: head})
}

// TakeHome copies all rows of the old home at base (GET /v1/events/rows until more is false). It implements group.HomeTaker.
// It copies the usage rows, then the span rows, after the event rows. The copied rows do not go to the outbox.
// When rows came, it ties all sessions again (RetieAll). A tie error goes to the log and does not stop the move.
// When the old home does not answer, offline is true and the move goes on.
func (r *Routes) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	records, offline, err = r.takeEvents(ctx, base, token)
	if err != nil || offline {
		return records, offline, err
	}
	n, err := r.takeUsage(ctx, base, token)
	records += n
	if err != nil {
		return records, false, err
	}
	n, err = r.takeSpans(ctx, base, token)
	records += n
	if err != nil {
		return records, false, err
	}
	if records > 0 {
		if res, err := r.store.RetieAll(ctx); err != nil {
			r.log.Warn("events: tie the copied sessions again", "err", err)
		} else {
			r.log.Info("events: tied the copied sessions again", "sessions", res.Sessions, "spans", res.Spans, "usage", res.Usage)
		}
	}
	return records, false, nil
}

func (r *Routes) takeEvents(ctx context.Context, base, token string) (records int, offline bool, err error) {
	ctx = obs.WithTrace(ctx, "") // a copied row does not get the trace of this move
	var after int64
	for {
		page, down, err := r.get(ctx, fmt.Sprintf("%s/v1/events/rows?after=%d&limit=1000", base, after), token)
		if down && after == 0 {
			r.log.Warn("events: the old home does not answer; the rows of the members come from their outboxes", "home", base, "err", err)
			return 0, true, nil
		}
		if err != nil {
			return records, false, err
		}
		drafts := make([]wire.EventDraft, len(page.Events))
		for i, e := range page.Events {
			drafts[i] = e.EventDraft
		}
		rows, err := r.store.add(ctx, drafts, true)
		if err != nil {
			return records, false, err
		}
		records += len(rows)
		if !page.More || page.Next <= after {
			return records, false, nil
		}
		after = page.Next
	}
}

func (r *Routes) get(ctx context.Context, url, token string) (p wire.EventPage, down bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return p, false, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return p, true, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode == http.StatusNotFound {
		return p, false, nil // an old daemon with no events table
	}
	if resp.StatusCode != http.StatusOK {
		return p, false, fmt.Errorf("events: the old home answered %d %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return p, false, fmt.Errorf("events: the answer of the old home is not valid: %w", err)
	}
	return p, false, nil
}

func kindList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func cursor(w http.ResponseWriter, a, l string) (after int64, limit int, ok bool) {
	var err error
	if a != "" {
		if after, err = strconv.ParseInt(a, 10, 64); err != nil || after < 0 {
			server.WriteError(w, http.StatusBadRequest, "after and before must be a seq")
			return 0, 0, false
		}
	}
	if l != "" {
		if limit, err = strconv.Atoi(l); err != nil || limit < 1 || limit > MaxLimit {
			server.WriteError(w, http.StatusBadRequest, fmt.Sprintf("limit must be 1 to %d", MaxLimit))
			return 0, 0, false
		}
	}
	return after, limit, true
}
