package fleet_test

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/fleet"

	webserver "github.com/oversire/cli/internal/server"
)

func addrs(s ...string) []netip.Addr {
	out := []netip.Addr{}
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func bases(cs []fleet.Candidate) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Base)
	}
	return out
}

func TestMemberURLsOrder(t *testing.T) {
	m := fleet.GroupMember{Machine: "mbp", Host: "mbp.local", Addrs: []string{"100.109.201.2"}, Port: 7690}
	peers := []webserver.Peer{
		{Name: "other", DNS: "other.tail1.ts.net", Addrs: addrs("100.1.1.1"), Online: true},
		{Name: "mbp", DNS: "mbp.tail1.ts.net", Addrs: addrs("fd7a::1", "100.97.81.23"), Online: true},
	}
	got := fleet.MemberURLs(m, netip.MustParseAddr("100.5.5.5"), peers)
	want := []fleet.Candidate{
		{"http://100.5.5.5:7690", false},
		{"http://100.97.81.23:7690", true},
		{"http://[fd7a::1]:7690", true},
		{"http://100.109.201.2:7690", false},
		{"http://mbp.tail1.ts.net:7690", true},
		{"http://mbp:7690", true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}

	// An address in the record stays unverified, and no base repeats.
	m.Addrs = []string{"100.97.81.23"}
	got = fleet.MemberURLs(m, netip.MustParseAddr("100.97.81.23"), peers)
	if want := []string{"http://100.97.81.23:7690", "http://[fd7a::1]:7690", "http://mbp.tail1.ts.net:7690", "http://mbp:7690"}; !slices.Equal(bases(got), want) || got[0].Verify {
		t.Fatalf("%v", got)
	}

	// No peers, no addresses, no host: nothing to dial.
	if got := fleet.MemberURLs(fleet.GroupMember{Machine: "x"}, netip.Addr{}, nil); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestMatchPeer(t *testing.T) {
	m := fleet.GroupMember{Machine: "MBP", Host: "mbp.local", Addrs: []string{"100.109.201.2"}}
	byAddr := webserver.Peer{Name: "renamed", Addrs: addrs("100.109.201.2")}
	byName := webserver.Peer{Name: "Mbp", Addrs: addrs("100.97.81.23"), Online: true}
	byDNS := webserver.Peer{Name: "x", DNS: "mbp.tail1.ts.net", Addrs: addrs("100.97.81.24")}
	offline := webserver.Peer{Name: "mbp", Addrs: addrs("100.97.81.25")}
	cases := []struct {
		name  string
		peers []webserver.Peer
		want  webserver.Peer
		found bool
	}{
		{"a shared address wins over a name", []webserver.Peer{byName, byAddr}, byAddr, true},
		{"the name is not case sensitive", []webserver.Peer{byName}, byName, true},
		{"the first label of the DNS name", []webserver.Peer{byDNS}, byDNS, true},
		{"an online peer wins", []webserver.Peer{offline, byName}, byName, true},
		{"no match", []webserver.Peer{{Name: "other", Addrs: addrs("100.1.1.1")}}, webserver.Peer{}, false},
		{"no peers", nil, webserver.Peer{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, found := fleet.MatchPeer(m, c.peers)
			if found != c.found || got.Name != c.want.Name {
				t.Fatalf("got %+v %v", got, found)
			}
		})
	}
}

func TestShortName(t *testing.T) {
	for in, want := range map[string]string{
		"mbp.local":         "mbp",
		"mbp":               "mbp",
		"mbp.tail1.ts.net":  "mbp.tail1.ts.net",
		"100.97.81.23":      "100.97.81.23",
		"fd7a:115c:a1e0::1": "fd7a:115c:a1e0::1",
		"127.0.0.1:7690":    "127.0.0.1:7690",
		"mini.example.com":  "mini",
		"":                  "",
	} {
		if got := fleet.ShortName(in); got != want {
			t.Errorf("shortName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOrderAddrs(t *testing.T) {
	got := fleet.OrderAddrs([]string{"fd7a::1", "100.2.2.2", "fd7a::2", "100.1.1.1"})
	if want := []string{"100.2.2.2", "100.1.1.1", "fd7a::1", "fd7a::2"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestRequestJoinAndPollOverHTTP(t *testing.T) {
	clock := newClock()
	n := newNode(t, "mbp", clock)
	ctx, hc, nonce := t.Context(), peer.New(http.DefaultClient), "0123456789abcdef"
	p, err := fleet.RequestJoin(ctx, hc, n.net.URL+"/", cliReq("mba"))
	if err != nil || p.Request == "" || len(p.Confirm) != 4 {
		t.Fatal(p, err)
	}
	if _, status, err := fleet.PollJoin(ctx, hc, n.net.URL, p.Request, nonce); err != nil || status != fleet.StatusPending {
		t.Fatal(status, err)
	}
	if _, status, err := fleet.PollJoin(ctx, hc, n.net.URL, p.Request, "wrong-nonce"); err != nil || status != fleet.StatusExpired {
		t.Fatal("wrong nonce:", status, err)
	}
	n.local(t, http.MethodPost, "/v1/group/requests/"+p.Request+"/approve", map[string]any{}, nil)
	res, status, err := fleet.PollJoin(ctx, hc, n.net.URL, p.Request, nonce)
	if err != nil || status != fleet.StatusApproved || res.Secret != "" || res.Credential.Token == "" || res.Group.ID == "" {
		t.Fatal(status, err, res.Secret)
	}
	if c, ok := (webserver.Devices{DeviceRoster: n.store}).Verify(res.Credential.Token); !ok || !c.IsCLI() {
		t.Fatalf("%+v", c)
	}

	// A denied request.
	r := cliReq("mini")
	p2, err := fleet.RequestJoin(ctx, hc, n.net.URL, r)
	if err != nil {
		t.Fatal(err)
	}
	n.local(t, http.MethodPost, "/v1/group/requests/"+p2.Request+"/deny", map[string]any{}, nil)
	if _, status, err := fleet.PollJoin(ctx, hc, n.net.URL, p2.Request, nonce); err != nil || status != fleet.StatusDenied {
		t.Fatal(status, err)
	}

	// An unknown kind: a *RemoteError with 400.
	r.Kind = "watch"
	var re *fleet.RemoteError
	if _, err := fleet.RequestJoin(ctx, hc, n.net.URL, r); !errors.As(err, &re) || re.Code != http.StatusBadRequest {
		t.Fatal(err)
	}

	// By code: a used code is 403.
	var inv fleet.GroupInvite
	n.local(t, http.MethodPost, "/v1/group/invites", map[string]any{}, &inv)
	r = cliReq("mini")
	r.Code = inv.Code
	if res, err := fleet.JoinWithCode(ctx, hc, n.net.URL, r); err != nil || res.Secret != "" || res.Credential.DeviceID == "" {
		t.Fatal(err)
	}
	if _, err := fleet.JoinWithCode(ctx, hc, n.net.URL, r); !errors.As(err, &re) || re.Code != http.StatusForbidden {
		t.Fatal(err)
	}
}

func TestMemberBases(t *testing.T) {
	m := fleet.GroupMember{Machine: "mbp", Host: "mbp.tail1.ts.net", Addrs: []string{"fd7a::1", "100.1.1.1", "100.1.1.1"}, Port: 7690}
	want := []string{"http://100.1.1.1:7690", "http://mbp.tail1.ts.net:7690", "http://[fd7a::1]:7690"}
	if got := fleet.MemberBases(m); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	if got := fleet.MemberBases(fleet.GroupMember{Machine: "x"}); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/refuse":
			webserver.WriteError(w, http.StatusConflict, "The run is closed.")
		case "/v1/slow":
			_, _ = io.Copy(io.Discard, r.Body) // the server sees a gone client only after the body
			<-r.Context().Done()
		default:
			webserver.WriteJSON(w, http.StatusOK, r.Method+" "+r.Header.Get("Authorization"))
		}
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	self := member("mbp")
	self.Port = port
	s := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), newSecrets(), peer.New(http.DefaultClient), newClock().Now)
	if err := s.EnsureCreated(self); err != nil {
		t.Fatal(err)
	}
	mini, nas := member("mini"), member("nas")
	mini.Host, mini.Addrs, nas.Host, nas.Addrs = u.Host, nil, "127.0.0.1:1", nil
	zed := member("zed")
	zed.Host, zed.Addrs = "fe80::1%en0", nil // the zone makes a URL that is not valid
	if err := s.Adopt(fleet.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, fleet.KeySize)),
		Group: fleet.Group{ID: "g1", Home: "mbp", Members: []fleet.GroupMember{mini, nas, zed},
			Devices: []fleet.GroupDevice{{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: fleet.DeviceDaemon, Machine: "mbp"}}}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, machine, path, want, err string
		offline                        bool
	}{
		{"this machine", "mbp", "/v1/x", "POST ", "", false},
		{"another machine", "mini", "/v1/x", "POST Bearer " + s.Tokens()[0], "", false},
		{"a refusal", "mini", "/v1/refuse", "", "The run is closed.", false},
		{"no answer", "nas", "/v1/x", "", "nas does not answer: ", true},
		{"no request goes out", "zed", "/v1/x", "", "zed does not answer: parse ", true},
		{"the context ends first", "mini", "/v1/slow", "", "context deadline exceeded", true},
		{"an unknown name", "top", "/v1/x", "", "top is not in the group.", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			var got string
			err := s.Call(ctx, c.machine, http.MethodPost, c.path, map[string]int{"a": 1}, &got)
			if got != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) || errors.Is(err, fleet.ErrDown) != c.offline {
				t.Fatalf("%q %v", got, err)
			}
		})
	}
}
