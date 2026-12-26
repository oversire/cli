package fleet_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/fleet"
)

func joinReq(machine, code string) fleet.JoinRequest {
	return fleet.JoinRequest{Code: code, Machine: machine, Host: machine, Kind: fleet.DeviceDaemon, Nonce: "0123456789abcdef"}
}

func TestCodes(t *testing.T) {
	if c := fleet.NewCode(); len(c) != 8 || strings.Trim(c, fleet.CodeAlphabet) != "" {
		t.Fatal(c)
	}
	if len(fleet.CodeAlphabet) != 32 {
		t.Fatal("alphabet")
	}
	if fleet.NormalizeCode("k7q2-m9xd") != "K7Q2M9XD" || fleet.NormalizeCode("O1L I") != "0111" {
		t.Fatal(fleet.NormalizeCode("O1L I"))
	}
	if fleet.FormatCode("K7Q2M9XD") != "K7Q2-M9XD" {
		t.Fatal()
	}
}

func TestInvite(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	j := fleet.NewJoins(s, peer.New(http.DefaultClient), nil, nil, clock.Now)

	inv, err := j.Invite()
	if err != nil || len(inv.Code) != 9 || inv.Via != "mbp" || !inv.ExpiresAt.Equal(clock.Now().Add(fleet.InviteTTL)) {
		t.Fatalf("%+v %v", inv, err)
	}
	if _, err := j.Join(context.Background(), joinReq("mba", "AAAA-AAAA")); !errors.Is(err, fleet.ErrBadCode) {
		t.Fatal(err)
	}
	res, err := j.Join(context.Background(), joinReq("mba", strings.ToLower(inv.Code)))
	if err != nil || res.Secret == "" || res.Credential.Token == "" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, ok := s.Verify(res.Credential.Token); !ok {
		t.Fatal("credential refused")
	}
	// One use.
	if _, err := j.Join(context.Background(), joinReq("mini", inv.Code)); !errors.Is(err, fleet.ErrBadCode) {
		t.Fatal(err)
	}
	// Expiry.
	inv2, _ := j.Invite()
	clock.Add(fleet.InviteTTL)
	if _, err := j.Join(context.Background(), joinReq("mini", inv2.Code)); !errors.Is(err, fleet.ErrBadCode) {
		t.Fatal(err)
	}
	// An app gets no secret.
	inv3, _ := j.Invite()
	app := joinReq("mini", inv3.Code)
	app.Kind = fleet.DeviceApp
	if res, err := j.Join(context.Background(), app); err != nil || res.Secret != "" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRequests(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	changes := 0
	j := fleet.NewJoins(s, peer.New(http.DefaultClient), nil, func() { changes++ }, clock.Now)

	p, err := j.Request(joinReq("mba", ""))
	if err != nil || len(p.Confirm) != 4 || !p.ExpiresAt.Equal(clock.Now().Add(fleet.RequestTTL)) {
		t.Fatalf("%+v %v", p, err)
	}
	if changes != 1 {
		t.Fatalf("changes %d", changes)
	}
	if l := j.Pending(); len(l) != 1 || l[0].Request != p.Request || l[0].Confirm != p.Confirm || l[0].Machine != "mba" {
		t.Fatalf("%+v", l)
	}
	// The wrong nonce.
	if _, _, err := j.Poll(p.Request, "other-nonce"); !errors.Is(err, fleet.ErrNotFound) {
		t.Fatal(err)
	}
	if _, st, err := j.Poll(p.Request, "0123456789abcdef"); err != nil || st != fleet.StatusPending {
		t.Fatal(st, err)
	}
	if err := j.Decide(p.Request, true); err != nil {
		t.Fatal(err)
	}
	res, st, err := j.Poll(p.Request, "0123456789abcdef")
	if err != nil || st != fleet.StatusApproved || res.Secret == "" {
		t.Fatal(st, err)
	}
	if err := j.Decide(p.Request, false); !errors.Is(err, fleet.ErrDecided) {
		t.Fatal(err)
	}

	// Deny.
	p2, _ := j.Request(joinReq("mini", ""))
	if err := j.Decide(p2.Request, false); err != nil {
		t.Fatal(err)
	}
	if _, st, _ := j.Poll(p2.Request, "0123456789abcdef"); st != fleet.StatusDenied {
		t.Fatal(st)
	}

	// Approve after expiry.
	p3, _ := j.Request(joinReq("studio", ""))
	clock.Add(fleet.RequestTTL)
	if err := j.Decide(p3.Request, true); !errors.Is(err, fleet.ErrExpired) {
		t.Fatal(err)
	}
	if _, st, _ := j.Poll(p3.Request, "0123456789abcdef"); st != fleet.StatusExpired {
		t.Fatal(st)
	}
	if err := j.Decide("r-none", true); !errors.Is(err, fleet.ErrNotFound) {
		t.Fatal(err)
	}

	// At most MaxOpen open requests.
	for i := range fleet.MaxOpen {
		if _, err := j.Request(joinReq("m"+string(rune('a'+i)), "")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := j.Request(joinReq("mz", "")); !errors.Is(err, fleet.ErrBusy) {
		t.Fatal(err)
	}
	// A bad request.
	if _, err := j.Request(fleet.JoinRequest{Machine: "x", Nonce: "short"}); !errors.Is(err, fleet.ErrBadInput) {
		t.Fatal(err)
	}
}

func TestRateLimit(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	j := fleet.NewJoins(s, peer.New(http.DefaultClient), nil, nil, clock.Now)
	for range fleet.RateLimit {
		if !j.Allow("100.64.0.2:5555") {
			t.Fatal("refused too early")
		}
	}
	if j.Allow("100.64.0.2:6666") {
		t.Fatal("not limited")
	}
	if !j.Allow("100.64.0.3:5555") {
		t.Fatal("other peer limited")
	}
	clock.Add(fleet.RateWindow)
	if !j.Allow("100.64.0.2:5555") {
		t.Fatal("still limited after the window")
	}
}

func TestOfferNeedsAlone(t *testing.T) {
	clock := newClock()
	s, _ := newTestStore(t, clock, "mbp")
	j := fleet.NewJoins(s, peer.New(http.DefaultClient), nil, nil, clock.Now)
	if _, err := j.Offer(); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Admit(joinReq("mba", ""))
	if _, err := j.Offer(); !errors.Is(err, fleet.ErrInGroup) {
		t.Fatal(err)
	}
	if _, err := j.TakeOffer(t.Context(), fleet.GroupInvite{Code: "AAAA-AAAA", Via: "x"}); !errors.Is(err, fleet.ErrInGroup) {
		t.Fatal(err)
	}
}
