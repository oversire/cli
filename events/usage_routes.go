package events

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// usageRoutes serves the usage rows between the daemons: POST /v1/usage/rows and GET /v1/usage/rows.
func (r *Routes) usageRoutes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/usage/rows", Access: server.Member, Handle: r.appendUsage},
		{Pattern: "GET /v1/usage/rows", Access: server.Member, Handle: r.usageRows},
	}
}

func (r *Routes) appendUsage(w http.ResponseWriter, req *http.Request) {
	if c, ok := server.CallerFrom(req.Context()); !ok || c.Loopback || !c.IsDaemon() {
		server.WriteError(w, http.StatusForbidden, "only a daemon of the group sends usage rows")
		return
	}
	var body wire.TokenUsageAppend
	if !server.Decode(w, req, maxBody, "", &body) {
		return
	}
	if len(body.Rows) > wire.MaxUsageAppend {
		server.WriteError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("at most %d rows", wire.MaxUsageAppend))
		return
	}
	for i, u := range body.Rows {
		if _, err := NormalizeUsage(u); err != nil {
			server.WriteError(w, http.StatusBadRequest, fmt.Sprintf("rows[%d]: %v", i, err))
			return
		}
	}
	rows, err := r.store.AppendUsage(req.Context(), body.Rows)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	head, _ := r.store.UsageHead(req.Context())
	server.WriteJSON(w, http.StatusOK, wire.TokenUsageAppendResult{Accepted: len(rows), Head: head})
}

func (r *Routes) usageRows(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	after, limit, ok := cursor(w, q.Get("after"), q.Get("limit"))
	if !ok {
		return
	}
	page, err := r.store.UsageTail(req.Context(), after, limit)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// takeUsage copies the usage rows of the old home. An old home that answers 404 has none.
func (r *Routes) takeUsage(ctx context.Context, base, token string) (int, error) {
	var after int64
	copied := 0
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/v1/usage/rows?after=%d&limit=%d", base, after, MaxLimit), nil)
		if err != nil {
			return copied, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := r.client.Do(req)
		if err != nil {
			return copied, err
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return copied, nil
		}
		if resp.StatusCode != http.StatusOK {
			return copied, fmt.Errorf("events: the old home answered %d %s", resp.StatusCode, strings.TrimSpace(string(data)))
		}
		var page wire.TokenUsageRowsPage
		if err := json.Unmarshal(data, &page); err != nil {
			return copied, fmt.Errorf("events: the usage answer of the old home is not valid: %w", err)
		}
		rows, err := r.store.addUsage(ctx, page.Rows, false)
		if err != nil {
			return copied, err
		}
		copied += len(rows)
		if !page.More || page.Next <= after {
			return copied, nil
		}
		after = page.Next
	}
}
