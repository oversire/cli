package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/session"
)

const memberSessionsTimeout = 10 * time.Second

// MemberSessions reads the live sessions of a member of the group, for the check of the cloud alerts.
func MemberSessions(ctx context.Context, base, token string) ([]session.DaemonSession, error) {
	ctx, cancel := context.WithTimeout(ctx, memberSessionsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/sessions", nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }() // the read is complete or failed
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the member answered %d", resp.StatusCode)
	}
	var page session.DaemonSessionsPage
	if err := json.Unmarshal(data, &page); err != nil {
		return nil, err
	}
	return page.Sessions, nil
}
