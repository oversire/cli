package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

const (
	noteTitle = "**Session summary** (OverSire)"
	noteInput = 24_000 // the most bytes of the transcript that the AI reads
)

// engine runs an AI task of a job (*ai.Client).
type engine interface {
	RunAuto(context.Context, wire.AITask) (wire.AIResult, error)
}

// SessionNote writes one summary comment on an item when its session ends the work.
type SessionNote struct {
	d        Deps
	sessions func() []wire.DaemonSession
	ai       engine
	history  func(context.Context, wire.DaemonSession, wire.HistoryBudget) (wire.SessionDigest, error)
}

func NewSessionNote(d Deps, sessions func() []wire.DaemonSession, ai engine,
	history func(context.Context, wire.DaemonSession, wire.HistoryBudget) (wire.SessionDigest, error)) *SessionNote {
	return &SessionNote{d: d, sessions: sessions, ai: ai, history: history}
}

func (n *SessionNote) Look(ctx context.Context) error {
	set := n.d.Settings.Now()
	on := set.AIJobs.SessionSummary && set.Agents.WriteBack.Enabled && set.Agents.WriteBack.SessionComment
	list := n.sessions()
	var ended []wire.DaemonSession
	// The memory keeps the sessions at work, so a session that ends while the daemon is stopped gets its comment.
	mem, err := n.d.Memory.writeBack(n.d.Now(), func(m *writeBackMemory) {
		for _, s := range list {
			key, ok := ticket.ItemOf(s)
			switch {
			case !ok || isAside(s) || s.State == wire.PhaseFailed || s.State == wire.PhaseDone && !on:
				delete(m.Active, s.ID)
			case s.State == wire.PhaseWorking || s.State == wire.PhaseWaiting:
				m.Active[s.ID] = key
			case s.State == wire.PhaseDone && m.Active[s.ID] != "":
				ended = append(ended, s)
			}
		}
		// An empty list can be a machine that does not answer.
		if len(list) > 0 {
			maps.DeleteFunc(m.Active, func(id, _ string) bool {
				return !slices.ContainsFunc(list, func(s wire.DaemonSession) bool { return s.ID == id })
			})
		}
	})
	if err != nil || len(ended) == 0 {
		return err
	}
	snaps, err := n.d.projects()
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range ended {
		key := mem.Active[s.ID]
		it, ok := find(snaps, key)
		if !ok || !n.d.Owns() {
			continue // a later look tries again
		}
		if err := n.note(ctx, s, it, mem); err != nil {
			errs = append(errs, fmt.Errorf("Session summary of %s: %w", key, err))
		}
	}
	return errors.Join(errs...)
}

func find(snaps []work.Snap, key string) (work.Item, bool) {
	for _, s := range snaps {
		for _, i := range s.Items {
			if i.Key == key {
				return work.Item{Project: s.ProjectSnapshot, Item: i}, true
			}
		}
	}
	return work.Item{}, false
}

// note makes one AI call for the session and writes its comment.
func (n *SessionNote) note(ctx context.Context, s wire.DaemonSession, it work.Item, mem writeBackMemory) error {
	key, ref := it.Item.Key, it.Ref()
	change := func(f func(*writeBackMemory)) error {
		_, err := n.d.Memory.writeBack(n.d.Now(), f)
		return err
	}
	finish := func() error { return change(func(m *writeBackMemory) { delete(m.Active, s.ID) }) }
	if e := mem.Items[key]; e != nil && e.Commented || slices.Contains(mem.Noted, s.ID) {
		return finish()
	}
	t, err := n.d.Board.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return err
	}
	comments, err := t.Comments(ctx, ref)
	if err != nil {
		return err
	}
	// Plane gives the Markdown without the bold marks in some comments.
	plain := strings.ReplaceAll(noteTitle, "**", "")
	if slices.ContainsFunc(comments, func(c provider.Comment) bool {
		return strings.Contains(strings.ReplaceAll(c.Body, "**", ""), plain)
	}) {
		return errors.Join(change(func(m *writeBackMemory) { m.item(key, n.d.Now()).Commented = true }), finish())
	}
	text, err := SessionText(ctx, n.history, s)
	if err != nil {
		return errors.Join(err, finish())
	}
	if text == "" {
		return finish()
	}
	err = change(func(m *writeBackMemory) {
		delete(m.Active, s.ID)
		m.Noted = append(m.Noted, s.ID)
		m.Noted = m.Noted[max(0, len(m.Noted)-notedKept):]
	})
	if err != nil {
		return err
	}
	subject := wire.ItemSubject(ref)
	res, err := n.ai.RunAuto(ctx, wire.AITask{Schema: 1, ID: "sessionSummary:" + key, Kind: "sessionSummary", Subject: &subject,
		Input: wire.AIInput{Text: text, Context: map[string]string{"key": key, "title": it.Item.Title}}})
	if err != nil {
		var unavailable ai.UnavailableError
		if errors.Is(err, ai.ErrNotConfigured) || errors.As(err, &unavailable) {
			// The next end of work tries again.
			return errors.Join(err, change(func(m *writeBackMemory) {
				m.Noted = slices.DeleteFunc(m.Noted, func(id string) bool { return id == s.ID })
			}))
		}
		return err
	}
	comment, ok := noteText(res.Text)
	if !ok || !n.d.Owns() {
		return nil
	}
	mark := func(on bool) error {
		return change(func(m *writeBackMemory) { m.item(key, n.d.Now()).Commented = on })
	}
	if err := mark(true); err != nil {
		return err
	}
	if err := t.Comment(ctx, ref, comment); err != nil {
		if refused(err) {
			err = errors.Join(err, mark(false))
		}
		return err
	}
	return nil
}

// SessionText gives the history of a session as the text of an AI task, or "" for a session with no turn.
func SessionText(ctx context.Context, history func(context.Context, wire.DaemonSession, wire.HistoryBudget) (wire.SessionDigest, error),
	s wire.DaemonSession) (string, error) {
	earlier, full, chars := 100, wire.DefaultFull, noteInput
	digest, err := history(ctx, s, wire.HistoryBudget{Earlier: &earlier, Full: &full, MaxChars: &chars})
	if err != nil {
		return "", err
	}
	return transcript(digest), nil
}

// transcript gives the first lines of a history and as many of the last lines as fit.
func transcript(d wire.SessionDigest) string {
	var parts []string
	for _, t := range d.Earlier {
		parts = append(parts, "user: "+t.Prompt, "assistant: "+t.Closing)
	}
	for _, t := range d.Last {
		parts = append(parts, "user: "+t.Prompt, "assistant: "+t.Text)
	}
	all := strings.Join(parts, "\n")
	if len(all) <= noteInput {
		return all
	}
	lines := strings.Split(all, "\n")
	head := strings.Join(lines[:min(3, len(lines))], "\n")
	head = head[:min(len(head), noteInput/4)]
	size, from := len(head)+40, len(lines)
	for from > 3 && size+len(lines[from-1])+1 <= noteInput {
		from--
		size += len(lines[from]) + 1
	}
	text := head + "\n[… earlier lines left out …]\n" + strings.Join(lines[from:], "\n")
	return strings.ToValidUTF8(text, "")
}

// noteText makes the comment from the JSON reply of the prompt sessionSummary.
func noteText(reply string) (string, bool) {
	raw, ok := ai.Object(reply)
	var r struct{ Done, Files, Decisions, Questions []string }
	if !ok || json.Unmarshal(raw, &r) != nil || len(r.Done)+len(r.Files)+len(r.Questions) == 0 {
		return "", false
	}
	out := noteTitle + "\n"
	for _, part := range []struct {
		title string
		list  []string
		most  int
	}{{"Done", r.Done, 8}, {"Files", r.Files, 15}, {"Decisions", r.Decisions, 6}, {"Open questions", r.Questions, 6}} {
		lines := []string{}
		for _, l := range part.list {
			if utf8.RuneCountInString(l) > 300 {
				l = string([]rune(l)[:300])
			}
			if l != "" && len(lines) < part.most {
				lines = append(lines, "- "+l)
			}
		}
		if len(lines) > 0 {
			out += "\n**" + part.title + "**\n" + strings.Join(lines, "\n") + "\n"
		}
	}
	return out, true
}
