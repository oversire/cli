package transcript

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session/digest"
)

// The documents of telemetry.db that hold the state of the capture.
const (
	// transcriptKind has one document for each stored session: its cursor and info.
	transcriptKind = "usage.transcripts"
	// visorSeqKind has the seq of the last span read of each oversire session.
	visorSeqKind = "usage.visorSeq"
	// captureKind has the two documents below.
	captureKind = "usage.capture"
	backfillID  = "backfill"
	heldID      = "held"
)

// backfillTimes are the times of the reads from the start.
type backfillTimes struct {
	Backfilled time.Time `json:"backfilled"`
	// SpansBackfilled is the time of the one read from the start of each file, for the spans of old sessions.
	SpansBackfilled time.Time `json:"spansBackfilled,omitzero"`
	// TranscriptsBackfilled is the time of the one read of the stored session files for the backfill window.
	TranscriptsBackfilled time.Time `json:"transcriptsBackfilled,omitzero"`
}

// captureState is the stored state in memory. The held spans are in Capture.held.
type captureState struct {
	backfillTimes
	// Transcripts is keyed by <origin>:<session id>.
	Transcripts map[string]transcriptState
	// VisorSeq is keyed by the oversire session.
	VisorSeq map[string]uint64
}

// oldState is <data>/usage-state.json. Files is its form before the transcript cursors: one offset for each
// Claude file.
type oldState struct {
	backfillTimes
	Files       map[string]fileState       `json:"files"`
	Transcripts map[string]transcriptState `json:"transcripts"`
	VisorSeq    map[string]uint64          `json:"visorSeq"`
	Held        []heldSpan                 `json:"held"`
}

type fileState struct {
	Offset  int64     `json:"offset"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

// MoveState copies <data>/usage-state.json to telemetry.db, one time. The old file stays. A damaged file gives an
// error one time and no state: the capture reads the transcripts again, and the row ids drop the repeats.
func MoveState(ctx context.Context, data string, telemetry *store.DB) error {
	var damaged error
	err := telemetry.CopyOnce(ctx, data, "usage-state.json", func(tx *store.Tx, body []byte) error {
		var old oldState
		if damaged = json.Unmarshal(body, &old); damaged != nil {
			return nil // the file does not get better, so it has its mark
		}
		return old.put(tx, telemetry)
	})
	if damaged != nil {
		damaged = fmt.Errorf("usage-state.json is not valid: %w", damaged)
	}
	return cmp.Or(err, damaged)
}

// put writes the old state as documents.
func (o oldState) put(tx *store.Tx, db *store.DB) error {
	for path, old := range o.Files {
		key, st, ok := claudeStateFromFile(path, old)
		if _, exists := o.Transcripts[key]; ok && !exists {
			if err := db.Docs(transcriptKind).PutTx(tx, key, st); err != nil {
				return err
			}
		}
	}
	for key, st := range o.Transcripts {
		if err := db.Docs(transcriptKind).PutTx(tx, key, st); err != nil {
			return err
		}
	}
	for id, seq := range o.VisorSeq {
		if err := db.Docs(visorSeqKind).PutTx(tx, id, seq); err != nil {
			return err
		}
	}
	own := db.Docs(captureKind)
	return errors.Join(own.PutTx(tx, backfillID, o.backfillTimes), own.PutTx(tx, heldID, o.Held))
}

// claudeStateFromFile makes the transcript state of an old per-file Claude entry.
func claudeStateFromFile(path string, old fileState) (string, transcriptState, bool) {
	base := filepath.Base(path)
	if !strings.HasSuffix(base, ".jsonl") {
		return "", transcriptState{}, false
	}
	dir := filepath.Dir(path)
	if filepath.Base(dir) == "subagents" && strings.HasPrefix(base, "agent-") {
		agent := strings.TrimSuffix(strings.TrimPrefix(base, "agent-"), ".jsonl")
		parent := filepath.Base(filepath.Dir(dir))
		if agent == "" || parent == "" || parent == "." || parent == string(filepath.Separator) {
			return "", transcriptState{}, false
		}
		return "claude:" + agent, transcriptState{Harness: digest.Claude, Session: agent,
			Cursor: agentwire.TranscriptCursor{Offset: old.Offset}, Size: old.Size, ModTime: old.ModTime,
			Info: agentwire.TranscriptInfo{ID: agent, Parent: parent, Root: parent, Agent: agent}}, true
	}
	session := strings.TrimSuffix(base, ".jsonl")
	if session == "" || session == "." {
		return "", transcriptState{}, false
	}
	return "claude:" + session, transcriptState{Harness: digest.Claude, Session: session,
		Cursor: agentwire.TranscriptCursor{Offset: old.Offset}, Size: old.Size, ModTime: old.ModTime,
		Info: agentwire.TranscriptInfo{ID: session}}, true
}

// load reads the state one time. A read error keeps the state unread, so the next call reads it again. The caller
// holds c.mu.
func (c *Capture) load(ctx context.Context) error {
	if c.loaded {
		return nil
	}
	transcripts, err := readDocs[transcriptState](ctx, c, transcriptKind)
	if err != nil {
		return err
	}
	seqs, err := readDocs[uint64](ctx, c, visorSeqKind)
	if err != nil {
		return err
	}
	own, err := readDocs[json.RawMessage](ctx, c, captureKind)
	if err != nil {
		return err
	}
	c.state = captureState{Transcripts: transcripts, VisorSeq: seqs}
	var held []heldSpan
	for id, into := range map[string]any{backfillID: &c.state.backfillTimes, heldID: &held} {
		if body, ok := own[id]; ok {
			if err := json.Unmarshal(body, into); err != nil {
				c.o.Log.WarnContext(ctx, "usage: a state document is not valid", "kind", captureKind, "id", id, "err", err)
			}
		}
	}
	// The spans that came before the load stay after the stored spans.
	c.hmu.Lock()
	c.held = append(held, c.held...)
	c.hmu.Unlock()
	c.loaded = true
	return nil
}

// readDocs gives the documents of kind by id. It drops a damaged one: its read starts again.
func readDocs[T any](ctx context.Context, c *Capture, kind string) (map[string]T, error) {
	docs, err := c.o.DB.Docs(kind).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("usage: read the state: %w", err)
	}
	out := make(map[string]T, len(docs))
	for _, d := range docs {
		var v T
		if err := json.Unmarshal(d.Body, &v); err != nil {
			c.o.Log.WarnContext(ctx, "usage: a state document is not valid", "kind", kind, "id", d.ID, "err", err)
			continue
		}
		out[d.ID] = v
	}
	return out, nil
}

// saveTranscriptTx writes the state of one stored session. It writes nothing when the state did not change.
func (c *Capture) saveTranscriptTx(tx *store.Tx, oldKey, key string, st transcriptState) error {
	docs := c.o.DB.Docs(transcriptKind)
	if oldKey != key {
		if err := docs.DeleteTx(tx, oldKey); err != nil {
			return err
		}
	}
	body, err := json.Marshal(st)
	if err == nil {
		_, err = docs.SetTx(tx, key, body)
	}
	return err
}

// saveHeld writes the held spans when they changed. The caller holds c.mu.
func (c *Capture) saveHeld(ctx context.Context) {
	c.hmu.Lock()
	dirty, held := c.heldDirty, slices.Clone(c.held)
	c.heldDirty = false
	c.hmu.Unlock()
	if !dirty {
		return
	}
	if err := c.o.DB.Docs(captureKind).Put(context.WithoutCancel(ctx), heldID, held); err != nil {
		c.o.Log.WarnContext(ctx, "usage: save the state", "err", err)
		c.hmu.Lock()
		c.heldDirty = true
		c.hmu.Unlock()
	}
}

// prune drops the sessions whose file did not change for two backfill windows.
func (c *Capture) prune(ctx context.Context) {
	old := c.o.Clock().Add(-2 * cmp.Or(c.o.Backfill, 30*24*time.Hour))
	var gone []string
	for key, st := range c.state.Transcripts {
		if st.ModTime.Before(old) {
			delete(c.state.Transcripts, key)
			gone = append(gone, key)
		}
	}
	if len(gone) == 0 {
		return
	}
	docs := c.o.DB.Docs(transcriptKind)
	// A document that stays is read and dropped again at the next start.
	if err := c.o.DB.Tx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		for _, key := range gone {
			if err := docs.DeleteTx(tx, key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		c.o.Log.WarnContext(ctx, "usage: save the state", "err", err)
	}
}
