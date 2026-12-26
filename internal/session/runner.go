package session

import (
	"github.com/oversire/cli/internal/agent"
)

// Report applies a session report of the oversire runtime as a wire patch. It does not block.
func (b *Book) Report(s RunnerSession) { b.Apply(RunnerPatch(s)) }

// RunnerPatch converts a session of the oversire runtime into a wire patch.
func RunnerPatch(s RunnerSession) Patch {
	str := func(v string) *string { return &v }
	state, reason := PhaseWorking, SessionReason("")
	switch s.State {
	case SessionQueued, SessionStarting:
		state = PhaseStarting
	case SessionWaitingInput:
		state, reason = PhaseWaiting, ReasonTurnEnd
	case SessionWaitingPermission:
		state, reason = PhaseWaiting, ReasonPermission
	case SessionDone:
		state = PhaseDone
	case SessionFailed:
		state, reason = PhaseFailed, ReasonError
	}
	question := ""
	if s.Question != nil && !s.State.Ended() {
		state, reason, question = PhaseWaiting, ReasonQuestion, s.Question.ID
	}
	p := Patch{
		ID: s.ID, Source: FromWire, At: s.UpdatedAt,
		Runtime: str(agent.RuntimeOversire), Harness: str(s.Agent), Workspace: str(s.Session.Workspace.ID),
		Repo: str(s.Repo), Branch: str(s.Branch),
		State: &state, Reason: &reason, Question: &question,
		End: s.State.Ended(),
	}
	view := s.View
	if view == "" {
		view = SessionViewChat
	}
	p.View = &view
	if s.Summary != "" {
		p.LastMessage = str(s.Summary)
	}
	if s.Permission != nil {
		p.Tool, p.ToolInput = str(s.Permission.Tool), str(s.Permission.Text)
	}
	return p
}

// EndRunnerSessions fails each live session of the oversire runtime that known does not have.
// The daemon calls it after the boot of the runtime, so that no session of a lost run stays live.
func (b *Book) EndRunnerSessions(known func(id string) bool) {
	b.mu.Lock()
	var stale []string
	for id, e := range b.byID {
		ended := e.s.State == PhaseDone || e.s.State == PhaseFailed || !e.ended.IsZero()
		if e.s.Runtime == agent.RuntimeOversire && !ended && !known(id) {
			stale = append(stale, id)
		}
	}
	b.mu.Unlock()
	for _, id := range stale {
		state, reason, msg := PhaseFailed, ReasonError, "The daemon stopped during the session."
		b.Apply(Patch{ID: id, Source: FromWire, State: &state, Reason: &reason, LastMessage: &msg, End: true})
	}
}
