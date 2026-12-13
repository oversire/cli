package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
)

// Pair posts a pairing code to POST <hub>/pair. The answer holds the token of the new device.
func Pair(ctx context.Context, hub, code, name string) (wire.PairResult, error) {
	var res wire.PairResult
	body, _ := json.Marshal(map[string]string{"code": code, "name": name})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hub+"/pair", bytes.NewReader(body))
	if err != nil {
		return res, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return res, fmt.Errorf("The hub %s is not reachable: %w", hub, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusBadRequest:
		return res, errors.New("The code is not valid. A code has 8 letters and digits, for example ABCD-1234.")
	case http.StatusUnauthorized:
		return res, errors.New("The code is unknown or old. Make a new runner code in the console.")
	default:
		return res, fmt.Errorf("The hub answered %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return res, fmt.Errorf("The hub answer is not valid: %w", err)
	}
	return res, nil
}
