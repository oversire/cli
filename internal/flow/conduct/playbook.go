package conduct

import (
	"bytes"
	"cmp"
	"embed"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"text/template"

	"github.com/oversire/cli/internal/session"
)

//go:embed text/*.md
var texts embed.FS

// templates holds the playbook of the conductor and the prompt of a worker.
var templates = template.Must(template.New("").Funcs(template.FuncMap{"lower": strings.ToLower, "trim": strings.TrimSpace, //nolint:gochecknoglobals // the templates of the embedded texts
	"impactedTests": func() string { return session.ImpactedTests }}).ParseFS(texts, "text/*.md"))

// Texts gives the embedded text files.
func Texts() fs.FS { return texts }

// HarnessSteps is what changes with the harness of the conductor: how it starts a worker, how it continues one after
// a park, and what happens to the workers when the conductor stops. Spawn, Continue and Stops are Markdown lines.
// Kind is "subagent" or "session".
type HarnessSteps struct {
	Harness         string
	Kind            string
	Spawn, Continue string
	Stops, Note     string
}

// sessionSteps are the steps of a harness with no steps of its own: the workers are oversire worker sessions, which
// the daemon starts and wakes.
var sessionSteps = HarnessSteps{ //nolint:gochecknoglobals // a fixed table that no code changes
	Kind:     "session",
	Spawn:    "Run `oversire worker start KEY --run RUN --harness H`. H is the worker harness of the run. Add `--machine M` to start it on another machine of the run.",
	Continue: "The daemon wakes a parked session worker. Run `oversire worker wait --run RUN --timeout 8m` to get its report.",
	Stops:    "When this session stops, the workers go on.",
}

// harnessSteps are the steps of each harness that has its own. The workers of Codex are sessions until a live test
// of its subagents.
var harnessSteps = map[string]HarnessSteps{ //nolint:gochecknoglobals // a fixed table that no code changes
	"opencode":  opencodeSteps("opencode"),
	"opencode2": opencodeSteps("opencode2"),
	"claude": {
		Harness: "claude", Kind: "subagent",
		Spawn: "Call the Agent tool with `run_in_background: true`, `description` \"Work KEY\", `subagent_type` set to the worker agent of the run (default `general-purpose`), " +
			"and the text of the prompt file as `prompt`. Keep the agent id for the ticket.",
		Continue: "Send the continue text to the agent id with the SendMessage tool. Run `oversire pace wait` with `run_in_background: true`, so that you get its exit as a message.",
		Stops:    "When this session stops, the workers stop too. The run record keeps the state. Start the conductor again with the same words.",
	},
	"codex": {
		Harness: "codex", Kind: sessionSteps.Kind, Spawn: sessionSteps.Spawn, Continue: sessionSteps.Continue, Stops: sessionSteps.Stops,
		Note: "Codex has native subagents (`spawn_agent`, `send_input`). OverSire uses sessions until a live test.",
	},
}

// opencodeSteps gives the steps of an OpenCode conductor: its workers are subagents of its session.
func opencodeSteps(harness string) HarnessSteps {
	return HarnessSteps{Harness: harness, Kind: "subagent",
		Spawn: "Call the `subagent` tool with `agent` set to the worker agent of the run (default `general`), `description` \"Work KEY\", " +
			"and the text of the prompt file as `prompt`. Keep the session id that the tool gives for the ticket.",
		Continue: "Call the `subagent` tool with `sessionID` set to the id of the worker and the prompt `continue: the pace is back. Run oversire pace gate, then go on from your last commit.`",
		Stops:    "When this session stops, the workers go on. The OpenCode service keeps them."}
}

// Steps gives the steps of a harness. An empty or unknown harness gives the session steps, with Harness set to the
// name, or to "unknown".
func Steps(harness string) HarnessSteps {
	if s, ok := harnessSteps[harness]; ok {
		return s
	}
	s := sessionSteps
	s.Harness = cmp.Or(harness, "unknown")
	return s
}

// Harnesses gives the names of the harnesses that have their own steps, in order.
func Harnesses() []string { return slices.Sorted(maps.Keys(harnessSteps)) }

// PlaybookInput is the input of Playbook. With an empty Run, the commands have no --run flag.
type PlaybookInput struct {
	Version string
	Run     string
	Steps   HarnessSteps
}

// Playbook renders the conductor playbook: the loop and the rules of the conductor, with the steps of its harness.
func Playbook(in PlaybookInput) (string, error) {
	var b bytes.Buffer
	if err := templates.ExecuteTemplate(&b, "playbook.md", in); err != nil {
		return "", err
	}
	return b.String(), nil
}
