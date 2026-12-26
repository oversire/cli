package aiapi_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/aiapi"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/settings"
)

const openAIReply = `{"id":"r1","model":"m-1","choices":[{"message":{"content":"from the API"}}],
	"usage":{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":4}}}`

const anthropicReply = `{"id":"r2","model":"m-2","content":[{"type":"text","text":"from the API"}],
	"usage":{"input_tokens":6,"output_tokens":3,"cache_read_input_tokens":4}}`

// The request of each format has the path, the key and the limit of the format.
func TestKeyRequest(t *testing.T) {
	for _, tc := range []struct{ format, reply, path, auth, want string }{
		{"openai", openAIReply, "/v1/chat/completions", "Bearer test-key-0001", `"reasoning_effort":"low"`},
		{"anthropic", anthropicReply, "/v1/messages", "test-key-0001", `"max_tokens":`},
	} {
		t.Run(tc.format, func(t *testing.T) {
			var path, auth, body string
			hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				path, auth, body = r.URL.Path, r.Header.Get("Authorization")+r.Header.Get("x-api-key"), string(b)
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer hs.Close()
			cfg := settings.EngineSettings{Format: tc.format, BaseURL: hs.URL + "/v1", Model: "m", Effort: "low", MaxTokens: 1024}
			res, err := aiapi.New(hs.Client())(cfg, "test-key-0001").Run(context.Background(), ai.Prompt{System: "s", User: "u"})
			if err != nil || res.Text != "from the API" || res.Usage.Input != 10 || res.Usage.Output != 3 || *res.Usage.Cached != 4 {
				t.Fatalf("%+v %v", res, err)
			}
			if path != tc.path || auth != tc.auth || !strings.Contains(body, tc.want) {
				t.Fatal(path, auth, body)
			}
		})
	}
}
