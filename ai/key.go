package ai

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

	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/wire"
)

const (
	formatAnthropic = "anthropic"
	keyTimeout      = 30 * time.Second
	maxReply        = 4 << 20
)

// engine runs one prompt. Its implementations are the two I/O seams: HTTP and an agent CLI.
type engine interface {
	run(ctx context.Context, p Prompt) (reply, error)
}

type reply struct {
	text, model, id string
	usage           wire.AIUsage
}

// badReply holds a part of the body, so the log does not get its text.
type badReply string

func (e badReply) Error() string { return "Unexpected reply: " + string(e) }

// keyEngine calls the AI service of the user with the key of the user. Two formats: OpenAI compatible and Anthropic.
type keyEngine struct {
	http *http.Client
	cfg  settings.EngineSettings
	key  string
}

// endpoint gives the URL of the call for the base URL of the settings.
func (e keyEngine) endpoint() string {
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

func (e keyEngine) request(ctx context.Context, p Prompt) (*http.Request, error) {
	target := e.endpoint()
	if u, err := url.Parse(target); err != nil || u.Scheme == "" {
		return nil, ErrNotConfigured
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
		return nil, ErrNotConfigured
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

func (e keyEngine) run(ctx context.Context, p Prompt) (reply, error) {
	ctx, cancel := context.WithTimeout(ctx, keyTimeout)
	defer cancel()
	req, err := e.request(ctx, p)
	if err != nil {
		return reply{}, err
	}
	var data []byte
	resp, err := e.http.Do(req)
	if err == nil {
		defer resp.Body.Close()
		data, err = io.ReadAll(io.LimitReader(resp.Body, maxReply))
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return reply{}, errors.New("The AI endpoint did not reply in 30 s.")
	case err != nil:
		return reply{}, err
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return reply{}, httpError(data, resp.StatusCode)
	}
	return e.read(data)
}

// read gives the text, the usage and the id of a reply.
func (e keyEngine) read(data []byte) (reply, error) {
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
	bad := badReply(data[:min(len(data), 120)])
	if json.Unmarshal(data, &in) != nil {
		return reply{}, bad
	}
	out := reply{id: in.ID, model: cmp.Or(in.Model, e.cfg.Model)}
	u := in.Usage
	cached := u.Details.Cached
	if e.cfg.Format == formatAnthropic {
		if in.Content == nil {
			return reply{}, bad
		}
		out.text = text(in.Content, "text")
		cached = u.CacheRead
		out.usage = wire.AIUsage{Input: u.Input + u.CacheRead + u.CacheWrite, Output: u.Output}
	} else {
		if len(in.Choices) == 0 || in.Choices[0].Message == nil {
			return reply{}, bad
		}
		content := in.Choices[0].Message.Content
		// Some servers send content parts.
		var parts []part
		if json.Unmarshal(content, &out.text) != nil && json.Unmarshal(content, &parts) == nil {
			out.text = text(parts, "")
		}
		out.usage = wire.AIUsage{Input: u.Prompt, Output: u.Completion}
	}
	if cached > 0 {
		out.usage.Cached = &cached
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
	return fmt.Errorf("HTTP %d: %s", status, wire.ClipWithEllipsis(msg, 160))
}
