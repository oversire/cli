package artifact

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/chrome"
	"github.com/trebi-ai/trebi-artifacts/elements"

	art "github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

// Events is the event writer of the daemon.
type Events interface {
	AddSession(ctx context.Context, session string, d wire.EventDraft)
}

// AccountLookup gives the Claude account of a harness session: its name, its source
// (cli or defined), and whether the session has one.
type AccountLookup interface {
	Account(harnessSession string) (account, source string, ok bool)
}

// BatchSink takes each batch that a submit makes.
type BatchSink interface {
	BatchSubmitted(ctx context.Context, b artifacts.Batch)
}

// Deps are the parts that the daemon gives to the artifact service.
type Deps struct {
	Root    string
	Machine string
	// Home gives the machine name of the home. Only its daemon sets the targets. Nil: no daemon does.
	Home func() string
	// Group reaches the artifacts of the members. Nil: the daemon has only its own.
	Group Group
	Store *DraftStore
	Host  *artifacts.Host
	Web   func() string
	// Link adds a web link to a ticket. agent names the agent that asks, or is "".
	Link     func(ctx context.Context, agent, key, url, title string) error
	Events   Events
	Accounts AccountLookup
	Changed  func() // an artifact or a draft changed
	Clock    func() time.Time
	MaxBytes int64
	// Loopback is the origin that the renderer of an export loads: http://127.0.0.1:<port>.
	Loopback string
	// Renderer makes the PDF and PNG files. Nil: the daemon finds Chrome or Chromium at the
	// first export (FindBrowser, else chrome.FindBrowser).
	Renderer    artifacts.Renderer
	FindBrowser func() (string, error)
	// RenderWait is how long an export waits for the renderer of another export. 0 is 60 s.
	RenderWait time.Duration
	// Shares is the book of the share links of the daemon. Nil keeps the shares in memory.
	Shares *ShareBook
	// Sessions is the session book and Sender types into a session. They give the state of the link of an
	// artifact, and Sender gets each batch that goes to a runtime. Nil makes each link broken.
	Sessions Sessions
	Sender   Sender
	// Comments is the comment store of the daemon. NewService imports the comments file of the
	// old store into it.
	Comments *art.CommentStore
	// Batches takes each batch that a submit makes. Nil takes the Feedback of the service.
	Batches BatchSink
}

// Service keeps the artifacts of the daemon and publishes them to This Mac.
type Service struct {
	root     string
	machine  string
	store    *DraftStore
	host     *artifacts.Host
	web      func() string
	link     func(ctx context.Context, agent, key, url, title string) error
	events   Events
	accounts AccountLookup
	onChange func()
	now      func() time.Time
	max      int64

	home        func() string
	group       Group
	book        *Book
	shares      *ShareBook
	targetsPath string
	hubs        *liveHubs
	sums        *treeSums
	links       *sessionLinks
	comments    *art.CommentStore
	batches     BatchSink
	feedback    *Feedback
	commentHub  *commentHub
	crops       *crops
	snapshots   *snapshots
	reanchor    *reanchorer

	loopback    string
	renderer    artifacts.Renderer
	rendererMu  sync.Mutex
	findBrowser func() (string, error)
	renderSlot  chan struct{}
	renderWait  time.Duration
	elements    *elements.Library

	mu      sync.Mutex
	targets wire.ArtifactTargets
	// sent is the state of the link of each artifact as of its last frame (checkLinks).
	sent map[string]wire.ArtifactSessionState
}

// NewService opens the book and the targets of the daemon. MaxBytes 0 is 50 MiB.
func NewService(d Deps) (*Service, error) {
	if err := os.MkdirAll(d.Root, 0o700); err != nil {
		return nil, err
	}
	rep, err := Migrate(d.Root, d.Clock)
	if err != nil {
		return nil, err
	}
	if rep.Moved > 0 {
		log.Printf("artifact: moved %d records of the v1 book to the v2 book", rep.Moved)
	}
	// The migration re-keys the comments file, so the import reads it after the migration. A
	// file that does not decode stays, and the daemon starts.
	if n, err := d.Comments.ImportJSON(filepath.Join(d.Root, "comments.json")); err != nil {
		log.Printf("artifact: the comments file %s stays: %v", filepath.Join(d.Root, "comments.json"), err)
	} else if n > 0 {
		log.Printf("artifact: moved %d comments of comments.json to comments.db", n)
	}
	book, err := OpenBook(filepath.Join(d.Root, "records.json"))
	if err != nil {
		return nil, err
	}
	if d.MaxBytes <= 0 {
		d.MaxBytes = 50 << 20
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.Shares == nil {
		d.Shares = &ShareBook{now: d.Clock}
	}
	if d.Home == nil {
		d.Home = func() string { return "" }
	}
	if d.Changed == nil {
		d.Changed = func() {}
	}
	s := &Service{
		root: d.Root, machine: d.Machine, home: d.Home, group: d.Group, store: d.Store, host: d.Host, web: d.Web, link: d.Link,
		events: d.Events, accounts: d.Accounts, onChange: d.Changed, now: d.Clock, max: d.MaxBytes, book: book, shares: d.Shares,
		targetsPath: filepath.Join(d.Root, "targets.json"), hubs: newLiveHubs(), sums: newTreeSums(),
		links: &sessionLinks{sessions: d.Sessions, sender: d.Sender, machine: d.Machine}, sent: map[string]wire.ArtifactSessionState{},
		comments: d.Comments, commentHub: newCommentHub(),
		targets:  wire.ArtifactTargets{Projects: map[string]string{}},
		loopback: d.Loopback, renderer: d.Renderer, findBrowser: d.FindBrowser, renderSlot: make(chan struct{}, 1),
		renderWait: d.RenderWait,
	}
	if s.findBrowser == nil {
		s.findBrowser = chrome.FindBrowser
	}
	if s.renderWait <= 0 {
		s.renderWait = defaultRenderWait
	}
	s.feedback = newFeedback(s)
	s.batches = d.Batches
	if s.batches == nil {
		s.batches = s.feedback
	}
	s.comments.Label = s.deliveryLabelOf
	s.comments.Doc = s.isDoc
	s.crops = newCrops(filepath.Join(d.Root, "crops"), s)
	s.snapshots = &snapshots{byKey: map[string]snapshotEntry{}, now: s.now}
	s.reanchor = newReanchorer(d.Comments, s.Bundle, s.versionNumbers, s.anchorsChanged)
	s.links.waits = s.feedback.present
	// The export checks and builds with the elements of the host. A library that does not open
	// leaves the export without it, as the put does.
	s.elements, _ = elements.New(elements.FS())
	raw, err := os.ReadFile(s.targetsPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &s.targets); err != nil {
			return nil, fmt.Errorf("%s: %w", s.targetsPath, err)
		}
		if s.targets.Projects == nil {
			s.targets.Projects = map[string]string{}
		}
	}
	s.store.SetTitle(func(id string) string {
		rec, ok := s.book.Get(id)
		if !ok {
			return ""
		}
		if rec.Title != "" {
			return rec.Title
		}
		return rec.Name
	})
	if err := s.dropTrebi(); err != nil {
		return nil, err
	}
	return s, nil
}

// dropTrebi moves the records and the project targets that still say trebi to This Mac. It runs
// once at the start of the daemon and writes no event: this is a data migration.
func (s *Service) dropTrebi() error {
	changed := false
	for id, rec := range s.book.records {
		if rec.Target != "trebi" {
			continue
		}
		rec.Target = "mac"
		delete(rec.Copies, "trebi")
		for key, links := range rec.Tracker {
			delete(links, "trebi")
			if len(links) == 0 {
				delete(rec.Tracker, key)
			}
		}
		if len(rec.Versions) > 0 {
			latest := 0
			for _, v := range rec.Versions {
				if v.N > latest {
					latest = v.N
				}
			}
			rec.Copies["mac"] = s.publishMac(&rec, latest)
		}
		s.book.records[id] = rec
		changed = true
	}
	dropped := false
	for project, target := range s.targets.Projects {
		if target == "trebi" {
			delete(s.targets.Projects, project)
			dropped = true
		}
	}
	if changed {
		if err := s.book.Save(); err != nil {
			return err
		}
	}
	if dropped {
		return s.SetTargets(s.targets)
	}
	return nil
}

// Put stores the folder of in as a new version of the artifact, picks the target, publishes,
// writes the tracker link and the events, and answers what the agent does next. A put with no
// change makes no version and writes no event: the answer says Unchanged. A refusal keeps the
// version. A put with a caller links the artifact to the session of the caller when the artifact
// has no link or its link is broken; SessionLink says what the call did to the link.
// Errors: server.Refuse for a bad key, name, folder or size; the error of Check
// when the folder is not a bundle (nothing is stored); a store error.
func (s *Service) Put(ctx context.Context, in wire.ArtifactPut) (wire.ArtifactAnswer, error) {
	if in.To != "" {
		if _, _, err := wire.ParseArtifactTarget(in.To); err != nil {
			return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
		}
	}
	if in.Dir == "" && in.ID == "" && in.Name == "" {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "Give <dir>, or the id or name of an artifact with a draft.")
	}
	from := "dir"
	if in.Dir == "" {
		from = "draft"
		rec, ok := s.book.Resolve(putRef(in))
		if !ok {
			return wire.ArtifactAnswer{}, server.Refuse(server.NotFound, "No artifact %s.", putRef(in))
		}
		in.Dir = s.draftDir(rec.ID)
	}
	if !filepath.IsAbs(in.Dir) {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The folder %q is not an absolute path on this machine.", in.Dir)
	}
	if info, err := os.Stat(in.Dir); err != nil || !info.IsDir() {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The folder %q is not on this machine.", in.Dir)
	}
	tickets, err := normalTickets(in.Tickets)
	if err != nil {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
	}
	rep, err := artifacts.Check(ctx, os.DirFS(in.Dir), artifacts.CheckOptions{MaxBytes: s.max})
	if err != nil {
		var limit *artifacts.LimitError
		if errors.As(err, &limit) {
			return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
		}
		return wire.ArtifactAnswer{}, err
	}
	rec, _, err := s.recordForPut(in)
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	if rec.Kind == KindDesignSystem {
		// A design system holds its three files at the root; a refusal stores nothing.
		if errs := CheckSystem(os.DirFS(in.Dir)); len(errs) > 0 {
			return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", &artifacts.InvalidError{Fields: errs})
		}
	}
	if rec.LinkToken == "" {
		if rec.LinkToken, err = NewToken(); err != nil {
			return wire.ArtifactAnswer{}, err
		}
	}
	if rec.Copies == nil {
		rec.Copies = map[string]wire.ArtifactCopy{}
	}
	// The files are the ones of the newest version: no new version. A read error stores, to be safe.
	unchanged := false
	if len(rec.Versions) > 0 {
		if changed, err := s.changedSince(rec, in.Dir); err == nil && len(changed) == 0 {
			unchanged = true
		}
	}
	now := s.now().UTC()
	n := latestVersion(rec)
	if !unchanged {
		v, err := s.store.Put(ctx, rec.ID, os.DirFS(in.Dir))
		if err != nil {
			return wire.ArtifactAnswer{}, err
		}
		n = v.N
		ver := wire.ArtifactVersion{N: v.N, At: now, By: byOf(in), Files: rep.Files, Bytes: rep.Bytes, Tier: string(rep.Tier)}
		ver.Local = s.versionLink(rec.LinkToken, v.N)
		rec.Versions = append(rec.Versions, ver)
		slices.SortFunc(rec.Versions, func(a, b wire.ArtifactVersion) int { return cmp.Compare(b.N, a.N) })
		rec.takeReport(v, rep)
	}
	if from == "dir" {
		if err := s.replaceDraft(rec.ID, n); err != nil {
			return wire.ArtifactAnswer{}, err
		}
	}
	rec.Tickets = tickets
	if in.Project != "" {
		rec.Project = in.Project
	} else if rec.Project == "" && len(tickets) > 0 {
		rec.Project = ProjectOf(tickets[0])
	}
	rec.UpdatedAt = now
	old := rec.Target
	target, _ := Pick(in.To, old, s.targets.Projects[rec.Project])
	fit, reason := FitOf(rep, target)
	// The link comes before the plain repeat too: the first session that saves the artifact links it.
	prev, note := s.autoLink(&rec, in.Caller, agentOf(in), "put")
	savedLink := func() {
		if note.Linked() {
			s.linkEvent(ctx, rec, prev, Actor{Type: wire.ActorAgent, Name: agentOf(in), Via: "cli"})
		}
	}
	next := wire.ArtifactNext{Next: "done"}
	if unchanged && fit != FitRefused {
		if copy := rec.Copies[target]; copy.State == wire.ArtifactPublished && copy.Version == n {
			// A plain repeat: the copy is published and holds the newest version, so nothing is
			// published again and no event is written. A ticket without its link still gets it.
			rec.Target = target
			s.linkTicket(ctx, &rec, target, s.trackerURL(rec, target), in.Agent)
			if err := s.book.Put(rec); err != nil {
				return wire.ArtifactAnswer{}, err
			}
			savedLink()
			s.changed(rec)
			return wire.ArtifactAnswer{
				Artifact: s.row(rec), Version: n, Next: wire.ArtifactNext{Next: "done", Link: s.trackerURL(rec, target)},
				Warnings: rep.Warnings, Unchanged: true, SessionLink: note,
			}, nil
		}
	}
	copy := wire.ArtifactCopy{Target: target, Version: n, At: now}
	switch {
	case fit == FitRefused:
		copy.State = wire.ArtifactRefused
		copy.Reason = reason
		next = wire.ArtifactNext{Next: "refused", Reason: reason}
	case target == "mac":
		copy = s.publishMac(&rec, n)
		if fit == FitPartial {
			copy.Reason = reason
		}
		next.Link = copy.URL
	case strings.HasPrefix(target, "claude"):
		// The daemon holds no token for a Claude account: the agent of a Claude session makes
		// the publish, and link reports it. The copy waits until then.
		account, err := s.claudeAccount(target, s.targets.Projects[rec.Project], in.Session)
		if err != nil {
			copy.State, copy.Reason = wire.ArtifactRefused, err.Error()
			next = wire.ArtifactNext{Next: "refused", Reason: copy.Reason}
			break
		}
		copy, next, err = s.offerClaude(ctx, &rec, n, account, fit, in)
		if err != nil {
			return wire.ArtifactAnswer{}, err
		}
		// A bare claude target takes the account of the project or of the session: the copy
		// names it, and the record follows the copy.
		target = copy.Target
	default:
		copy.State = wire.ArtifactRefused
		copy.Reason = fmt.Sprintf("This daemon cannot publish to %s yet.", target)
		next = wire.ArtifactNext{Next: "refused", Reason: copy.Reason}
	}
	if copy.State == wire.ArtifactFailed {
		// The target took the format, but the publish broke. The agent gets the reason, not a done without a link.
		reason = copy.Reason
		next = wire.ArtifactNext{Next: "refused", Reason: reason}
	}
	rec.Copies[target] = copy
	if copy.State != wire.ArtifactRefused || old == "" {
		rec.Target = target
	}
	if copy.State == wire.ArtifactPublished {
		s.linkTicket(ctx, &rec, target, s.trackerURL(rec, target), in.Agent)
	}
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactAnswer{}, err
	}
	if !unchanged {
		s.event(ctx, rec, in, "artifact.saved", wire.ActorAgent, agentOf(in), "cli", fmt.Sprintf("Saved %s v%d of %s (tier %s)", rec.Name, n, firstTicket(rec), rec.Tier), map[string]any{
			"id": rec.ID, "name": rec.Name, "version": n, "target": target, "tier": rec.Tier, "from": from,
		})
	}
	s.publishEvent(ctx, in, rec, rec.Tier, copy, reason)
	savedLink()
	s.changed(rec)
	if !unchanged {
		s.pushTimeline(rec)
		s.reanchor.Kick(rec.ID)
	}
	return wire.ArtifactAnswer{Artifact: s.row(rec), Version: n, Next: next, Warnings: rep.Warnings, Unchanged: unchanged, SessionLink: note}, nil
}

// takeReport makes the record describe its newest version from the report of the check of
// that version: the kind, the tier, the host capabilities and the Design mark. A design system
// keeps its kind.
func (rec *Record) takeReport(v artifacts.Version, rep artifacts.Report) {
	if rec.Kind != KindDesignSystem {
		rec.Kind = kindOf(v, rep)
	}
	rec.Tier = string(rep.Tier)
	rec.Uses = rep.Uses
	rec.Capabilities = capabilityNames(rep.Capabilities)
	rec.Design = rep.Design
}

// recordForPut picks the record of a put: in.ID (NotFound when unknown), else the record with
// the name, else a new record. A given name that is reserved is Invalid. A name that the
// caller did not give, and that is taken or reserved, gets -2, -3, ...
func (s *Service) recordForPut(in wire.ArtifactPut) (Record, bool, error) {
	if in.ID != "" {
		rec, ok := s.book.Get(in.ID)
		if !ok {
			return Record{}, false, server.Refuse(server.NotFound, "No artifact %s.", in.ID)
		}
		if in.Name != "" {
			name, err := NormalName(in.Name, in.Dir)
			if err != nil {
				return Record{}, false, server.Refuse(server.Invalid, "%s", err)
			}
			rec.Name = name
		}
		if in.Title != "" {
			rec.Title = in.Title
		}
		return rec, false, nil
	}
	var name string
	switch {
	case in.Name != "":
		n, err := NormalName(in.Name, in.Dir)
		if err != nil {
			return Record{}, false, server.Refuse(server.Invalid, "%s", err)
		}
		name = n
	case in.Title != "":
		name = s.uniqueName(Slug(in.Title))
	default:
		n, err := normalName("", in.Dir)
		if err != nil {
			return Record{}, false, server.Refuse(server.Invalid, "%s", err)
		}
		name = s.uniqueName(n)
	}
	if rec, ok := s.book.ByName(name); ok {
		return rec, false, nil
	}
	id, err := NewID(Slug(name), s.book.IDs(), rand.Reader)
	if err != nil {
		return Record{}, false, err
	}
	return Record{ID: id, Name: name, Title: in.Title, Tracker: map[string]map[string]string{}, UpdatedAt: s.now().UTC()}, true, nil
}

// uniqueName gives a free name from a base: the base, else base-2, base-3, ... A reserved base
// gets the first number.
func (s *Service) uniqueName(base string) string {
	if !reservedNames[base] {
		if _, ok := s.book.ByName(base); !ok {
			return base
		}
	}
	for i := 2; i < 1000; i++ {
		name := fmt.Sprintf("%s-%d", base, i)
		if len(name) > 64 {
			name = name[:64]
		}
		if reservedNames[name] {
			continue
		}
		if _, ok := s.book.ByName(name); !ok {
			return name
		}
	}
	return base
}

// normalTickets checks each ticket key and drops the doubles.
func normalTickets(keys []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, k := range keys {
		key, err := ticket.NormalKey(k)
		if err != nil {
			return nil, err
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	return out, nil
}

// firstTicket gives the first ticket of a record, or "".
func firstTicket(rec Record) string {
	if len(rec.Tickets) == 0 {
		return ""
	}
	return rec.Tickets[0]
}

// List gives the rows that pass the filter.
func (s *Service) List(f Filter) wire.ArtifactsPage {
	recs := s.book.List(f)
	page := wire.ArtifactsPage{Artifacts: []wire.ArtifactRow{}}
	for _, r := range recs {
		page.Artifacts = append(page.Artifacts, s.row(r))
	}
	return page
}

// Detail gives the versions and the copies of one artifact. ref is an id or a unique name.
func (s *Service) Detail(ref string) (wire.ArtifactDetail, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactDetail{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	d := wire.ArtifactDetail{Artifact: s.row(rec), Versions: s.shownVersions(rec), Copies: []wire.ArtifactCopy{}}
	if c, ok := rec.Copies["mac"]; ok {
		d.Copies = append(d.Copies, s.shownCopy(rec, c))
	}
	names := make([]string, 0, len(rec.Copies))
	for target := range rec.Copies {
		if target != "mac" {
			names = append(names, target)
		}
	}
	sort.Strings(names)
	for _, target := range names {
		d.Copies = append(d.Copies, s.shownCopy(rec, rec.Copies[target]))
	}
	d.ExportFormats = s.exportFormats(rec)
	return d, nil
}

// Publish publishes the latest version of an artifact again to its current target. ref is an
// id or a unique name.
func (s *Service) Publish(ctx context.Context, ref, agent string) (wire.ArtifactAnswer, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactAnswer{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	latest := 0
	for _, v := range rec.Versions {
		if v.N > latest {
			latest = v.N
		}
	}
	if latest == 0 {
		return wire.ArtifactAnswer{}, server.Refuse(server.NotFound, "%s has no version of %s.", firstTicket(rec), rec.Name)
	}
	now := s.now().UTC()
	fit, reason := FitOf(reportOf(rec), rec.Target)
	copy := wire.ArtifactCopy{Target: rec.Target, Version: latest, At: now}
	next := wire.ArtifactNext{Next: "done"}
	switch {
	case fit == FitRefused:
		copy.State = wire.ArtifactRefused
		copy.Reason = reason
		next = wire.ArtifactNext{Next: "refused", Reason: reason}
	case rec.Target == "mac":
		copy = s.publishMac(&rec, latest)
		next.Link = copy.URL
	case strings.HasPrefix(rec.Target, "claude"):
		// A new offer with no session: it waits, and the next Claude session gets it from pending.
		account, err := s.claudeAccount(rec.Target, s.targets.Projects[rec.Project], "")
		if err != nil {
			copy.State, copy.Reason = wire.ArtifactRefused, err.Error()
			next = wire.ArtifactNext{Next: "refused", Reason: copy.Reason}
			break
		}
		copy, next, err = s.offerClaude(ctx, &rec, latest, account, fit, wire.ArtifactPut{ID: rec.ID, Name: rec.Name, To: rec.Target, Agent: agent})
		if err != nil {
			return wire.ArtifactAnswer{}, err
		}
	default:
		copy.State = wire.ArtifactRefused
		copy.Reason = fmt.Sprintf("This daemon cannot publish to %s yet.", rec.Target)
		next = wire.ArtifactNext{Next: "refused", Reason: copy.Reason}
	}
	if copy.State == wire.ArtifactFailed {
		reason = copy.Reason
		next = wire.ArtifactNext{Next: "refused", Reason: reason}
	}
	rec.Copies[rec.Target] = copy
	rec.UpdatedAt = now
	if copy.State == wire.ArtifactPublished {
		s.linkTicket(ctx, &rec, rec.Target, s.trackerURL(rec, rec.Target), agent)
	}
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactAnswer{}, err
	}
	s.publishEvent(ctx, wire.ArtifactPut{ID: rec.ID, Name: rec.Name, To: rec.Target, Agent: agent}, rec, rec.Tier, copy, reason)
	s.changed(rec)
	return wire.ArtifactAnswer{Artifact: s.row(rec), Version: latest, Next: next}, nil
}

// Targets gives the project targets.
func (s *Service) Targets() wire.ArtifactTargets {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.targets
}

// SetTargets keeps the project targets: of the settings on the home, else what the home or an app pushed.
func (s *Service) SetTargets(t wire.ArtifactTargets) error {
	if t.Projects == nil {
		t.Projects = map[string]string{}
	}
	s.mu.Lock()
	s.targets = t
	s.mu.Unlock()
	raw, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.targetsPath, raw, 0o600)
}

// Comments gives the comments of an artifact (an id or a unique name): of one origin version with Version 1 or
// more, in one state with State, or the threads of each version, newest first, with AllVersions. Each root gets its
// match in version in: where its anchor is in that version. in 0 is the latest version. The answer also holds the
// batches of the artifact that have open comments, oldest first, with their delivery. Errors: NotFound for an unknown
// artifact or version.
func (s *Service) Comments(ref string, args artifacts.CommentsListArgs, in int) (artifacts.CommentsListResult, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return artifacts.CommentsListResult{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	for _, n := range []int{args.Version, in} {
		if n != 0 && !hasVersion(rec, n) {
			return artifacts.CommentsListResult{}, server.Refuse(server.NotFound, "No version %d of %s.", n, rec.Name)
		}
	}
	ctx := context.Background()
	list, err := s.comments.ListIn(ctx, rec.ID, args.Version, args, cmp.Or(in, latestVersion(rec)))
	if err != nil {
		return artifacts.CommentsListResult{}, err
	}
	out := artifacts.CommentsListResult{Comments: list}
	out.Batches, err = s.comments.Batches(ctx, art.BatchFilter{Artifact: rec.ID, Open: true})
	return out, err
}

// Feedback gives the delivery of the batches of comments to the agents. The daemon gives it to the hooks as their
// inbox, and runs it.
func (s *Service) Feedback() *Feedback { return s.feedback }

// Crops gives the worker of the crops of the comments. The daemon runs it.
func (s *Service) Crops() *crops { return s.crops }

// isDoc tells if the artifact id is a doc: a comment on a doc gets no crop yet.
func (s *Service) isDoc(id string) bool {
	rec, ok := s.book.Get(id)
	return ok && rec.Kind == "doc"
}

// deliveryLabelOf gives the line of the tray for the delivery of a batch of the artifact id, from the link of the
// artifact as the daemon reads it now.
func (s *Service) deliveryLabelOf(id string, d wire.ArtifactDelivery) string {
	rec, _ := s.book.Get(id)
	return deliveryLabel(d, s.links.view(id, rec.Session))
}

// AddComment keeps a comment on a saved version of the artifact, or a reply. With no version, the
// comment goes on the newest saved version. A top-level comment on a board names a board of the
// canvas of that version.
// Errors: NotFound for an unknown artifact or version; Invalid when the artifact has no version,
// or the version has no such board; then the errors of CommentStore.New.
func (s *Service) AddComment(ctx context.Context, ref string, in artifacts.CommentNewArgs, actor Actor) (artifacts.Comment, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return artifacts.Comment{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	if in.Version == 0 {
		if in.Version = latestVersion(rec); in.Version == 0 {
			return artifacts.Comment{}, server.Refuse(server.Invalid, "Save a version of %s first.", rec.Name)
		}
	}
	if !hasVersion(rec, in.Version) {
		return artifacts.Comment{}, server.Refuse(server.NotFound, "No version %d of %s.", in.Version, rec.Name)
	}
	if board := in.Anchor.Board; in.ParentID == "" && board != "" {
		if _, ok := s.Board(rec.ID, in.Version, board); !ok {
			return artifacts.Comment{}, server.Refuse(server.Invalid, "%s is not a board of %s v%d.", board, rec.Name, in.Version)
		}
	}
	return s.comments.New(ctx, rec.ID, in, actor)
}

// ReplyComment keeps the answer to the thread of a comment. Addressed names a saved version of
// the artifact of the comment.
// Errors: NotFound for an unknown comment or version; then the errors of CommentStore.Reply.
func (s *Service) ReplyComment(ctx context.Context, comment string, in wire.ArtifactCommentReply, actor Actor) (artifacts.Comment, error) {
	if in.Addressed != 0 {
		root, err := s.comments.Get(ctx, comment)
		if err != nil {
			return artifacts.Comment{}, err
		}
		rec, ok := s.book.Get(root.ArtifactID)
		if !ok || !hasVersion(rec, in.Addressed) {
			return artifacts.Comment{}, server.Refuse(server.NotFound, "No version %d of %s.", in.Addressed, rec.Name)
		}
	}
	return s.comments.Reply(ctx, comment, in.Text, in.Addressed, actor)
}

// CommentChanged keeps a change of the comment store after its commit: the count of the row, the
// event of the change, the stream of the tray and the frame to the app. The summary and the payload hold no text of
// a comment. An edit and a delete write no event. The answer of a person to a thread writes the event of its add. A
// submit changes many comments: its frame on the stream names the artifact only, and the page reads the list again.
// The submit gives its batch to the sink. A change of a delivery sends the frame, and a delivered batch writes its
// event. An add puts the crop of the comment in the queue, and a delete removes the files of its crop.
func (s *Service) CommentChanged(ch art.CommentChange) {
	rec, ok := s.book.Get(ch.ArtifactID)
	if !ok {
		return
	}
	defer s.commentHub.publish(rec.ID, artifacts.CommentChange{ArtifactID: rec.ID, Comment: ch.Comment.ID, State: ch.Comment.State, Revision: ch.Comment.Revision})
	if ch.Op == art.OpAdded || ch.Op == art.OpSubmitted {
		// A new thread, or one that opens again, gets its match in each newer version.
		s.reanchor.Kick(rec.ID)
	}
	switch ch.Op {
	case art.OpEdited:
		return
	case art.OpDeleted:
		s.crops.drop(ch.ArtifactID, ch.Comment.ID)
		return
	case art.OpDelivered:
		s.delivered(context.Background(), rec, ch)
		return
	case art.OpAdded:
		s.crops.enqueue(ch.Comment, ch.Snapshot)
	}
	rec.Comments, rec.UpdatedAt = s.comments.Count(rec.ID), s.now().UTC()
	if err := s.book.Put(rec); err != nil {
		return
	}
	ctx, com, name, item := context.Background(), ch.Comment, rec.Name, eventItem(rec)
	write := func(kind, summary string, payload map[string]any) {
		s.event(ctx, rec, wire.ArtifactPut{}, kind, ch.Actor.Type, ch.Actor.Name, ch.Actor.Via, summary, payload)
	}
	switch ch.Op {
	case art.OpAdded:
		payload := map[string]any{"id": rec.ID, "name": name, "version": com.Version, "comment": com.ID, "anchor": com.Anchor.Kind(), "state": com.State}
		what := "comment"
		if com.ParentID != "" {
			payload["parent"], what = com.ParentID, "reply"
		}
		write(wire.KindArtifactCommentAdded, fmt.Sprintf("Added a %s (%s) on %s v%d of %s", what, com.Anchor.Kind(), name, com.Version, item), payload)
	case art.OpSubmitted:
		b := ch.Batch
		word := "comments"
		if len(b.Comments) == 1 {
			word = "comment"
		}
		write(wire.KindArtifactFeedbackSubmitted, fmt.Sprintf("Submitted %d %s on %s v%d of %s", len(b.Comments), word, name, b.Version, item),
			map[string]any{"id": rec.ID, "name": name, "version": b.Version, "batch": b.ID, "count": len(b.Comments), "note": b.Note != ""})
		s.batches.BatchSubmitted(ctx, *b)
	case art.OpReplied:
		if com.AuthorKind != artifacts.AuthorAgent {
			return
		}
		payload := map[string]any{"id": rec.ID, "name": name, "comment": com.ParentID, "reply": com.ID}
		summary := fmt.Sprintf("Answered %s on %s of %s", com.ParentID, name, item)
		if com.Addressed > 0 {
			payload["addressed"], summary = com.Addressed, fmt.Sprintf("%s (addressed in v%d)", summary, com.Addressed)
		}
		write(wire.KindArtifactCommentReplied, summary, payload)
	case art.OpResolved:
		write(wire.KindArtifactCommentResolved, fmt.Sprintf("Resolved %s on %s v%d of %s", com.ID, name, com.Version, item),
			map[string]any{"id": rec.ID, "name": name, "version": com.Version, "comment": com.ID})
	}
	s.changed(rec)
}

// delivered sends the frame of a change of a delivery, and writes artifact.feedback.delivered when the agent got the
// batch. The system is the actor, and the path is the way of the call. The summary and the payload hold the count of
// the comments, never their text.
func (s *Service) delivered(ctx context.Context, rec Record, ch art.CommentChange) {
	d, b := ch.Delivery, ch.Batch
	if d != nil && d.State == wire.ArtifactDeliveryDone {
		word := "comments"
		if len(b.Comments) == 1 {
			word = "comment"
		}
		s.event(ctx, rec, wire.ArtifactPut{Session: d.Session}, wire.KindArtifactFeedbackDelivered, wire.ActorSystem, "daemon", d.Path,
			fmt.Sprintf("Delivered feedback %s on %s v%d (%d %s) %s", b.ID, rec.Name, b.Version, len(b.Comments), word, pathWord(d.Path)),
			map[string]any{"id": rec.ID, "name": rec.Name, "version": b.Version, "batch": b.ID, "count": len(b.Comments), "path": d.Path}, b.ID)
	}
	s.changed(rec)
}

// versionNumbers gives the saved versions of the artifact id, oldest first.
func (s *Service) versionNumbers(id string) []int {
	rec, ok := s.book.Get(id)
	if !ok {
		return nil
	}
	out := make([]int, 0, len(rec.Versions))
	for _, v := range rec.Versions {
		out = append(out, v.N)
	}
	slices.Sort(out)
	return out
}

// anchorsChanged tells each open tray of the artifact id to read the list again: the daemon found the anchors of
// its comments in a newer version, or a page measured their boxes. The frame names the artifact only.
func (s *Service) anchorsChanged(id string) {
	s.commentHub.publish(id, artifacts.CommentChange{ArtifactID: id})
}

// linkTicket writes the link of an artifact and a target on the ticket. One link for each
// artifact and target: the title has no version. A failed call keeps the entry empty, so the
// next put or publish tries again.
func (s *Service) linkTicket(ctx context.Context, rec *Record, target, url, agent string) {
	if rec.Tracker == nil {
		rec.Tracker = map[string]map[string]string{}
	}
	for _, key := range rec.Tickets {
		if rec.Tracker[key] != nil && rec.Tracker[key][target] == url {
			continue
		}
		if err := s.link(ctx, agent, key, url, "Artifact "+rec.Name+" · "+TargetTitle(target)); err != nil {
			return
		}
		if rec.Tracker[key] == nil {
			rec.Tracker[key] = map[string]string{}
		}
		rec.Tracker[key][target] = url
	}
}

// publishEvent writes the event of the state of a copy after a put or a publish: refused,
// waiting (a Claude offer) or published. reason is the reason of the format table.
func (s *Service) publishEvent(ctx context.Context, in wire.ArtifactPut, rec Record, tier string, copy wire.ArtifactCopy, reason string) {
	switch copy.State {
	case wire.ArtifactRefused, wire.ArtifactFailed:
		if reason == "" {
			reason = copy.Reason
		}
		s.event(ctx, rec, in, "artifact.refused", wire.ActorSystem, s.machine, "daemon", fmt.Sprintf("Refused %s v%d of %s for %s: %s", rec.Name, copy.Version, firstTicket(rec), copy.Target, reason), map[string]any{
			"id": rec.ID, "name": rec.Name, "version": copy.Version, "target": copy.Target, "tier": tier, "reason": reason,
		})
	case wire.ArtifactWaiting:
		account := strings.TrimPrefix(copy.Target, "claude:")
		s.event(ctx, rec, in, wire.KindArtifactWaiting, wire.ActorSystem, s.machine, "daemon",
			fmt.Sprintf("Waiting %s v%d of %s for %s: %s", rec.Name, copy.Version, firstTicket(rec), copy.Target, lowerFirst(copy.Reason)),
			map[string]any{"id": rec.ID, "name": rec.Name, "version": copy.Version, "account": account, "reason": copy.Reason})
	default:
		s.event(ctx, rec, in, "artifact.published", wire.ActorSystem, s.machine, "daemon", fmt.Sprintf("Published %s v%d of %s to %s", rec.Name, copy.Version, firstTicket(rec), copy.Target), map[string]any{
			"id": rec.ID, "name": rec.Name, "version": copy.Version, "target": copy.Target, "tier": tier,
		})
	}
}

// trackerURL gives the link that goes on the ticket for a target: the stable This Mac link for
// mac, the copy URL for the other targets.
func (s *Service) trackerURL(rec Record, target string) string {
	if target == "mac" {
		return s.stableLocal(rec)
	}
	return rec.Copies[target].URL
}

// event writes a row of the events table for the artifact rec. native names the native id of the change for a kind
// that has one, as a batch of a delivery: the row is then the same at each try. Else the native id is the time.
func (s *Service) event(ctx context.Context, rec Record, in wire.ArtifactPut, kind string, actorType wire.ActorType, actor, via, summary string, payload map[string]any, native ...string) {
	if s.events == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	now := s.now().UTC()
	// The id is <source>:<native id>. The source has no dot, so the kind gives its verb.
	id := strconv.FormatInt(now.UnixNano(), 10)
	if len(native) > 0 {
		id = native[0]
	}
	s.events.AddSession(ctx, in.Session, wire.EventDraft{
		ID:        fmt.Sprintf("artifact:%s:%s:%s", rec.ID, strings.TrimPrefix(kind, "artifact."), id),
		At:        now,
		Kind:      kind,
		Item:      firstTicket(rec),
		Project:   rec.Project,
		Machine:   s.machine,
		Session:   in.Session,
		ActorType: actorType,
		Actor:     actor,
		Via:       via,
		Summary:   summary,
		Payload:   raw,
	})
}

// ticketEventRecord gives the record with one ticket, so the event of a ticket link has that
// ticket as its item.
func ticketEventRecord(rec Record, key string) Record {
	rec.Tickets = []string{key}
	return rec
}

func (s *Service) changed(rec Record) {
	// A client reads the row again, so the state of the link is sent from now.
	state := wire.ArtifactSessionNone
	if rec.Session != nil {
		state = s.links.view(rec.ID, rec.Session).State
	}
	s.mu.Lock()
	s.sent[rec.ID] = state
	s.mu.Unlock()
	s.onChange()
}

// row makes the wire row of a record.
func (s *Service) row(rec Record) wire.ArtifactRow {
	latest := 0
	for _, v := range rec.Versions {
		if v.N > latest {
			latest = v.N
		}
	}
	link := s.links.view(rec.ID, rec.Session)
	row := wire.ArtifactRow{
		ID: rec.ID, Name: rec.Name, Title: rec.Title, Tickets: nonNil(rec.Tickets), Project: rec.Project,
		Machine: s.machine, Kind: rec.Kind, Tier: rec.Tier, Uses: rec.Uses,
		Latest: latest, Target: rec.Target, Copy: s.rowCopy(rec, latest), Local: s.stableLocal(rec),
		Path: s.versionPath(rec, latest), Comments: rec.Comments, UpdatedAt: rec.UpdatedAt, Systems: rec.Systems,
		Session: &link,
	}
	row.Draft = s.draftInfo(rec.ID)
	if s.hasDraft(rec.ID) {
		// The stable link shows the newest state, so it is also the link of the draft.
		row.Live = s.stableLocal(rec)
	}
	return row
}

// rowCopy gives the copy of the latest version, or nil when the artifact has no version. The
// copy goes through shownCopy, so a row never gives a stored cap of This Mac.
func (s *Service) rowCopy(rec Record, latest int) *wire.ArtifactCopy {
	if latest == 0 {
		return nil
	}
	c := s.shownCopy(rec, rec.Copies[rec.Target])
	return &c
}

// shownCopy gives a copy as the app and an agent see it: a published copy on This Mac holds the
// stable link of the artifact, made at read time, in place of a cap that the record stored
// before the stable links, or that an older daemon gave. It does not change the record.
func (s *Service) shownCopy(rec Record, c wire.ArtifactCopy) wire.ArtifactCopy {
	if c.Target == "mac" && c.State == wire.ArtifactPublished && rec.LinkToken != "" {
		c.URL = s.stableLocal(rec)
	}
	return c
}

// shownVersions gives the versions of an artifact as the app sees them: each local link is the
// stable link of its version, made at read time. It does not change the record.
func (s *Service) shownVersions(rec Record) []wire.ArtifactVersion {
	if rec.LinkToken == "" {
		return rec.Versions
	}
	out := make([]wire.ArtifactVersion, len(rec.Versions))
	copy(out, rec.Versions)
	for i := range out {
		out[i].Local = s.versionLink(rec.LinkToken, out[i].N)
	}
	return out
}

func (s *Service) versionPath(rec Record, n int) string {
	if n == 0 {
		return ""
	}
	return filepath.Join(s.root, "store", rec.ID, strconv.Itoa(n))
}

// versionLink gives the stable link of version n of an artifact: /artifacts/<token>/v/<n>.
func (s *Service) versionLink(token string, n int) string {
	if token == "" {
		return ""
	}
	return s.web() + "/artifacts/" + token + "/v/" + strconv.Itoa(n)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func byOf(in wire.ArtifactPut) string {
	if in.Agent != "" {
		return in.Agent
	}
	if in.Harness != "" {
		return in.Harness
	}
	return "unknown"
}

func agentOf(in wire.ArtifactPut) string {
	if in.Agent != "" {
		return in.Agent
	}
	if in.Harness != "" {
		return in.Harness
	}
	return "cli"
}

// kindOf maps the kind of a bundle to the kind of the contract.
func kindOf(v artifacts.Version, rep artifacts.Report) string {
	if v.Manifest != nil && v.Manifest.Report != nil {
		return "report"
	}
	if artifacts.IsJSXEntry(v.Entry) {
		return "react"
	}
	switch v.Kind {
	case artifacts.KindHTML:
		return "html"
	case artifacts.KindDoc, artifacts.KindMarkdown:
		return "doc"
	case artifacts.KindCanvas:
		return "canvas"
	case artifacts.KindApp:
		return "html"
	}
	return string(v.Kind)
}

// TargetTitle gives the name of a target for a person: This Mac, Claude or Claude · <account>.
func TargetTitle(target string) string {
	kind, account, _ := wire.ParseArtifactTarget(target)
	switch kind {
	case "mac":
		return "This Mac"
	case "claude":
		if account != "" {
			return "Claude · " + account
		}
		return "Claude"
	}
	return target
}

// SetTickets adds and removes ticket links of an artifact. It writes artifact.ticket_added and
// artifact.ticket_removed and sends the frame. An added ticket gets the tracker link of the
// published copy; a removed ticket keeps its link, because OverSire has no unlink. Errors:
// NotFound for an unknown artifact; Invalid for a bad key or an empty body. Nothing changes on
// an error.
func (s *Service) SetTickets(ctx context.Context, ref string, in wire.ArtifactTickets, agent string) (wire.ArtifactRow, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactRow{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	add, err := normalTickets(in.Add)
	if err != nil {
		return wire.ArtifactRow{}, server.Refuse(server.Invalid, "%s", err)
	}
	remove, err := normalTickets(in.Remove)
	if err != nil {
		return wire.ArtifactRow{}, server.Refuse(server.Invalid, "%s", err)
	}
	if len(add) == 0 && len(remove) == 0 {
		return wire.ArtifactRow{}, server.Refuse(server.Invalid, "Give --add <KEY> or --remove <KEY>.")
	}
	actorType, actor := wire.ActorHuman, "you"
	if agent != "" {
		actorType, actor = wire.ActorAgent, agent
	}
	now := s.now().UTC()
	inPut := wire.ArtifactPut{Agent: agent}
	for _, key := range add {
		if hasTicket(rec, key) {
			continue
		}
		rec.Tickets = append(rec.Tickets, key)
		if rec.Project == "" {
			rec.Project = ProjectOf(key)
		}
		s.event(ctx, ticketEventRecord(rec, key), inPut, wire.KindArtifactTicketAdded, actorType, actor, "cli",
			fmt.Sprintf("Linked %s to %s", rec.Name, key), map[string]any{"id": rec.ID, "name": rec.Name, "ticket": key})
		if c := rec.Copies[rec.Target]; c.State == wire.ArtifactPublished && c.URL != "" {
			s.linkTicket(ctx, &rec, rec.Target, s.trackerURL(rec, rec.Target), agent)
		}
	}
	for _, key := range remove {
		if !hasTicket(rec, key) {
			continue
		}
		rec.Tickets = filterTicket(rec.Tickets, key)
		s.event(ctx, ticketEventRecord(rec, key), inPut, wire.KindArtifactTicketRemoved, actorType, actor, "cli",
			fmt.Sprintf("Unlinked %s from %s", rec.Name, key), map[string]any{"id": rec.ID, "name": rec.Name, "ticket": key})
	}
	rec.UpdatedAt = now
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactRow{}, err
	}
	s.changed(rec)
	return s.row(rec), nil
}

func filterTicket(keys []string, drop string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != drop {
			out = append(out, k)
		}
	}
	return out
}
