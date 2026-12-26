package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// usageRoutes serves the usage rows between the daemons: POST /v1/usage/rows and GET /v1/usage/rows.
func (r *Routes) usageRoutes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/usage", Access: server.Member, Handle: r.usage},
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
		if _, err := usage.NormalizeUsage(u); err != nil {
			server.WriteError(w, http.StatusBadRequest, fmt.Sprintf("rows[%d]: %v", i, err))
			return
		}
	}
	rows, err := r.store.Usage().AppendUsage(req.Context(), body.Rows)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	head, _ := r.store.Usage().UsageHead(req.Context())
	server.WriteJSON(w, http.StatusOK, wire.TokenUsageAppendResult{Accepted: len(rows), Head: head})
}

func (r *Routes) usageRows(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	after, limit, ok := cursor(w, q.Get("after"), q.Get("limit"))
	if !ok {
		return
	}
	page, err := r.store.Usage().UsageTail(req.Context(), after, limit)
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
		rows, err := r.store.Usage().CopyUsage(ctx, page.Rows)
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

// usageForwardedHeader marks a read that a member sent to home (the header app.ForwardedHeader).
const usageForwardedHeader = "X-OverSire-Forwarded"

// UsageHome tells where home is (group.Store). self is true on home, with no group, and with a cloud home.
type UsageHome interface {
	HomeEndpoint() (base, token string, self bool)
	Info() (id, home string)
}

// WithHome sets the home for GET /v1/usage. A member that is not home forwards the request.
func (r *Routes) WithHome(h UsageHome) *Routes {
	r.home = h
	return r
}

// WithCoster sets the coster that prices the answer of GET /v1/usage?cost=1. Set it on home.
func (r *Routes) WithCoster(c usage.UsageCoster) *Routes {
	r.coster = c
	return r
}

// WithAccountLinks sets the map from an observed account to a defined account.
func (r *Routes) WithAccountLinks(l usage.AccountLinks) *Routes {
	r.accounts = l
	return r
}

// sendHome sends a call on the home rows to home when this daemon is a member that is not home. It gives true when it answered.
// A forwarded read that reaches a member gets 409.
func (r *Routes) sendHome(w http.ResponseWriter, req *http.Request) bool {
	if r.home == nil {
		return false
	}
	base, token, self := r.home.HomeEndpoint()
	if self {
		return false
	}
	_, home := r.home.Info()
	if req.Header.Get(usageForwardedHeader) != "" {
		server.WriteJSON(w, http.StatusConflict, map[string]string{"error": home + " is home", "home": home})
		return true
	}
	r.forwardHome(w, req, base, token, home)
	return true
}

func (r *Routes) usage(w http.ResponseWriter, req *http.Request) {
	if r.sendHome(w, req) {
		return
	}
	now := r.store.Usage().Now()
	q, err := usage.ParseUsageQuery(req.URL.Query(), now, time.Local)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := r.store.Usage().Usage(req.Context(), q, r.accounts, r.coster)
	switch {
	case errors.Is(err, usage.ErrBadUsageQuery):
		server.WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, page)
	}
}

func (r *Routes) forwardHome(w http.ResponseWriter, req *http.Request, base, token, home string) {
	noRoute := fmt.Sprintf("This machine cannot reach %s (home).", home)
	var body io.Reader
	if req.ContentLength != 0 && req.Method != http.MethodGet {
		body = http.MaxBytesReader(w, req.Body, maxBody)
	}
	out, err := http.NewRequestWithContext(req.Context(), req.Method, base+req.URL.Path, body)
	if err != nil {
		server.WriteError(w, http.StatusBadGateway, noRoute)
		return
	}
	out.URL.RawQuery = req.URL.RawQuery
	out.Header.Set("Authorization", "Bearer "+token)
	out.Header.Set(usageForwardedHeader, "1")
	if ct := req.Header.Get("Content-Type"); ct != "" && body != nil {
		out.Header.Set("Content-Type", ct)
	}
	if agent := req.Header.Get(server.AgentHeader); agent != "" {
		out.Header.Set(server.AgentHeader, agent)
	}
	if c, _ := server.CallerFrom(req.Context()); c.Loopback && r.machine != "" {
		out.Header.Set(server.ViaHeader, "cli@"+r.machine)
	}
	resp, err := r.client.Do(out)
	if err != nil {
		var dns *net.DNSError
		switch {
		case req.Context().Err() != nil:
		case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &dns):
			server.WriteError(w, http.StatusBadGateway, noRoute)
		default:
			server.WriteError(w, http.StatusServiceUnavailable, home+" (home) is offline.")
		}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		server.WriteError(w, http.StatusBadGateway, noRoute)
		return
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
