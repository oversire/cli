package poll_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// homeAt is a ci.HomeFinder. An empty base means that this machine is home.
type homeAt string

func (h homeAt) MirrorHome() (string, string, bool) { return string(h), "tok", h == "" }
func (homeAt) Info() (string, string)               { return "g", "mbp" }
func (homeAt) Self() fleet.GroupMember              { return fleet.GroupMember{Machine: "mba"} }

func TestVendorDataRoutes(t *testing.T) {
	bubble(t, "state and refresh", func(t *testing.T, w *world) {
		w.repo("o/r")
		w.repo("o/h")
		w.plan.Repos[1].Hooked = true
		w.plan.Projects = []poll.Project{{Project: source.Project{Ref: session.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "acme"}, ID: "p1"}, Identifier: "KEY"}}}
		w.build()
		h := newHand(t)
		h.noList = true
		handover := vendors.NewHandover(vendors.HandoverConfig{
			Lease:  func() (fleet.Lease, bool) { return h.book.Last("automations") },
			IsHome: func() bool { return true }, HasDocs: func() bool { return true }, Current: func() bool { h.mu.Lock(); defer h.mu.Unlock(); return !h.noList },
			Logins: func() []vendors.AccountID { return nil },
			Desk:   h, Run: w.poller.Run, Now: time.Now, Sleep: sleep,
		})
		list := webserver.PollRoutes(w.poller, handover, webserver.NewForward(homeAt(""), http.DefaultClient))
		if list[1].Access != webserver.HostOnly {
			t.Fatal("a paired client can refresh")
		}
		mux := http.NewServeMux()
		for _, r := range list {
			mux.HandleFunc(r.Pattern, r.Handle)
		}
		do := func(method, path, body string) (int, string) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
			return rec.Code, rec.Body.String()
		}
		run(t, handover.Run)
		const state, refresh = "/v1/vendor-data", "/v1/vendor-data/refresh"
		if code, body := do("GET", state, ""); code != 200 || !strings.Contains(body, `"reader":"none"`) || !strings.Contains(body, "did not send") {
			t.Fatal(code, body)
		}
		if code, body := do("POST", refresh, `{}`); code != 409 {
			t.Fatal(code, body)
		}
		h.set(func() { h.noList = false })
		handover.Wake()
		wait(time.Second)
		for _, c := range []struct {
			body string
			code int
		}{
			{`{"repos":["o/x"]}`, 400},
			{`{"projects":[{"account":{"provider":"plane","id":"acme"},"id":"p2"}]}`, 400},
			{`{"projects":[{"key":"NOPE"}]}`, 400},
			{`{"marks":[{"kind":"page","id":"1","actorType":"human"}]}`, 400},
			{`{"repos":["o/r"],"wait":1}`, 200},
		} {
			if code, body := do("POST", refresh, c.body); code != c.code {
				t.Error(c.body, code, body)
			}
		}
		if code, body := do("GET", state, ""); code != 200 || !strings.Contains(body, `"reader":"daemon"`) || w.count("runs", "o/r") == 0 {
			t.Fatal(code, body)
		}

		// A hint of the app: the daemon has the signal of a hooked repo itself.
		wait(30 * time.Second)
		for _, c := range []struct {
			repo  string
			reads int
		}{{"o/h", 0}, {"o/r", 1}} {
			before := w.count("poll-host", c.repo)
			if code, body := do("POST", refresh, `{"repos":["`+c.repo+`"],"hint":true}`); code != 200 {
				t.Fatal(code, body)
			}
			wait(2 * time.Second)
			if n := w.count("poll-host", c.repo) - before; n != c.reads {
				t.Error(c.repo, "reads", n)
			}
		}
	})
	t.Run("a member forwards the read", func(t *testing.T) {
		var asked []string
		home := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			asked = append(asked, req.Method+" "+req.URL.Path)
		}))
		defer home.Close()
		get := webserver.PollRoutes(nil, nil, webserver.NewForward(homeAt(home.URL), http.DefaultClient))[0]
		rec := httptest.NewRecorder()
		get.Handle(rec, httptest.NewRequest("GET", "/v1/vendor-data", nil))
		if rec.Code != 200 || !slices.Equal(asked, []string{"GET /v1/vendor-data"}) {
			t.Fatal(rec.Code, asked)
		}
	})
}
