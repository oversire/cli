package wire

import (
	"log/slog"
	"maps"
	"slices"

	"github.com/oversire/cli/internal/agent"
)

// CheckEnv checks the keys of Env and EnvSecrets, and the size of each value. An error never holds a value.
func (r LaunchRequest) CheckEnv() error { return agent.CheckLaunchEnv(r.Env, r.EnvSecrets) }

// EnvKeys gives the keys of Env and EnvSecrets, sorted.
func (r LaunchRequest) EnvKeys() []string {
	keys := slices.Collect(maps.Keys(r.Env))
	for k := range r.EnvSecrets {
		if _, ok := r.Env[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// AgentName is the OverSire agent name: Profile, else the base CLI.
func (r LaunchRequest) AgentName() string {
	if r.Profile != "" {
		return r.Profile
	}
	return r.Agent
}

// LogValue gives the env keys and never a value or the prompt.
func (r LaunchRequest) LogValue() slog.Value {
	attrs := []slog.Attr{slog.String("repo", r.Repo), slog.String("agent", r.Agent)}
	for _, a := range []struct{ k, v string }{{"key", r.Key}, {"profile", r.Profile}, {"model", r.Model}, {"workDir", r.WorkDir}} {
		if a.v != "" {
			attrs = append(attrs, slog.String(a.k, a.v))
		}
	}
	if r.Tab != nil {
		attrs = append(attrs, slog.String("tab", r.Tab.Key))
	}
	if keys := r.EnvKeys(); len(keys) > 0 {
		attrs = append(attrs, slog.Any("envKeys", keys))
	}
	return slog.GroupValue(attrs...)
}
