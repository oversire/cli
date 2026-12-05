package group

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func addrs(s ...string) []netip.Addr {
	out := []netip.Addr{}
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func bases(cs []candidate) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.base)
	}
	return out
}

func TestMemberURLsOrder(t *testing.T) {
	m := wire.GroupMember{Machine: "mbp", Host: "mbp.local", Addrs: []string{"100.109.201.2"}, Port: 7690}
	peers := []server.Peer{
		{Name: "other", DNS: "other.tail1.ts.net", Addrs: addrs("100.1.1.1"), Online: true},
		{Name: "mbp", DNS: "mbp.tail1.ts.net", Addrs: addrs("fd7a::1", "100.97.81.23"), Online: true},
	}
	got := memberURLs(m, netip.MustParseAddr("100.5.5.5"), peers)
	want := []candidate{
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
	got = memberURLs(m, netip.MustParseAddr("100.97.81.23"), peers)
	if want := []string{"http://100.97.81.23:7690", "http://[fd7a::1]:7690", "http://mbp.tail1.ts.net:7690", "http://mbp:7690"}; !slices.Equal(bases(got), want) || got[0].verify {
		t.Fatalf("%v", got)
	}

	// No peers, no addresses, no host: nothing to dial.
	if got := memberURLs(wire.GroupMember{Machine: "x"}, netip.Addr{}, nil); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestMatchPeer(t *testing.T) {
	m := wire.GroupMember{Machine: "MBP", Host: "mbp.local", Addrs: []string{"100.109.201.2"}}
	byAddr := server.Peer{Name: "renamed", Addrs: addrs("100.109.201.2")}
	byName := server.Peer{Name: "Mbp", Addrs: addrs("100.97.81.23"), Online: true}
	byDNS := server.Peer{Name: "x", DNS: "mbp.tail1.ts.net", Addrs: addrs("100.97.81.24")}
	offline := server.Peer{Name: "mbp", Addrs: addrs("100.97.81.25")}
	cases := []struct {
		name  string
		peers []server.Peer
		want  server.Peer
		found bool
	}{
		{"a shared address wins over a name", []server.Peer{byName, byAddr}, byAddr, true},
		{"the name is not case sensitive", []server.Peer{byName}, byName, true},
		{"the first label of the DNS name", []server.Peer{byDNS}, byDNS, true},
		{"an online peer wins", []server.Peer{offline, byName}, byName, true},
		{"no match", []server.Peer{{Name: "other", Addrs: addrs("100.1.1.1")}}, server.Peer{}, false},
		{"no peers", nil, server.Peer{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, found := matchPeer(m, c.peers)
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
		if got := shortName(in); got != want {
			t.Errorf("shortName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOrderAddrs(t *testing.T) {
	got := orderAddrs([]string{"fd7a::1", "100.2.2.2", "fd7a::2", "100.1.1.1"})
	if want := []string{"100.2.2.2", "100.1.1.1", "fd7a::1", "fd7a::2"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}
