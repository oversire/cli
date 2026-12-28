package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

// Record is what the daemon keeps for one worker session. Key is the start key, for example work:OVERSIRE-12.
type Record struct {
	Session    string         `json:"session"`
	Key        string         `json:"key,omitempty"`
	Cursors    map[string]int `json:"cursors,omitempty"`
	UpdatedAt  time.Time      `json:"updatedAt"`
	Overseer   string         `json:"overseer,omitempty"` // the session id of the overseer
	Harness    string         `json:"harness,omitempty"`
	Model      string         `json:"model,omitempty"`
	Dir        string         `json:"dir,omitempty"`
	Plan       string         `json:"plan,omitempty"`
	Run        string         `json:"run,omitempty"` // the conductor run of a session worker of a run
	State      State          `json:"state,omitempty"`
	Verdict    string         `json:"verdict,omitempty"` // the last done or blocked report
	Note       string         `json:"note,omitempty"`
	Budget     time.Duration  `json:"budget,omitempty"` // the time budget; each answer to a budget escalation adds DefaultBudget
	StartedAt  time.Time      `json:"startedAt,omitzero"`
	LastAction time.Time      `json:"lastAction,omitzero"` // the last action of the overseer on the worker
	Escalation *Escalation    `json:"escalation,omitempty"`
}

// Item is the item key of the worker: the start key without its work: prefix.
func (r Record) Item() string { return strings.TrimPrefix(r.Key, "work:") }

// State is the state of a worker that the daemon keeps. The runtime state stays on the session.
type State string

const (
	StateWorking       State = "working"
	StateAwaitingCheck State = "awaitingCheck" // the worker reported done
	StateBlocked       State = "blocked"       // the worker reported blocked
	StateStopped       State = "stopped"
)

// DefaultBudget is the time budget of a worker. A budget answer of the user adds it again.
const DefaultBudget = 3 * time.Hour

// EscalationReason tells why a worker asks the user.
type EscalationReason string

const (
	ReasonOverseer EscalationReason = "overseer"
	ReasonFallback EscalationReason = "fallback" // the overseer did no action on an ask for too long
	ReasonBudget   EscalationReason = "budget"
	ReasonPace     EscalationReason = "pace" // no work after the continues of the pace
)

// Escalation is an open ask to the user. An empty ID is the open ask of the worker itself.
type Escalation struct {
	ID       string           `json:"id,omitempty"`
	Question string           `json:"question,omitempty"`
	Reason   EscalationReason `json:"reason"`
	At       time.Time        `json:"at"`
}

// clone gives a copy that shares no map or pointer with r.
func (r Record) clone() Record {
	r.Cursors = maps.Clone(r.Cursors)
	if r.Escalation != nil {
		esc := *r.Escalation
		r.Escalation = &esc
	}
	return r
}

// stateKind holds one document for each worker session in core.db. The id is the session id.
const stateKind = "flow.workers"

// MoveState copies <data>/worker-sessions/<session>.json into core.db, one time for each file. A file that does
// not read is not copied: it does not stop the start.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	files, err := os.ReadDir(filepath.Join(data, "worker-sessions"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.WarnContext(ctx, "worker records", "err", err)
	}
	docs := db.Docs(stateKind)
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".json")
		if f.IsDir() || !ok || checkID(id) != nil {
			continue
		}
		err := docs.Copy(ctx, data, "worker-sessions/"+f.Name(), nil)
		if _, unread := errors.AsType[*fs.PathError](err); unread {
			slog.WarnContext(ctx, "worker records", "err", err)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// Store keeps one document for each worker session. It reads them one time and keeps the records in memory.
// Each Save writes the document first. The daemon has one Store, so each reader sees each write at once.
type Store struct {
	docs *store.Docs

	mu     sync.Mutex
	loaded bool
	recs   map[string]Record // by session id
	bad    map[string]error  // documents that do not decode
}

func NewStore(db *store.DB) *Store { return &Store{docs: db.Docs(stateKind)} }

func checkID(session string) error {
	if session == "" || session != filepath.Base(session) || strings.HasPrefix(session, ".") {
		return fmt.Errorf("bad session id %q", session)
	}
	return nil
}

// load reads the documents when it did not yet. The caller holds s.mu.
func (s *Store) load() error {
	if s.loaded {
		return nil
	}
	docs, err := s.docs.All(context.Background())
	if err != nil {
		return err
	}
	recs, bad := map[string]Record{}, map[string]error{}
	for _, d := range docs {
		var r Record
		if err := json.Unmarshal(d.Body, &r); err != nil {
			bad[d.ID] = fmt.Errorf("%s.json: %w", d.ID, err)
			continue
		}
		recs[d.ID] = r
	}
	s.recs, s.bad, s.loaded = recs, bad, true
	return nil
}

// Load gives the record of the session. A session with no record gives an empty Record.
func (s *Store) Load(session string) (Record, error) {
	if err := checkID(session); err != nil {
		return Record{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return Record{}, err
	}
	if err := s.bad[session]; err != nil {
		return Record{}, err
	}
	return s.recs[session].clone(), nil
}

// Save writes the document, then keeps the record in memory.
func (s *Store) Save(r Record) error {
	if err := checkID(r.Session); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	if err := s.docs.Put(context.Background(), r.Session, r); err != nil {
		return err
	}
	s.recs[r.Session] = r.clone()
	delete(s.bad, r.Session)
	return nil
}

// List gives all records in the order of the names <session>.json. A bad document is skipped.
func (s *Store) List() ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(s.recs))
	for name, r := range s.recs {
		if r.Session != "" {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool { return names[i]+".json" < names[j]+".json" })
	var out []Record
	for _, name := range names {
		out = append(out, s.recs[name].clone())
	}
	return out, nil
}

// ByKey gives the record with the start key and the newest UpdatedAt. A bad document is skipped.
func (s *Store) ByKey(key string) (Record, bool, error) {
	all, err := s.List()
	if err != nil {
		return Record{}, false, err
	}
	var best Record
	found := false
	for _, r := range all {
		if r.Key != key {
			continue
		}
		if !found || r.UpdatedAt.After(best.UpdatedAt) {
			best, found = r, true
		}
	}
	return best, found, nil
}
