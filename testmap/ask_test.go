package testmap

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

type oneCheckout struct{}

func (oneCheckout) Find(context.Context, string) (string, bool) { return "/co", true }

type listedGit struct{}

func (listedGit) Run(_ context.Context, _ string, args ...string) (string, error) {
	if args[0] == "ls-files" {
		return "go.mod\x00pkg/a.go\x00", nil
	}
	return "", errors.New("no " + args[0])
}

func TestTestMapAsk(t *testing.T) {
	const good = "Here is the map.\n```json\n" + `{"suites":[{"kind":"go","root":".","rules":[{"glob":"docs/**","target":"none"}]}],"notes":["One Go module.",""]}` + "\n```"
	for _, tc := range []struct {
		name, mode, reply string
		fail              error
		code              int
		want              string
	}{
		{name: "a draft", reply: good, code: http.StatusOK},
		{name: "a check", mode: "check", reply: good, code: http.StatusOK},
		{name: "bad mode", mode: "guess", code: http.StatusBadRequest, want: "draft"},
		{name: "no engine", fail: errors.New("Set an AI engine."), code: http.StatusConflict, want: "Set an AI engine."},
		{name: "no JSON", reply: "no", code: http.StatusBadGateway, want: "The reply is not a JSON object."},
		{name: "no suites", reply: `{"suites":[]}`, code: http.StatusBadGateway, want: "The reply has no suites."},
		{name: "unknown kind", reply: `{"suites":[{"kind":"ruby"}]}`, code: http.StatusBadGateway, want: "Unknown suite kind ruby."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			book, events := openBook(t), &fakeEvents{}
			rt := NewRoutes(book, nil, oneCheckout{}, listedGit{}, webserver.NewForward(selfHome{}, nil), events, func() {}, selfHome{}.Self, func() time.Time { return t0 })
			var task wire.AITask
			rt.AI = func(_ context.Context, in wire.AITask) (wire.AIResult, error) {
				task = in
				return wire.AIResult{Text: tc.reply, Engine: "key"}, tc.fail
			}
			mux := http.NewServeMux()
			for _, route := range rt.Routes() {
				mux.HandleFunc(route.Pattern, route.Handle)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/test-maps/ask?repo=o/m&mode="+tc.mode, nil)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatal(w.Code, w.Body)
			}
			m, _, err := book.Map("o/m")
			if err != nil {
				t.Fatal(err)
			}
			if tc.code != http.StatusOK {
				if m.Pending != nil || len(events.rows) != 0 {
					t.Fatalf("%+v %+v", m.Pending, events.rows)
				}
				return
			}
			p := m.Pending
			if p == nil || p.Mode != cmp.Or(tc.mode, "draft") || p.Engine != "key" || len(p.Suites) != 1 || p.Suites[0].ID != "go:." ||
				p.Suites[0].Rules[0].Source != wire.SourceAI || len(p.Notes) != 1 {
				t.Fatalf("%+v", p)
			}
			if task.Kind != "testMap" || !strings.Contains(task.Input.Text, "pkg/a.go") || len(events.rows) != 1 || events.rows[0].Kind != wire.KindVerifyMapChanged {
				t.Fatalf("%+v %+v", task, events.rows)
			}
		})
	}
}
