package review

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
)

// record is the review state of one key and kind on this machine.
type record struct {
	Key      string          `json:"key"`
	Kind     ReviewKind      `json:"kind"`
	Comments []ReviewComment `json:"comments"`
	Rounds   []ReviewRound   `json:"rounds"`
	// Prompts holds the prompt of each round that requests changes, by round number.
	Prompts map[int]string `json:"prompts,omitempty"`
	// Viewed holds the files that the user marked, as repo + "/" + path.
	Viewed map[string]bool `json:"viewed,omitempty"`
	// Prints holds the content hash of each viewed file at the mark. A new hash clears the mark.
	Prints map[string]string `json:"viewedPrints,omitempty"`
	// Stale holds the files that lost the mark by a change, until the user marks them again.
	Stale   map[string]bool `json:"viewedStale,omitempty"`
	Note    string          `json:"note,omitempty"`
	ReadyAt *time.Time      `json:"readyAt,omitempty"`
	Plan    *PlanDoc        `json:"plan,omitempty"`
	// Root is the workspace root of a code review, or the folder of a plan.
	Root     string     `json:"root,omitempty"`
	Conflict bool       `json:"conflict,omitempty"`
	MergedAt *time.Time `json:"mergedAt,omitempty"`
	// Landed holds the range that a local merge put into each base.
	Landed []LandedRepo `json:"landed,omitempty"`
	// Backfilled is true after the start check of the landed range. A merge sets it too.
	Backfilled bool `json:"backfilled,omitempty"`
	// Mode is pr after a hand-off that opened pull requests. Empty: local.
	Mode ReviewMode `json:"mode,omitempty"`
	PRs  []ReviewPR `json:"prs,omitempty"`
	// Approved is true after a plan round that approves. A new plan or a hand-off clears it.
	Approved bool `json:"approved,omitempty"`
	// Approval is the last code approve. A later round, a fix or an unapprove clears it.
	Approval *approvalMemo `json:"approval,omitempty"`
	// Agent is the agent of the last known session, for a new session after it ended.
	Agent *agentMemo `json:"agent,omitempty"`
	// Session is the DaemonSession id of the last known session.
	Session   string    `json:"session,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// approvalMemo is a code approve with the repo heads at that time.
type approvalMemo struct {
	Round int          `json:"round"`
	At    time.Time    `json:"at"`
	Heads []ReviewHead `json:"heads"`
	// Worked latches when the agent worked after At. It stays after the session ends.
	Worked bool `json:"worked,omitempty"`
}

// agentMemo is the runtime and the agent of a session.
type agentMemo struct {
	Runtime string              `json:"runtime"`
	Launch  session.AgentLaunch `json:"launch"`
}

// The documents in core.db: one for each key and kind, with the id <kind>-<key>, and the roots. The ids are the
// names of the old files.
const reviewsKind, rootsID = "code.reviews", "roots"

// MoveState copies the old files of <data>/reviews into core.db, one time for each file. A file that does not read
// is not copied: the daemon did not load it before, and the start must go on.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	files, err := os.ReadDir(filepath.Join(data, "reviews"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.WarnContext(ctx, "review load", "err", err)
	}
	docs := db.Docs(reviewsKind)
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".json")
		if f.IsDir() || !ok || id != rootsID && !strings.HasPrefix(id, "code-") && !strings.HasPrefix(id, "plan-") {
			continue
		}
		err := docs.Copy(ctx, data, "reviews/"+f.Name(), nil)
		if _, unread := errors.AsType[*fs.PathError](err); unread {
			slog.WarnContext(ctx, "review load", "err", err)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// Store keeps the review records and the roots that a hand-off named in core.db.
type Store struct{ docs *store.Docs }

func NewStore(db *store.DB) *Store { return &Store{docs: db.Docs(reviewsKind)} }

// Save has no context of a caller: the change is in memory, so the write must end also when a request stops.
func (s *Store) Save(r *record) error {
	return s.docs.Put(context.Background(), string(r.Kind)+"-"+r.Key, r)
}

// load reads each record. A bad document is in the error, and the other records load.
func (s *Store) load() ([]*record, error) {
	list, err := s.docs.All(context.Background())
	if err != nil {
		return nil, err
	}
	var out []*record
	var errs []error
	for _, d := range list {
		if d.ID == rootsID {
			continue
		}
		r := &record{}
		err := json.Unmarshal(d.Body, r)
		if err == nil && (r.Key == "" || r.Kind == "") {
			err = errors.New("no key or kind")
		}
		if err != nil {
			errs = append(errs, errors.New(d.ID+": "+err.Error()))
			continue
		}
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}

func (s *Store) Roots() (roots []string, err error) {
	_, err = s.docs.Get(context.Background(), rootsID, &roots)
	return roots, err
}

func (s *Store) SaveRoots(roots []string) error {
	return s.docs.Put(context.Background(), rootsID, roots)
}
