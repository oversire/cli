package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/session"
)

const memberSessionsTimeout = 10 * time.Second

// alertLinker pairs the home daemon with the hub as a reporter (alerts.Pairing).
type alertLinker interface {
	Link(ctx context.Context, l alerts.AlertsLink) (alerts.DaemonAlerts, error)
}

// AlertRoutes serves POST /v1/alerts/link.
func AlertRoutes(link alertLinker) []Route {
	return []Route{{Pattern: "POST /v1/alerts/link", Access: Member, Handle: alertRoutes{link}.pair}}
}

type alertRoutes struct{ link alertLinker }

func (a alertRoutes) pair(w http.ResponseWriter, req *http.Request) {
	var l alerts.AlertsLink
	if !Decode(w, req, 4096, "bad link: ", &l) {
		return
	}
	if l.Hub == "" || l.Code == "" || l.Name == "" {
		WriteError(w, http.StatusBadRequest, "bad link: hub, code and name are required")
		return
	}
	st, err := a.link.Link(req.Context(), l)
	var pe *alerts.PairError
	switch {
	case errors.As(err, &pe):
		WriteError(w, http.StatusBadGateway, pe.Error())
	case err != nil:
		Fail(w, err)
	default:
		WriteJSON(w, http.StatusOK, st)
	}
}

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
