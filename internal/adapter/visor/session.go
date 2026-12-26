//go:build !windows

package visor

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

// session is the OverSire side of one visor session: the order, the item, the transcript,
// the open requests with their expiry, and the state of the reports.
type visorSession struct {
	id  string
	rt  *Runtime
	dir string
	// workdir is the visor workdir id of a session that this daemon started.
	workdir string
	// req is the launch request. It is empty for a session from before a restart of the daemon.
	req session.LaunchRequest
	// overseer is the session id of the overseer. An overseen session hides its asks until the overseer escalates.
	overseer string
	cancel   context.CancelFunc
	// ended closes when the session is done or failed.
	ended chan struct{}

	mu       sync.Mutex
	info     session.RunnerSession
	vid      string
	vstate   agentvisor.State
	vendorID string
	// slot is true while the session holds a slot.
	slot bool
	// moving is true while a handover runs.
	moving bool
	// live is false during the replay of the events at Boot: no reports and no expiry timers.
	live    bool
	log     *transcript
	turns   *turnLog
	partial string
	last    string
	lastErr string
	exitErr string
	// lastInput is the text of the last user input. output is true when agent events came after it.
	lastInput string
	output    bool
	// failure fails the session at its exit, also after a clean exit.
	failure     string
	stopped     bool
	permissions []*openPermission
	// question is the open AskUserQuestion request. rounds counts the questions of the session.
	question *openQuestion
	rounds   int
	// tokens counts Result.Usage of each turn.
	tokens int64
	// seq is the visor seq of the last event. msgs holds the last count of each model call since the last result.
	seq    uint64
	msgs   []agentwire.Usage
	msgIdx map[string]int
	// escalated shows the open asks to the user, also when the session is overseen.
	escalated bool

	// scan keeps one paths scan at a time. lastPaths is the set of the last report.
	scan      sync.Mutex
	lastPaths []string
}

func newSession(rt *Runtime, info session.RunnerSession, dir string) *visorSession {
	return &visorSession{
		id: info.ID, rt: rt, dir: dir, info: info, cancel: func() {}, ended: make(chan struct{}),
		log: &transcript{}, turns: newTurnLog(),
	}
}

// sessionOf makes a session from the labels of a visor session that this daemon did not start.
func sessionOf(rt *Runtime, vs agentvisor.Session) *visorSession {
	l := vs.Labels
	repo := l[labelRepo]
	var item *session.ItemRef
	if raw := l[labelItem]; raw != "" {
		var it session.ItemRef
		if json.Unmarshal([]byte(raw), &it) == nil {
			item = &it
		}
	}
	info := session.RunnerSession{
		ID: l[LabelSession], Runner: l[labelRunner], Order: l[labelOrder], Agent: vs.Harness, Repo: repo, Branch: l[labelBranch], Item: item,
		Session:   sessionRef(repo, l[labelKey], l[LabelSession]),
		State:     session.SessionStarting,
		StartedAt: vs.CreatedAt, UpdatedAt: vs.UpdatedAt,
	}
	s := newSession(rt, info, vs.WorkingDir)
	s.vstate, s.vendorID = vs.State, vs.VendorID
	s.overseer = l[labelOverseer]
	return s
}

func sessionRef(repo, key, id string) session.SessionRef {
	return session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: Local}, ID: filepath.Base(repo) + "/" + key}, ID: id}
}

// run waits for a slot and starts the session in the visor. A session with no slot at expires fails.
func (s *visorSession) run(ctx context.Context, expires time.Time) {
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.cancel = cancel
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		cancel()
	}
	if !expires.IsZero() {
		var stop func()
		wait, stop = context.WithDeadline(wait, expires)
		defer stop()
	}
	if err := s.rt.slots.Acquire(wait); err != nil {
		s.end("The order expired before a session slot was free.")
		return
	}
	s.mu.Lock()
	s.slot = true
	if s.stopped {
		s.finish("")
		s.mu.Unlock()
		return
	}
	s.change(session.SessionStarting)
	s.mu.Unlock()
	vs, err := s.rt.host.Start(ctx, s.spec())
	if err != nil {
		s.end(err.Error())
		return
	}
	s.rt.bind(s, vs)
	s.mu.Lock()
	stopped = s.stopped
	s.mu.Unlock()
	if stopped {
		_ = s.rt.host.Stop(ctx, vs.ID)
	}
}

func (s *visorSession) spec() agentvisor.StartSpec {
	labels := map[string]string{
		LabelRuntime: ID, LabelSession: s.id, labelOrder: s.info.Order, labelRepo: s.info.Repo, labelBranch: s.info.Branch,
		labelKey: s.key(), labelRunner: s.info.Runner,
	}
	mode, extraArgs := s.permission()
	promptKind := ""
	var raw map[string]any
	if s.overseer != "" {
		// Mode auto: the library allows each request, so the worker does not stop at each edit.
		labels[labelOverseer], mode, extraArgs, promptKind = s.overseer, agentwire.PermissionAuto, nil, string(session.OriginOverseer)
		// The git data of a worktree is outside the folder, so the Codex sandbox workspace-write refuses a commit.
		raw = map[string]any{"sandbox": "danger-full-access"}
	}
	if s.info.Item != nil {
		if data, err := json.Marshal(s.info.Item); err == nil {
			labels[labelItem] = string(data)
		}
	}
	return agentvisor.StartSpec{
		Kind: agentvisor.KindWire, Title: s.key(), Harness: s.req.Agent, Model: s.req.Model, Effort: s.req.Effort,
		Workdir: s.workdir, WorkingDir: s.dir, Instructions: s.instructions(), Prompt: s.req.Prompt,
		PromptKind:  promptKind,
		Permissions: agentvisor.Permissions{Mode: mode},
		ExtraArgs:   extraArgs,
		Labels:      labels,
		Env:         s.env(),
		Restart:     agentvisor.RestartPolicy{Mode: agentvisor.RestartResume, Prompt: restartPrompt},
		Raw:         raw,
	}
}

// permission maps LaunchRequest.Mode. agent-wire has no plan mode, so plan keeps the mode of the harness and adds the flag.
// An unknown mode is ask.
func (s *visorSession) permission() (agentwire.PermissionMode, []string) {
	switch agent.AgentMode(s.req.Mode) {
	case agent.ModeSkip:
		return agentwire.PermissionAuto, nil
	case agent.ModeAcceptEdits:
		return agentwire.PermissionAutoEdit, nil
	case agent.ModePlan:
		flags, _ := agent.ModeFlags(s.req.Agent, agent.ModePlan)
		return agentwire.PermissionInherit, flags
	}
	return agentwire.PermissionAsk, nil
}

// env is the env of the launch, then OVERSIRE_SESSION. The hook command drops the calls of a session with it,
// so the book has no copy of it.
func (s *visorSession) env() map[string]string {
	env := maps.Clone(s.req.Env)
	if env == nil {
		env = map[string]string{}
	}
	env["OVERSIRE_SESSION"] = s.id
	return env
}

// key is the workspace key: the part of the workspace id after the repo name.
func (s *visorSession) key() string {
	_, key, _ := strings.Cut(s.info.Session.Workspace.ID, "/")
	return key
}

func (s *visorSession) instructions() string {
	text := fmt.Sprintf("You work in the git worktree %s on the branch %s. Commit your changes to this branch.", s.dir, s.info.Branch)
	if s.req.InPlace {
		text = fmt.Sprintf("You work in the folder %s.", s.dir)
	}
	if s.req.Item != nil {
		text += fmt.Sprintf(" The task is %s: %s", s.req.Item.Key, s.req.Item.URL)
	}
	return text
}

// apply changes the session for one visor event.
func (s *visorSession) apply(e agentvisor.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.VendorID != "" {
		s.vendorID = e.VendorID
	}
	s.seq = e.Seq
	if s.info.State.Ended() {
		return
	}
	if !e.At.IsZero() {
		s.info.UpdatedAt = e.At.UTC()
	}
	switch e.Type {
	case agentvisor.EventSessionState:
		s.vstate = e.State
		s.onState()
	case agentvisor.EventUser:
		// A user event with no Input mark is the echo of the vendor. A send that the visor writes
		// again after a state error gives the same input twice, with no agent output between.
		if e.Input && (e.Text != s.lastInput || s.output) {
			s.lastInput, s.output = e.Text, false
			s.flushPartial()
			s.log.add("> " + e.Text)
			s.addTurn(session.RoleUser, e.Text, e.At, originOf(e.Kind))
		}
	case agentvisor.EventRequestClosed:
		s.closeRequest(e.RequestID)
	default:
		if ev, ok := e.Wire(); ok {
			s.output = true
			s.handle(ev, e.At)
		}
	}
}

// onState follows a new visor state. Call it with s.mu held.
func (s *visorSession) onState() {
	switch s.vstate {
	case agentvisor.StateExited:
		s.finish(cmp.Or(s.failure, s.exitErr))
	case agentvisor.StateLost:
		if s.live && s.vendorID == "" {
			s.lose()
			return
		}
		s.show()
	case agentvisor.StateStarting, agentvisor.StateRunning:
		s.exitErr = ""
		s.show()
	default:
		s.show()
	}
}

// lose fails a session that the visor lost and cannot resume. Call it with s.mu held.
func (s *visorSession) lose() {
	vid := s.vid
	s.finish("The agent process stopped before it gave a session id, so the session cannot resume.")
	go func() { _ = s.rt.host.Stop(context.Background(), vid) }()
}

// handle changes the session for one agent event. Call it with s.mu held.
func (s *visorSession) handle(ev agentwire.Event, at time.Time) {
	if s.keepPartial(ev) {
		return
	}
	switch ev.Type {
	case agentwire.EventAssistant:
		s.addText(ev.Text, at)
		// The agent went on, for example after an answer in a terminal.
		s.clearQuestion()
	case agentwire.EventTool:
		s.handleTool(ev.Tool, at)
	case agentwire.EventPermission:
		s.handlePermission(ev.Permission, at)
	case agentwire.EventUsage:
		if ev.Usage != nil && ev.Usage.MessageID != "" {
			s.keepMessage(*ev.Usage)
		}
	case agentwire.EventResult:
		s.endTurn(ev.Result, at)
	case agentwire.EventError:
		s.lastErr = cmp.Or(ev.Error, ev.Code)
		s.log.add("! " + s.lastErr)
		s.addTurn(session.RoleSystem, s.lastErr, at, "")
	case agentwire.EventExit:
		// The last classified error tells more than the exit status.
		if ev.Error != "" {
			s.exitErr = cmp.Or(s.lastErr, ev.Error)
		}
	}
}

// keepPartial keeps the streamed text of a turn. true: ev is a delta and has no other work. Call it with s.mu held.
func (s *visorSession) keepPartial(ev agentwire.Event) bool {
	if ev.Type == agentwire.EventAssistant && ev.Delta {
		s.partial += ev.Text
		return true
	}
	// The full block repeats its deltas (claude, codex). Keep only the deltas after it.
	if rest, ok := strings.CutPrefix(s.partial, ev.Text); ok && ev.Type == agentwire.EventAssistant && ev.Text != "" {
		s.partial = rest
	} else if flushes(ev.Type) {
		s.flushPartial()
	}
	return false
}

// handleTool adds a tool call to the log and the turns. Call it with s.mu held.
func (s *visorSession) handleTool(t *agentwire.ToolEvent, at time.Time) {
	if t == nil {
		return
	}
	if t.Status == "started" {
		s.log.add("· " + t.Name + " " + app.ClipWithEllipsis(t.Input, 200))
	}
	s.turns.tool(t, at.UTC())
}

// handlePermission keeps a question or a permission prompt. Call it with s.mu held.
func (s *visorSession) handlePermission(p *agentwire.Permission, at time.Time) {
	if p == nil {
		return
	}
	if p.Tool == askTool && s.askQuestion(p, at) {
		return
	}
	s.ask(p, at)
}

// endTurn reports the result of a turn. r can be nil. Call it with s.mu held.
func (s *visorSession) endTurn(r *agentwire.Result, at time.Time) {
	text := s.last
	if text == "" && r != nil {
		text = r.Text
	}
	s.info.Summary = tail(strings.TrimSpace(text), maxText)
	s.info.Error = ""
	if r != nil {
		// EventUsage of Codex has the total of the thread, so only the usage of the turn counts.
		u := r.Usage
		s.tokens += u.Input + u.Output + u.CacheRead + u.CacheCreation
		if r.IsError {
			s.info.Error = r.Text
		}
		if sink := s.rt.usage.Load(); sink != nil {
			(*sink).VisorUsage(session.VisorTurn{Session: s.id, Harness: s.info.Agent, HarnessSession: s.vendorID, Model: s.req.Model,
				Seq: s.seq, At: at.UTC(), Usage: u, Models: r.Models, Messages: slices.Clone(s.msgs)})
		}
	}
	s.msgs, s.msgIdx = nil, nil
	// The visor closes the open requests at the end of a turn.
	s.dropRequests()
	s.last = ""
	s.show()
	s.publish()
	s.scanPaths()
}

// keepMessage keeps the newest count of a model call. Call it with s.mu held.
func (s *visorSession) keepMessage(u agentwire.Usage) {
	if i, ok := s.msgIdx[u.MessageID]; ok {
		s.msgs[i] = u
		return
	}
	if s.msgIdx == nil {
		s.msgIdx = map[string]int{}
	}
	s.msgIdx[u.MessageID] = len(s.msgs)
	s.msgs = append(s.msgs, u)
}

// wake ends the replay of the session: it arms the expiry timers and reports the session.
func (s *visorSession) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.live = true
	if s.info.State.Ended() {
		// The report keeps the time of the end.
		if s.rt.report != nil {
			s.rt.report.Report(s.info)
		}
		return
	}
	for _, p := range s.permissions {
		s.arm(p)
	}
	switch {
	case s.vstate == agentvisor.StateExited:
		s.finish(cmp.Or(s.failure, s.exitErr))
	case s.vstate == agentvisor.StateLost && s.vendorID == "":
		s.lose()
	default:
		s.show()
		s.publish()
	}
}

// show sets the state from the visor state and the open requests, and reports a change.
// Call it with s.mu held.
func (s *visorSession) show() {
	if s.info.State.Ended() || s.vid == "" && s.vstate == "" {
		return
	}
	if len(s.permissions) > 0 {
		p := s.permissions[0].prompt
		s.info.Permission = &p
	} else {
		s.info.Permission = nil
	}
	state := session.SessionWorking
	switch {
	case s.vstate == agentvisor.StateStarting || s.vstate == agentvisor.StateLost:
		state = session.SessionStarting
	case len(s.permissions) > 0:
		state = session.SessionWaitingPermission
	case s.question != nil:
		state = session.SessionWaitingInput
	case s.vstate == agentvisor.StateIdle || s.vstate == agentvisor.StateSuspended:
		state = session.SessionWaitingInput
	}
	if state != s.info.State {
		s.change(state)
	}
}

// addText keeps one assistant text block. Call it with s.mu held.
func (s *visorSession) addText(text string, at time.Time) {
	if strings.TrimSpace(text) == "" {
		return
	}
	s.last = text
	s.log.add(text)
	s.addTurn(session.RoleAssistant, text, at, "")
}

// addTurn adds a turn to the chat view. Call it with s.mu held.
func (s *visorSession) addTurn(role session.TurnRole, text string, at time.Time, origin session.TurnOrigin) {
	s.turns.add(session.SessionTurn{Role: role, At: at.UTC(), Text: text, Origin: origin})
}

// originOf maps the kind of a visor input to the origin of a user turn.
func originOf(kind string) session.TurnOrigin {
	switch kind {
	case string(session.OriginOverseer):
		return session.OriginOverseer
	case agentvisor.InputKindRestart:
		return session.OriginSystem
	}
	return session.OriginUser
}

// flushes tells if an event ends the open text block. Status, thought, usage, limits and init events do not.
func flushes(t agentwire.EventType) bool {
	switch t {
	case agentwire.EventAssistant, agentwire.EventTool, agentwire.EventPermission,
		agentwire.EventResult, agentwire.EventError, agentwire.EventExit:
		return true
	}
	return false
}

func (s *visorSession) flushPartial() {
	if s.partial != "" {
		s.addText(s.partial, s.rt.now())
		s.partial = ""
	}
}

// started gives the visor session id, or an error when the session ended or has no visor session yet.
func (s *visorSession) started() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.info.State.Ended() {
		return "", fmt.Errorf("The session %s has ended.", s.id) //nolint:staticcheck // a person reads the text
	}
	if s.vid == "" {
		return "", fmt.Errorf("The session %s has not started yet.", s.id) //nolint:staticcheck // a person reads the text
	}
	return s.vid, nil
}

// say sends a user message. A message during a turn joins the turn or waits for its end.
// The visor resumes a suspended session first. An empty origin means user.
func (s *visorSession) say(ctx context.Context, text string, origin session.TurnOrigin) error {
	vid, err := s.started()
	if err != nil {
		return err
	}
	// A send at the end of the holder can see the old state (agent-visor 0.2.1). It goes again.
	for range 5 {
		if _, err = s.rt.host.Send(ctx, vid, agentvisor.Input{Text: text, Kind: string(cmp.Or(origin, session.OriginUser))}); !errors.Is(err, agentvisor.ErrState) {
			return err
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (s *visorSession) interrupt(ctx context.Context) error {
	vid, err := s.started()
	if err != nil {
		return err
	}
	return s.rt.host.Interrupt(ctx, vid)
}

func (s *visorSession) stop(ctx context.Context) error {
	s.mu.Lock()
	if s.info.State.Ended() {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	vid := s.vid
	cancel := s.cancel
	s.mu.Unlock()
	if vid == "" {
		cancel()
	} else if err := s.rt.host.Stop(ctx, vid); err != nil {
		return err
	}
	select {
	case <-s.ended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// dropQueued fails a session that waits for a slot, because the daemon stops.
func (s *visorSession) dropQueued() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vid == "" && !s.info.State.Ended() {
		s.finish("The daemon stopped before the session started.")
	}
}

// end makes the session done, or failed with reason. Only the first call has an effect.
func (s *visorSession) end(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finish(reason)
}

// finish is end with s.mu held. A stopped session is done.
func (s *visorSession) finish(reason string) {
	if s.info.State.Ended() {
		return
	}
	if s.stopped {
		reason = ""
	}
	s.flushPartial()
	s.dropRequests()
	state := session.SessionDone
	if reason != "" {
		state = session.SessionFailed
		s.info.Error = reason
		s.log.add("! " + reason)
		if reason != s.lastErr {
			s.addTurn(session.RoleSystem, reason, s.rt.now(), "")
		}
	}
	s.change(state)
	s.turns.close()
	if s.slot {
		s.slot = false
		s.rt.slots.Release()
	}
	s.cancel()
	close(s.ended)
	s.scanPaths()
}

// scanPaths reports the changed paths in the background. Call it with s.mu held.
func (s *visorSession) scanPaths() {
	if s.live {
		go s.reportPaths()
	}
}

// reportPaths sends the changed paths of an item session, only when the set changed since the last report.
func (s *visorSession) reportPaths() {
	pr, ok := s.rt.report.(PathsReporter)
	s.mu.Lock()
	item, repo, order := s.info.Item, s.info.Repo, s.info.Order
	s.mu.Unlock()
	if !ok || item == nil || s.rt.git == nil {
		return
	}
	s.scan.Lock()
	defer s.scan.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	paths, err := proc.NewGit(s.rt.git).Changed(ctx, filepath.Clean(repo), s.dir)
	if err != nil {
		return
	}
	p := session.NewItemPaths(*item, paths, s.rt.now())
	if slices.Equal(p.Paths, s.lastPaths) {
		return
	}
	s.lastPaths = p.Paths
	pr.ReportPaths(order, p)
}

// change sets the state and reports it. Call it with s.mu held.
func (s *visorSession) change(state session.RunnerSessionState) {
	s.info.State = state
	s.publish()
}

// publish reports the session. Call it with s.mu held, so that the reports keep their order.
func (s *visorSession) publish() {
	if !s.live {
		return
	}
	if s.info.Permission == nil && s.info.Question == nil {
		s.escalated = false
	}
	s.info.UpdatedAt = s.rt.now().UTC()
	if s.rt.report == nil {
		return
	}
	out := s.info
	if s.overseer != "" && !s.escalated {
		out.Permission, out.Question = nil, nil
	}
	s.rt.report.Report(out)
}
