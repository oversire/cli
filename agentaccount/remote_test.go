package agentaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/oversire/cli/internal/fleet"
)

// httpRemote is a fleet.Remote over HTTP.
type httpRemote struct{ c *http.Client }

func (h httpRemote) Do(ctx context.Context, method, url, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := h.c.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", fleet.ErrDown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	switch {
	case resp.StatusCode/100 != 2:
		return &fleet.RemoteError{Code: resp.StatusCode, Body: data}
	case err != nil:
		return err
	}
	return json.Unmarshal(data, out)
}
