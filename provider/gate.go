package provider

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

type (
	Limits       = vendors.Limits
	BlockKind    = vendors.BlockKind
	Block        = vendors.Block
	GatesOptions = vendors.GatesOptions
	Gates        = vendors.Gates
	Gate         = vendors.Gate
)

const (
	BlockPrimary   = vendors.BlockPrimary
	BlockSecondary = vendors.BlockSecondary
)

var NewGates = vendors.NewGates

// GateHTTP sends each request through the budget of g. A 429 blocks the gate. The request goes again at most two times.
// When it cannot go again, the caller gets the 429.
func GateHTTP(g *Gate, base HTTP) HTTP { return gatedHTTP{g, base} }

type gatedHTTP struct {
	gate *Gate
	base HTTP
}

func (h gatedHTTP) Do(req *http.Request) (answer *http.Response, failed error) {
	vendor, _, _ := strings.Cut(h.gate.Key(), ":")
	ctx, line := h.gate.Line(req.Context(), vendor+" "+req.Method, req.Method == http.MethodGet || req.Method == http.MethodHead)
	line.Add(slog.String("path", req.URL.Path))
	defer func() {
		err := failed
		if answer != nil {
			line.Add(slog.Int("status", answer.StatusCode))
			if left := answer.Header.Get("X-RateLimit-Remaining"); left != "" {
				line.Add(slog.String("remaining", left))
			}
			if answer.StatusCode >= 400 {
				err = fmt.Errorf("HTTP %d", answer.StatusCode)
			}
		}
		line.End(err)
	}()
	var limited *http.Response // the last 429
	for attempt := 0; ; attempt++ {
		leave, err := line.Enter(ctx)
		if err != nil {
			if limited != nil && errors.Is(err, ErrRateLimited) {
				return limited, nil
			}
			drop(limited)
			return nil, err
		}
		drop(limited)
		send := req
		if attempt > 0 && req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				leave()
				return nil, err
			}
			send = req.Clone(req.Context())
			send.Body = body
		}
		resp, err := h.base.Do(send)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests {
			leave()
			return resp, err
		}
		h.block(resp.Header)
		leave() // after the block, so that no parked call goes first
		if attempt == 2 || req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
			return resp, nil
		}
		limited = resp
	}
}

func (h gatedHTTP) block(header http.Header) {
	kind, resetAt := BlockSecondary, time.Time{}
	if header.Get("X-RateLimit-Remaining") == "0" {
		kind = BlockPrimary
		if unix, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			resetAt = time.Unix(unix, 0)
		}
	}
	h.gate.Block(kind, vendors.RetryAfter(header.Get("Retry-After")), resetAt)
}

func drop(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}
