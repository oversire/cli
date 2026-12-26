package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

type placementRows struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (p *placementRows) AddFor(_ context.Context, _ session.DaemonSession, d event.Draft) {
	p.mu.Lock()
	p.rows = append(p.rows, d)
	p.mu.Unlock()
}

type placementRig struct {
	base   string
	l      *verify.Ledger
	rows   *placementRows
	mu     sync.Mutex
	frames int // the changes that the routes told
}

// placementHome is a home daemon (mbp) with the member mini.
func placementHome(t *testing.T) *placementRig {
	t.Helper()
	l := verifyLedger(t)
	g := verifyGroup{self: "mbp", home: "mbp", members: []string{"mini"}}
	rig := &placementRig{l: l, rows: &placementRows{}}
	pr := server.NewVerifyPlacementRoutes(l, server.NewForward(g, http.DefaultClient), g, rig.rows, func() {
		rig.mu.Lock()
		rig.frames++
		rig.mu.Unlock()
	}, func() time.Time { return verifyT0 })
	rig.base = verifyServer(t, pr.Routes()).URL
	return rig
}

func TestVerifyPlacementPutWritesTheRowAndFrame(t *testing.T) {
	rig := placementHome(t)
	var out checks.VerifyPlacement
	in := checks.VerifyPlacement{Order: []string{"mini", "mbp"}, Place: checks.VerifyPlaceHeavy}
	if code := verifyCall(t, "PUT", rig.base+"/v1/verify/placement", "", in, &out); code != 200 || !slices.Equal(out.Order, in.Order) || out.UpdatedBy != "mbp" {
		t.Fatalf("%d %+v", code, out)
	}
	if len(rig.rows.rows) != 1 {
		t.Fatalf("rows %+v", rig.rows.rows)
	}
	row := rig.rows.rows[0]
	var payload struct {
		Section string   `json:"section"`
		Keys    []string `json:"keys"`
		From    string   `json:"from"`
	}
	_ = json.Unmarshal(row.Payload, &payload)
	if row.Kind != "settings.changed" || row.ActorType != event.ActorHuman || row.Via != "app@mbp" || row.Summary != "Verify order changed from mbp" ||
		!strings.HasPrefix(row.ID, "verifyplacement:") || payload.Section != "verify" || !slices.Equal(payload.Keys, []string{"order"}) || payload.From != "mbp" {
		t.Fatalf("%+v %+v", row, payload)
	}
	if rig.frames != 1 {
		t.Fatalf("frames %d", rig.frames)
	}
	// The same PUT again changes nothing.
	verifyCall(t, "PUT", rig.base+"/v1/verify/placement", "", in, &out)
	if len(rig.rows.rows) != 1 || rig.frames != 1 {
		t.Fatalf("rows %d frames %d", len(rig.rows.rows), rig.frames)
	}
	// A new place from a daemon gives a place row.
	in.Place = checks.VerifyPlaceAll
	if code := verifyCall(t, "PUT", rig.base+"/v1/verify/placement", "tok-mini", in, &out); code != 200 || len(rig.rows.rows) != 2 {
		t.Fatalf("%d %+v", code, rig.rows.rows)
	}
	if r := rig.rows.rows[1]; r.Summary != "Send runs to other machines changed from mini" || r.Via != "app@mini" {
		t.Fatalf("%+v", r)
	}
	var got checks.VerifyPlacement
	if code := verifyCall(t, "GET", rig.base+"/v1/verify/placement", "tok-mini", nil, &got); code != 200 || got.Place != checks.VerifyPlaceAll || got.UpdatedBy != "mini" {
		t.Fatalf("%d %+v", code, got)
	}
}

func TestVerifyPlacementPutRefusesUnknownMachine(t *testing.T) {
	rig := placementHome(t)
	var body map[string]string
	in := checks.VerifyPlacement{Order: []string{"mini", "devbox"}, Place: checks.VerifyPlaceHeavy}
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(http.MethodPut, rig.base+"/v1/verify/placement", strings.NewReader(string(b)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != 400 || body["error"] != "devbox is not a machine of the group." {
		t.Fatalf("%d %v", resp.StatusCode, body)
	}
	if p, _ := rig.l.Placement(context.Background()); p.UpdatedAt != nil || len(rig.rows.rows) != 0 || rig.frames != 0 {
		t.Fatalf("a refused PUT changed state: %+v", p)
	}
}

func TestVerifyPlacementPutRefusesBadBody(t *testing.T) {
	rig := placementHome(t)
	for name, body := range map[string]any{
		"place":   checks.VerifyPlacement{Place: "fast"},
		"twice":   checks.VerifyPlacement{Order: []string{"mini", "mini"}},
		"unknown": map[string]any{"order": []string{}, "place": "heavy", "extra": 1},
	} {
		if code := verifyCall(t, "PUT", rig.base+"/v1/verify/placement", "", body, nil); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
}

func TestVerifyPlacementForwardedOnMemberGives409(t *testing.T) {
	g := verifyGroup{self: "mba", home: "mbp", homeBase: "http://127.0.0.1:1", homeToken: "t"}
	srv := verifyServer(t, server.NewVerifyPlacementRoutes(verifyLedger(t), server.NewForward(g, http.DefaultClient), g, nil, nil, nil).Routes())
	for _, m := range []string{"GET", "PUT"} {
		if code := verifyCall(t, m, srv.URL+"/v1/verify/placement", "tok-mbc", checks.VerifyPlacement{}, nil, app.ForwardedHeader, "1"); code != 409 {
			t.Fatalf("%s %d", m, code)
		}
	}
}
