package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/flow/automation"
)

// AutomationMemory moves the memory of the automations to a new home (fleet.HomeTaker).
type AutomationMemory struct{ m *automation.Memory }

// NewAutomationMemory makes the taker and the route of the old home.
func NewAutomationMemory(m *automation.Memory) *AutomationMemory { return &AutomationMemory{m} }

// Routes gives the route of the old home. Only a daemon of the group can call it.
func (h *AutomationMemory) Routes() []Route {
	return []Route{{Pattern: "GET /v1/automations/memory", Access: Member, Handle: h.export}}
}

func (h *AutomationMemory) export(w http.ResponseWriter, req *http.Request) {
	if c, ok := CallerFrom(req.Context()); !ok || !c.IsDaemon() {
		WriteError(w, http.StatusForbidden, "Only a daemon of the group reads the memory of the automations.")
		return
	}
	files, err := h.m.Files()
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, files)
}

// TakeHome copies the memory of the old home at base. An old daemon has no route.
func (h *AutomationMemory) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/automations/memory", nil)
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, true, nil //nolint:nilerr // the caller decides what a silent old home means
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return 0, false, nil
	default:
		return 0, false, fmt.Errorf("automations: the old home answered %s", resp.Status)
	}
	var files map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<24)).Decode(&files); err != nil {
		return 0, false, fmt.Errorf("automations: the answer of the old home: %w", err)
	}
	for name, data := range files {
		if err := h.m.Put(name, data); err != nil {
			return 0, false, err
		}
	}
	return len(files), false, nil
}
