package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Group gives the roster of this machine (group.Store).
type Group interface {
	Snapshot() (wire.Group, bool)
	Self() wire.GroupMember
}

// Routes serves the store API of the cloud hub on the home daemon: GET and POST /v1/store/ops.
type Routes struct {
	log    *OpLog
	group  Group
	client *http.Client
	logger *slog.Logger
}

// NewRoutes makes the store routes.
func NewRoutes(log *OpLog, group Group, logger *slog.Logger) *Routes {
	if logger == nil {
		logger = slog.Default()
	}
	return &Routes{log: log, group: group, client: &http.Client{Timeout: 30 * time.Second}, logger: logger}
}

// notHome is the 409 body when this daemon does not serve the store. Home is the machine that does; Cloud is set when the cloud hub does.
type notHome struct {
	Error string           `json:"error"`
	Home  string           `json:"home,omitempty"`
	Cloud *wire.GroupCloud `json:"cloud,omitempty"`
}

// Routes gives the store routes. A member that is not home gets 409.
func (r *Routes) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/store/ops", Access: server.Member, Handle: r.home(r.pull)},
		{Pattern: "POST /v1/store/ops", Access: server.Member, Handle: r.home(r.write)},
	}
}

// home answers 409 when the group has cloud, or when another member is home.
func (r *Routes) home(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		g, ok := r.group.Snapshot()
		switch {
		case !ok:
			server.WriteJSON(w, http.StatusConflict, notHome{Error: "this machine has no group"})
		case g.Cloud != nil:
			server.WriteJSON(w, http.StatusConflict, notHome{Error: "the cloud is home", Cloud: g.Cloud})
		case g.Home != r.group.Self().Machine:
			server.WriteJSON(w, http.StatusConflict, notHome{Error: g.Home + " is home", Home: g.Home})
		default:
			next(w, req)
		}
	}
}

func (r *Routes) pull(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	after, _ := strconv.Atoi(q.Get("after"))
	limit := PageLimit
	if s := q.Get("limit"); s != "" {
		limit, _ = strconv.Atoi(s)
		limit = min(max(limit, 1), PageLimit)
	}
	p, err := r.log.Pull(max(after, 0), limit)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, p)
}

func (r *Routes) write(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(io.LimitReader(req.Body, 8<<20))
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, "bad json")
		return
	}
	ops, err := DecodeOps(body)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := r.log.Apply(ops)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, res)
}

// TakeHome copies all records of the old home at base (GET /v1/store/ops from 0 until more is false) with their HLC.
// It implements group.HomeTaker. When the old home does not answer, offline is true and the move goes on:
// the apps then push their full local store.
func (r *Routes) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	after := 0
	for {
		var page wire.StorePull
		down, err := exchange(ctx, r.client, http.MethodGet, fmt.Sprintf("%s/v1/store/ops?after=%d&limit=%d", base, after, PageLimit), token, nil, &page)
		if down && after == 0 {
			r.logger.Warn("store: the old home does not answer; the apps push their stores", "home", base, "err", err)
			return 0, true, nil
		}
		if err != nil {
			return records, false, fmt.Errorf("store: the old home: %w", err)
		}
		for i, op := range page.Ops {
			if err := check(op, fmt.Sprintf("ops[%d]", i)); err != nil {
				return records, false, fmt.Errorf("store: the old home sent a bad op: %w", err)
			}
		}
		if _, err := r.log.Apply(page.Ops); err != nil {
			return records, false, err
		}
		records += len(page.Ops)
		if !page.More || page.Cursor <= after {
			return records, false, nil
		}
		after = page.Cursor
	}
}

// answerError is an answer of a store API that is not 200.
type answerError struct {
	code  int
	text  string
	after time.Duration // of Retry-After; 0: none
}

func (e *answerError) Error() string {
	return fmt.Sprintf("answered %d %s: %s", e.code, http.StatusText(e.code), e.text)
}

// exchange sends one request to a store API, of an old home or of the cloud hub. down is true when no answer comes.
// A nil body sends none. A nil out reads no answer.
func exchange(ctx context.Context, client *http.Client, method, url, token string, body []byte, out any) (down bool, err error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if token != "" {
			e.Error = strings.ReplaceAll(e.Error, token, "[token]")
		}
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return false, &answerError{code: resp.StatusCode, text: e.Error, after: time.Duration(seconds) * time.Second}
	}
	if out == nil {
		return false, nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return false, fmt.Errorf("the answer is not valid: %w", err)
	}
	return false, nil
}
