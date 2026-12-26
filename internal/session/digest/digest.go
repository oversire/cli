// Package digest makes a SessionDigest (contract/schema/session-digest.json) from the transcript of a harness session.
// The rules are the same as in the AgentBinder TranscriptReader.
// The Codex digest comes from the stored-session reader of agent-wire.
// contract/fixtures/session-digest holds the cases that all readers pass.
package digest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/oversire/cli/internal/session"
	agentwire "github.com/trebi-ai/agent-wire"
)

// Reader makes the digest of one session of a harness.
type Reader interface {
	// Digest reads ref, a transcript file or a harness session id.
	Digest(ref string, b *session.HistoryBudget, source string) (session.SessionDigest, error)
}

// ErrNoSession means that the reader found no transcript for the session.
var ErrNoSession = errors.New("no transcript")

// ForHarness gives the reader of the harness. home is the home folder of the user.
func ForHarness(harness, home string) (Reader, error) {
	switch harness {
	case Claude:
		return NewTranscriptReader(agentwire.Claude, filepath.Join(home, ".claude")), nil
	case Codex:
		return NewTranscriptReader(agentwire.Codex, filepath.Join(home, ".codex")), nil
	}
	return nil, fmt.Errorf("The runner cannot read the history of the harness %q. Only %s and %s are supported.", harness, Claude, Codex) //nolint:staticcheck // the user reads this text
}

// ForUser is ForHarness with the home folder of this user.
func ForUser(harness string) (Reader, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return ForHarness(harness, home)
}
