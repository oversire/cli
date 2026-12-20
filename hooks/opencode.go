package hooks

import (
	"cmp"
	_ "embed"
	"path/filepath"

	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/wire"
)

//go:embed plugins/opencode.js
var openCodeJS []byte

var openCodePlugin = plugin{
	file:     ".config/opencode/plugins/oversire-hook.js",
	agentDir: ".config/opencode",
	tmpl:     openCodeJS,
	tools:    map[string]string{"shell": "Bash", "bash": "Bash", "edit": "Edit", "write": "Write"},
}

// OpenCode hooks the plugin folder of OpenCode. Agent "opencode2" is the name that Orca gives to OpenCode 2.
type OpenCode struct{ Agent string }

func (o OpenCode) Name() string { return cmp.Or(o.Agent, "opencode") }

func (OpenCode) ConfigPath(home string) string {
	return filepath.Join(home, filepath.FromSlash(openCodePlugin.file))
}

func (OpenCode) AgentDir(home string) string {
	return filepath.Join(home, filepath.FromSlash(openCodePlugin.agentDir))
}

func (OpenCode) Install(cfg []byte, exe string) ([]byte, error) {
	return openCodePlugin.install(cfg, exe)
}

func (OpenCode) Remove(cfg []byte) ([]byte, error) { return openCodePlugin.remove(cfg) }

func (o OpenCode) Status(cfg, _ []byte) wire.HarnessHooks {
	return wire.HarnessHooks{Name: o.Name(), Hooks: openCodePlugin.state(cfg)}
}

func (OpenCode) Exes(cfg []byte) []string {
	if exe, ok := pluginExe(cfg); ok {
		return []string{exe}
	}
	return nil
}

// Map uses the tool "question", not "AskUserQuestion": the question channel answers that one through the Claude form.
func (o OpenCode) Map(ev Event) (sessions.Patch, bool) {
	return eventMap{harness: o.Name(), questions: []string{"question"}}.patch(ev)
}

func (OpenCode) Reply() []byte { return []byte("{}\n") }

// Asks tells that the call needs the answer of the daemon.
func (OpenCode) Asks(event string) bool {
	switch event {
	case "StopFailure", LimitPending, LimitResume:
		return true
	}
	return false
}

func (OpenCode) Deny(reason string) []byte { return denyReply(reason) }

func (OpenCode) Normalize(payload []byte) []byte { return openCodePlugin.normalize(payload) }
