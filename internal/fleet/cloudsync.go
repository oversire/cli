package fleet

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

// cloudBoth are the collections that sync with the cloud in both directions (OVERSIRE-1258). HubOnly comes only down.
// A new collection stays on the home until it is in this list, so it needs no deploy of the cloud.
func cloudBoth() []string {
	return []string{
		"queue-lanes", "queue-triggers", "queue-autopilot", "queue-autopilot-items", "queue-autopilot-global", "planner-settings",
		"suggestions", "item-areas", "area-catalog", "area-candidates", "changed-paths", "pins", "snoozes", "notes", "memory", "jobs",
		"agent-links", "ignored-failures", "ai-outputs", "worktree-bindings",
	}
}

const (
	cloudEvery   = 5 * time.Minute  // between rounds, and the longest wait after an error
	cloudSoon    = 2 * time.Second  // from a Kick to its round
	cloudStart   = 60 * time.Second // the longest CatchUp
	cloudRefused = time.Hour        // after 401, 402 or 403
)

// errMoved ends a round: the account changed or went.
var errMoved = errors.New("the cloud account changed")

// CloudOptions configures CloudSync. All fields are necessary.
type CloudOptions struct {
	Log *Records
	DB  *store.DB // of the numbers of the sync
	// Account gives the sign-in of this machine (vendors.Cloud.Client).
	Account func(ctx context.Context) (hub, device, token string, ok bool)
	Remote  Remote
	Now     func() time.Time
	Logger  *slog.Logger
}

// CloudStatus is the state of the sync.
type CloudStatus struct {
	State    string    `json:"state"` // off, ok, offline, signedOut or plan; "" before the first round
	Waiting  int       `json:"waiting"`
	LastSync time.Time `json:"lastSync,omitzero"`
	Error    string    `json:"error,omitempty"`
	Refused  []string  `json:"refused,omitempty"` // collection/id of each record that the cloud refuses
}

// Text tells the state to a person. home is the home machine.
func (s CloudStatus) Text(home string) string {
	switch s.State {
	case "ok":
		return "State sync: up to date."
	case "offline":
		if s.Waiting == 1 {
			return "State sync: offline, 1 change waits."
		}
		return fmt.Sprintf("State sync: offline, %d changes wait.", s.Waiting)
	case "plan":
		return "State sync: your plan does not have it. The state stays on your home machine."
	}
	return "State sync: sign in on " + home + ": oversire cloud login."
}

type cloudAccount struct {
	hub, device, token string
	ok                 bool
}

// cloudFile is the document of the sync. It never holds the token.
type cloudFile struct {
	V       int      `json:"v"`
	Hub     string   `json:"hub"`
	Device  string   `json:"device"`
	Read    int      `json:"read"` // the cursor of the cloud
	Sent    int      `json:"sent"` // the seq of the home log
	Refused []string `json:"refused,omitempty"`
}

// CloudSync syncs the home store with the cloud hub.
type CloudSync struct {
	o    CloudOptions
	kick chan struct{}

	round   sync.Mutex // one round at a time; it guards saved, retry and backoff
	saved   []byte     // the stored document
	retry   bool       // the refused records did not go again since the start
	backoff time.Duration

	mu     sync.Mutex
	file   cloudFile
	status CloudStatus  // State, LastSync and Error
	failed cloudAccount // the account of an error wait; zero: none
}

// NewCloudSync reads the numbers of the last run.
func NewCloudSync(o CloudOptions) *CloudSync {
	s := &CloudSync{o: o, kick: make(chan struct{}, 1), retry: true}
	found, err := o.DB.Docs(cloudKind).Get(context.Background(), cloudID, &s.file)
	if err != nil {
		o.Logger.Warn("cloud sync: it starts again from 0", "err", err)
		s.file = cloudFile{}
	}
	if found {
		s.saved, _ = json.Marshal(s.file) // numbers and texts always marshal
	}
	return s
}

// CatchUp does one round, at most 60 s. It runs before the automatic work, so that no job reads old state.
func (s *CloudSync) CatchUp(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, cloudStart)
	defer cancel()
	s.sync(ctx)
}

// Run does a round at the start, after a Kick and each 5 minutes, until ctx ends.
func (s *CloudSync) Run(ctx context.Context) error {
	next := time.NewTimer(0)
	defer next.Stop()
	soon := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.kick:
			if !soon && !s.waits(ctx) {
				soon = true
				next.Reset(cloudSoon)
			}
		case <-next.C:
			soon = false
			next.Reset(s.sync(ctx))
		}
	}
}

// Kick tells that something changed. It does not block.
func (s *CloudSync) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Status gives the state of the last round.
func (s *CloudSync) Status() CloudStatus {
	s.mu.Lock()
	out, sent := s.status, s.file.Sent
	out.Refused = slices.Clone(s.file.Refused)
	s.mu.Unlock()
	waiting, err := s.o.Log.changed(sent, cloudBoth())
	if err != nil {
		s.o.Logger.Warn("cloud sync: count the changes", "err", err)
	}
	out.Waiting = waiting
	return out
}

func (s *CloudSync) account(ctx context.Context) cloudAccount {
	hub, device, token, ok := s.o.Account(ctx)
	if !ok {
		return cloudAccount{}
	}
	return cloudAccount{hub, device, token, true}
}

// waits tells that an error wait runs for this account. Only another account ends it before its time.
func (s *CloudSync) waits(ctx context.Context) bool {
	a := s.account(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed.ok && s.failed == a
}

// sync does one round, sets the status and gives the wait until the next round.
func (s *CloudSync) sync(ctx context.Context) time.Duration {
	s.round.Lock()
	defer s.round.Unlock()
	a := s.account(ctx)
	var err error
	if a.ok {
		err = s.readThenSend(ctx, a)
	}
	// An app took the lease, or the daemon stops.
	if errors.Is(ctx.Err(), context.Canceled) {
		return cloudEvery
	}
	if errors.Is(err, errMoved) {
		return cloudSoon
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.status.State
	s.failed, s.status.Error = cloudAccount{}, ""
	if err == nil {
		s.backoff = 0
		s.status.State = "off"
		if a.ok {
			s.status.State, s.status.LastSync = "ok", s.o.Now()
		}
		return cloudEvery
	}
	s.failed, s.status.Error = a, err.Error()
	var answer RemoteError // zero: no answer of the cloud
	if e, ok := errors.AsType[*RemoteError](err); ok {
		answer = *e
	}
	var wait time.Duration
	switch answer.Code {
	case statusUnauthorized, statusForbidden:
		s.status.State, wait = "signedOut", cloudRefused
	case statusPaymentRequired:
		s.status.State, wait = "plan", cloudRefused
	default:
		s.backoff = min(max(2*s.backoff, time.Second), cloudEvery)
		s.status.State, wait = "offline", cmp.Or(answer.RetryAfter, s.backoff)
	}
	if s.status.State != was {
		s.o.Logger.WarnContext(ctx, "cloud sync: failed", "state", s.status.State, "err", err, "retry", wait)
	}
	return wait
}

func (s *CloudSync) readThenSend(ctx context.Context, a cloudAccount) error {
	s.mu.Lock()
	f := s.file
	f.Refused = slices.Clone(f.Refused)
	s.mu.Unlock()
	if f.Hub != a.hub || f.Device != a.device {
		f = cloudFile{V: 1, Hub: a.hub, Device: a.device}
	}
	if err := s.read(ctx, a, &f); err != nil {
		return err
	}
	return s.send(ctx, a, &f)
}

// keep writes the numbers when they changed. The caller can change f after it. Only a round calls it.
func (s *CloudSync) keep(ctx context.Context, f cloudFile) error {
	f.Refused = slices.Clone(f.Refused)
	s.mu.Lock()
	s.file = f
	s.mu.Unlock()
	body, err := json.Marshal(f)
	if err != nil || bytes.Equal(body, s.saved) {
		return err
	}
	// The numbers tell what was done, so the write ends also when the round stops.
	if err := s.o.DB.Docs(cloudKind).Put(context.WithoutCancel(ctx), cloudID, f); err != nil {
		return err
	}
	s.saved = body
	return nil
}

// call sends one request to the cloud. It sends none when the account is not a any more.
func (s *CloudSync) call(ctx context.Context, a cloudAccount, method, path string, body, out any) error {
	if s.account(ctx) != a {
		return errMoved
	}
	return exchange(ctx, s.o.Remote, method, a.hub+path, a.token, body, out)
}

func (s *CloudSync) page(ctx context.Context, a cloudAccount, after int) (p StorePull, err error) {
	err = s.call(ctx, a, methodGet, fmt.Sprintf("/v1/store/ops?after=%d&limit=%d", after, StorePageLimit), nil, &p)
	return p, err
}

// read applies the changes of the cloud after f.Read.
func (s *CloudSync) read(ctx context.Context, a cloudAccount, f *cloudFile) error {
	for {
		p, err := s.page(ctx, a, f.Read)
		if err != nil {
			return err
		}
		if p.Reset {
			return s.rebuild(ctx, a, f)
		}
		if err := s.take(p.Ops); err != nil {
			return err
		}
		more := p.More && p.Cursor > f.Read
		f.Read = p.Cursor
		if err := s.keep(ctx, *f); err != nil || !more {
			return err
		}
	}
}

// rebuild runs when the cloud dropped deletes that this home did not read. The home sends first, then reads all, and
// then deletes each record that the cloud does not have.
func (s *CloudSync) rebuild(ctx context.Context, a cloudAccount, f *cloudFile) error {
	if err := s.send(ctx, a, f); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, key := range f.Refused {
		seen[key] = true
	}
	after := 0
	for more := true; more; {
		p, err := s.page(ctx, a, after)
		if err != nil {
			return err
		}
		for _, op := range p.Ops {
			seen[op.Collection+"/"+op.ID] = true
		}
		if err := s.take(p.Ops); err != nil {
			return err
		}
		more = p.More && p.Cursor > after
		after = p.Cursor
	}
	// A record with a seq after f.Sent is new here: an app or a job wrote it after the send.
	if err := s.o.Log.drop(seen, f.Sent, a.device); err != nil {
		return err
	}
	f.Read = after
	return s.keep(ctx, *f)
}

// take applies the ops of the cloud.
func (s *CloudSync) take(ops []StoreOp) error {
	var good []StoreOp
	for _, op := range ops {
		err := s.o.Log.check(op, "op")
		if err == nil && !slices.Contains(cloudBoth(), op.Collection) && !slices.Contains(HubOnly(), op.Collection) {
			err = errors.New("the collection does not come from the cloud")
		}
		if err != nil {
			s.o.Logger.Info("cloud sync: skip an op", "collection", op.Collection, "id", op.ID, "err", err)
			continue
		}
		good = append(good, op)
	}
	_, err := s.o.Log.Apply(good)
	return err
}

// send posts the changes of the home after f.Sent.
func (s *CloudSync) send(ctx context.Context, a cloudAccount, f *cloudFile) error {
	if s.retry {
		for _, key := range slices.Clone(f.Refused) {
			collection, id, _ := strings.Cut(key, "/")
			op, ok, err := s.o.Log.current(collection, id)
			if err != nil {
				return err
			}
			if !ok {
				f.Refused = slices.DeleteFunc(f.Refused, func(k string) bool { return k == key })
			} else if err := s.post(ctx, a, f, []StoreOp{op}); err != nil {
				return err
			}
		}
		if err := s.keep(ctx, *f); err != nil {
			return err
		}
		s.retry = false
	}
	for {
		p, err := s.o.Log.Pull(f.Sent, StorePageLimit)
		if err != nil {
			return err
		}
		ops := slices.DeleteFunc(p.Ops, func(op StoreOp) bool { return !slices.Contains(cloudBoth(), op.Collection) })
		for batch := range slices.Chunk(ops, MaxOps) {
			if err := s.post(ctx, a, f, batch); err != nil {
				return err
			}
		}
		f.Sent = p.Cursor
		if err := s.keep(ctx, *f); err != nil || !p.More {
			return err
		}
	}
}

// post sends one batch. When the cloud refuses it, each op goes alone, and f notes the bad ones.
func (s *CloudSync) post(ctx context.Context, a cloudAccount, f *cloudFile, ops []StoreOp) error {
	err := s.call(ctx, a, methodPost, "/v1/store/ops", StoreOps{Ops: ops}, nil)
	refused := false
	if e, ok := errors.AsType[*RemoteError](err); ok && e.Code == statusBadRequest {
		if len(ops) > 1 {
			for i := range ops {
				if err := s.post(ctx, a, f, ops[i:i+1]); err != nil {
					return err
				}
			}
			return nil
		}
		s.o.Logger.WarnContext(ctx, "cloud sync: the cloud refuses a record", "collection", ops[0].Collection, "id", ops[0].ID, "err", err)
		refused, err = true, nil
	}
	if err != nil {
		return err
	}
	for _, op := range ops {
		key := op.Collection + "/" + op.ID
		f.Refused = slices.DeleteFunc(f.Refused, func(k string) bool { return k == key })
		if refused {
			f.Refused = append(f.Refused, key)
		}
	}
	return nil
}

// current gives the op of the stored record, a tombstone too.
func (l *Records) current(collection, id string) (op StoreOp, ok bool, err error) {
	var record sql.NullString
	ctx := context.Background()
	err = l.db.Read(ctx).QueryRowContext(ctx, "SELECT hlc, device, op, record, schema FROM fleet_records WHERE collection = ? AND id = ?", collection, id).
		Scan(&op.HLC, &op.Device, &op.Op, &record, &op.Schema)
	if errors.Is(err, sql.ErrNoRows) {
		return op, false, nil
	}
	op.Collection, op.ID = collection, id
	if record.Valid {
		op.Record = json.RawMessage(record.String)
	}
	return op, err == nil, err
}

// changed counts the records of the collections that changed after after.
func (l *Records) changed(after int, collections []string) (int, error) {
	ctx := context.Background()
	rows, err := l.db.Read(ctx).QueryContext(ctx, "SELECT collection FROM fleet_records WHERE seq > ?", after)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return 0, err
		}
		if slices.Contains(collections, c) {
			n++
		}
	}
	return n, rows.Err()
}

// drop deletes each live record of the cloud collections that is not in seen and has a seq of through or less. The
// delete is only just newer than the record, so a write that is on the way wins.
func (l *Records) drop(seen map[string]bool, through int, device string) error {
	ctx := context.Background()
	rows, err := l.db.Read(ctx).QueryContext(ctx, "SELECT collection, id, hlc, schema FROM fleet_records WHERE op = 'put' AND seq <= ?", through)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ops []StoreOp
	for rows.Next() {
		op := StoreOp{Op: StoreDelete, Device: device}
		var hlc string
		if err := rows.Scan(&op.Collection, &op.ID, &hlc, &op.Schema); err != nil {
			return err
		}
		if seen[op.Collection+"/"+op.ID] || !slices.Contains(cloudBoth(), op.Collection) && !slices.Contains(HubOnly(), op.Collection) {
			continue
		}
		counter, err := strconv.Atoi(hlc[16:22])
		if err != nil {
			return fmt.Errorf("store: clock of %s/%s: %w", op.Collection, op.ID, err)
		}
		op.HLC = fmt.Sprintf("%s%06d-%s", hlc[:16], counter+1, device)
		ops = append(ops, op)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = l.Apply(ops)
	return err
}
