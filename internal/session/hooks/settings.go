package hooks

import (
	"slices"

	"github.com/oversire/cli/internal/core/config"

	"github.com/oversire/cli/internal/session"
)

// Settings reads and writes the hook switches in config.json of this machine.
type Settings struct{ paths config.Paths }

func NewSettings(p config.Paths) *Settings { return &Settings{paths: p} }

func (s *Settings) Get() (session.HookSettings, error) {
	cfg, _, err := s.paths.LoadConfig()
	if err != nil {
		return session.HookSettings{}, err
	}
	v := cfg.VerifyRedirect()
	return session.HookSettings{CIRedirect: cfg.CIRedirect(), VerifyRedirect: &v}, nil
}

// Set writes the switches and gives the new value.
func (s *Settings) Set(v session.HookSettings) (session.HookSettings, error) {
	cfg, _, err := s.paths.LoadConfig()
	if err != nil {
		return session.HookSettings{}, err
	}
	if cfg.Hooks == nil {
		cfg.Hooks = &config.HooksConfig{}
	}
	cfg.Hooks.CIRedirect = &v.CIRedirect
	if v.VerifyRedirect != nil {
		cfg.Hooks.VerifyRedirect = v.VerifyRedirect
	}
	if err := s.paths.SaveConfig(cfg); err != nil {
		return session.HookSettings{}, err
	}
	on := cfg.VerifyRedirect()
	return session.HookSettings{CIRedirect: v.CIRedirect, VerifyRedirect: &on}, nil
}

// Removed gives the harnesses whose hooks the user removed.
func (s *Settings) Removed() ([]string, error) {
	cfg, _, err := s.paths.LoadConfig()
	if err != nil {
		return nil, err
	}
	return cfg.HooksRemoved(), nil
}

// SetRemoved records or clears the removal of the hooks of a harness. It keeps the other switches.
func (s *Settings) SetRemoved(harness string, removed bool) error {
	cfg, _, err := s.paths.LoadConfig()
	if err != nil {
		return err
	}
	list := cfg.HooksRemoved()
	if slices.Contains(list, harness) == removed {
		return nil
	}
	if cfg.Hooks == nil {
		cfg.Hooks = &config.HooksConfig{}
	}
	if removed {
		cfg.Hooks.Removed = append(slices.Clone(list), harness)
	} else {
		cfg.Hooks.Removed = slices.DeleteFunc(slices.Clone(list), func(n string) bool { return n == harness })
	}
	return s.paths.SaveConfig(cfg)
}
