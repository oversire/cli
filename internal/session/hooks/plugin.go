package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/session"
)

// pluginMarker starts line 1 of each plugin file that we write. It finds our file next to the files of the user.
const pluginMarker = "// : oversire-hook="

// pluginTimeout is how long a plugin waits for the hook command.
const pluginTimeout = 5 * time.Second

// pluginTick is the period of the OpenCode plugin check of a usage limit resume.
const pluginTick = 30 * time.Second

const exeLine = "const OVERSIRE_EXE = "

// ErrForeignFile tells that a file of the user is at the plugin path.
var ErrForeignFile = errors.New("a file that OverSire did not write is at the plugin path")

// plugin is a harness whose hooks are one JS file. file and agentDir are relative to the home folder.
// tools maps the vendor tool names to the Claude names.
type plugin struct {
	file, agentDir string
	tmpl           []byte
	tools          map[string]string
}

// render fills the template. The exe is a JSON string on its own line.
func (p plugin) render(exe string, timeout, tick time.Duration) []byte {
	q, _ := json.Marshal(exe)
	out := bytes.ReplaceAll(p.tmpl, []byte("__OVERSIRE_VERSION__"), []byte(strconv.Itoa(Version)))
	out = bytes.ReplaceAll(out, []byte("__OVERSIRE_EXE__"), q)
	out = bytes.ReplaceAll(out, []byte("__OVERSIRE_TIMEOUT_MS__"), []byte(strconv.FormatInt(timeout.Milliseconds(), 10)))
	return bytes.ReplaceAll(out, []byte("__OVERSIRE_TICK_MS__"), []byte(strconv.FormatInt(tick.Milliseconds(), 10)))
}

func ours(cfg []byte) bool {
	line, _, _ := bytes.Cut(cfg, []byte("\n"))
	return bytes.HasPrefix(line, []byte(pluginMarker))
}

// install gives the plugin file. It refuses to replace a file that we did not write.
func (p plugin) install(cfg []byte, exe string) ([]byte, error) {
	if len(cfg) > 0 && !ours(cfg) {
		return nil, ErrForeignFile
	}
	return p.render(exe, pluginTimeout, pluginTick), nil
}

// remove gives nil (delete the file) when the file is ours, else the file as it is.
func (p plugin) remove(cfg []byte) ([]byte, error) {
	if ours(cfg) {
		return nil, nil
	}
	return cfg, nil
}

// state gives missing, installed or outdated. A file that differs from the template is outdated.
func (p plugin) state(cfg []byte) session.HookState {
	if !ours(cfg) {
		return session.HooksMissing
	}
	if exe, ok := pluginExe(cfg); ok && bytes.Equal(cfg, p.render(exe, pluginTimeout, pluginTick)) {
		return session.HooksInstalled
	}
	return session.HooksOutdated
}

// pluginExe reads the binary path from the exe line of a plugin file.
func pluginExe(src []byte) (exe string, ok bool) {
	for _, line := range strings.Split(string(src), "\n") {
		rest, found := strings.CutPrefix(line, exeLine)
		if !found {
			continue
		}
		return exe, json.Unmarshal([]byte(strings.TrimSuffix(rest, ";")), &exe) == nil
	}
	return "", false
}

// normalize gives the payload with Claude tool names, and file_path for the edit tools.
// A payload that is not JSON stays as it is.
func (p plugin) normalize(payload []byte) []byte {
	var top map[string]json.RawMessage
	if json.Unmarshal(payload, &top) != nil {
		return payload
	}
	var name string
	if json.Unmarshal(top["tool_name"], &name) != nil || name == "" {
		return payload
	}
	if mapped, ok := p.tools[name]; ok {
		name = mapped
	}
	top["tool_name"], _ = json.Marshal(name)
	if name == "Edit" || name == "Write" {
		var in map[string]json.RawMessage
		if json.Unmarshal(top["tool_input"], &in) == nil && in["file_path"] == nil {
			for _, k := range []string{"path", "filePath"} {
				if v, ok := in[k]; ok {
					in["file_path"] = v
					top["tool_input"], _ = json.Marshal(in)
					break
				}
			}
		}
	}
	out, err := json.Marshal(top)
	if err != nil {
		return payload
	}
	return out
}
