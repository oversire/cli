// Package aiapi calls the AI service of the user with the API key of the user. Two formats: OpenAI compatible and
// Anthropic.
package aiapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/settings"
)

const (
	formatAnthropic = "anthropic"
	timeout         = 30 * time.Second
	maxReply        = 4 << 20
)

type engine struct {
	http *http.Client
	cfg  settings.EngineSettings
	key  string
}

// New gives the engine of the API key on client, for ai.Options.Key.
func New(client *http.Client) func(cfg settings.EngineSettings, key string) ai.Engine {
	return func(cfg settings.EngineSettings, key string) ai.Engine {
		return engine{http: client, cfg: cfg, key: key}
	}
}

// endpoint gives the URL of the call for the base URL of the settings.
func (e engine) endpoint() string {
	base := strings.TrimRight(strings.TrimSpace(e.cfg.BaseURL), "/")
	switch {
	case e.cfg.Format != formatAnthropic && strings.HasSuffix(base, "/chat/completions"):
		return base
	case e.cfg.Format != formatAnthropic:
		return base + "/chat/completions"
	case strings.HasSuffix(base, "/v1/messages"):
		return base
	case strings.HasSuffix(base, "/v1"):
		return base + "/messages"
	}
	return base + "/v1/messages"
}

func (e engine) request(ctx context.Context, p ai.Prompt) (*http.Request, error) {
	target := e.endpoint()
	if u, err := url.Parse(target); err != nil || u.Scheme == "" {
		return nil, ai.ErrNotConfigured
	}
	system := map[string]string{"role": "system", "content": p.System}
	user := map[string]string{"role": "user", "content": p.User}
	body := map[string]any{"model": e.cfg.Model}
	if e.cfg.Format == formatAnthropic {
		body["max_tokens"] = cmp.Or(p.MaxTokens, e.cfg.MaxTokens)
		body["system"] = p.System
		body["messages"] = []any{user}
	} else {
		body["messages"] = []any{system, user}
		if e.cfg.Effort != "" && e.cfg.Effort != "none" {
			body["reasoning_effort"] = e.cfg.Effort
		}
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(b))
	if err != nil {
		return nil, ai.ErrNotConfigured
	}
	req.Header.Set("Content-Type", "application/json")
	if e.cfg.Format == formatAnthropic {
		req.Header.Set("x-api-key", e.key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+e.key)
	}
	return req, nil
}

func (e engine) Run(ctx context.Context, p ai.Prompt) (ai.Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := e.request(ctx, p)
	if err != nil {
		return ai.Reply{}, err
	}
	var data []byte
	resp, err := e.http.Do(req)
	if err == nil {
		defer resp.Body.Close()
		data, err = io.ReadAll(io.LimitReader(resp.Body, maxReply))
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return ai.Reply{}, errors.New("The AI endpoint did not reply in 30 s.") //nolint:staticcheck // a person reads the text
	case err != nil:
		return ai.Reply{}, err
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return ai.Reply{}, httpError(data, resp.StatusCode)
	}
	return e.read(data)
}

// read gives the text, the usage and the id of a reply.
func (e engine) read(data []byte) (ai.Reply, error) {
	var in struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Message *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Content []part `json:"content"`
		Usage   struct {
			// OpenAI format. The prompt tokens include the cached ones.
			Prompt     int64 `json:"prompt_tokens"`
			Completion int64 `json:"completion_tokens"`
			Details    struct {
				Cached int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			// Anthropic format. The input tokens do not include the cached ones.
			Input      int64 `json:"input_tokens"`
			Output     int64 `json:"output_tokens"`
			CacheRead  int64 `json:"cache_read_input_tokens"`
			CacheWrite int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	bad := ai.BadReply(data[:min(len(data), 120)])
	if json.Unmarshal(data, &in) != nil {
		return ai.Reply{}, bad
	}
	out := ai.Reply{ID: in.ID, Model: cmp.Or(in.Model, e.cfg.Model)}
	u := in.Usage
	cached := u.Details.Cached
	if e.cfg.Format == formatAnthropic {
		if in.Content == nil {
			return ai.Reply{}, bad
		}
		out.Text = text(in.Content, "text")
		cached = u.CacheRead
		out.Usage = ai.AIUsage{Input: u.Input + u.CacheRead + u.CacheWrite, Output: u.Output}
	} else {
		if len(in.Choices) == 0 || in.Choices[0].Message == nil {
			return ai.Reply{}, bad
		}
		content := in.Choices[0].Message.Content
		// Some servers send content parts.
		var parts []part
		if json.Unmarshal(content, &out.Text) != nil && json.Unmarshal(content, &parts) == nil {
			out.Text = text(parts, "")
		}
		out.Usage = ai.AIUsage{Input: u.Prompt, Output: u.Completion}
	}
	if cached > 0 {
		out.Usage.Cached = &cached
	}
	return out, nil
}

type part struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// text joins the parts of one type. An empty type takes each part.
func text(parts []part, kind string) string {
	var b strings.Builder
	for _, p := range parts {
		if kind == "" || p.Type == kind {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// httpError gives the first line of the error message in the body, or of the body itself.
func httpError(data []byte, status int) error {
	var in struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &in)
	msg := ""
	switch e := in.Error.(type) {
	case string:
		msg = e
	case map[string]any:
		msg, _ = e["message"].(string)
	}
	msg = cmp.Or(msg, in.Message, string(data[:min(len(data), 300)]))
	msg, _, _ = strings.Cut(strings.TrimSpace(msg), "\n")
	if msg == "" {
		return fmt.Errorf("HTTP %d", status)
	}
	return fmt.Errorf("HTTP %d: %s", status, app.ClipWithEllipsis(msg, 160))
}
