// Package needs gives the things that wait for the user (OVERSIRE-1304). The rules are those of needs_you.swift.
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

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// snoozeFor is the time of a snooze with no hours.
const snoozeFor = 24 * time.Hour

// Question is one open question or permission of an agent.
type Question struct {
	ID, Key, Text, Machine string
	Permission             bool
	At                     time.Time
}

// Item is what a row needs of an item.
type Item struct {
	Ref    wire.ItemRef
	Title  string
	Status provider.StatusCategory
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
	Runs []wire.CIRun // newest first
	PRs  []provider.ChangeRequest
	// ItemOf gives the key of the item of a run, or "".
	ItemOf func(wire.CIRun) string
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
	Runbooks  func(context.Context) []wire.RunbookRun // of all machines
	Sessions  func(context.Context) []wire.DaemonSession
	KeyOf     func(wire.DaemonSession) string
	Statuses  func() []aijobs.Record
	// Decided tells that a person answered or reviewed after the record.
	Decided func(context.Context, aijobs.Record) bool
	// AIReads tells that the status job reads the sessions. Else the last message gives the blocked steps.
	AIReads  func() bool
	Item     func(key string) (Item, bool)
	Parents  func() []Parent
	Repos    func() []Repo
	Ignored  func() map[string]wire.IgnoredFailure
	User     func() string // the login on the code host
	Mentions func() []Mention
	Snoozes  fleet.Collection[wire.Snooze]
}

// Book makes the list and keeps the snoozes.
type Book struct {
	s   Sources
	now func() time.Time
}

func NewBook(s Sources, now func() time.Time) *Book { return &Book{s, now} }

// The kinds in rank order.
var kinds = []wire.NeedsKind{wire.NeedsQuestion, wire.NeedsPermission, wire.NeedsGate, wire.NeedsInput, wire.NeedsBlocked,
	wire.NeedsStepEnded, wire.NeedsRoundLimit, wire.NeedsUsageLimit, wire.NeedsStuck, wire.NeedsNotFinished, wire.NeedsOpenSubItems,
	wire.NeedsDone, wire.NeedsRunFailed, wire.NeedsRunsStuck, wire.NeedsReview, wire.NeedsMention}

// Snooze hides the row with the id for d, or for one day. A new event of the same item has a new id.
func (b *Book) Snooze(id string, d time.Duration) error {
	first, last := strings.Index(id, "|"), strings.LastIndex(id, "|")
	if first < 0 || first == last {
		return server.Refuse(server.Invalid, "Give the id of a row, from `oversire needs ls --json`.")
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
	subject, _ := json.Marshal(wire.SessionRef{Workspace: wire.WorkspaceRef{Account: wire.AccountID{Provider: "oversire", ID: "needs"}}, ID: key})
	ref := wire.SubjectRef{Kind: "session", Ref: subject}
	if item, ok := b.s.Item(key); ok {
		ref = wire.ItemSubject(item.Ref)
	}
	until := b.now().Add(cmp.Or(d, snoozeFor)).UTC().Truncate(time.Second)
	return b.s.Snoozes.Put(id, wire.Snooze{ID: id, Subject: ref, Until: until})
}

// List gives one row for each key, the row of the most urgent kind first.
func (b *Book) List(ctx context.Context) wire.NeedsList {
	sessions := b.s.Sessions(ctx)
	agents := b.agents(sessions)
	questions := b.s.Questions(ctx)
	runs := b.s.Runbooks(ctx)
	rows := slices.Concat(b.questions(questions, runs), b.runbooks(runs), b.waiting(agents, questions), b.blocked(ctx, agents),
		b.results(ctx, agents), b.openSubItems(), b.failedRuns(agents), b.stuckRuns(), b.reviews(), b.mentions())
	snoozed, _ := b.s.Snoozes.All()
	rows = slices.DeleteFunc(rows, func(r wire.NeedsRow) bool { return snoozed[r.ID].Until.After(b.now()) })
	// Kind first. A failure that a session watches comes after one that no session watches. Then the newest first.
	// The key is last, so that rows of one time keep their order between two reads.
	slices.SortStableFunc(rows, func(x, y wire.NeedsRow) int {
		watched := map[bool]int{true: 1}
		return cmp.Or(cmp.Compare(slices.Index(kinds, x.Kind), slices.Index(kinds, y.Kind)),
			cmp.Compare(watched[x.Watched], watched[y.Watched]), y.At.Compare(x.At), cmp.Compare(x.Key, y.Key))
	})
	out := wire.NeedsList{Rows: []wire.NeedsRow{}}
	seen := map[string]bool{}
	for _, r := range rows {
		if seen[r.Key] {
			continue
		}
		seen[r.Key] = true
		out.Rows = append(out.Rows, r)
		if slices.Index(kinds, r.Kind) <= slices.Index(kinds, wire.NeedsRoundLimit) {
			out.Waiting++
		}
	}
	for _, s := range sessions {
		if ofItem(s) && (s.State == wire.PhaseStarting || s.State == wire.PhaseWorking) {
			out.Working++
		}
	}
	return out
}

// row makes a row. Its id holds the time, so a new event of the same key shows again after a snooze.
func (b *Book) row(kind wire.NeedsKind, key, reason string, at time.Time, page string, acts ...wire.NeedsAct) wire.NeedsRow {
	item, _ := b.s.Item(key)
	return wire.NeedsRow{ID: string(kind) + "|" + key + "|" + strconv.FormatInt(at.Unix(), 10), Kind: kind, Key: key, Title: item.Title,
		Reason: reason, At: at.UTC(), Page: page, Acts: append([]wire.NeedsAct{}, acts...)}
}

// away gives the machine when it is not this one.
func (b *Book) away(machine string) string {
	if machine == b.s.Machine {
		return ""
	}
	return machine
}

// act is a button that runs an action of the table.
func act(label, id string, args map[string]any) wire.NeedsAct {
	return wire.NeedsAct{Label: label, Path: "/v1/actions/" + id, Body: map[string]any{"args": args}}
}

// open is a button that opens the page of the row.
func open(label string) wire.NeedsAct { return wire.NeedsAct{Label: label} }

func oneLine(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\n", " ")) }

func (b *Book) questions(list []Question, runs []wire.RunbookRun) (out []wire.NeedsRow) {
	for _, q := range list {
		kind, text := wire.NeedsQuestion, cmp.Or(oneLine(q.Text), "Asks a question")
		if q.Permission {
			kind, text = wire.NeedsPermission, "Allow "+text
		}
		for _, r := range runs {
			if st := r.Runbook.Step(r.Current); st != nil && q.Key != "" && strings.EqualFold(r.Item.Key, q.Key) && r.State == wire.RunRunning {
				if s := lastRound(r, st.ID); s != nil {
					text = fmt.Sprintf("%s · round %d: %s", st.Name, s.Round, text)
				}
			}
		}
		row := b.row(kind, cmp.Or(q.Key, "Session"), text, q.At, "needs/"+q.ID, open("Answer"))
		row.Detail = b.away(q.Machine)
		out = append(out, row)
	}
	return out
}

func lastRound(r wire.RunbookRun, step string) *wire.StepRun {
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if r.Steps[i].Step == step {
			return &r.Steps[i]
		}
	}
	return nil
}

// runbooks gives the runs that wait for the user. A run that the user paused gets no row.
func (b *Book) runbooks(runs []wire.RunbookRun) (out []wire.NeedsRow) {
	for _, r := range runs {
		st := r.Runbook.Step(r.Current)
		if st == nil {
			continue
		}
		key := r.Item.Key
		args, step := map[string]any{"key": key}, map[string]any{"key": key, "step": st.ID}
		add := func(kind wire.NeedsKind, reason string, acts ...wire.NeedsAct) {
			row := b.row(kind, key, reason, r.Updated, "item/"+key+"/runbook", acts...)
			row.Detail = b.away(r.Machine)
			out = append(out, row)
		}
		switch r.State {
		case wire.RunGate:
			reason := "Approve to start " + st.Name
			if prev := previous(r); prev != nil {
				name := prev.Step
				if p := r.Runbook.Step(prev.Step); p != nil {
					name = p.Name
				}
				word := "is done"
				if prev.State == wire.StepPass {
					word = "passed"
				}
				reason += " · " + name + " " + word + quoted(": ", prev.Note)
			}
			add(wire.NeedsGate, reason, act("Approve", "runbook.approve", args))
		case wire.RunPaused:
			s := lastRound(r, st.ID)
			if s == nil {
				continue
			}
			switch {
			case s.State == wire.StepGaps && st.Review != nil:
				add(wire.NeedsRoundLimit, fmt.Sprintf("%s: review still finds gaps · the fix round limit is %d%s", st.Name, st.Review.Rounds, quoted(". ", s.Note)),
					act("One more round", "runbook.resume", args), act("Mark pass", "runbook.skip", step))
			case s.State == wire.StepEnded || s.State == wire.StepFailed:
				retry := act("Retry step", "runbook.retry", step)
				acts := []wire.NeedsAct{retry, act("Skip step", "runbook.skip", step)}
				// The daemon takes a verdict only for a step that ended, not for one that failed.
				if s.State == wire.StepEnded {
					done := wire.NeedsAct{Label: "Mark done", Path: "/v1/runbook-runs/" + r.ID + "/steps/" + st.ID + "/done", Body: map[string]any{"verdict": "done"}}
					if st.Review != nil {
						done.Label, done.Body = "Mark pass", map[string]any{"verdict": "pass"}
					}
					if away := b.away(r.Machine); away != "" {
						done.Path += "?machine=" + away
					}
					acts = []wire.NeedsAct{done, retry}
				}
				add(wire.NeedsStepEnded, st.Name+": step ended with no result · "+cmp.Or(r.Reason, "the session ended"), acts...)
			case s.State == wire.StepBlocked:
				add(wire.NeedsStepEnded, st.Name+" is blocked · "+cmp.Or(s.Note, r.Reason, "the agent gives no reason"), act("Retry step", "runbook.retry", step))
			}
		}
	}
	return out
}

func quoted(before, note string) string {
	if note == "" {
		return ""
	}
	return before + "“" + note + "”"
}

// previous gives the step that ended last before the gate.
func previous(r wire.RunbookRun) (out *wire.StepRun) {
	ended := func(s *wire.StepRun) time.Time {
		if s.Ended == nil {
			return time.Time{}
		}
		return *s.Ended
	}
	for i := range r.Steps {
		s := &r.Steps[i]
		switch s.State {
		case wire.StepPass, wire.StepGaps, wire.StepComplete, wire.StepBlocked, wire.StepEnded, wire.StepFailed:
			if s.Step != r.Current && (out == nil || ended(s).After(ended(out))) {
				out = s
			}
		}
	}
	return out
}

// ofItem tells that a session can be of an item: Enhance and Groom sessions are not.
func ofItem(s wire.DaemonSession) bool {
	return !strings.HasPrefix(s.Key, "enhance:") && !strings.HasPrefix(s.Key, "groom:")
}

// urgency ranks the sessions of one item.
var urgency = []wire.SessionPhase{wire.PhaseWaiting, wire.PhaseLimited, wire.PhaseWorking, wire.PhaseStarting, wire.PhaseDone, wire.PhaseFailed}

// agents gives the most urgent session of each item.
func (b *Book) agents(all []wire.DaemonSession) map[string]wire.DaemonSession {
	out := map[string]wire.DaemonSession{}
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
func (b *Book) waiting(agents map[string]wire.DaemonSession, questions []Question) (out []wire.NeedsRow) {
	asked := map[string]bool{}
	for _, q := range questions {
		asked[strings.ToUpper(q.Key)] = true
	}
	for key, s := range agents {
		var row wire.NeedsRow
		switch {
		// The overseer handles the turn ends of its worker. An escalation sets a question, which shows again.
		case s.State == wire.PhaseWaiting && (s.Overseer == "" || asked[key]):
			reason := "Waits for your input"
			if msg := oneLine(s.LastMessage); msg != "" {
				reason = "Asks: " + msg
			}
			row = b.row(wire.NeedsInput, key, reason, s.StateSince, "item/"+key+"/session", open("Reply"))
		case s.State == wire.PhaseLimited && s.Limit != nil:
			reason := limitReason(*s.Limit)
			if reason == "" {
				continue
			}
			resume := wire.NeedsAct{Label: "Resume now", Path: "/v1/sessions/" + s.ID + "/resume"}
			if away := b.away(s.Machine); away != "" {
				resume.Path += "?machine=" + away
			}
			row = b.row(wire.NeedsUsageLimit, key, reason, s.StateSince, "item/"+key+"/session", resume)
		default:
			continue
		}
		row.Detail = b.away(s.Machine)
		out = append(out, row)
	}
	return out
}

// limitReason is "" for a session that resumes by itself.
func limitReason(l wire.SessionLimit) string {
	switch l.Resume {
	case wire.LimitUnknownReset:
		return "Limited · reset time unknown · resume by hand"
	case wire.LimitOutOfRange:
		if l.ResetsAt == nil {
			return "Limited · reset time unknown · resume by hand"
		}
		return "Limited · resets " + l.ResetsAt.Local().Format("15:04") + " · resume by hand"
	case wire.LimitOff:
		return "Limited · auto-resume off"
	case wire.LimitStopped:
		if l.Cap == 1 {
			return "Limited · stopped after 1 try"
		}
		return fmt.Sprintf("Limited · stopped after %d tries", l.Cap)
	case wire.LimitFailed:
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
func (b *Book) blocked(ctx context.Context, agents map[string]wire.DaemonSession) (out []wire.NeedsRow) {
	records, ai := b.records(), b.s.AIReads()
	for key, s := range agents {
		if s.State != wire.PhaseDone {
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
		row := b.row(wire.NeedsBlocked, key, stepWords(steps), at, "item/"+key, open("Checklist"))
		row.Detail = b.away(s.Machine)
		out = append(out, row)
	}
	return out
}

// results gives the statuses that wait for a decision.
func (b *Book) results(ctx context.Context, agents map[string]wire.DaemonSession) (out []wire.NeedsRow) {
	for key, r := range b.records() {
		s, ok := agents[key]
		if !ok || r.Handled != "open" || s.State == wire.PhaseWaiting || s.State == wire.PhaseLimited || s.State == wire.PhaseFailed ||
			s.State != wire.PhaseWorking && !r.Reads(s) {
			continue
		}
		// The status job does not read a done item again, so only "Looks done" holds.
		if item, ok := b.s.Item(key); ok && item.Status == provider.StatusDone && r.Reply.State != "done" || b.s.Decided(ctx, r) {
			continue
		}
		args, headline := map[string]any{"id": r.ID}, strings.TrimSpace(r.Reply.Headline)
		rest := []wire.NeedsAct{act("Hold", "status.hold", args), act("Blocked on you", "status.markBlocked", args)}
		var kind wire.NeedsKind
		var first wire.NeedsAct
		switch r.Reply.State {
		case "stuck":
			kind, headline, first = wire.NeedsStuck, cmp.Or(headline, "Looks stuck"), act("Send nudge", "status.approve", args)
		case "unfinished":
			kind, headline, first = wire.NeedsNotFinished, cmp.Or(headline, "Not finished"), act("Ask the agent", "status.ask", args)
		case "done":
			kind, headline, first = wire.NeedsDone, "Looks done", act("Approve", "status.approve", args)
			if r.Phase == "" || r.Phase == "quiet" || r.Phase == "done" {
				headline = "Looks done · approve to free the slot"
			}
		default:
			continue
		}
		row := b.row(kind, key, headline, r.At, "item/"+key, append([]wire.NeedsAct{first}, rest...)...)
		row.Detail = b.away(s.Machine)
		out = append(out, row)
	}
	return out
}

func (b *Book) openSubItems() (out []wire.NeedsRow) {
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
		out = append(out, b.row(wire.NeedsOpenSubItems, p.Key, fmt.Sprintf("Done with %d open %s · %s", p.Open, noun, p.Title), p.At,
			"item/"+p.Key, closeAll))
	}
	return out
}

func (b *Book) mentions() (out []wire.NeedsRow) {
	for _, m := range b.s.Mentions() {
		if b.now().Sub(m.At) < 3*24*time.Hour {
			out = append(out, b.row(wire.NeedsMention, m.Key, "Mentions you: "+m.Title, m.At, "item/"+m.Key, open("Open item")))
		}
	}
	return out
}
