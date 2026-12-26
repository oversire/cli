package fleet_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/fleet"
)

var t0 = time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)

func mem(name string, joined time.Time, addr string) fleet.GroupMember {
	return fleet.GroupMember{Machine: name, Host: name, Addrs: []string{addr}, Port: 7690, JoinedAt: joined}
}

func dev(id, machine string) fleet.GroupDevice {
	return fleet.GroupDevice{DeviceID: id, Name: "oversire on " + machine, Kind: fleet.DeviceDaemon, Machine: machine, IssuedAt: t0}
}

func roster(version int, home string, members []fleet.GroupMember, devices []fleet.GroupDevice) fleet.Group {
	return fleet.Group{ID: "g1", Name: fleet.DefaultName, Home: home, Version: version, Members: members, Devices: devices}
}

func machines(g fleet.Group) string {
	var s []string
	for _, m := range g.Members {
		s = append(s, m.Machine)
	}
	return fmt.Sprint(s)
}

func deviceIDs(g fleet.Group) string {
	var s []string
	for _, d := range g.Devices {
		s = append(s, d.DeviceID)
	}
	return fmt.Sprint(s)
}

func TestMerge(t *testing.T) {
	now := t0.Add(48 * time.Hour)
	base := []fleet.GroupMember{mem("mba", t0, "a"), mem("mbp", t0, "p")}
	baseDev := []fleet.GroupDevice{dev("D1", "mbp"), dev("D2", "mba")}
	withRemoved := func(g fleet.Group, r ...fleet.RemovedMember) fleet.Group { g.Removed = r; return g }
	withRevoked := func(g fleet.Group, r ...string) fleet.Group { g.Revoked = r; return g }

	cases := []struct {
		name          string
		local, remote fleet.Group
		from, self    string
		version       int
		home          string
		members       string
		devices       string
	}{
		{
			name:   "concurrent adds give the union and a new version",
			local:  roster(4, "mbp", append(slices.Clone(base), mem("mini", t0.Add(time.Hour), "m")), append(slices.Clone(baseDev), dev("D3", "mini"))),
			remote: roster(4, "mbp", append(slices.Clone(base), mem("studio", t0.Add(time.Hour), "s")), append(slices.Clone(baseDev), dev("D4", "studio"))),
			from:   "mba", self: "mbp",
			version: 5, home: "mbp", members: "[mba mbp mini studio]", devices: "[D1 D2 D3 D4]",
		},
		{
			name:   "a higher version wins for home and keeps its version",
			local:  roster(3, "mbp", base, baseDev),
			remote: roster(5, "mba", base, baseDev),
			from:   "mba", self: "mbp",
			version: 5, home: "mba", members: "[mba mbp]", devices: "[D1 D2]",
		},
		{
			name:   "equal versions: the lower machine name (self) wins",
			local:  roster(3, "mbp", base, baseDev),
			remote: roster(3, "mba", base, baseDev),
			from:   "mbp2", self: "mbp",
			version: 4, home: "mbp", members: "[mba mbp]", devices: "[D1 D2]",
		},
		{
			name:   "equal versions: the lower machine name (from) wins",
			local:  roster(3, "mbp", base, baseDev),
			remote: roster(3, "mba", base, baseDev),
			from:   "mba", self: "mbp",
			version: 4, home: "mba", members: "[mba mbp]", devices: "[D1 D2]",
		},
		{
			name:   "a remove after the add wins",
			local:  withRemoved(roster(5, "mbp", base, baseDev), fleet.RemovedMember{Machine: "mini", At: t0.Add(2 * time.Hour)}),
			remote: roster(5, "mbp", append(slices.Clone(base), mem("mini", t0.Add(time.Hour), "m")), append(slices.Clone(baseDev), dev("D3", "mini"))),
			from:   "mba", self: "mbp",
			version: 6, home: "mbp", members: "[mba mbp]", devices: "[D1 D2]",
		},
		{
			name:   "an add after the remove wins",
			local:  withRemoved(roster(5, "mbp", base, baseDev), fleet.RemovedMember{Machine: "mini", At: t0.Add(-time.Hour)}),
			remote: roster(5, "mbp", append(slices.Clone(base), mem("mini", t0.Add(time.Hour), "m")), append(slices.Clone(baseDev), dev("D3", "mini"))),
			from:   "mba", self: "mbp",
			version: 6, home: "mbp", members: "[mba mbp mini]", devices: "[D1 D2 D3]",
		},
		{
			name:   "an old tombstone expires",
			local:  withRemoved(roster(5, "mbp", base, baseDev), fleet.RemovedMember{Machine: "old", At: now.Add(-fleet.MemberTombstoneTTL - time.Hour)}),
			remote: roster(5, "mbp", base, baseDev),
			from:   "mba", self: "mbp",
			version: 5, home: "mbp", members: "[mba mbp]", devices: "[D1 D2]",
		},
		{
			name:   "revoked is a union",
			local:  roster(5, "mbp", base, append(slices.Clone(baseDev), dev("A1", "mba"))),
			remote: withRevoked(roster(6, "mbp", base, baseDev), "A1"),
			from:   "mba", self: "mbp",
			version: 6, home: "mbp", members: "[mba mbp]", devices: "[D1 D2]",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := fleet.MergeGroups(fleet.Normalize(c.local, now), c.remote, c.from, c.self, now)
			if out.Version != c.version || out.Home != c.home || machines(out) != c.members || deviceIDs(out) != c.devices {
				t.Fatalf("got v%d home %s members %s devices %s", out.Version, out.Home, machines(out), deviceIDs(out))
			}
			// The other side gets the same content.
			back := fleet.MergeGroups(fleet.Normalize(c.remote, now), out, c.self, c.from, now)
			if !fleet.SameContent(back, out) || back.Version != out.Version {
				t.Fatalf("not the same on the other side: v%d %s vs v%d %s", back.Version, machines(back), out.Version, machines(out))
			}
		})
	}
}

// An old home that was cut off raises its own version. Its stale home does not win: the higher homeEpoch does.
func TestMergeHigherHomeEpochWins(t *testing.T) {
	now := t0.Add(48 * time.Hour)
	base := []fleet.GroupMember{mem("mbp", t0, "p"), mem("mini", t0, "m")}
	old := roster(9, "mbp", base, nil) // the old home, cut off, with a higher version and the lower epoch
	fresh := roster(4, "mini", base, nil)
	fresh.HomeEpoch = 2

	// A remote with a higher version and a lower epoch does not change the home.
	out := fleet.MergeGroups(fleet.Normalize(fresh, now), old, "mbp", "mini", now)
	if out.Home != "mini" || out.HomeEpoch != 2 || out.Version != 10 {
		t.Fatalf("got home %s epoch %d version %d", out.Home, out.HomeEpoch, out.Version)
	}
	// A remote with a higher epoch changes it.
	back := fleet.MergeGroups(fleet.Normalize(old, now), fresh, "mini", "mbp", now)
	if back.Home != "mini" || back.HomeEpoch != 2 || back.Version != out.Version || !fleet.SameContent(back, out) {
		t.Fatalf("the old home kept its home: %+v", back)
	}

	// On equal epochs, the higher version wins, as before.
	low := roster(3, "mbp", base, nil)
	low.HomeEpoch = 2
	if out := fleet.MergeGroups(fleet.Normalize(fresh, now), low, "mbp", "mini", now); out.Home != "mini" || out.HomeEpoch != 2 {
		t.Fatalf("equal epochs: home %s epoch %d", out.Home, out.HomeEpoch)
	}
	high := roster(7, "mbp", base, nil)
	high.HomeEpoch = 2
	if out := fleet.MergeGroups(fleet.Normalize(fresh, now), high, "mbp", "mini", now); out.Home != "mbp" || out.HomeEpoch != 2 {
		t.Fatalf("equal epochs, higher remote version: home %s epoch %d", out.Home, out.HomeEpoch)
	}
}

func TestMergeSelfEntry(t *testing.T) {
	local := roster(3, "mbp", []fleet.GroupMember{mem("mba", t0, "a"), mem("mbp", t0, "new")}, nil)
	remote := roster(4, "mbp", []fleet.GroupMember{mem("mba", t0, "a2"), mem("mbp", t0, "old")}, nil)
	seen := t0.Add(time.Hour)
	remote.Members[1].LastSeen = &seen
	out := fleet.MergeGroups(fleet.Normalize(local, t0), remote, "mba", "mbp", t0)
	if out.Members[1].Addrs[0] != "new" || out.Members[0].Addrs[0] != "a2" {
		t.Fatalf("%+v", out.Members)
	}
	if out.Members[1].LastSeen == nil || !out.Members[1].LastSeen.Equal(seen) {
		t.Fatal("last seen not kept")
	}
	if out.Version != 5 {
		t.Fatal(out.Version)
	}
}

func TestMergeKeepsTheLaterDeviceLastSeen(t *testing.T) {
	early, late := t0.Add(time.Hour), t0.Add(2*time.Hour)
	members := []fleet.GroupMember{mem("mba", t0, "a"), mem("mbp", t0, "p")}
	local := roster(4, "mbp", members, []fleet.GroupDevice{dev("D1", "mbp"), dev("D2", "mba")})
	remote := roster(4, "mbp", members, []fleet.GroupDevice{dev("D1", "mbp"), dev("D2", "mba")})
	local.Devices[1].LastSeen = &early
	remote.Devices[1].LastSeen = &late
	remote.Devices[0].LastSeen = &early
	if !fleet.SameContent(local, remote) {
		t.Fatal("LastSeen changes the content")
	}
	for _, from := range []string{"mba", "zz"} { // the remote side wins, then loses
		out := fleet.MergeGroups(fleet.Normalize(local, t0), remote, from, "mbp", t0)
		if out.Version != 4 {
			t.Fatalf("%s: version %d", from, out.Version)
		}
		if d := out.Devices[1]; d.LastSeen == nil || !d.LastSeen.Equal(late) {
			t.Fatalf("%s: D2 %v", from, d.LastSeen)
		}
		if d := out.Devices[0]; d.LastSeen == nil || !d.LastSeen.Equal(early) {
			t.Fatalf("%s: D1 %v", from, d.LastSeen)
		}
	}
}
