package hooks

import (
	_ "embed"
	"path/filepath"

	"github.com/oversire/cli/internal/session"
)

//go:embed plugins/omp.ts
var ompTS []byte

var ompPlugin = plugin{ //nolint:gochecknoglobals // a fixed table that no code changes
	file:     ".omp/agent/extensions/oversire-hook.ts",
	agentDir: ".omp/agent",
	tmpl:     ompTS,
	tools:    map[string]string{"bash": "Bash"},
}

// OMP hooks the extension folder of omp (oh-my-pi). It has the gate only, with no session events yet.
type OMP struct{}

func (OMP) Name() string { return "omp" }

func (OMP) ConfigPath(home string) string {
	return filepath.Join(home, filepath.FromSlash(ompPlugin.file))
}

func (OMP) AgentDir(home string) string {
	return filepath.Join(home, filepath.FromSlash(ompPlugin.agentDir))
}

func (OMP) Install(cfg []byte, exe string) ([]byte, error) { return ompPlugin.install(cfg, exe) }

func (OMP) Remove(cfg []byte) ([]byte, error) { return ompPlugin.remove(cfg) }

func (o OMP) Status(cfg, _ []byte) session.HarnessHooks {
	return session.HarnessHooks{Name: o.Name(), Hooks: ompPlugin.state(cfg)}
}

func (OMP) Exes(cfg []byte) []string {
	if exe, ok := pluginExe(cfg); ok {
		return []string{exe}
	}
	return nil
}

func (OMP) Map(Event) (session.Patch, bool) { return session.Patch{}, false }

func (OMP) Reply() []byte { return []byte("{}\n") }

func (OMP) Deny(reason string) []byte { return denyReply(reason) }

func (OMP) Normalize(payload []byte) []byte { return ompPlugin.normalize(payload) }
