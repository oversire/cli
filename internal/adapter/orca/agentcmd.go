package orca

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/session"
)

const (
	// opencodeID is the Orca id of OpenCode. Its TUI has no model flag: it reads the model from its config.
	opencodeID = "opencode"
	// opencodeEnv holds an opencode config as JSON. Orca sets it for a launch with a model.
	opencodeEnv = "OPENCODE_CONFIG_CONTENT"
	// opencodeConfigMax is the largest OPENCODE_CONFIG_CONTENT that Orca accepts.
	opencodeConfigMax = 1 << 20
)

// agentPlan is where a start of an Orca agent kind runs. A pane plan runs the command in a pane that the
// driver makes, with Env. An own-tab plan goes through `orca agent launch`, and Why says why.
type agentPlan struct {
	Pane    bool
	Command string
	Env     map[string]string
	Why     string
}

// planAgent plans the start of the agent kind id with the model and the effort. The driver can give the
// model in a pane when the kind takes a model flag, or when opencode takes it from its config (base is the
// OPENCODE_CONFIG_CONTENT of the daemon). Else Orca starts the kind in its own tab.
func planAgent(id, model, effort, base string) agentPlan {
	switch {
	case model == "":
		return agentPlan{Pane: true, Command: id}
	case id == opencodeID && effort == "":
		if cfg, err := opencodeConfig(base, model); err == nil {
			return agentPlan{Pane: true, Command: id, Env: map[string]string{opencodeEnv: cfg}}
		}
		return agentPlan{Why: fmt.Sprintf("OverSire cannot give %s the model %s.", id, model)}
	case len(agentwire.ModelArgs(agentwire.Harness(id), model, "")) > 0:
		args := []string{id}
		for _, a := range agentwire.ModelArgs(agentwire.Harness(id), model, effort) {
			args = append(args, shellValue(a))
		}
		return agentPlan{Pane: true, Command: strings.Join(args, " ")}
	case effort != "":
		return agentPlan{Why: fmt.Sprintf("OverSire cannot give %s the effort %s.", id, effort)}
	}
	return agentPlan{Why: "OverSire does not know how to start " + id + "."}
}

// opencodeConfig gives the OPENCODE_CONFIG_CONTENT of an opencode start on model: the JSON of base (or an
// empty object) with the top-level model set, as Orca does.
func opencodeConfig(base, model string) (string, error) {
	cfg := map[string]json.RawMessage{}
	if strings.TrimSpace(base) != "" {
		if err := json.Unmarshal([]byte(base), &cfg); err != nil || cfg == nil {
			return "", errors.New("The OPENCODE_CONFIG_CONTENT of the daemon is not a JSON object.") //nolint:staticcheck // a person reads the text
		}
	}
	cfg["model"], _ = json.Marshal(model)
	out, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	if len(out) > opencodeConfigMax {
		return "", fmt.Errorf("The opencode config is over %d bytes.", opencodeConfigMax) //nolint:staticcheck // a person reads the text
	}
	return string(out), nil
}

// checkRuntimeAgent refuses a start of an agent kind that the driver cannot do. The kind starts itself,
// so it takes no command, no env and no account. Orca takes an effort only with a model.
func checkRuntimeAgent(r session.LaunchRequest) error {
	id := r.RuntimeAgent
	if !agentName.MatchString(id) {
		return fmt.Errorf("The agent kind %q is not valid.", id) //nolint:staticcheck // a person reads the text
	}
	switch {
	case r.Command != "":
		return fmt.Errorf("The agent kind %s starts itself, so it takes no command.", id) //nolint:staticcheck // a person reads the text
	case len(r.Env) > 0 || len(r.EnvSecrets) > 0:
		return fmt.Errorf("The agent kind %s starts itself, so it takes no env.", id) //nolint:staticcheck // a person reads the text
	case r.DefinedAccount != "":
		return fmt.Errorf("The agent kind %s starts itself, so it takes no account.", id) //nolint:staticcheck // a person reads the text
	case r.Effort != "" && r.Model == "":
		return fmt.Errorf("The effort of %s needs a model.", id) //nolint:staticcheck // a person reads the text
	}
	// The values go into the command of a pane.
	for _, v := range []struct{ value, label string }{{r.Model, "model"}, {r.Effort, "effort"}} {
		if v.value != "" && !modelValue.MatchString(v.value) {
			return fmt.Errorf("The %s %q is not valid.", v.label, v.value) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// WithStartScripts sets the folder of the start scripts of the panes that need an env. The driver writes
// them only when it has no visor.
func (o *Orca) WithStartScripts(dir string) *Orca {
	o.scripts = dir
	return o
}

// startScript writes the start script of a pane that needs an env: a 0700 file in the script folder that
// exports the env, moves into dir and runs argv. The script removes itself when it starts, as the script
// of the visor does: the config of opencode can hold a key. Orca has no env option for a pane. The script
// is not a user command, so checkCommand does not apply to it.
func (o *Orca) startScript(dir string, env map[string]string, argv []string) (string, error) {
	if o.scripts == "" {
		return "", errors.New("This Orca driver has no folder for a start script, so it cannot set the env of an agent.") //nolint:staticcheck // a person reads the text
	}
	var s strings.Builder
	s.WriteString("#!/bin/sh\nrm -f -- \"$0\"\n")
	for _, k := range slices.Sorted(maps.Keys(env)) {
		fmt.Fprintf(&s, "export %s=%s\n", k, shellQuote(env[k]))
	}
	if dir != "" {
		fmt.Fprintf(&s, "cd %s || exit 1\n", shellQuote(dir))
	}
	s.WriteString("exec")
	for _, a := range argv {
		s.WriteString(" " + shellQuote(a))
	}
	s.WriteString("\n")
	if err := os.MkdirAll(o.scripts, 0o700); err != nil {
		return "", fmt.Errorf("make the folder of the start scripts: %w", err)
	}
	f, err := os.CreateTemp(o.scripts, "start-*.sh")
	if err != nil {
		return "", fmt.Errorf("write the start script: %w", err)
	}
	path := f.Name()
	_, werr := f.WriteString(s.String())
	cerr := f.Close()
	if werr == nil {
		// CreateTemp makes the file 0600.
		werr = os.Chmod(path, 0o700)
	}
	if werr != nil || cerr != nil {
		os.Remove(path)
		return "", fmt.Errorf("write the start script: %w", errors.Join(werr, cerr))
	}
	return path, nil
}

// paneCommand is the command of a pane. With an env, the command runs from a start script that exports
// the env and moves into dir; the pane is then a shell of the workspace. With no env, the command moves
// into dir itself when dir is set.
func (o *Orca) paneCommand(dir string, env map[string]string, command string) (string, error) {
	if len(env) == 0 {
		if dir == "" {
			return command, nil
		}
		return inDir(dir, command), nil
	}
	script, err := o.startScript(dir, env, []string{"sh", "-c", command})
	if err != nil {
		return "", err
	}
	return "sh " + shellQuote(script), nil
}

// shellValue keeps a model or an effort value safe to type into a shell: a plain value stays as it is,
// the others go in single quotes.
func shellValue(v string) string {
	if plainValue.MatchString(v) {
		return v
	}
	return shellQuote(v)
}

// shellQuote puts s in single quotes.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
