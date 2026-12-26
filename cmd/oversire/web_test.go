package main

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("POST /v1/web/codes", "web pair")
	coverRoute("GET /v1/web/devices", "web ls")
	coverRoute("PUT /v1/web/devices/{id}", "web access")
	coverRoute("GET /v1/web/https", "web https")
	coverRoute("PUT /v1/web/https", "web https")
	for _, pattern := range []string{"GET /v1/web/session", "DELETE /v1/web/session", "POST /v1/web/pair"} {
		internalRoute(pattern, "the protocol of the browser")
	}
}

func TestWebCommands(t *testing.T) {
	seen := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	var calls []string
	stub := func(pattern string, answer any) webserver.Route {
		return webserver.Route{Pattern: pattern, Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			calls = append(calls, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
			webserver.WriteJSON(w, http.StatusOK, answer)
		}}
	}
	c, out, _ := testCLI(t, "")
	appDaemon(t, c,
		stub("POST /v1/web/codes", wire.WebCode{Code: "048213", URL: "http://mbp:7690/ui/pair", ExpiresAt: seen}),
		stub("GET /v1/web/devices", wire.WebDevicesPage{Devices: []wire.WebDevice{
			{DeviceID: "7A8B", Name: "Safari on iPhone", Access: wire.WebAnswer, PairedAt: seen, LastSeen: &seen, Active: true},
			{DeviceID: "9C0D", Name: "Chrome on Windows", PairedAt: seen},
		}}),
		stub("PUT /v1/web/devices/{id}", map[string]bool{"ok": true}),
		stub("GET /v1/web/https", wire.WebHTTPS{On: true, Error: "tailscale does not answer"}),
		stub("PUT /v1/web/https", wire.WebHTTPS{On: true, URL: "https://mbp:7443/ui/"}))

	for _, tc := range []struct {
		args, call string
		want       []string
	}{
		{"pair", "POST /v1/web/codes {}", []string{"Code 048213", "http://mbp:7690/ui/pair", "works one time"}},
		{"pair --json", "POST /v1/web/codes {}", []string{`"code": "048213"`}},
		{"ls", "GET /v1/web/devices", []string{"7A8B  Safari on iPhone   answer", "9C0D  Chrome on Windows  -", "not active"}},
		{"ls --json", "GET /v1/web/devices", []string{`"deviceId": "9C0D"`}},
		{"https", "GET /v1/web/https", []string{"it does not work now", "Error: tailscale does not answer"}},
		{"https on", `PUT /v1/web/https {"on":true}`, []string{"HTTPS is on: https://mbp:7443/ui/", "now public"}},
		{"https off --json", `PUT /v1/web/https {"on":false}`, []string{`"url": "https://mbp:7443/ui/"`}},
		{"https maybe", "", nil},
		{"access 7A8B full", `PUT /v1/web/devices/7A8B {"access":"full"}`, []string{"The browser 7A8B now has the access full."}},
		{"access 7A8B root", "", nil},
		{"access 7A8B", "", nil},
		{"pair now", "", nil},
		{"sign-out", "", nil},
		{"", "", nil},
	} {
		out.Reset()
		calls = nil
		err := c.web(context.Background(), strings.Fields(tc.args))
		if tc.call == "" {
			if exit, ok := err.(*exitError); !ok || exit.code != 2 || len(calls) != 0 {
				t.Errorf("web %s: %v %v, want the usage and no call", tc.args, err, calls)
			}
			continue
		}
		if err != nil || !slices.Equal(calls, []string{tc.call}) {
			t.Errorf("web %s: %v %q", tc.args, err, calls)
		}
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("web %s: no %q in\n%s", tc.args, want, out)
			}
		}
	}
}
