package verify

import (
	"sync"
	"sync/atomic"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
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
