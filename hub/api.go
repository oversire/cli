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

	"github.com/oversire/cli/wire"
)

// API calls the JSON routes of one hub.
type API struct {
	Hub, Token string // an empty token sends no credential
	HTTP       *http.Client
}

// StatusError is an answer of the hub that is not 200. Text is the body. It never holds the token.
type StatusError struct {
	Code int
	Text string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("The hub answered %d %s: %s", e.Code, http.StatusText(e.Code), e.Text)
}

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
		return fmt.Errorf("The hub %s is not reachable: %w", a.Hub, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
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
		return fmt.Errorf("The hub answer is not valid: %w", err)
	}
	return nil
}

// WhoAmI tells what the token is.
func (a *API) WhoAmI(ctx context.Context) (wire.WhoAmI, error) {
	var out wire.WhoAmI
	err := a.Do(ctx, http.MethodGet, "/v1/whoami", nil, &out)
	return out, err
}

// PairingCode makes a code for a runner or a reporter. Only a client token can.
func (a *API) PairingCode(ctx context.Context, role string) (string, error) {
	var out struct {
		Code string `json:"code"`
	}
	err := a.Do(ctx, http.MethodPost, "/v1/pairing", map[string]string{"role": role}, &out)
	return out.Code, err
}

// Register tells the hub the name of this device and what it watches.
func (a *API) Register(ctx context.Context, name string, repos, orgs []string) error {
	// The hub refuses a null list.
	return a.Do(ctx, http.MethodPut, "/v1/devices/self",
		map[string]any{"name": name, "repos": append([]string{}, repos...), "orgs": append([]string{}, orgs...)}, nil)
}
