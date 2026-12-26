// Package orca drives the Orca of this machine through the Orca CLI. Each call has an argument array and --json.
// The daemon talks only to its own Orca: no call has --environment. Watcher keeps the session book in line with it.
package orca

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	agentvisor "github.com/trebi-ai/agent-visor"
	vorca "github.com/trebi-ai/agent-visor/backend/orca"
	agentwire "github.com/trebi-ai/agent-wire"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/digest"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/vendors"
)

const (
	ID      = "orca"
	MacPath = "/Applications/Orca.app/Contents/Resources/bin/orca"
	// account is the account id of the session refs. The app puts the machine name in its place.
	account = "local"
)

// Runner runs one child process.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// Error is an error answer of the Orca CLI. LeafID is the pane that a terminal split that timed out can still make.
// OperationID is the launch that a lost reply can retry.
type Error struct {
	Code, Message string
	LeafID        string
	OperationID   string
}

func (e *Error) Error() string { return e.Message + " (" + e.Code + ")" }

// FindCLI gives the Orca CLI of the app on macOS, else orca on PATH. ok is false when there is none.
func FindCLI(lookPath func(string) (string, error)) (path string, ok bool) {
	if st, err := os.Stat(MacPath); err == nil && !st.IsDir() {
		return MacPath, true
	}
	p, err := lookPath("orca")
	return p, err == nil
}

// visorRunner gives the Runner to the Orca CLI of agent-visor. Its calls take a slot too.
type visorRunner struct{ o *Orca }

func (v visorRunner) Run(ctx context.Context, exe string, args []string) ([]byte, []byte, error) {
	release, err := v.o.slot(ctx, args)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	stdout, stderr, err := v.o.run.Run(ctx, exe, args, nil)
	if writes(args) {
		v.o.gate.Touch()
	}
	return stdout, stderr, err
}

// Host is the part of the visor that the driver uses.
type Host interface {
	Start(ctx context.Context, spec agentvisor.StartSpec) (agentvisor.Session, error)
	Send(ctx context.Context, id string, in agentvisor.Input) (agentvisor.Delivery, error)
	Stop(ctx context.Context, id string) error
	Sessions(ctx context.Context, f agentvisor.Filter) ([]agentvisor.Session, error)
}

// Backend is the orca backend of the visor.
type Backend interface {
	Binding(session string) (pane, terminal, worktree string, ok bool)
}

// agentName keeps the agent command safe to type into a shell.
var agentName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

type Orca struct {
	exe       string
	run       Runner
	cli       *vorca.CLI
	host      Host      // nil: the driver starts the terminals itself
	backend   Backend   // nil with host
	gate      *PollGate // the shared read of the visor backend; nil: each reader calls Orca
	stat      func(string) (os.FileInfo, error)
	shellWait time.Duration
	sendWait  time.Duration // between tries of a prompt that Orca did not send
	// digests gives the transcript reader of a harness.
	digests func(harness string) (digest.Reader, error)
	now     func() time.Time

	pairing *Pairing // nil: the views are text only
	tabs    *TabBook // nil: the driver makes no tabs (WithTabs)
	log     *slog.Logger

	slots chan struct{}             // the Orca processes that run now
	reads *runtime.Shared[[]string] // the screen of each terminal, for readShare
	// agents and models keep the agent kinds of Orca and the models of each (agent, repo) for 10 minutes.
	agents *runtime.Shared[[]session.RuntimeAgent]
	models *runtime.Shared[agentdef.AgentModels]

	scripts string // the folder of the start scripts with no visor (WithStartScripts)
}

// The limits of the Orca CLI calls (OVERSIRE-427). Each call starts a process that talks to the Orca app.
const (
	maxCalls  = 4
	readShare = time.Second // reads of one terminal within this time share one call
)

func New(exe string, run Runner) *Orca {
	o := &Orca{exe: exe, run: run, stat: os.Stat, shellWait: 300 * time.Millisecond, sendWait: 3 * time.Second, digests: digest.ForUser, now: time.Now,
		log: slog.Default(), slots: make(chan struct{}, maxCalls)}
	o.cli = vorca.NewCLI(exe, visorRunner{o})
	now := func() time.Time { return o.now() }
	o.reads = runtime.NewShared[[]string](readShare, 30*time.Second, false, now)
	o.agents = runtime.NewShared[[]session.RuntimeAgent](agentsTTL, agentsWait, false, now)
	o.models = runtime.NewShared[agentdef.AgentModels](agentsTTL, modelsWait, true, now)
	return o
}

// WithLog sets the logger of the calls that can fail with no harm to the start.
func (o *Orca) WithLog(log *slog.Logger) *Orca {
	o.log = log
	return o
}

// slot waits for a free process slot. A call that waits stops when ctx ends.
// `terminal wait` takes no slot: it waits up to 45 s for an agent, and Orca does no work in that time.
func (o *Orca) slot(ctx context.Context, args []string) (release func(), err error) {
	if len(args) >= 2 && args[0] == "terminal" && args[1] == "wait" {
		return func() {}, nil
	}
	select {
	case o.slots <- struct{}{}:
		return func() { <-o.slots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("orca: no free call slot: %w", ctx.Err())
	}
}

// WithVisor runs the sessions in the orca backend of the visor. The backend follows each session,
// and the driver reads the Orca state from its last poll.
func (o *Orca) WithVisor(h Host, b Backend) *Orca {
	o.host, o.backend = h, b
	return o
}

// WithGate makes the readers use the shared read of the visor backend.
func (o *Orca) WithGate(g *PollGate) *Orca {
	o.gate = g
	return o
}

// WithPairing turns on the live view through a paired device.
func (o *Orca) WithPairing(p *Pairing) *Orca {
	o.pairing = p
	return o
}

func (o *Orca) ID() string { return ID }

// Launch opens an agent session in the workspace with the request name, then sends the prompt once.
// A workspace with that name at the repo path is used again. A new workspace gets a fallback shell,
// and the agent command goes into it. With InPlace, a new terminal opens in the folder Repo.
// With Tab, the session is a new pane of the tab of the main workspace (tabTerminal), and the command
// starts in WorkDir, else in Repo.
// With RuntimeAgent, the agent kind of Orca starts through planAgent: in a pane when the driver can give
// it its model, else in its own tab through launchAgent, and the note says why.
func (o *Orca) Launch(ctx context.Context, _ runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	var none runtime.Started
	name, title, command, err := launchNames(r)
	if err != nil {
		return none, err
	}
	var env map[string]string
	if r.RuntimeAgent != "" {
		if err := checkRuntimeAgent(r); err != nil {
			return none, err
		}
		plan := planAgent(r.RuntimeAgent, r.Model, r.Effort, os.Getenv(opencodeEnv))
		if !plan.Pane {
			if r.Title == "" {
				title = name + " · " + r.RuntimeAgent
			}
			st, err := o.launchAgent(ctx, r, title)
			if err != nil {
				return none, err
			}
			st.Note = r.RuntimeAgent + " opens in its own tab: " + plan.Why
			return st, nil
		}
		command, env = plan.Command, plan.Env
	} else if command, err = withModel(r.Agent, command, r.Model, r.Effort); err != nil {
		return none, err
	}
	if o.host != nil {
		return o.launchInVisor(ctx, r, name, title, command, env)
	}
	return o.launchInTerminal(ctx, r, name, title, command, env)
}

// launchNames checks the request. It gives the workspace name, the tab title and the start command.
func launchNames(r session.LaunchRequest) (name, title, command string, err error) {
	name = r.WorkspaceName()
	if r.InPlace {
		name = r.Title
	}
	if name == "" {
		return "", "", "", errors.New("A launch needs a name or an item.") //nolint:staticcheck // a person reads the text
	}
	if !agentName.MatchString(r.Agent) {
		return "", "", "", fmt.Errorf("The agent name %q is not valid.", r.Agent) //nolint:staticcheck // a person reads the text
	}
	title = r.Title
	if title == "" {
		title = name
	}
	command = AgentCommand(r.Agent, name)
	if r.Command != "" {
		if err := checkCommand(r.Agent, r.Command); err != nil {
			return "", "", "", err
		}
		command = r.Command
	}
	return name, title, command, nil
}

// launchInTerminal starts the session with no visor: the driver makes the terminal and sends the prompt.
func (o *Orca) launchInTerminal(ctx context.Context, r session.LaunchRequest, name, title, command string, env map[string]string) (runtime.Started, error) {
	var none runtime.Started
	if r.DefinedAccount != "" {
		return none, fmt.Errorf("This Orca driver has no visor, so it cannot start an agent with the account %s.", r.DefinedAccount) //nolint:staticcheck // a person reads the text
	}
	if len(r.Env) > 0 {
		return none, errors.New("This Orca driver has no visor, so it cannot set the env of an agent.") //nolint:staticcheck // a person reads the text
	}
	t, err := o.openTerminal(ctx, r, name, title, command, env)
	if err != nil {
		return none, err
	}
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: account}, ID: t.Worktree}, ID: t.Handle}
	if err := o.waitIdle(ctx, t.Handle, name); err != nil {
		return none, o.abandon(ctx, t.Handle, err)
	}
	started, err := o.sendPrompt(ctx, ref, r.Prompt)
	if err != nil {
		return none, o.abandon(ctx, t.Handle, fmt.Errorf("The agent started in %s, but Orca did not send the prompt: %w", name, err)) //nolint:staticcheck // a person reads the text
	}
	return runtime.Started{Session: ref, PaneKey: t.paneKey(), TurnStarted: started}, nil
}

// openTerminal runs the command in a pane of a tab, in a terminal of the folder, or in the workspace.
func (o *Orca) openTerminal(ctx context.Context, r session.LaunchRequest, name, title, command string, env map[string]string) (terminal, error) {
	var err error
	switch {
	case r.Tab != nil:
		if command, err = o.paneCommand(cmp.Or(r.WorkDir, r.Repo), env, command); err != nil {
			return terminal{}, err
		}
		return o.tabTerminal(ctx, r, command)
	case r.InPlace:
		// The terminal opens in the folder Repo, so the start script needs no cd.
		if command, err = o.paneCommand("", env, command); err != nil {
			return terminal{}, err
		}
		return o.createTerminal(ctx, "path:"+r.Repo, title, command)
	}
	if command, err = o.paneCommand("", env, command); err != nil {
		return terminal{}, err
	}
	return o.workspaceTerminal(ctx, r, name, title, command)
}

// inDir makes the command start in dir. The driver uses it after checkCommand, which refuses the operator.
func inDir(dir, command string) string {
	return "cd " + shellQuote(dir) + " && " + command
}

// launchWait is the timeout of `orca agent launch`: Orca makes the tab, starts the agent and sends the prompt.
const launchWait = 120 * time.Second

// launchAgent starts an agent kind of Orca in its own tab: the fall back of a start that the driver cannot
// run in a pane. The tab gets the title. The tab book does not know the tab.
func (o *Orca) launchAgent(ctx context.Context, r session.LaunchRequest, title string) (runtime.Started, error) {
	var none runtime.Started
	id := r.RuntimeAgent
	installed, err := o.Agents(ctx)
	if err != nil {
		return none, err
	}
	if !slices.ContainsFunc(installed, func(a session.RuntimeAgent) bool { return a.ID == id }) {
		return none, &Error{Code: "agent_not_installed", Message: "Orca does not list the agent " + id + "."}
	}
	sel, err := o.agentWorkspace(ctx, r, r.WorkspaceName())
	if err != nil {
		return none, err
	}
	args := []string{"agent", "launch", "--agent", id, "--worktree", sel, "--surface", "terminal"}
	if r.Prompt != "" {
		args = append(args, "--prompt", r.Prompt)
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Effort != "" {
		args = append(args, "--effort", r.Effort)
	}
	raw, err := o.runLaunch(ctx, args)
	if err != nil {
		return none, err
	}
	var made struct {
		Outcome struct {
			Kind    string `json:"kind"`
			Handle  string `json:"handle"`
			PaneKey string `json:"paneKey"`
		} `json:"outcome"`
		WorktreeID string `json:"worktreeId"`
		Prompt     struct {
			Outcome string `json:"outcome"`
		} `json:"prompt"`
	}
	if err := json.Unmarshal(raw, &made); err != nil {
		return none, fmt.Errorf("orca agent launch: %w", err)
	}
	if made.Outcome.Kind != "terminal" || made.Outcome.Handle == "" {
		return none, errors.New("Orca did not give the terminal of " + id + ".")
	}
	if _, err := o.call(ctx, 20*time.Second, "terminal", "rename", "--terminal", made.Outcome.Handle, "--title", title); err != nil {
		o.log.WarnContext(ctx, "orca: tab title", "terminal", made.Outcome.Handle, "err", err)
	}
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: account}, ID: cmp.Or(made.WorktreeID, strings.TrimPrefix(sel, "id:"))}, ID: made.Outcome.Handle}
	// handed-to-terminal: the prompt rode the launch command of the agent, so a turn starts.
	turn := r.Prompt != "" && made.Prompt.Outcome == "handed-to-terminal"
	return runtime.Started{Session: ref, PaneKey: made.Outcome.PaneKey, TurnStarted: turn}, nil
}

// runLaunch runs `agent launch`. A lost reply does not mean that the launch failed: Orca runs the same launch again.
func (o *Orca) runLaunch(ctx context.Context, args []string) (json.RawMessage, error) {
	raw, err := o.call(ctx, launchWait, args...)
	var e *Error
	if errors.As(err, &e) && e.Code == "agent_session_operation_unknown" && e.OperationID != "" {
		o.log.InfoContext(ctx, "orca: the reply of the launch was lost; wait for the launch", "operation", e.OperationID)
		return o.call(ctx, launchWait, append(args, "--retry-launch", e.OperationID)...)
	}
	return raw, err
}

// agentWorkspace gives the Orca workspace of an own-tab start: the main workspace of the repo for a tab
// start or an in-place start, else the card of the item, found or made as workspaceTerminal does.
func (o *Orca) agentWorkspace(ctx context.Context, r session.LaunchRequest, name string) (string, error) {
	if r.Tab != nil || r.InPlace {
		main, err := o.mainWorkspace(ctx, r.Repo)
		return "id:" + main, err
	}
	card, err := o.findWorkspace(ctx, r.Repo, name)
	if err == nil && card == "" {
		card, err = o.createWorkspace(ctx, r)
	}
	return "id:" + card, err
}

// launchInVisor starts the session in the orca backend of the visor. The backend writes the
// command into a start script, waits until the agent is idle and sends the prompt. env is the env of the
// plan of an agent kind: it goes into the script too.
// With Tab, the driver makes a shell pane of the tab, and the backend types the script into it.
func (o *Orca) launchInVisor(ctx context.Context, r session.LaunchRequest, name, title, command string, env map[string]string) (runtime.Started, error) {
	var none runtime.Started
	spec := agentvisor.StartSpec{
		Kind: vorca.Kind, Role: agentvisor.RoleAgent, Harness: r.Agent, Title: title, WorkingDir: r.Repo,
		Prompt: r.Prompt, Command: []string{"sh", "-c", command}, Labels: map[string]string{},
		// The backend writes the env into a 0700 start script that removes itself: no value in argv or in the terminal.
		Env: r.Env,
	}
	if len(env) > 0 {
		spec.Env = make(map[string]string, len(r.Env)+len(env))
		maps.Copy(spec.Env, r.Env)
		maps.Copy(spec.Env, env)
	}
	switch {
	case r.Tab != nil:
		t, err := o.tabTerminal(ctx, r, "")
		if err != nil {
			return none, err
		}
		o.waitPane(ctx, t.Worktree, t.Handle)
		spec.Labels[vorca.LabelWorktree] = t.Worktree
		spec.Labels[vorca.LabelShell] = t.Handle
		spec.WorkingDir = cmp.Or(r.WorkDir, r.Repo)
	case !r.InPlace:
		ws, err := o.cli.EnsureWorkspace(ctx, vorca.WorkspaceSpec{Repo: r.Repo, Name: name, BaseBranch: r.BaseBranch, Comment: r.WorkspaceNote()}, o.shellWait)
		if vorca.IsCode(err, "repo_not_found") {
			return none, &Error{Code: "repo_not_found", Message: "Orca has no workspace at " + r.Repo}
		}
		if err != nil {
			return none, err
		}
		spec.Labels[vorca.LabelWorktree] = ws.ID
		if ws.Shell != "" {
			spec.Labels[vorca.LabelShell] = ws.Shell
		}
		if ws.Path != "" {
			spec.WorkingDir = ws.Path
		}
	}
	s, err := o.host.Start(ctx, spec)
	if err != nil {
		return none, fmt.Errorf("The agent did not start in %s: %w", name, err) //nolint:staticcheck // a person reads the text
	}
	pane, handle, worktree, _ := o.backend.Binding(s.ID)
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: account}, ID: worktree}, ID: handle}
	return runtime.Started{Session: ref, PaneKey: pane, TurnStarted: r.Prompt != "" && s.State == agentvisor.StateRunning}, nil
}

// visorSession gives the visor session of an Orca terminal. ok is false for a terminal that the
// visor does not follow.
func (o *Orca) visorSession(ctx context.Context, terminal string) (string, bool) {
	if o.host == nil || terminal == "" {
		return "", false
	}
	ss, err := o.host.Sessions(ctx, agentvisor.Filter{Kind: vorca.Kind, Labels: map[string]string{vorca.LabelTerminal: terminal}})
	if err != nil {
		return "", false
	}
	for _, s := range ss {
		if s.State != agentvisor.StateExited {
			return s.ID, true
		}
	}
	return "", false
}

// sendPrompt tries again two times while Orca says that it sent no input.
func (o *Orca) sendPrompt(ctx context.Context, s session.SessionRef, text string) (bool, error) {
	for i := 0; ; i++ {
		started, err := o.send(ctx, s, text)
		var e *Error
		if err == nil || i == 2 || !errors.As(err, &e) || e.Code != "runtime_unavailable" {
			return started, err
		}
		select {
		case <-ctx.Done():
			return false, err
		case <-time.After(o.sendWait):
		}
	}
}

// abandon closes the terminal of a failed launch, so that a retry does not add a second agent.
func (o *Orca) abandon(ctx context.Context, handle string, err error) error {
	if _, cerr := o.call(context.WithoutCancel(ctx), 20*time.Second, "terminal", "close", "--terminal", handle); cerr != nil {
		return fmt.Errorf("%w The new terminal is still open in Orca.", err) //nolint:staticcheck // a person reads the text
	}
	return fmt.Errorf("%w OverSire closed the new terminal.", err) //nolint:staticcheck // a person reads the text
}

// terminal is one row of `terminal list`, or the terminal of `terminal create`.
type terminal struct {
	Handle   string `json:"handle"`
	Worktree string `json:"worktreeId"`
	Title    string `json:"title"`
	TabID    string `json:"tabId"`
	LeafID   string `json:"leafId"`
	PaneKey  string `json:"paneKey"`
	Recorded string `json:"recordedPaneKey"` // terminal list: the tab and leaf ids can be pty ids
	Orphaned bool   `json:"orphaned"`
}

// paneKey is <tabId>:<leafId>, the id of the session in the session book.
func (t terminal) paneKey() string {
	if t.PaneKey != "" {
		return t.PaneKey
	}
	if t.Recorded != "" {
		return t.Recorded
	}
	if t.TabID == "" || t.LeafID == "" {
		return ""
	}
	return t.TabID + ":" + t.LeafID
}

// workspaceTerminal finds or makes the workspace and starts the agent command in it.
func (o *Orca) workspaceTerminal(ctx context.Context, r session.LaunchRequest, name, title, command string) (terminal, error) {
	card, err := o.findWorkspace(ctx, r.Repo, name)
	if err != nil {
		return terminal{}, err
	}
	shell, ok := terminal{}, false
	if card == "" {
		if card, err = o.createWorkspace(ctx, r); err != nil {
			return terminal{}, err
		}
		shell, ok = o.waitShell(ctx, card)
	}
	t := shell
	if ok {
		if _, err := o.call(ctx, 20*time.Second, "terminal", "send", "--terminal", shell.Handle, "--text", command, "--enter"); err != nil {
			return terminal{}, err
		}
	} else if t, err = o.createTerminal(ctx, "id:"+card, title, command); err != nil {
		return terminal{}, err
	}
	t.Worktree = card
	return t, nil
}

func (o *Orca) createTerminal(ctx context.Context, worktree, title, command string) (terminal, error) {
	var made struct {
		Terminal terminal `json:"terminal"`
	}
	args := []string{"terminal", "create", "--worktree", worktree, "--title", title}
	if command != "" {
		args = append(args, "--command", command)
	}
	if err := o.callInto(ctx, 30*time.Second, &made, args...); err != nil {
		return terminal{}, err
	}
	if made.Terminal.Handle == "" {
		return terminal{}, errors.New("Orca made no terminal.") //nolint:staticcheck // a person reads the text
	}
	if made.Terminal.Worktree == "" {
		made.Terminal.Worktree = strings.TrimPrefix(worktree, "id:")
	}
	return made.Terminal, nil
}

func (o *Orca) findWorkspace(ctx context.Context, repo, name string) (string, error) {
	var ps struct {
		Worktrees []struct {
			ID          string `json:"worktreeId"`
			Path        string `json:"path"`
			DisplayName string `json:"displayName"`
			IsArchived  bool   `json:"isArchived"`
		} `json:"worktrees"`
	}
	if err := o.callInto(ctx, 20*time.Second, &ps, "worktree", "ps", "--limit", "500"); err != nil {
		return "", err
	}
	for _, w := range ps.Worktrees {
		if !w.IsArchived && w.Path == repo && strings.EqualFold(w.DisplayName, name) {
			return w.ID, nil
		}
	}
	return "", nil
}

// mainWorkspace gives the id of the main workspace of the repo path. A folder card with the same path
// is not the main workspace. It uses the shared read of the gate when no command changed Orca after it.
func (o *Orca) mainWorkspace(ctx context.Context, repo string) (string, error) {
	var rows []worktree
	if s, ok := o.gate.Last(); ok && !s.Dirty && len(s.Terminals) < gateLimit {
		rows = s.rows
	} else {
		var err error
		if rows, err = o.worktrees(ctx); err != nil {
			return "", err
		}
	}
	for _, w := range rows {
		if w.IsMain && !w.IsArchived && w.Path == repo {
			return w.ID, nil
		}
	}
	return "", &Error{Code: "repo_not_found", Message: "Orca has no main workspace at " + repo + ". Add the folder to Orca."}
}

func (o *Orca) createWorkspace(ctx context.Context, r session.LaunchRequest) (string, error) {
	args := []string{"worktree", "create", "--repo", "path:" + r.Repo, "--name", r.WorkspaceName()}
	if note := r.WorkspaceNote(); note != "" {
		args = append(args, "--comment", note)
	}
	if r.BaseBranch != "" {
		args = append(args, "--base-branch", r.BaseBranch)
	}
	var made struct {
		Worktree struct {
			ID string `json:"id"`
		} `json:"worktree"`
	}
	err := o.callInto(ctx, 30*time.Second, &made, args...)
	if e := (*Error)(nil); errors.As(err, &e) && e.Code == "repo_not_found" {
		return "", &Error{Code: e.Code, Message: "Orca has no workspace at " + r.Repo}
	}
	if err != nil {
		return "", err
	}
	if made.Worktree.ID == "" {
		return "", errors.New("Orca made no workspace.") //nolint:staticcheck // a person reads the text
	}
	return made.Worktree.ID, nil
}

// waitShell gives the fallback shell of a new workspace. ok is false when none shows up.
func (o *Orca) waitShell(ctx context.Context, card string) (terminal, bool) {
	return o.waitTerminal(ctx, card, func(t terminal) bool { return !t.Orphaned })
}

// waitPane waits until the terminals of the workspace show the pane. ok is false when it does not show up.
func (o *Orca) waitPane(ctx context.Context, card, handle string) bool {
	_, ok := o.waitTerminal(ctx, card, func(t terminal) bool { return t.Handle == handle })
	return ok
}

// waitTerminal polls the terminals of the workspace ten times until one passes ok. Each row has a handle.
func (o *Orca) waitTerminal(ctx context.Context, card string, ok func(terminal) bool) (terminal, bool) {
	for i := range 10 {
		var list struct {
			Terminals []terminal `json:"terminals"`
		}
		if o.callInto(ctx, 20*time.Second, &list, "terminal", "list", "--worktree", "id:"+card) == nil {
			for _, t := range list.Terminals {
				if t.Handle != "" && ok(t) {
					return t, true
				}
			}
		}
		if i < 9 {
			select {
			case <-ctx.Done():
				return terminal{}, false
			case <-time.After(o.shellWait):
			}
		}
	}
	return terminal{}, false
}

// waitIdle waits two times, since a cold start of the agent can take longer than one wait.
func (o *Orca) waitIdle(ctx context.Context, handle, name string) error {
	for range 2 {
		var r struct {
			Wait struct {
				Satisfied bool `json:"satisfied"`
			} `json:"wait"`
		}
		err := o.callInto(ctx, 60*time.Second, &r, "terminal", "wait", "--terminal", handle, "--for", "tui-idle", "--timeout-ms", "45000")
		if err == nil && r.Wait.Satisfied {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return &Error{Code: "not_started", Message: "The agent did not start in " + name}
}

// AgentCommand starts the agent. Claude gets the workspace name as its session name.
func AgentCommand(agent, name string) string {
	if agent == "claude" {
		return "claude -n '" + strings.ReplaceAll(name, "'", "") + "'"
	}
	return agent
}

// shellOperators may not show in a start command, also not in quotes.
var shellOperators = []string{";", "|", "&", "`", "$(", ">", "<", "\n"} //nolint:gochecknoglobals // a list that no one writes

// checkCommand accepts a start command only if its first word is the agent (or a path to it) and it has no shell operator.
func checkCommand(agent, cmd string) error {
	for _, op := range shellOperators {
		if strings.Contains(cmd, op) {
			if op == "\n" {
				op = "newline"
			}
			return fmt.Errorf("The command has the shell operator %s. The runner does not run it.", op) //nolint:staticcheck // a person reads the text
		}
	}
	words := strings.Fields(cmd)
	if len(words) == 0 || (words[0] != agent && !strings.HasSuffix(words[0], "/"+agent)) {
		return fmt.Errorf("The command must start with %s.", agent) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// modelValue keeps a model or effort value safe to type into a shell, in single quotes when needed.
var (
	modelValue = regexp.MustCompile(`^[A-Za-z0-9._/:@+=,\[\]-]+$`)
	plainValue = regexp.MustCompile(`^[A-Za-z0-9._/:@+=,-]+$`)
)

// Flags that set the model or the effort on some CLI. A command with one of them keeps its own value.
var (
	modelFlags  = []string{"--model", "-m"}                                                          //nolint:gochecknoglobals // a list that no one writes
	effortFlags = []string{"--effort", "--thinking", "--reasoning-effort", "model_reasoning_effort"} //nolint:gochecknoglobals // a list that no one writes
)

// withModel adds the agent-wire model and effort flags of the base CLI to the command.
// A flag that the command has already stays as it is: the command wins.
// A harness whose CLI has no model flag (opencode) refuses a model: its agent kind of Orca takes one.
func withModel(agent, command, model, effort string) (string, error) {
	h := agentwire.Harness(agent)
	if model != "" && slices.Contains(agentwire.Harnesses(), h) && len(agentwire.ModelArgs(h, model, "")) == 0 {
		return "", fmt.Errorf("OverSire cannot give a model to %s. Pick %s (Orca) to use a model.", agent, agent) //nolint:staticcheck // a person reads the text
	}
	words := strings.Fields(command)
	var add []string
	for _, v := range []struct {
		value, label string
		flags        []string
		args         []string
	}{
		{model, "model", modelFlags, agentwire.ModelArgs(h, model, "")},
		{effort, "effort", effortFlags, agentwire.ModelArgs(h, "", effort)},
	} {
		if v.value == "" || len(v.args) == 0 || hasAnyFlag(words, v.flags) {
			continue
		}
		if !modelValue.MatchString(v.value) {
			return "", fmt.Errorf("The %s %q is not valid.", v.label, v.value) //nolint:staticcheck // a person reads the text
		}
		for _, a := range v.args {
			add = append(add, shellValue(a))
		}
	}
	if len(add) == 0 {
		return command, nil
	}
	return command + " " + strings.Join(add, " "), nil
}

// hasAnyFlag is true when a word is one of the flags, sets it with =, or names it in -c key=value.
func hasAnyFlag(words, flags []string) bool {
	for _, w := range words {
		for _, f := range flags {
			if w == f || strings.HasPrefix(w, f+"=") || strings.HasPrefix(strings.Trim(w, `'"`), f+"=") {
				return true
			}
		}
	}
	return false
}

// Stop closes the pane of the session. A tab of the book with no live pane then leaves the book.
func (o *Orca) Stop(ctx context.Context, s session.SessionRef) error {
	defer o.reads.Clear(s.ID)
	if id, ok := o.visorSession(ctx, s.ID); ok {
		if err := o.host.Stop(ctx, id); err != nil {
			return err
		}
		o.forgetEmptyTab(ctx, s)
		return nil
	}
	if _, err := o.call(ctx, 20*time.Second, "terminal", "close", "--terminal", s.ID); err != nil {
		return err
	}
	o.forgetEmptyTab(ctx, s)
	return nil
}

func (o *Orca) Send(ctx context.Context, p session.SendPayload) error {
	_, err := o.Submit(ctx, p)
	return err
}

// Submit types the text into the terminal. Orca has no permission prompts, so a permission answer fails.
func (o *Orca) Submit(ctx context.Context, p session.SendPayload) (bool, error) {
	if p.Permission != nil {
		return false, errors.New("The orca runtime has no permission prompts. Answer the agent in its terminal.") //nolint:staticcheck // a person reads the text
	}
	if p.Answer != nil {
		return false, errors.New("The orca runtime has no runner questions. Answer the agent in Orca.") //nolint:staticcheck // a person reads the text
	}
	defer o.reads.Clear(p.Session.ID)
	if id, ok := o.visorSession(ctx, p.Session.ID); ok {
		d, err := o.host.Send(ctx, id, agentvisor.Input{Text: p.Text})
		return err == nil && d == agentvisor.DeliveryPrompted, err
	}
	return o.send(ctx, p.Session, p.Text)
}

// send is true when the agent started a turn on the text.
func (o *Orca) send(ctx context.Context, s session.SessionRef, text string) (bool, error) {
	var r struct {
		Send struct {
			Prompt struct {
				Stages []string `json:"stages"`
			} `json:"prompt"`
		} `json:"send"`
	}
	if err := o.callInto(ctx, 30*time.Second, &r, "terminal", "send", "--terminal", s.ID, "--text", text, "--enter", "--wait-submit", "15"); err != nil {
		return false, err
	}
	return slices.Contains(r.Send.Prompt.Stages, "turn_started"), nil
}

// Read gives the last lines of the screen without blank lines and rules. Reads of one terminal within readShare share one call.
func (o *Orca) Read(ctx context.Context, s session.SessionRef, lines int) ([]string, error) {
	all, err := o.reads.Get(ctx, s.ID, func(ctx context.Context) ([]string, error) { return o.screen(ctx, s.ID) })
	if err != nil {
		return nil, err
	}
	if lines > 0 && len(all) > lines {
		all = all[len(all)-lines:]
	}
	return slices.Clone(all), nil
}

// screen gives the lines of the visible screen of the terminal, with no blank lines and no rules.
func (o *Orca) screen(ctx context.Context, terminal string) ([]string, error) {
	var r struct {
		Terminal struct {
			Tail []string `json:"tail"`
		} `json:"terminal"`
	}
	if err := o.callInto(ctx, 20*time.Second, &r, "terminal", "read", "--terminal", terminal, "--screen"); err != nil {
		return nil, err
	}
	out := []string{}
	for _, l := range r.Terminal.Tail {
		l = strings.TrimSpace(strings.ReplaceAll(l, " ", " "))
		if l == "" || strings.Trim(l, "─") == "" {
			continue
		}
		out = append(out, l)
	}
	return out, nil
}

// ReadScrollback gives the last lines of the output, with blank lines.
func (o *Orca) ReadScrollback(ctx context.Context, s session.SessionRef, lines int) ([]string, error) {
	var r struct {
		Terminal struct {
			Tail []string `json:"tail"`
		} `json:"terminal"`
	}
	if err := o.callInto(ctx, 20*time.Second, &r, "terminal", "read", "--terminal", s.ID, "--limit", strconv.Itoa(max(lines, 1))); err != nil {
		return nil, err
	}
	out := make([]string, len(r.Terminal.Tail))
	for i, l := range r.Terminal.Tail {
		out[i] = strings.ReplaceAll(l, "\u00a0", " ")
	}
	return out, nil
}

// History finds the transcript of the agent in the terminal through orca search, then reads it.
// The session is the newest one of the agent at the workspace path with the terminal title as its name.
// The agent of a pane of a tab works in its group folder, so a search that finds nothing at the path
// runs again with no path. Orca gives the transcript path only for a session on this machine.
func (o *Orca) History(ctx context.Context, s session.SessionRef, b session.HistoryBudget) (session.SessionDigest, error) {
	var none session.SessionDigest
	var shown struct {
		Terminal struct {
			Title         string `json:"title"`
			WorktreePath  string `json:"worktreePath"`
			AgentIdentity string `json:"agentIdentity"`
		} `json:"terminal"`
	}
	if err := o.callInto(ctx, 20*time.Second, &shown, "terminal", "show", "--terminal", s.ID); err != nil {
		return none, err
	}
	t := shown.Terminal
	if t.AgentIdentity == "" {
		return none, fmt.Errorf("Orca knows no agent in the terminal %s.", s.ID) //nolint:staticcheck // a person reads the text
	}
	reader, err := o.digests(t.AgentIdentity)
	if err != nil {
		return none, err
	}
	// The agent puts a status glyph in front of the session name.
	name := strings.TrimLeftFunc(t.Title, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if name == "" || t.WorktreePath == "" {
		return none, fmt.Errorf("Orca gives no session name or path for the terminal %s.", s.ID) //nolint:staticcheck // a person reads the text
	}
	for _, path := range []string{t.WorktreePath, ""} {
		hits, err := o.search(ctx, name, t.AgentIdentity, path)
		if err != nil {
			return none, err
		}
		for _, h := range hits {
			if !strings.EqualFold(strings.TrimSpace(h.Title), name) {
				continue
			}
			if h.Source.FilePath == "" {
				return none, fmt.Errorf("Orca gives no transcript path for the session %q.", name) //nolint:staticcheck // a person reads the text
			}
			return reader.Digest(h.Source.FilePath, &b, session.DigestFromRunner)
		}
	}
	return none, fmt.Errorf("Orca found no %s session %q at %s.", t.AgentIdentity, name, t.WorktreePath) //nolint:staticcheck // a person reads the text
}

// searchHit is one session that orca search gives.
type searchHit struct {
	Title  string `json:"title"`
	Source struct {
		FilePath string `json:"filePath"`
	} `json:"source"`
}

// search gives the newest sessions of the agent with the name as the query. path limits them to a folder; empty is no limit.
func (o *Orca) search(ctx context.Context, name, agent, path string) ([]searchHit, error) {
	args := []string{"search", "--query", name, "--agent", agent}
	if path != "" {
		args = append(args, "--path", path)
	}
	var found struct {
		Hits []searchHit `json:"hits"`
	}
	if err := o.callInto(ctx, 30*time.Second, &found, append(args, "--sort", "newest", "--limit", "100")...); err != nil {
		return nil, err
	}
	return found.Hits, nil
}

func (o *Orca) callInto(ctx context.Context, timeout time.Duration, v any, args ...string) error {
	raw, err := o.call(ctx, timeout, args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("orca %s: %w", strings.Join(args[:2], " "), err)
	}
	return nil
}

// call runs the CLI and gives the result object. The timeout starts when the call has a slot.
func (o *Orca) call(ctx context.Context, timeout time.Duration, args ...string) (json.RawMessage, error) {
	release, err := o.slot(ctx, args)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	full := append(slices.Clone(args), "--json")
	stdout, stderr, runErr := o.run.Run(ctx, o.exe, full, nil)
	if writes(args) {
		o.gate.Touch()
	}
	command := strings.Join(args[:min(2, len(args))], " ")
	var reply struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
		Error  *replyError     `json:"error"`
	}
	if err := json.Unmarshal(stdout, &reply); err != nil {
		text := strings.TrimSpace(string(stderr))
		if text == "" && runErr != nil {
			text = runErr.Error()
		}
		if text == "" {
			text = "no JSON reply"
		}
		return nil, fmt.Errorf("orca %s: %s", command, text)
	}
	if reply.OK {
		if len(reply.Result) == 0 {
			return json.RawMessage("{}"), nil
		}
		return reply.Result, nil
	}
	e := &Error{Code: "error", Message: "orca " + command + " failed"}
	if reply.Error != nil {
		if reply.Error.Code != "" {
			e.Code = reply.Error.Code
		}
		if reply.Error.Message != "" {
			e.Message = reply.Error.Message
		}
		e.LeafID = reply.Error.leafID()
		e.OperationID = reply.Error.operationID()
	}
	return nil, e
}

// replyError is the error object of a CLI reply.
type replyError struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// retryLeaf finds the pane id in the text of a split that timed out: "--retry-split <leafId>".
var retryLeaf = regexp.MustCompile(`--retry-split (\S+)`)

// leafID gives the pane that a split that timed out can still make. Orca puts it in data.splitId and in the text.
func (e *replyError) leafID() string {
	var d struct {
		SplitID string `json:"splitId"`
	}
	if json.Unmarshal(e.Data, &d) == nil && d.SplitID != "" {
		return d.SplitID
	}
	if m := retryLeaf.FindStringSubmatch(e.Message); m != nil {
		return m[1]
	}
	return ""
}

// retryLaunch finds the operation id in the text of a lost launch reply. An operation id is the time in ms
// and 32 hex digits of a uuid: "--retry-launch <operationId>.".
var retryLaunch = regexp.MustCompile(`--retry-launch (\d{13}-[0-9a-f]{32})`)

// operationID gives the launch that a lost reply can retry. Orca puts it in data.operationId and in the text.
func (e *replyError) operationID() string {
	var d struct {
		OperationID string `json:"operationId"`
	}
	if json.Unmarshal(e.Data, &d) == nil && d.OperationID != "" {
		return d.OperationID
	}
	if m := retryLaunch.FindStringSubmatch(e.Message); m != nil {
		return m[1]
	}
	return ""
}
