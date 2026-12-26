package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

type fakeMembers map[string]string // machine: base URL

func (f fakeMembers) Self() fleet.GroupMember { return fleet.GroupMember{Machine: "mbp"} }

func (f fakeMembers) MemberEndpoint(machine string) (string, string, bool) {
	base, ok := f[machine]
	return base, "osd1.home", ok
}

func TestOnMember(t *testing.T) {
	// A channel: the "too-slow" answer comes from the home, maybe while the member still handles the request.
	seen := make(chan *http.Request, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/remote/{what}", func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Clone(r.Context())
		http.SetCookie(w, &http.Cookie{Name: "member", Value: "x"})
		w.Header().Set("Access-Control-Allow-Origin", "*")
		switch r.PathValue("what") {
		case "gone":
			WriteError(w, http.StatusNotFound, "no session")
		case "slow":
			<-r.Context().Done()
		default:
			WriteJSON(w, http.StatusOK, map[string]string{"from": "mini", "query": r.URL.RawQuery})
		}
	})
	member := httptest.NewServer(mux)
	t.Cleanup(member.Close)
	old := httptest.NewServer(http.NewServeMux()) // a daemon with no such route
	t.Cleanup(old.Close)
	off := httptest.NewServer(mux)
	off.Close()

	w := newWeb(t)
	h := OnMember(fakeMembers{"mini": member.URL, "old": old.URL, "off": off.URL}, 300*time.Millisecond,
		func(rw http.ResponseWriter, _ *http.Request) { WriteJSON(rw, 200, map[string]string{"from": "home"}) })
	w.s.Handle(
		Route{Pattern: "GET /v1/remote/{what}", Access: Member, Handle: h},
		Route{Pattern: "POST /v1/remote/{what}", Access: Member, Handle: h},
	)
	full, answer := w.tailHeader("full"), w.tailHeader("answer")
	for _, tc := range []struct {
		name, method, path string
		header             []string
		code               int
		body               string
		forwarded          bool
	}{
		{"no-machine", "GET", "/v1/remote/x", full, 200, `"from":"home"`, false},
		{"own-machine", "POST", "/v1/remote/x?machine=mbp", full, 200, `"from":"home"`, false},
		{"member", "POST", "/v1/remote/x?machine=mini&n=1", full, 200, `"query":"machine=mini\u0026n=1"`, true},
		{"member-read-by-answer", "GET", "/v1/remote/x?machine=mini", answer, 200, `"from":"mini"`, true},
		{"member-write-by-answer", "POST", "/v1/remote/x?machine=mini", answer, 403, "read and answer", false},
		{"member-refusal-passes", "GET", "/v1/remote/gone?machine=mini", full, 404, "no session", true},
		{"unknown", "GET", "/v1/remote/x?machine=nas", full, 404, "No machine nas in the group.", false},
		{"offline", "GET", "/v1/remote/x?machine=off", full, 502, "off does not answer.", false},
		{"too-slow", "GET", "/v1/remote/slow?machine=mini", full, 502, "mini does not answer.", true},
		{"old-member", "GET", "/v1/remote/x?machine=old", full, 409, "Update oversire on old.", false},
		{"agent-write", "POST", "/v1/remote/x?machine=mini", with(full, app.AgentHeader, "claude"), 403, "agent", false},
		{"socket", "GET", "/v1/remote/x?machine=mini", with(with(full, "Upgrade", "websocket"), "Connection", "Upgrade"), 400, "socket", false},
	} {
		header := tc.header
		for name, value := range map[string]string{ForwardedHeader: "1", ViaHeader: "cli@mbp", "Sec-Fetch-Mode": "cors"} {
			header = with(header, name, value)
		}
		body := expect(t, tc.name, tc.code, tc.method, w.net.URL+tc.path, "", header)
		var got *http.Request
		if tc.forwarded {
			select {
			case got = <-seen:
			case <-time.After(10 * time.Second):
			}
		} else {
			select {
			case got = <-seen:
			default:
			}
		}
		if !strings.Contains(body, tc.body) || (got != nil) != tc.forwarded {
			t.Errorf("%s: %s, forwarded %v", tc.name, body, got != nil)
		}
		if got == nil {
			continue
		}
		for _, name := range []string{"Cookie", "Origin", "Sec-Fetch-Site", "Sec-Fetch-Mode", CSRFHeader, ForwardedHeader, ViaHeader, "X-Forwarded-For"} {
			if v := got.Header.Get(name); v != "" {
				t.Errorf("%s: the member got %s: %s", tc.name, name, v)
			}
		}
		if got.Header.Get("Authorization") != "Bearer osd1.home" {
			t.Errorf("%s: authorization %q", tc.name, got.Header.Get("Authorization"))
		}
	}
	resp := sendRequest(t, "GET", w.net.URL+"/v1/remote/x?machine=mini", "", full...)
	if len(resp.Cookies()) != 0 || len(resp.Header.Values("Content-Security-Policy")) != 1 {
		t.Error("the member set a header of the home", resp.Header)
	}
}
