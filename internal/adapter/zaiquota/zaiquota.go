// Package zaiquota reads the plan quota of a z.ai GLM Coding Plan key.
//
// z.ai does not document the endpoint. Its own glm-plan-usage plugin uses it.
package zaiquota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
)

const (
	originGlobal = "https://api.z.ai"
	originChina  = "https://open.bigmodel.cn"
	quotaPath    = "/api/monitor/usage/quota/limit"
	readTimeout  = 15 * time.Second
)

// unitMinutes maps the z.ai unit code of a window to its length in minutes.
// z.ai documents no codes: 3 (hours), 5 (months) and 6 (weeks) are seen in answers, 4 (days) is a guess.
var unitMinutes = map[int]int{3: 60, 4: 1440, 5: 43200, 6: 10080} //nolint:gochecknoglobals // a table that no one writes

// Client reads the quota endpoint.
type Client struct {
	http *http.Client
}

// New makes a client. A nil c uses a client with a short timeout.
func New(c *http.Client) *Client {
	if c == nil {
		c = &http.Client{Timeout: readTimeout}
	}
	return &Client{http: c}
}

// Origin gives the quota origin for an account. The host of the base URL wins, then the provider id.
// ok is false for an account that is not on z.ai.
func Origin(provider, baseURL string) (string, bool) {
	if u, err := url.Parse(baseURL); err == nil && baseURL != "" {
		switch u.Hostname() {
		case "api.z.ai":
			return originGlobal, true
		case "open.bigmodel.cn":
			return originChina, true
		}
		return "", false
	}
	switch provider {
	case "zai", "zai-coding-plan":
		return originGlobal, true
	case "zhipuai", "zhipuai-coding-plan":
		return originChina, true
	}
	return "", false
}

// Quota reads the quota of key when the account is on z.ai. ok is false for another vendor.
// The account has no ID: z.ai gives no account id. The error holds no key.
func (c *Client) Quota(ctx context.Context, provider, baseURL, key string) (agentwire.Account, bool, error) {
	origin, ok := Origin(provider, baseURL)
	if !ok {
		return agentwire.Account{}, false, nil
	}
	a, err := c.Read(ctx, origin, key)
	return a, true, err
}

type answer struct {
	Code    int    `json:"code"`
	Msg     string `json:"msg"`
	Success bool   `json:"success"`
	Data    struct {
		Level  string  `json:"level"`
		Limits []limit `json:"limits"`
	} `json:"data"`
}

type limit struct {
	Type          string   `json:"type"`
	Unit          int      `json:"unit"`
	Number        int      `json:"number"`
	Usage         float64  `json:"usage"`
	CurrentValue  float64  `json:"currentValue"`
	Percentage    float64  `json:"percentage"`
	NextResetTime *float64 `json:"nextResetTime"`
}

// Read reads the quota of key at origin, for example https://api.z.ai.
func (c *Client) Read(ctx context.Context, origin, key string) (agentwire.Account, error) {
	if key == "" {
		return agentwire.Account{}, errors.New("The z.ai key is empty.") //nolint:staticcheck // a person reads the text
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+quotaPath, nil)
	if err != nil {
		return agentwire.Account{}, err
	}
	// The raw key, with no Bearer: z.ai refuses a Bearer key on this endpoint.
	req.Header.Set("Authorization", key)
	req.Header.Set("Accept-Language", "en-US,en")
	resp, err := c.http.Do(req)
	if err != nil {
		return agentwire.Account{}, errors.New("z.ai did not answer.") //nolint:staticcheck // a person reads the text
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return agentwire.Account{}, fmt.Errorf("z.ai refused the key (HTTP %d).", resp.StatusCode) //nolint:staticcheck // a person reads the text
	}
	if resp.StatusCode != http.StatusOK {
		return agentwire.Account{}, fmt.Errorf("z.ai answered HTTP %d.", resp.StatusCode) //nolint:staticcheck // a person reads the text
	}
	var ans answer
	if err := json.NewDecoder(resp.Body).Decode(&ans); err != nil {
		return agentwire.Account{}, errors.New("The z.ai answer is not valid.") //nolint:staticcheck // a person reads the text
	}
	if !ans.Success || ans.Code != http.StatusOK {
		return agentwire.Account{}, fmt.Errorf("z.ai refused the quota read (code %d).", ans.Code) //nolint:staticcheck // a person reads the text
	}
	return ans.account(), nil
}

func (ans answer) account() agentwire.Account {
	plan := agent.ZAIPlanPrefix
	if l := ans.Data.Level; l != "" {
		plan += " " + strings.ToUpper(l[:1]) + l[1:]
	}
	lim := &agentwire.Limits{Plan: plan, Windows: []agentwire.LimitWindow{}}
	for _, l := range ans.Data.Limits {
		if w, ok := l.window(); ok {
			lim.Windows = append(lim.Windows, w)
		}
	}
	return agentwire.Account{Login: agentwire.LoginAPIKey, Plan: plan, Limits: lim, ReadAt: time.Now().UTC()}
}

// window converts one limit. TOKENS_LIMIT is the model use; TIME_LIMIT is the count of MCP tool calls.
func (l limit) window() (agentwire.LimitWindow, bool) {
	var scope string
	switch l.Type {
	case "TOKENS_LIMIT":
	case "TIME_LIMIT":
		scope = "mcp"
	default:
		return agentwire.LimitWindow{}, false
	}
	minutes := unitMinutes[l.Unit] * max(l.Number, 1)
	used := l.Percentage
	if l.Usage > 0 {
		used = 100 * l.CurrentValue / l.Usage
	}
	w := agentwire.LimitWindow{Key: agentwire.WindowKey(minutes), Scope: scope, Minutes: minutes, UsedPercent: min(max(used, 0), 100)}
	if l.NextResetTime != nil && *l.NextResetTime > 0 {
		w.ResetsAt = time.UnixMilli(int64(*l.NextResetTime)).UTC()
	}
	return w, true
}
