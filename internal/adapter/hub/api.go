package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/notify/alerts"
)

// API calls the JSON routes of one hub.
type API struct {
	Hub, Token string // an empty token sends no credential
	HTTP       *http.Client
}

// StatusError is an answer of the hub that is not 2xx. Text is the body. It never holds the token.
type StatusError struct {
	Code int
	Text string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("The hub answered %d %s: %s", e.Code, http.StatusText(e.Code), e.Text)
}

// Unwrap gives the status and the body to a module, which does not know this type.
func (e *StatusError) Unwrap() error { return &app.RemoteError{Code: e.Code, Body: []byte(e.Text)} }

// Do sends in as JSON and reads the answer into out. A nil in sends no body. A nil out reads no answer.
func (a *API) Do(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.Hub, "/")+path, body)
	if err != nil {
		return err
	}
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("The hub %s is not reachable: %w", a.Hub, err) //nolint:staticcheck // a person reads the text
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		text := strings.TrimSpace(string(data))
		if a.Token != "" {
			text = strings.ReplaceAll(text, a.Token, "[token]")
		}
		return &StatusError{Code: resp.StatusCode, Text: text}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out); err != nil {
		return fmt.Errorf("The hub answer is not valid: %w", err) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// Caller calls the JSON routes of a hub. It is the network seam of the cloud sign-in (vendors.Hub).
type Caller struct{ HTTP *http.Client }

// Do is API.Do on the hub with the token.
func (c Caller) Do(ctx context.Context, hub, token, method, path string, in, out any) error {
	return (&API{Hub: hub, Token: token, HTTP: c.HTTP}).Do(ctx, method, path, in, out)
}

// reports posts the reports of the cloud alerts to <base>/v1/alerts/report.
type reports struct{ base, token string }

// NewReports gives the hub of the cloud alerts at base (alerts.Hub).
func NewReports(base, token string) alerts.Hub { return &reports{base, token} }

func (h *reports) Report(ctx context.Context, r alerts.WaitReport) (alerts.WaitReportAnswer, error) {
	var ans alerts.WaitReportAnswer
	body, err := json.Marshal(r)
	if err != nil {
		return ans, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(h.base, "/")+"/v1/alerts/report", bytes.NewReader(body))
	if err != nil {
		return ans, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return ans, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return ans, alerts.ErrUnauthorized
	case http.StatusForbidden:
		return ans, alerts.ErrRefused
	default:
		return ans, fmt.Errorf("the hub answered %d: %s", resp.StatusCode, bytes.TrimSpace(data))
	}
	if err := json.Unmarshal(data, &ans); err != nil {
		return ans, fmt.Errorf("the hub answer is not valid: %w", err)
	}
	return ans, nil
}
