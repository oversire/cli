package fleet_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"

	webserver "github.com/oversire/cli/internal/server"
)

// fakeRows keeps the rows that the group writes.
type fakeRows struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (f *fakeRows) Add(_ context.Context, d event.Draft) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, d)
}

func (f *fakeRows) all() []event.Draft {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.rows)
}

func cliReq(machine string) fleet.JoinRequest {
	return fleet.JoinRequest{Machine: machine, Host: machine, Kind: fleet.DeviceCLI, Nonce: "0123456789abcdef"}
}

func TestAdmitCLIDevice(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	res, err := s.Admit(cliReq("mba"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Secret != "" {
		t.Fatal("a CLI got the secret")
	}
	g, _ := s.Snapshot()
	if len(g.Members) != 1 {
		t.Fatalf("a CLI became a member: %+v", g.Members)
	}
	i := slices.IndexFunc(g.Devices, func(d fleet.GroupDevice) bool { return d.DeviceID == res.Credential.DeviceID })
	if i < 0 || g.Devices[i].Kind != fleet.DeviceCLI || g.Devices[i].Name != "oversire CLI on mba" || g.Devices[i].Machine != "mba" {
		t.Fatalf("%+v", g.Devices)
	}
	c, ok := webserver.Devices{DeviceRoster: s}.Verify(res.Credential.Token)
	if !ok || !c.IsCLI() || c.Machine != "mba" || c.Name != "oversire CLI on mba" || !c.Local() || c.Loopback {
		t.Fatalf("%+v %v", c, ok)
	}
}

func TestRequestRefusesAnUnknownKind(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	j := fleet.NewJoins(s, peer.New(http.DefaultClient), nil, nil, clock.Now)
	r := cliReq("mba")
	r.Kind = "watch"
	if _, err := j.Request(r); !errors.Is(err, fleet.ErrBadInput) {
		t.Fatal(err)
	}
	if _, err := s.Admit(r); !errors.Is(err, fleet.ErrBadInput) {
		t.Fatal(err)
	}
	if len(j.Pending()) != 0 {
		t.Fatal("an open request with an unknown kind")
	}
	if _, err := j.Request(cliReq("mba")); err != nil {
		t.Fatal(err)
	}
}

// savedSeen reads the LastSeen of the device in group.json.
func savedSeen(t *testing.T, path, id string) *time.Time {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st fleet.Stored
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	for _, d := range st.Devices {
		if d.DeviceID == id {
			return d.LastSeen
		}
	}
	t.Fatal("no device", id)
	return nil
}

func TestDeviceSeenThrottlesTheWrite(t *testing.T) {
	clock := newClock()
	notified := 0
	path := filepath.Join(t.TempDir(), "group.json")
	s := fleet.NewRoster(path, newSecrets(), peer.New(http.DefaultClient), clock.Now)
	s.OnChange(func() { notified++ })
	if err := s.EnsureCreated(member("mbp")); err != nil {
		t.Fatal(err)
	}
	res, err := s.Admit(cliReq("mba"))
	if err != nil {
		t.Fatal(err)
	}
	id := res.Credential.DeviceID
	g0, _ := s.Snapshot()
	n0 := notified
	seen := func() *time.Time { d, _ := s.Device(id); return d.LastSeen }

	t1 := clock.Now()
	s.DeviceSeen(id)
	if got := seen(); got == nil || !got.Equal(t1) {
		t.Fatalf("first call: %v", got)
	}
	if got := savedSeen(t, path, id); got == nil || !got.Equal(t1) {
		t.Fatalf("first write: %v", got)
	}
	// In the same minute: no change.
	clock.Add(30 * time.Second)
	s.DeviceSeen(id)
	if got := seen(); !got.Equal(t1) {
		t.Fatalf("in the same minute: %v", got)
	}
	// After a minute: a new time in memory, but no write yet.
	clock.Add(40 * time.Second)
	t2 := clock.Now()
	s.DeviceSeen(id)
	if got := seen(); !got.Equal(t2) {
		t.Fatalf("after a minute: %v", got)
	}
	if got := savedSeen(t, path, id); !got.Equal(t1) {
		t.Fatalf("written before five minutes: %v", got)
	}
	// After five minutes: a write.
	clock.Add(5 * time.Minute)
	t3 := clock.Now()
	s.DeviceSeen(id)
	if got := savedSeen(t, path, id); got == nil || !got.Equal(t3) {
		t.Fatalf("after five minutes: %v", got)
	}
	g, _ := s.Snapshot()
	if g.Version != g0.Version || notified != n0 {
		t.Fatalf("version %d to %d, notified %d to %d", g0.Version, g.Version, n0, notified)
	}
	s.DeviceSeen("unknown") // no panic, no change
}

func TestGroupRouteHidesCLIDevicesFromOldClients(t *testing.T) {
	clock := newClock()
	n := newNode(t, "mbp", clock)
	cliRes, err := n.store.Admit(cliReq("mba"))
	if err != nil {
		t.Fatal(err)
	}
	app, err := n.store.Issue(fleet.GroupDevice{Machine: "mini"})
	if err != nil {
		t.Fatal(err)
	}
	hasCLI := func(g fleet.Group) bool {
		return slices.ContainsFunc(g.Devices, func(d fleet.GroupDevice) bool { return d.Kind == fleet.DeviceCLI })
	}
	var g fleet.Group
	n.local(t, http.MethodGet, "/v1/group", nil, &g)
	if hasCLI(g) || len(g.Devices) != 2 {
		t.Fatalf("loopback: %+v", g.Devices)
	}
	g = fleet.Group{}
	n.local(t, http.MethodGet, "/v1/group?devices=all", nil, &g)
	if !hasCLI(g) {
		t.Fatalf("devices=all: %+v", g.Devices)
	}
	for _, c := range []struct {
		name, token, query string
		want               bool
	}{
		{"app", app.Token, "", false},
		{"app with all", app.Token, "?devices=all", true},
		{"cli", cliRes.Credential.Token, "", false},
		{"daemon", n.store.Tokens()[0], "", true},
	} {
		g = fleet.Group{}
		if _, err := peerDo(t.Context(), http.MethodGet, n.net.URL+"/v1/group"+c.query, c.token, nil, &g); err != nil {
			t.Fatal(c.name, err)
		}
		if hasCLI(g) != c.want {
			t.Errorf("%s: %+v", c.name, g.Devices)
		}
	}
}

func TestLeaveRevokesTheOwnDevice(t *testing.T) {
	clock := newClock()
	n := newNode(t, "mbp", clock)
	rows := &fakeRows{}
	n.syncer.Rows = rows
	cliRes, _ := n.store.Admit(cliReq("mba"))
	app, _ := n.store.Issue(fleet.GroupDevice{Machine: "mini"})
	leave := func(base, token string) int {
		code, _ := peerDo(t.Context(), http.MethodPost, base+"/v1/group/leave", token, map[string]any{}, nil)
		return code
	}
	if code := leave(n.loop.URL, ""); code != http.StatusNotFound {
		t.Fatal("loopback:", code)
	}
	if code := leave(n.net.URL, n.store.Tokens()[0]); code != http.StatusForbidden {
		t.Fatal("daemon:", code)
	}
	if code := leave(n.net.URL, cliRes.Credential.Token); code != http.StatusOK {
		t.Fatal("cli:", code)
	}
	if _, ok := n.store.Verify(cliRes.Credential.Token); ok {
		t.Fatal("the credential still works")
	}
	if code := leave(n.net.URL, cliRes.Credential.Token); code != http.StatusUnauthorized {
		t.Fatal("second leave:", code)
	}
	if code := leave(n.net.URL, app.Token); code != http.StatusOK {
		t.Fatal("app:", code)
	}
	g := n.group(t)
	if !slices.Contains(g.Revoked, cliRes.Credential.DeviceID) || !slices.Contains(g.Revoked, app.DeviceID) || len(g.Devices) != 1 {
		t.Fatalf("%+v", g)
	}
	if got := len(rows.all()); got != 2 {
		t.Fatalf("%d rows", got)
	}
}

func TestPairAndRevokeWriteRows(t *testing.T) {
	clock := newClock()
	n := newNode(t, "mbp", clock)
	rows := &fakeRows{}
	n.joins.SetRows(rows)
	n.syncer.Rows = rows
	ctx := t.Context()

	// By code: the system pairs.
	var inv fleet.GroupInvite
	n.local(t, http.MethodPost, "/v1/group/invites", map[string]any{}, &inv)
	r := cliReq("mba")
	r.Code = inv.Code
	byCode, err := fleet.JoinWithCode(ctx, peer.New(http.DefaultClient), n.net.URL, r)
	if err != nil {
		t.Fatal(err)
	}
	// By approval: a person pairs.
	p, err := fleet.RequestJoin(ctx, peer.New(http.DefaultClient), n.net.URL, cliReq("mini"))
	if err != nil {
		t.Fatal(err)
	}
	n.local(t, http.MethodPost, "/v1/group/requests/"+p.Request+"/approve", map[string]any{}, nil)
	byApproval, status, err := fleet.PollJoin(ctx, peer.New(http.DefaultClient), n.net.URL, p.Request, "0123456789abcdef")
	if err != nil || status != fleet.StatusApproved {
		t.Fatal(status, err)
	}
	// Remove on this Mac, and a leave of the device itself.
	n.local(t, http.MethodDelete, "/v1/group/devices/"+byApproval.Credential.DeviceID, nil, nil)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, n.net.URL+"/v1/group/leave", nil)
	req.Header.Set("Authorization", "Bearer "+byCode.Credential.Token)
	req.Header.Set(app.AgentHeader, "claude/s1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatal(resp, err)
	}
	resp.Body.Close()

	got := rows.all()
	if len(got) != 4 {
		t.Fatalf("%d rows: %+v", len(got), got)
	}
	type want struct {
		id, kind string
		actor    event.ActorType
		name     string
		via, by  string
		summary  string
	}
	a, b := byCode.Credential.DeviceID, byApproval.Credential.DeviceID
	for i, w := range []want{
		{"device:" + a + ":paired", fleet.KindDevicePaired, event.ActorSystem, "", "daemon", "code", "Paired oversire CLI on mba"},
		{"device:" + b + ":paired", fleet.KindDevicePaired, event.ActorHuman, "", "cli", "approval", "Paired oversire CLI on mini"},
		{"device:" + b + ":revoked", fleet.KindDeviceRevoked, event.ActorHuman, "", "cli", "remove", "Revoked oversire CLI on mini"},
		{"device:" + a + ":revoked", fleet.KindDeviceRevoked, event.ActorAgent, "claude/s1", "cli@mba", "leave", "Revoked oversire CLI on mba"},
	} {
		d := got[i]
		var pl map[string]string
		_ = json.Unmarshal(d.Payload, &pl)
		if d.ID != w.id || d.Kind != w.kind || d.ActorType != w.actor || d.Actor != w.name || d.Via != w.via || d.Summary != w.summary ||
			pl["by"] != w.by || pl["kind"] != "cli" || pl["deviceId"] == "" || pl["machine"] == "" {
			t.Errorf("row %d: %+v %s", i, d, d.Payload)
		}
	}
}
