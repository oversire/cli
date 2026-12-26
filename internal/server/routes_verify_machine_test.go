package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/server"
)

func machineRig(t *testing.T) (*verify.MachineSettings, *verify.Queue, config.Paths, string) {
	t.Helper()
	p := config.Paths{Dir: t.TempDir()}
	q := verify.NewQueue(2)
	m := verify.NewMachineSettings(p, q)
	srv := verifyServer(t, server.NewVerifyMachineRoutes(m).Routes())
	return m, q, p, srv.URL + "/v1/verify/machine"
}

func TestVerifyMachineSetWritesConfigAndSlots(t *testing.T) {
	m, q, p, url := machineRig(t)
	var out checks.VerifyMachineSettings
	if code := verifyCall(t, "PUT", url, "app", checks.VerifyMachineSettings{Slots: 4, TakeRemote: true}, &out); code != 200 || out.Slots != 4 || !out.TakeRemote {
		t.Fatalf("%d %+v", code, out)
	}
	if s, _, _ := q.Load(); s != 4 {
		t.Fatalf("%d slots", s)
	}
	cfg, _, err := p.LoadConfig()
	if err != nil || cfg.VerifySlots() != 4 || !cfg.VerifyTakeRemote() || !m.TakeRemote() {
		t.Fatalf("%v %+v", err, cfg.Verify)
	}
	// A new instance reads the file.
	if !verify.NewMachineSettings(p, verify.NewQueue(1)).TakeRemote() {
		t.Fatal("take remote did not persist")
	}
	var got checks.VerifyMachineSettings
	if code := verifyCall(t, "GET", url, "", nil, &got); code != 200 || got != out {
		t.Fatalf("%d %+v", code, got)
	}
}

func TestVerifyMachinePutRefusesDaemons(t *testing.T) {
	_, q, _, url := machineRig(t)
	body := checks.VerifyMachineSettings{Slots: 4}
	if code := verifyCall(t, "PUT", url, "tok-mba", body, nil); code != http.StatusForbidden {
		t.Fatalf("%d", code)
	}
	if code := verifyCall(t, "GET", url, "tok-mba", nil, nil); code != http.StatusForbidden {
		t.Fatalf("%d", code)
	}
	if s, _, _ := q.Load(); s != 2 {
		t.Fatalf("%d slots", s)
	}
	if code := verifyCall(t, "PUT", url, "app", body, nil); code != 200 {
		t.Fatalf("%d", code)
	}
}

func TestVerifyMachineRange(t *testing.T) {
	m, _, _, url := machineRig(t)
	for _, n := range []int{0, 33, -1} {
		if _, err := m.Set(checks.VerifyMachineSettings{Slots: n}); err == nil {
			t.Fatalf("%d slots", n)
		}
		if code := verifyCall(t, "PUT", url, "app", checks.VerifyMachineSettings{Slots: n}, nil); code != 400 {
			t.Fatalf("%d slots: %d", n, code)
		}
	}
	if _, err := m.Set(checks.VerifyMachineSettings{Slots: 32}); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyMachineRefusesUnknownFields(t *testing.T) {
	_, _, _, url := machineRig(t)
	b, _ := json.Marshal(map[string]any{"slots": 2, "extra": 1})
	if code := verifyCall(t, "PUT", url, "app", json.RawMessage(b), nil); code != 400 {
		t.Fatalf("%d", code)
	}
}
