package events

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func getJSON(t *testing.T, url string, out any) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		_ = json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func TestItemTimeRouteForwardsToHome(t *testing.T) {
	homeStore, member := open(t), open(t)
	addSpans(t, homeStore, tspan("claude:h", wire.SpanModel, 0, 7*time.Second, "s1", "", "OVERSIRE-5"))
	addSpans(t, member, tspan("claude:m", wire.SpanModel, 0, time.Second, "s1", "", "OVERSIRE-5"))
	var gotAuth, gotFwd, gotQuery string
	homeMux := http.NewServeMux()
	for _, r := range NewRoutes(homeStore, nil, nil).WithHome(fakeHome{self: true}).Routes() {
		homeMux.HandleFunc(r.Pattern, r.Handle)
	}
	homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotAuth, gotFwd, gotQuery = req.Header.Get("Authorization"), req.Header.Get(usageForwardedHeader), req.URL.RawQuery
		homeMux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
	}))
	defer homeSrv.Close()
	srv := usageServer(t, member, fakeHome{base: homeSrv.URL, token: "tok"}, "")

	var p wire.AgentTimePage
	if code := getJSON(t, srv.URL+"/v1/items/OVERSIRE-5/time?agent=main", &p); code != 200 || p.Total.Model != 7000 ||
		gotAuth != "Bearer tok" || gotFwd == "" || gotQuery != "agent=main" {
		t.Fatalf("time %d %+v %q %q %q", code, p.Total, gotAuth, gotFwd, gotQuery)
	}
	var sp wire.AgentSpanPage
	if code := getJSON(t, srv.URL+"/v1/items/OVERSIRE-5/spans", &sp); code != 200 || len(sp.Spans) != 1 || sp.Spans[0].ID != "claude:h" {
		t.Fatalf("spans %d %+v", code, sp)
	}

	loop := usageServer(t, member, fakeHome{base: "http://x", token: "t"}, "1")
	for _, path := range []string{"/v1/items/OVERSIRE-5/time", "/v1/items/OVERSIRE-5/spans"} {
		var body map[string]string
		if code := getJSON(t, loop.URL+path, &body); code != http.StatusConflict || body["home"] != "mba" {
			t.Fatalf("%s loop gave %d %v", path, code, body)
		}
	}

	homeSrv.Close()
	if code := getJSON(t, srv.URL+"/v1/items/OVERSIRE-5/time", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("offline gave %d", code)
	}

	local := usageServer(t, member, fakeHome{self: true}, "")
	if code := getJSON(t, local.URL+"/v1/items/OVERSIRE-5/time", &p); code != 200 || p.Total.Model != 1000 {
		t.Fatalf("local %d %+v", code, p.Total)
	}
	if code := getJSON(t, local.URL+"/v1/items/OVERSIRE-5/time?wall=2", nil); code != http.StatusBadRequest {
		t.Fatalf("bad query gave %d", code)
	}
	if code := getJSON(t, local.URL+"/v1/items/OVERSIRE-5/spans?limit=0", nil); code != http.StatusBadRequest {
		t.Fatalf("bad limit gave %d", code)
	}
}

func TestItemSpansRoutePages(t *testing.T) {
	s := open(t)
	addSpans(t, s, tspan("claude:c", wire.SpanModel, 20*time.Second, 21*time.Second, "s1", "", "OVERSIRE-5"),
		tspan("claude:a", wire.SpanModel, 0, time.Second, "s1", "", "OVERSIRE-5"),
		tspan("claude:b", wire.SpanModel, 10*time.Second, 11*time.Second, "s1", "", "OVERSIRE-5"),
		tspan("claude:z", wire.SpanModel, 0, time.Second, "s1", "", "OVERSIRE-6"))
	srv := usageServer(t, s, fakeHome{self: true}, "")
	var p wire.AgentSpanPage
	if code := getJSON(t, srv.URL+"/v1/items/OVERSIRE-5/spans?limit=2", &p); code != 200 || !p.More || spanIDs(p.Spans) != "claude:a,claude:c" || p.Next != 2 {
		t.Fatalf("first %d %+v", code, p)
	}
	p = wire.AgentSpanPage{}
	if code := getJSON(t, srv.URL+"/v1/items/OVERSIRE-5/spans?limit=2&after=2", &p); code != 200 || p.More || spanIDs(p.Spans) != "claude:b" {
		t.Fatalf("next %d %+v", code, p)
	}
}
