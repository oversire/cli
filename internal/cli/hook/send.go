package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
)

// maxAnswer is the largest answer of the daemon that the hook command reads.
const maxAnswer = 64 << 10

func (h *Hook) post(ctx context.Context, harness string, call session.HookCall) bool {
	body, err := json.Marshal(call)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, TotalTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL+"/v1/hooks/"+harness, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.Client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswer))
	// A 4xx is a call that the daemon will never take. Only a daemon that is not ready gets the spool.
	return resp.StatusCode < 500
}

// ask posts the call. reached is true when the daemon answered with a status below 500. ok is true when the answer
// is 200 with one JSON object of at most 64 KiB: then ask gives its compact body.
func (h *Hook) ask(ctx context.Context, harness string, call session.HookCall) (answer []byte, ok, reached bool) {
	body, err := json.Marshal(call)
	if err != nil {
		return nil, false, false
	}
	ctx, cancel := context.WithTimeout(ctx, TotalTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL+"/v1/hooks/"+harness, bytes.NewReader(body))
	if err != nil {
		return nil, false, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.Client.Do(req)
	if err != nil {
		return nil, false, false
	}
	defer resp.Body.Close()
	reached = resp.StatusCode < 500
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(data) > maxAnswer {
		return nil, false, reached
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, false, reached
	}
	var b bytes.Buffer
	if json.Compact(&b, trimmed) != nil {
		return nil, false, reached
	}
	return b.Bytes(), true, true
}

func (h *Hook) spool(harness string, call session.HookCall) {
	if h.Spool == "" {
		return
	}
	line, err := json.Marshal(sessionhooks.SpoolLine{Harness: harness, At: h.Clock(), HookCall: call})
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(h.Spool), 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(h.Spool, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size()+int64(len(line))+1 > sessionhooks.MaxSpool {
		return
	}
	_, _ = f.Write(append(line, '\n'))
}
