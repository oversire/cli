package fleet_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/fleet"
)

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[fleet.OpenRouteFrame](t, "open-route-frame")
	contracttest.RoundTrip[fleet.OpenRequest](t, "open-request")
	contracttest.RoundTrip[fleet.OpenResult](t, "open-result")
	contracttest.RoundTrip[fleet.Group](t, "group")
	contracttest.RoundTrip[fleet.WebSession](t, "web-session")
	contracttest.RoundTrip[fleet.WebPair](t, "web-pair")
	contracttest.RoundTrip[fleet.WebCode](t, "web-code")
	contracttest.RoundTrip[fleet.WebDevicesPage](t, "web-devices-page")
	contracttest.RoundTrip[fleet.WebHTTPS](t, "web-https")
	contracttest.RoundTrip[fleet.MCPKey](t, "mcp-key")
	contracttest.RoundTrip[fleet.MCPKeyNew](t, "mcp-key-new")
	contracttest.RoundTrip[fleet.MCPKeyMade](t, "mcp-key-made")
	contracttest.RoundTrip[fleet.MCPServer](t, "mcp-server")
	contracttest.RoundTrip[fleet.GroupInvite](t, "group-invite")
	contracttest.RoundTrip[fleet.JoinRequest](t, "join-request")
	contracttest.RoundTrip[fleet.JoinPending](t, "join-pending")
	contracttest.RoundTrip[fleet.JoinResult](t, "join-result")
	contracttest.RoundTrip[fleet.LeaseRequest](t, "lease-request")
	contracttest.RoundTrip[fleet.Lease](t, "lease")
	contracttest.RoundTrip[fleet.StateOwner](t, "state-owner")
}

func TestGroupHomeEpochDecodes(t *testing.T) {
	var g fleet.Group
	if err := app.Decode(contracttest.Fixtures(t, "group")["home-epoch.json"], &g); err != nil {
		t.Fatal(err)
	}
	if g.HomeEpoch != 2 {
		t.Fatalf("homeEpoch %d, want 2", g.HomeEpoch)
	}
	// A roster without the field has epoch 0. The encoding leaves 0 out.
	var old fleet.Group
	if err := app.Decode(contracttest.Fixtures(t, "group")["two-members.json"], &old); err != nil {
		t.Fatal(err)
	}
	if out, _ := json.Marshal(old); old.HomeEpoch != 0 || strings.Contains(string(out), "homeEpoch") {
		t.Fatalf("two-members.json: homeEpoch %d, json %s", old.HomeEpoch, out)
	}
}

func TestLeaseRequestLeavesOutTakeWhenFalse(t *testing.T) {
	out, err := json.Marshal(fleet.LeaseRequest{Holder: "a", HolderName: "x", TTLSeconds: 90})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "take") {
		t.Fatalf("take must be left out when it is false: %s", out)
	}
	var r fleet.LeaseRequest
	if err := app.Decode(contracttest.Fixtures(t, "lease-request")["old-app-take.json"], &r); err != nil {
		t.Fatal(err)
	}
	if !r.Take {
		t.Fatal("an app before OVERSIRE-1019 sends take: true")
	}
}

func TestStoreOpFixtures(t *testing.T) {
	contracttest.RoundTrip[fleet.StoreOp](t, "store-op")
}

func TestStorePagesRoundTrip(t *testing.T) {
	op := string(contracttest.Fixtures(t, "store-op")["put.json"])
	cases := []struct {
		name string
		data string
		v    any
	}{
		{"ops", `{"ops":[` + op + `]}`, &fleet.StoreOps{}},
		{"apply", `{"accepted":[` + op + `],"head":3}`, &fleet.StoreApplyResult{}},
		{"pull", `{"ops":[` + op + `],"cursor":3,"more":false,"reset":true}`, &fleet.StorePull{}},
	}
	for _, c := range cases {
		if err := app.Decode([]byte(c.data), c.v); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		out, _ := json.Marshal(c.v)
		contracttest.SameJSON(t, c.name, []byte(c.data), out)
	}
}
