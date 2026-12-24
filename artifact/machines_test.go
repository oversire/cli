package artifact

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/group"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// fakeGroup is the group of the home mbp with the member mini, and the member top that is off.
type fakeGroup struct{ mini string }

func (g fakeGroup) Self() wire.GroupMember { return wire.GroupMember{Machine: "mbp"} }

func (g fakeGroup) Members() []wire.GroupMember {
	return []wire.GroupMember{{Machine: "mbp"}, {Machine: "mini"}, {Machine: "top"}}
}

func (g fakeGroup) MemberEndpoint(machine string) (string, string, bool) {
	return g.mini, "osd1.home", machine == "mini"
}

func (g fakeGroup) Call(ctx context.Context, machine, method, path string, _, out any) error {
	if machine != "mini" {
		return fmt.Errorf("%s: %w", machine, group.ErrOffline)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.mini+path, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(res.Body).Decode(out)
}

// serveRoutes serves the /v1 routes of a service with no access rules.
func serveRoutes(t *testing.T, s *Service) string {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range s.Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestOtherMachines(t *testing.T) {
	mini := tailnetEnv(t)
	mini.svc.machine = "mini"
	theirs := mini.put(wire.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "on-mini"}).Artifact.ID

	home := newEnv(t, 0)
	home.svc.group = fakeGroup{mini: serveRoutes(t, mini.svc)}
	home.svc.home = func() string { return "mbp" }
	home.put(wire.ArtifactPut{Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "on-mbp"})
	base := serveRoutes(t, home.svc)

	for _, tc := range []struct {
		name, method, path, body string
		agent                    bool
		code                     int
		want                     []string
		frame                    bool // the home tells its browsers
	}{
		{name: "all", method: "GET", path: "/v1/artifacts?all=1", code: 200, want: []string{
			`"name":"on-mbp"`, `"name":"on-mini"`, `"machine":"mini"`, `"error":"top does not answer."`,
		}},
		{name: "detail", method: "GET", path: "/v1/artifacts/" + theirs + "?machine=mini", code: 200, want: []string{`"name":"on-mini"`}},
		{name: "move", method: "POST", path: "/v1/artifacts/move?machine=mini", body: `{"id":"` + theirs + `","to":"mac"}`, code: 200, frame: true},
		{name: "share", method: "POST", path: "/v1/artifacts/" + theirs + "/shares?machine=mini", body: `{"scope":"tailnet"}`, code: 201, want: []string{tailnetBase + "/share/"}, frame: true},
		{name: "unknown machine", method: "GET", path: "/v1/artifacts/" + theirs + "?machine=nope", code: 404, want: []string{"No machine nope in the group."}},
		{name: "write of an agent", method: "POST", path: "/v1/artifacts/" + theirs + "/publish?machine=mini", agent: true, code: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, base+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			if tc.agent {
				req.Header.Set(server.AgentHeader, "claude s1")
			}
			home.frames.got = nil
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			if res.StatusCode != tc.code {
				t.Fatalf("status %d: %s", res.StatusCode, body)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(body), want) {
					t.Errorf("no %s in %s", want, body)
				}
			}
			frame := slices.ContainsFunc(home.frames.got, func(f wire.ArtifactFrame) bool { return f.ID == theirs })
			if frame != tc.frame {
				t.Errorf("frames %+v", home.frames.got)
			}
		})
	}
}
