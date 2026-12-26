// Package peertest is the Remote of the tests of the old packages: only cmd/oversire imports adapter/peer.
package peertest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/fleet"
)

// Remote calls with HTTP and gives the errors of adapter/peer.
type Remote struct{ HTTP *http.Client }

// Do is fleet.Remote.
func (r Remote) Do(ctx context.Context, method, url, token string, in, out any) error {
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
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := r.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", fleet.ErrDown, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		_ = json.Unmarshal(data, &e)
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return &fleet.RemoteError{Code: resp.StatusCode, Status: resp.Status, Text: e.Error, Body: data,
			RetryAfter: time.Duration(seconds) * time.Second}
	}
	if err == nil && out != nil && resp.StatusCode != http.StatusNoContent {
		err = json.Unmarshal(data, out)
	}
	if err != nil {
		return fmt.Errorf("the answer of %s %w: %w", url, fleet.ErrBadAnswer, err)
	}
	return nil
}
