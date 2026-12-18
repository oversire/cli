package digest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversire/cli/wire"
	"github.com/trebi-ai/agent-wire"
)

// Codex is the AgentBinder harness name of Codex.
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
func (r *TranscriptReader) Digest(session string, b *wire.HistoryBudget, source string) (wire.SessionDigest, error) {
	if st, err := os.Stat(session); err == nil && st.Mode().IsRegular() {
		return r.DigestFile(session, b, source)
	}
	t, err := agentwire.FindTranscript(r.harness, r.home, session)
	if err != nil {
		if errors.Is(err, agentwire.ErrNoTranscript) {
			return wire.SessionDigest{}, fmt.Errorf("%w: %w", ErrNoSession, agentwire.ErrNoTranscript)
		}
		return wire.SessionDigest{}, err
	}
	return r.digestTranscript(t, b, source, session)
}

// DigestFile reads the transcript of a known file path.
func (r *TranscriptReader) DigestFile(path string, b *wire.HistoryBudget, source string) (wire.SessionDigest, error) {
	t, err := agentwire.TranscriptAt(r.harness, path)
	if err != nil {
		if errors.Is(err, agentwire.ErrNoTranscript) {
			return wire.SessionDigest{}, fmt.Errorf("%w: %w", ErrNoSession, agentwire.ErrNoTranscript)
		}
		return wire.SessionDigest{}, err
	}
	return r.digestTranscript(t, b, source, "")
}

func (r *TranscriptReader) digestTranscript(t agentwire.Transcript, b *wire.HistoryBudget, source, fallback string) (wire.SessionDigest, error) {
	read, err := agentwire.ReadTranscript(context.Background(), t, agentwire.TranscriptCursor{},
		agentwire.TranscriptOptions{Final: true, Text: true})
	if err != nil {
		return wire.SessionDigest{}, err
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
func DigestEvents(harness, session string, evs []agentwire.TranscriptEvent, b *wire.HistoryBudget, source string) wire.SessionDigest {
	var turns []*claudeTurn
	var last *claudeTurn
	byTurn := map[int]*claudeTurn{}
	turnOf := func(ev agentwire.TranscriptEvent) *claudeTurn {
		if ev.Turn > 0 {
			if t := byTurn[ev.Turn]; t != nil {
				return t
			}
		}
		return last
	}
	for _, ev := range evs {
		switch ev.Type {
		case agentwire.EventUser:
			p := pyStrip(ev.Text)
			switch {
			case strings.HasPrefix(p, "[Request interrupted"):
				if t := turnOf(ev); t != nil {
					t.interrupted = true
				}
			case p != "" && !isNotice(p) && !strings.HasPrefix(p, "Caveat:"):
				t := &claudeTurn{prompt: p}
				turns = append(turns, t)
				last = t
				if ev.Turn > 0 {
					byTurn[ev.Turn] = t
				}
			}
		case agentwire.EventAssistant:
			t := turnOf(ev)
			if t == nil {
				continue
			}
			if s := pyStrip(ev.Text); s != "" {
				t.text = append(t.text, s)
			}
		case agentwire.EventTool:
			if t := turnOf(ev); t != nil {
				t.tools++
			}
		case agentwire.EventResult:
			if ev.Result != nil && ev.Result.Subtype == "interrupted" {
				if t := turnOf(ev); t != nil {
					t.interrupted = true
				}
			}
		}
	}
	return finishDigest(harness, session, turns, b, source)
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
