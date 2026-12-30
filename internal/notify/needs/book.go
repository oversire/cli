// Package needs gives the things that wait for the user (OVERSIRE-1304).
package needs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// snoozeFor is the time of a snooze with no hours.
const snoozeFor = 24 * time.Hour

// Question is one open question or permission of an agent.
type Question struct {
	ID, Key, Text, Machine string
	Folder, Name           string // of the session. Only with no Key
	Permission             bool
	At                     time.Time
}

// Item is what a row needs of an item.
type Item struct {
	Ref    session.ItemRef
	Title  string
	Status source.StatusCategory
}

// Parent is a done item with open sub-items. At is its last activity.
type Parent struct {
	Key, Title string
	Open       int
	At         time.Time
}

// Repo holds the loaded runs and open pull requests of one repository.
type Repo struct {
	Path string
	Runs []checks.CIRun // newest first
	PRs  []code.ChangeRequest
	// ItemOf gives the key of the item of a run, or "".
	ItemOf func(checks.CIRun) string
}

// Mention is a comment that names the user.
type Mention struct {
	Key, Title string
	At         time.Time
}

// Sources reads what the rows come from.
type Sources struct {
	Machine   string // this machine
	Questions func(context.Context) []Question
	Runbooks  func(context.Context) []runbook.RunbookRun // of all machines
	Sessions  func(context.Context) []session.DaemonSession
	KeyOf     func(session.DaemonSession) string
	Statuses  func() []aijobs.Record
	// Decided tells that a person answered or reviewed after the record.
	Decided func(context.Context, aijobs.Record) bool
	// AIReads tells that the status job reads the sessions. Else the last message gives the blocked steps.
	AIReads  func() bool
	Item     func(key string) (Item, bool)
	Parents  func() []Parent
	Repos    func() []Repo
	Ignored  func() map[string]checks.IgnoredFailure
	User     func() string // the login on the code host
	Mentions func() []Mention
	Snoozes  fleet.Collection[work.Snooze]
}

// Book makes the list and keeps the snoozes.
type Book struct {
	s   Sources
	now func() time.Time
}

func NewBook(s Sources, now func() time.Time) *Book { return &Book{s, now} }

// The kinds in rank order.
var kinds = []work.NeedsKind{ //nolint:gochecknoglobals // a constant table
	work.NeedsQuestion, work.NeedsPermission, work.NeedsGate, work.NeedsInput, work.NeedsBlocked,
	work.NeedsStepEnded, work.NeedsRoundLimit, work.NeedsUsageLimit, work.NeedsStuck, work.NeedsNotFinished, work.NeedsOpenSubItems,
	work.NeedsDone, work.NeedsRunFailed, work.NeedsRunsStuck, work.NeedsReview, work.NeedsMention}

// Snooze hides the row with the id for d, or for one day. A new event of the same item has a new id.
func (b *Book) Snooze(id string, d time.Duration) error {
	first, last := strings.Index(id, "|"), strings.LastIndex(id, "|")
	if first < 0 || first == last {
		return app.Refuse(app.Invalid, "Give the id of a row, from `oversire needs ls --json`.")
	}
	key := id[first+1 : last]
	old, err := b.s.Snoozes.All()
	if err != nil {
		return err
	}
	for old, s := range old {
		if !s.Until.After(b.now()) {
			if err := b.s.Snoozes.Delete(old); err != nil {
				return err
			}
		}
	}
	// The record needs a subject. A row with no item has its key as the subject.
	subject, _ := json.Marshal(session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "oversire", ID: "needs"}}, ID: key})
	ref := event.SubjectRef{Kind: "session", Ref: subject}
	if item, ok := b.s.Item(key); ok {
		ref = session.ItemSubject(item.Ref)
	}
	until := b.now().Add(cmp.Or(d, snoozeFor)).UTC().Truncate(time.Second)
	return b.s.Snoozes.Put(id, work.Snooze{ID: id, Subject: ref, Until: until})
}

// List gives one row for each subject, the row of the most urgent kind first.
func (b *Book) List(ctx context.Context) work.NeedsList {
	sessions := b.s.Sessions(ctx)
	agents := b.agents(sessions)
	questions := b.s.Questions(ctx)
	runs := b.s.Runbooks(ctx)
	rows := slices.Concat(b.questions(questions, runs), b.runbooks(runs), b.waiting(agents, questions), b.blocked(ctx, agents),
		b.results(ctx, agents), b.openSubItems(), b.failedRuns(agents), b.stuckRuns(), b.reviews(), b.mentions())
	snoozed, _ := b.s.Snoozes.All()
	rows = slices.DeleteFunc(rows, func(r work.NeedsRow) bool { return snoozed[r.ID].Until.After(b.now()) })
	// Kind first. A failure that a session watches comes after one that no session watches. Then the newest first.
	// The key is last, so that rows of one time keep their order between two reads.
	slices.SortStableFunc(rows, func(x, y work.NeedsRow) int {
		watched := map[bool]int{true: 1}
		return cmp.Or(cmp.Compare(slices.Index(kinds, x.Kind), slices.Index(kinds, y.Kind)),
			cmp.Compare(watched[x.Watched], watched[y.Watched]), y.At.Compare(x.At), cmp.Compare(x.Key, y.Key))
	})
	out := work.NeedsList{Rows: []work.NeedsRow{}}
	seen := map[string]bool{}
	for _, r := range rows {
		if seen[r.Subject()] {
			continue
		}
		seen[r.Subject()] = true
		out.Rows = append(out.Rows, r)
		if slices.Index(kinds, r.Kind) <= slices.Index(kinds, work.NeedsRoundLimit) {
			out.Waiting++
		}
	}
	for _, s := range sessions {
		if ofItem(s) && (s.State == session.PhaseStarting || s.State == session.PhaseWorking) {
			out.Working++
		}
	}
	return out
}

// row makes a row. Its id holds the time, so a new event of the same key shows again after a snooze.
func (b *Book) row(kind work.NeedsKind, key, reason string, at time.Time, page string, acts ...work.NeedsAct) work.NeedsRow {
	item, _ := b.s.Item(key)
	return work.NeedsRow{ID: string(kind) + "|" + key + "|" + strconv.FormatInt(at.Unix(), 10), Kind: kind, Key: key, Title: item.Title,
		Reason: reason, At: at.UTC(), Page: page, Acts: append([]work.NeedsAct{}, acts...)}
}

// away gives the machine when it is not this one.
func (b *Book) away(machine string) string {
	if machine == b.s.Machine {
		return ""
	}
	return machine
}

// act is a button that runs an action of the table.
func act(label, id string, args map[string]any) work.NeedsAct {
	return work.NeedsAct{Label: label, Path: "/v1/actions/" + id, Body: map[string]any{"args": args}}
}

// open is a button that opens the page of the row.
func open(label string) work.NeedsAct { return work.NeedsAct{Label: label} }

func oneLine(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\n", " ")) }

func (b *Book) questions(list []Question, runs []runbook.RunbookRun) (out []work.NeedsRow) {
	for _, q := range list {
		kind, text := work.NeedsQuestion, cmp.Or(oneLine(q.Text), "Asks a question")
		if q.Permission {
			kind, text = work.NeedsPermission, "Allow "+text
		}
		for _, r := range runs {
			if st := r.Runbook.Step(r.Current); st != nil && q.Key != "" && strings.EqualFold(r.Item.Key, q.Key) && r.State == runbook.RunRunning {
				if s := lastRound(r, st.ID); s != nil {
					text = fmt.Sprintf("%s · round %d: %s", st.Name, s.Round, text)
				}
			}
		}
		row := b.row(kind, cmp.Or(q.Key, q.Folder, "Session"), text, q.At, "needs/"+q.ID, open("Answer"))
		if q.Key == "" {
			row.Title = q.Name
		}
		row.Detail = b.away(q.Machine)
		out = append(out, row)
	}
	return out
}

func lastRound(r runbook.RunbookRun, step string) *runbook.StepRun {
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if r.Steps[i].Step == step {
			return &r.Steps[i]
		}
	}
	return nil
}

// runbooks gives the runs that wait for the user. A run that the user paused gets no row.
func (b *Book) runbooks(runs []runbook.RunbookRun) (out []work.NeedsRow) {
	for _, r := range runs {
		st := r.Runbook.Step(r.Current)
		if st == nil {
			continue
		}
		switch r.State {
		case runbook.RunGate:
			approve := act("Approve", "runbook.approve", map[string]any{"key": r.Item.Key})
			out = append(out, b.runRow(r, work.NeedsGate, gateReason(r, st.Name), approve))
		case runbook.RunPaused:
			if row, ok := b.pausedRow(r, st); ok {
				out = append(out, row)
			}
		}
	}
	return out
}

func (b *Book) runRow(r runbook.RunbookRun, kind work.NeedsKind, reason string, acts ...work.NeedsAct) work.NeedsRow {
	row := b.row(kind, r.Item.Key, reason, r.Updated, "item/"+r.Item.Key+"/runbook", acts...)
	row.Detail = b.away(r.Machine)
	return row
}

// gateReason names the step that the gate holds, and the step that ended before it.
func gateReason(r runbook.RunbookRun, step string) string {
	reason := "Approve to start " + step
	prev := previous(r)
	if prev == nil {
		return reason
	}
	name := prev.Step
	if p := r.Runbook.Step(prev.Step); p != nil {
		name = p.Name
	}
	word := "is done"
	if prev.State == runbook.StepPass {
		word = "passed"
	}
	return reason + " · " + name + " " + word + quoted(": ", prev.Note)
}

// pausedRow gives the row of a paused run. false: the last round of its step needs no hand.
func (b *Book) pausedRow(r runbook.RunbookRun, st *settings.RunbookStep) (work.NeedsRow, bool) {
	s := lastRound(r, st.ID)
	if s == nil {
		return work.NeedsRow{}, false
	}
	args, step := map[string]any{"key": r.Item.Key}, map[string]any{"key": r.Item.Key, "step": st.ID}
	switch {
	case s.State == runbook.StepGaps && st.Review != nil:
		reason := fmt.Sprintf("%s: review still finds gaps · the fix round limit is %d%s", st.Name, st.Review.Rounds, quoted(". ", s.Note))
		return b.runRow(r, work.NeedsRoundLimit, reason, act("One more round", "runbook.resume", args), act("Mark pass", "runbook.skip", step)), true
	case s.State == runbook.StepEnded || s.State == runbook.StepFailed:
		reason := st.Name + ": step ended with no result · " + cmp.Or(r.Reason, "the session ended")
		return b.runRow(r, work.NeedsStepEnded, reason, b.endedActs(r, st, s.State)...), true
	case s.State == runbook.StepBlocked:
		reason := st.Name + " is blocked · " + cmp.Or(s.Note, r.Reason, "the agent gives no reason")
		return b.runRow(r, work.NeedsStepEnded, reason, act("Retry step", "runbook.retry", step)), true
	}
	return work.NeedsRow{}, false
}

// endedActs gives the buttons of a step with no result. The daemon takes a verdict only for a step that ended,
// not for one that failed.
func (b *Book) endedActs(r runbook.RunbookRun, st *settings.RunbookStep, state runbook.StepState) []work.NeedsAct {
	step := map[string]any{"key": r.Item.Key, "step": st.ID}
	retry := act("Retry step", "runbook.retry", step)
	if state != runbook.StepEnded {
		return []work.NeedsAct{retry, act("Skip step", "runbook.skip", step)}
	}
	done := work.NeedsAct{Label: "Mark done", Path: "/v1/runbook-runs/" + r.ID + "/steps/" + st.ID + "/done", Body: map[string]any{"verdict": "done"}}
	if st.Review != nil {
		done.Label, done.Body = "Mark pass", map[string]any{"verdict": "pass"}
	}
	if away := b.away(r.Machine); away != "" {
		done.Path += "?machine=" + away
	}
	return []work.NeedsAct{done, retry}
}

func quoted(before, note string) string {
	if note == "" {
		return ""
	}
	return before + "“" + note + "”"
}

// previous gives the step that ended last before the gate.
func previous(r runbook.RunbookRun) (out *runbook.StepRun) {
	ended := func(s *runbook.StepRun) time.Time {
		if s.Ended == nil {
			return time.Time{}
		}
		return *s.Ended
	}
	for i := range r.Steps {
		s := &r.Steps[i]
		switch s.State {
		case runbook.StepPass, runbook.StepGaps, runbook.StepComplete, runbook.StepBlocked, runbook.StepEnded, runbook.StepFailed:
			if s.Step != r.Current && (out == nil || ended(s).After(ended(out))) {
				out = s
			}
		}
	}
	return out
}

// ofItem tells that a session can be of an item: Enhance and Groom sessions are not.
func ofItem(s session.DaemonSession) bool {
	return !strings.HasPrefix(s.Key, "enhance:") && !strings.HasPrefix(s.Key, "groom:")
}

// urgency ranks the sessions of one item.
var urgency = []session.SessionPhase{ //nolint:gochecknoglobals // a constant table
	session.PhaseWaiting, session.PhaseLimited, session.PhaseWorking, session.PhaseStarting, session.PhaseDone, session.PhaseFailed}

// agents gives the most urgent session of each item.
func (b *Book) agents(all []session.DaemonSession) map[string]session.DaemonSession {
	out := map[string]session.DaemonSession{}
	for _, s := range all {
		key := strings.ToUpper(b.s.KeyOf(s))
		if key == "" || !ofItem(s) {
			continue
		}
		if old, ok := out[key]; !ok || slices.Index(urgency, s.State) < slices.Index(urgency, old.State) {
			out[key] = s
		}
	}
	return out
}

// waiting gives the sessions that need input and the sessions that wait at a usage limit.
func (b *Book) waiting(agents map[string]session.DaemonSession, questions []Question) (out []work.NeedsRow) {
	asked := map[string]bool{}
	for _, q := range questions {
		asked[strings.ToUpper(q.Key)] = true
	}
	for key, s := range agents {
		var row work.NeedsRow
		switch {
		// The overseer handles the turn ends of its worker. An escalation sets a question, which shows again.
		case s.State == session.PhaseWaiting && (s.Overseer == "" || asked[key]):
			reason := "Waits for your input"
			if msg := oneLine(s.LastMessage); msg != "" {
				reason = "Asks: " + msg
			}
			row = b.row(work.NeedsInput, key, reason, s.StateSince, "item/"+key+"/session", open("Reply"))
		case s.State == session.PhaseLimited && s.Limit != nil:
			reason := limitReason(*s.Limit)
			if reason == "" {
				continue
			}
			resume := work.NeedsAct{Label: "Resume now", Path: "/v1/sessions/" + s.ID + "/resume"}
			if away := b.away(s.Machine); away != "" {
				resume.Path += "?machine=" + away
			}
			row = b.row(work.NeedsUsageLimit, key, reason, s.StateSince, "item/"+key+"/session", resume)
		default:
			continue
		}
		row.Detail = b.away(s.Machine)
		out = append(out, row)
	}
	return out
}

// limitReason is "" for a session that resumes by itself.
func limitReason(l session.SessionLimit) string {
	switch l.Resume {
	case session.LimitUnknownReset:
		return "Limited · reset time unknown · resume by hand"
	case session.LimitOutOfRange:
		if l.ResetsAt == nil {
			return "Limited · reset time unknown · resume by hand"
		}
		return "Limited · resets " + l.ResetsAt.Local().Format("15:04") + " · resume by hand"
	case session.LimitOff:
		return "Limited · auto-resume off"
	case session.LimitStopped:
		if l.Cap == 1 {
			return "Limited · stopped after 1 try"
		}
		return fmt.Sprintf("Limited · stopped after %d tries", l.Cap)
	case session.LimitFailed:
		return "Limited · resume failed · resume by hand"
	}
	return ""
}

func (b *Book) records() map[string]aijobs.Record {
	out := map[string]aijobs.Record{}
	for _, r := range b.s.Statuses() {
		out[strings.ToUpper(r.Key)] = r
	}
	return out
}

// blocked gives the ended sessions that wait for steps of the user.
func (b *Book) blocked(ctx context.Context, agents map[string]session.DaemonSession) (out []work.NeedsRow) {
	records, ai := b.records(), b.s.AIReads()
	for key, s := range agents {
		if s.State != session.PhaseDone {
			continue
		}
		var steps []aijobs.Step
		at := s.StateSince
		switch r, ok := records[key]; {
		case ok && r.Reads(s):
			if r.Reply.State != "blocked" || r.SnoozedUntil != nil && r.SnoozedUntil.After(b.now()) || b.s.Decided(ctx, r) {
				continue
			}
			steps, at = r.Reply.NeedsYou, r.At
		case !ai:
			item, _ := b.s.Item(key)
			found, ok := blockedSteps(s.LastMessage, item.Status)
			if !ok {
				continue
			}
			steps = found
		default:
			continue
		}
		row := b.row(work.NeedsBlocked, key, stepWords(steps), at, "item/"+key, open("Checklist"))
		row.Detail = b.away(s.Machine)
		out = append(out, row)
	}
	return out
}

// results gives the statuses that wait for a decision.
func (b *Book) results(ctx context.Context, agents map[string]session.DaemonSession) (out []work.NeedsRow) {
	for key, r := range b.records() {
		s, ok := agents[key]
		if !ok || r.Handled != "open" || s.State == session.PhaseWaiting || s.State == session.PhaseLimited || s.State == session.PhaseFailed ||
			s.State != session.PhaseWorking && !r.Reads(s) {
			continue
		}
		// The status job does not read a done item again, so only "Looks done" holds.
		if item, ok := b.s.Item(key); ok && item.Status == source.StatusDone && r.Reply.State != "done" || b.s.Decided(ctx, r) {
			continue
		}
		args := map[string]any{"id": r.ID}
		kind, headline, first, ok := verdict(r, args)
		if !ok {
			continue
		}
		row := b.row(kind, key, headline, r.At, "item/"+key, first, act("Hold", "status.hold", args), act("Blocked on you", "status.markBlocked", args))
		row.Detail = b.away(s.Machine)
		out = append(out, row)
	}
	return out
}

// verdict gives the kind, the headline and the first button of the row of a status. false: the state has no row.
func verdict(r aijobs.Record, args map[string]any) (work.NeedsKind, string, work.NeedsAct, bool) {
	headline := strings.TrimSpace(r.Reply.Headline)
	switch r.Reply.State {
	case "stuck":
		return work.NeedsStuck, cmp.Or(headline, "Looks stuck"), act("Send nudge", "status.approve", args), true
	case "unfinished":
		return work.NeedsNotFinished, cmp.Or(headline, "Not finished"), act("Ask the agent", "status.ask", args), true
	case "done":
		headline = "Looks done"
		if r.Phase == "" || r.Phase == "quiet" || r.Phase == "done" {
			headline = "Looks done · approve to free the slot"
		}
		return work.NeedsDone, headline, act("Approve", "status.approve", args), true
	}
	return "", "", work.NeedsAct{}, false
}

func (b *Book) openSubItems() (out []work.NeedsRow) {
	for _, p := range b.s.Parents() {
		if b.now().Sub(p.At) >= 7*24*time.Hour {
			continue
		}
		noun := "sub-items"
		if p.Open == 1 {
			noun = "sub-item"
		}
		closeAll := act("Close sub-items", "item.closeSubItems", map[string]any{"key": p.Key})
		closeAll.Ask = fmt.Sprintf("Close %d open %s of %s?", p.Open, noun, p.Key)
		out = append(out, b.row(work.NeedsOpenSubItems, p.Key, fmt.Sprintf("Done with %d open %s · %s", p.Open, noun, p.Title), p.At,
			"item/"+p.Key, closeAll))
	}
	return out
}

func (b *Book) mentions() (out []work.NeedsRow) {
	for _, m := range b.s.Mentions() {
		if b.now().Sub(m.At) < 3*24*time.Hour {
			out = append(out, b.row(work.NeedsMention, m.Key, "Mentions you: "+m.Title, m.At, "item/"+m.Key, open("Open item")))
		}
	}
	return out
}
