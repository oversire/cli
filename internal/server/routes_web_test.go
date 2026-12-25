package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/server"
)

// handoff is the Handoff and the HandoffRef of notice.json.
type handoff struct {
	Text string `json:"text,omitempty"`
	ID   string `json:"id,omitempty"`
}

func TestHandoffs(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	for _, r := range server.NewHandoffs(func() time.Time { return now }).Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	call := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	put := func(text string) string {
		t.Helper()
		body, _ := json.Marshal(handoff{Text: text})
		code, out := call("POST", "/v1/handoff", string(body))
		var ref handoff
		if err := json.Unmarshal([]byte(out), &ref); err != nil || code != 200 {
			t.Fatalf("put: %d %s", code, out)
		}
		return ref.ID
	}
	get := func(id string) (int, string) { return call("GET", "/v1/handoff/"+id, "") }

	// One read.
	id := put("a <secret>\n")
	if code, out := get(id); code != 200 || !strings.Contains(out, `"text":"a \u003csecret\u003e\n"`) {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ := get(id); code != 404 {
		t.Fatalf("second read: %d", code)
	}
	// 10 minutes.
	id = put("old")
	now = now.Add(10 * time.Minute)
	if code, _ := get(id); code != 404 {
		t.Fatalf("after 10 minutes: %d", code)
	}
	// At most 20 texts: the oldest goes.
	first, second := put("1"), put("2")
	for range 19 {
		put("more")
	}
	if a, _ := get(first); a != 404 {
		t.Fatalf("first: %d", a)
	}
	if b, _ := get(second); b != 200 {
		t.Fatalf("second: %d", b)
	}
	// 64 KB at most.
	for text, want := range map[int]int{64 << 10: 200, 64<<10 + 1: 400, 0: 400} {
		body, _ := json.Marshal(handoff{Text: strings.Repeat("x", text)})
		if code, _ := call("POST", "/v1/handoff", string(body)); code != want {
			t.Errorf("%d bytes: %d", text, code)
		}
	}
}
