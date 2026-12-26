package verify

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/server"
)

const maxSlots = 32

// MachineSettings reads and writes the slots and the take-remote switch in config.json.
// A change takes effect at once, with no restart.
type MachineSettings struct {
	paths config.Paths
	queue *Queue
	take  atomic.Bool
	mu    sync.Mutex
}

func NewMachineSettings(p config.Paths, q *Queue) *MachineSettings {
	m := &MachineSettings{paths: p, queue: q}
	if cfg, _, err := p.LoadConfig(); err == nil {
		m.take.Store(cfg.VerifyTakeRemote())
	}
	return m
}

// TakeRemote tells if this machine takes runs from other machines.
func (m *MachineSettings) TakeRemote() bool { return m.take.Load() }

func (m *MachineSettings) Get() (checks.VerifyMachineSettings, error) {
	cfg, _, err := m.paths.LoadConfig()
	if err != nil {
		return checks.VerifyMachineSettings{}, err
	}
	return checks.VerifyMachineSettings{Slots: cfg.VerifySlots(), TakeRemote: cfg.VerifyTakeRemote()}, nil
}

// Set writes the settings and applies them. Slots go from 1 to 32.
func (m *MachineSettings) Set(v checks.VerifyMachineSettings) (checks.VerifyMachineSettings, error) {
	if v.Slots < 1 || v.Slots > maxSlots {
		return checks.VerifyMachineSettings{}, app.Refuse(app.Invalid, "slots must be from 1 to %d.", maxSlots)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, _, err := m.paths.LoadConfig()
	if err != nil {
		return checks.VerifyMachineSettings{}, err
	}
	if cfg.Verify == nil {
		cfg.Verify = &config.VerifyConfig{}
	}
	cfg.Verify.Slots = v.Slots
	cfg.Verify.TakeRemote = &v.TakeRemote
	if err := m.paths.SaveConfig(cfg); err != nil {
		return checks.VerifyMachineSettings{}, err
	}
	m.queue.SetSlots(v.Slots)
	m.take.Store(v.TakeRemote)
	return checks.VerifyMachineSettings{Slots: v.Slots, TakeRemote: v.TakeRemote}, nil
}

// Routes: an app reads and writes the settings of a machine. A daemon can do neither.
func (m *MachineSettings) Routes() []server.Route {
	deny := func(w http.ResponseWriter, r *http.Request) bool {
		if c := callerOf(r); !c.Trusted() {
			server.WriteError(w, http.StatusForbidden, "Only an app can change this setting.")
			return true
		}
		return false
	}
	return []server.Route{
		{Pattern: "GET /v1/verify/machine", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			if deny(w, r) {
				return
			}
			v, err := m.Get()
			if err != nil {
				server.Fail(w, err)
				return
			}
			server.WriteJSON(w, http.StatusOK, v)
		}},
		{Pattern: "PUT /v1/verify/machine", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			if deny(w, r) {
				return
			}
			var in checks.VerifyMachineSettings
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&in); err != nil {
				server.WriteError(w, http.StatusBadRequest, errors.New("The body is not valid: "+err.Error()).Error())
				return
			}
			v, err := m.Set(in)
			if err != nil {
				server.Fail(w, err)
				return
			}
			server.WriteJSON(w, http.StatusOK, v)
		}},
	}
}
