package digest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversire/cli/internal/session"
	agentwire "github.com/trebi-ai/agent-wire"
)

// Codex is the agent-wire harness name of Codex.
const Codex = "codex"

// TranscriptReader reads a harness session through the stored-session reader of agent-wire.
type TranscriptReader struct {
	harness agentwire.Harness
	home    string
}

// NewTranscriptReader reads sessions of harness from home, the harness data home (for example ~/.codex).
func NewTranscriptReader(h agentwire.Harness, home string) *TranscriptReader {
	return &TranscriptReader{harness: h, home: home}
}

// Find gives the transcript path of a harness session id.
func (r *TranscriptReader) Find(session string) (string, error) {
	t, err := agentwire.FindTranscript(r.harness, r.home, session)
	if err != nil {
		if errors.Is(err, agentwire.ErrNoTranscript) {
			return "", fmt.Errorf("%w: %w", ErrNoSession, agentwire.ErrNoTranscript)
		}
		return "", err
	}
	return t.Path, nil
}

// Digest reads the transcript of a session id or a transcript file path.
func (r *TranscriptReader) Digest(ref string, b *session.HistoryBudget, source string) (session.SessionDigest, error) {
	if st, err := os.Stat(ref); err == nil && st.Mode().IsRegular() {
		return r.DigestFile(ref, b, source)
	}
	t, err := agentwire.FindTranscript(r.harness, r.home, ref)
	if err != nil {
		if errors.Is(err, agentwire.ErrNoTranscript) {
			return session.SessionDigest{}, fmt.Errorf("%w: %w", ErrNoSession, agentwire.ErrNoTranscript)
		}
		return session.SessionDigest{}, err
	}
	return r.digestTranscript(t, b, source, ref)
}

// DigestFile reads the transcript of a known file path.
func (r *TranscriptReader) DigestFile(path string, b *session.HistoryBudget, source string) (session.SessionDigest, error) {
	t, err := agentwire.TranscriptAt(r.harness, path)
	if err != nil {
		if errors.Is(err, agentwire.ErrNoTranscript) {
			return session.SessionDigest{}, fmt.Errorf("%w: %w", ErrNoSession, agentwire.ErrNoTranscript)
		}
		return session.SessionDigest{}, err
	}
	return r.digestTranscript(t, b, source, "")
}

func (r *TranscriptReader) digestTranscript(t agentwire.Transcript, b *session.HistoryBudget, source, fallback string) (session.SessionDigest, error) {
	read, err := agentwire.ReadTranscript(context.Background(), t, agentwire.TranscriptCursor{},
		agentwire.TranscriptOptions{Final: true, Text: true})
	if err != nil {
		return session.SessionDigest{}, err
	}
	id := firstNonEmptyString(read.Info.ID, t.ID)
	if id == "" {
		if fallback != "" {
			id = fallback
		} else {
			id = strings.TrimSuffix(filepath.Base(t.Path), filepath.Ext(t.Path))
		}
	}
	return DigestEvents(string(r.harness), id, read.Events, b, source), nil
}

// DigestEvents makes the digest of normalized stored-session events, with the rules of the Claude reader.
func DigestEvents(harness, sessionID string, evs []agentwire.TranscriptEvent, b *session.HistoryBudget, source string) session.SessionDigest {
	l := turnList{byTurn: map[int]*claudeTurn{}}
	for _, ev := range evs {
		l.add(ev)
	}
	return finishDigest(harness, sessionID, l.all, b, source)
}

// turnList collects the turns of a session from its events.
type turnList struct {
	all    []*claudeTurn
	byTurn map[int]*claudeTurn
}

// of gives the turn of an event: the turn with its number, else the last turn. It is nil before the first prompt.
func (l *turnList) of(ev agentwire.TranscriptEvent) *claudeTurn {
	if ev.Turn > 0 {
		if t := l.byTurn[ev.Turn]; t != nil {
			return t
		}
	}
	if len(l.all) == 0 {
		return nil
	}
	return l.all[len(l.all)-1]
}

func (l *turnList) add(ev agentwire.TranscriptEvent) {
	switch ev.Type {
	case agentwire.EventUser:
		l.user(ev)
	case agentwire.EventAssistant:
		if t := l.of(ev); t != nil {
			if s := pyStrip(ev.Text); s != "" {
				t.text = append(t.text, s)
			}
		}
	case agentwire.EventTool:
		if t := l.of(ev); t != nil {
			t.tools++
		}
	case agentwire.EventResult:
		if ev.Result != nil && ev.Result.Subtype == "interrupted" {
			l.interrupt(ev)
		}
	}
}

// user starts a turn with a prompt, or marks a turn that the user interrupted.
func (l *turnList) user(ev agentwire.TranscriptEvent) {
	p := pyStrip(ev.Text)
	switch {
	case strings.HasPrefix(p, "[Request interrupted"):
		l.interrupt(ev)
	case p != "" && !isNotice(p) && !strings.HasPrefix(p, "Caveat:"):
		t := &claudeTurn{prompt: p}
		l.all = append(l.all, t)
		if ev.Turn > 0 {
			l.byTurn[ev.Turn] = t
		}
	}
}

func (l *turnList) interrupt(ev agentwire.TranscriptEvent) {
	if t := l.of(ev); t != nil {
		t.interrupted = true
	}
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
