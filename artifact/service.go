package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/dirstore"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

// AppCaller is the relay of the app calls of the CLI.
type AppCaller interface {
	Do(ctx context.Context, c wire.AppCall) (wire.AppCallResult, error)
}

// Events is the event writer of the daemon.
type Events interface {
	Add(session string, d wire.EventDraft)
}

// AccountLookup gives the Claude account of a harness session: its name, its source
// (cli or defined), and whether the session has one.
type AccountLookup interface {
	Account(harnessSession string) (account, source string, ok bool)
}

// Deps are the parts that the daemon gives to the artifact service.
type Deps struct {
	Root     string
	Machine  string
	Store    *dirstore.Store
	Host     *artifacts.Host
	Web      func() string
	App      AppCaller
	Events   Events
	Accounts AccountLookup
	Notify   func(msg any)
	Clock    func() time.Time
	MaxBytes int64
	Trebi    *Trebi
}

// Service keeps the artifacts of the daemon and publishes them to This Mac.
type Service struct {
	root     string
	machine  string
	store    *dirstore.Store
	host     *artifacts.Host
	web      func() string
	app      AppCaller
	events   Events
	accounts AccountLookup
	notify   func(msg any)
	now      func() time.Time
	max      int64
	trebi    *Trebi

	book        *Book
	targetsPath string

	mu      sync.Mutex
	targets wire.ArtifactTargets
}

// NewService opens the book and the targets of the daemon. MaxBytes 0 is 50 MiB.
func NewService(d Deps) (*Service, error) {
	if err := os.MkdirAll(d.Root, 0o700); err != nil {
		return nil, err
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
	s := &Service{
		root: d.Root, machine: d.Machine, store: d.Store, host: d.Host, web: d.Web, app: d.App,
		events: d.Events, accounts: d.Accounts, notify: d.Notify, now: d.Clock, max: d.MaxBytes, book: book,
		trebi: d.Trebi, targetsPath: filepath.Join(d.Root, "targets.json"),
		targets: wire.ArtifactTargets{Projects: map[string]string{}},
	}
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
	return s, nil
}

// Put stores the folder of in as a new version of the artifact, picks the target, publishes,
// writes the tracker link and the events, and answers what the agent does next. A refusal keeps
// the version. Errors: server.Refuse for a bad key, name, folder or size; the error of Check
// when the folder is not a bundle (nothing is stored); a store error.
func (s *Service) Put(ctx context.Context, in wire.ArtifactPut) (wire.ArtifactAnswer, error) {
	key, err := ticket.NormalKey(in.Key)
	if err != nil {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
	}
	if in.To != "" {
		if _, _, err := wire.ParseArtifactTarget(in.To); err != nil {
			return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
		}
	}
	if !filepath.IsAbs(in.Dir) {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The folder %q is not an absolute path on this machine.", in.Dir)
	}
	name, err := NormalName(in.Name, in.Dir)
	if err != nil {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
	}
	if info, err := os.Stat(in.Dir); err != nil || !info.IsDir() {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The folder %q is not on this machine.", in.Dir)
	}
	rep, err := artifacts.Check(ctx, os.DirFS(in.Dir), artifacts.CheckOptions{MaxBytes: s.max})
	if err != nil {
		var limit *artifacts.LimitError
		if errors.As(err, &limit) {
			return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
		}
		return wire.ArtifactAnswer{}, err
	}
	rec, _ := s.book.Get(key, name)
	if rec.LinkToken == "" {
		if rec.LinkToken, err = NewToken(); err != nil {
			return wire.ArtifactAnswer{}, err
		}
	}
	if rec.Tracker == nil {
		rec.Tracker = map[string]string{}
	}
	if rec.Copies == nil {
		rec.Copies = map[string]wire.ArtifactCopy{}
	}
	id := ID(key, name)
	v, err := s.store.Put(ctx, id, os.DirFS(in.Dir))
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	now := s.now().UTC()
	ver := wire.ArtifactVersion{N: v.N, At: now, By: byOf(in), Files: rep.Files, Bytes: rep.Bytes, Tier: string(rep.Tier)}
	if l, err := s.host.Link(ctx, id, v.N, "owner", artifacts.HostLinkTTL); err == nil {
		ver.Local = s.web() + l.HostURL
	}
	rec.Versions = append(rec.Versions, ver)
	sort.Slice(rec.Versions, func(i, j int) bool { return rec.Versions[i].N > rec.Versions[j].N })
	rec.Key, rec.Name = key, name
	rec.Kind = kindOf(v, rep)
	rec.Tier = string(rep.Tier)
	rec.Uses = rep.Uses
	rec.UpdatedAt = now
	old := rec.Target
	target, _ := Pick(in.To, old, s.targets.Projects[ProjectOf(key)])
	fit, reason := FitOf(rep, target)
	copy := wire.ArtifactCopy{Target: target, Version: v.N, At: now}
	next := wire.ArtifactNext{Next: "done"}
	switch {
	case fit == FitRefused:
		copy.State = wire.ArtifactRefused
		copy.Reason = reason
		next = wire.ArtifactNext{Next: "refused", Reason: reason}
	case target == "mac":
		copy = s.publishMac(&rec, v.N)
		if fit == FitPartial {
			copy.Reason = reason
		}
		next.Link = copy.URL
	case target == "trebi":
		copy = s.publishTrebi(ctx, &rec, v.N)
		next.Link = copy.URL
	case strings.HasPrefix(target, "claude"):
		// The daemon holds no token for a Claude account: the agent of a Claude session makes
		// the publish, and link reports it. The copy waits until then.
		account, err := s.claudeAccount(target, s.targets.Projects[ProjectOf(key)], in.Session)
		if err != nil {
			copy.State, copy.Reason = wire.ArtifactRefused, err.Error()
			next = wire.ArtifactNext{Next: "refused", Reason: copy.Reason}
			break
		}
		copy, next, err = s.offerClaude(ctx, &rec, v.N, account, fit, in)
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
	s.event(ctx, in, "artifact.saved", wire.ActorAgent, agentOf(in), "cli", fmt.Sprintf("Saved %s v%d of %s (tier %s)", name, v.N, key, rec.Tier), map[string]any{
		"name": name, "version": v.N, "target": target, "tier": rec.Tier,
	})
	s.publishEvent(ctx, in, rec.Key, rec.Tier, copy, reason)
	s.changed(rec.Key, rec.Name)
	return wire.ArtifactAnswer{Artifact: s.row(rec), Version: v.N, Next: next}, nil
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

// Detail gives the versions and the copies of one artifact.
func (s *Service) Detail(key, name string) (wire.ArtifactDetail, error) {
	rec, ok := s.book.Get(key, name)
	if !ok {
		return wire.ArtifactDetail{}, server.Refuse(server.NotFound, "%s has no artifact %s.", key, name)
	}
	d := wire.ArtifactDetail{Artifact: s.row(rec), Versions: rec.Versions, Copies: []wire.ArtifactCopy{}}
	for _, target := range []string{"mac", "trebi"} {
		if c, ok := rec.Copies[target]; ok {
			d.Copies = append(d.Copies, c)
		}
	}
	names := make([]string, 0, len(rec.Copies))
	for target := range rec.Copies {
		if target != "mac" && target != "trebi" {
			names = append(names, target)
		}
	}
	sort.Strings(names)
	for _, target := range names {
		d.Copies = append(d.Copies, rec.Copies[target])
	}
	return d, nil
}

// Publish publishes the latest version of an artifact again to its current target.
func (s *Service) Publish(ctx context.Context, key, name, agent string) (wire.ArtifactAnswer, error) {
	rec, ok := s.book.Get(key, name)
	if !ok {
		return wire.ArtifactAnswer{}, server.Refuse(server.NotFound, "%s has no artifact %s.", key, name)
	}
	latest := 0
	for _, v := range rec.Versions {
		if v.N > latest {
			latest = v.N
		}
	}
	if latest == 0 {
		return wire.ArtifactAnswer{}, server.Refuse(server.NotFound, "%s has no version of %s.", key, name)
	}
	now := s.now().UTC()
	fit, reason := FitOf(artifacts.Report{Tier: artifacts.Tier(rec.Tier), Uses: rec.Uses}, rec.Target)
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
	case rec.Target == "trebi":
		copy = s.publishTrebi(ctx, &rec, latest)
		next.Link = copy.URL
	case strings.HasPrefix(rec.Target, "claude"):
		// A new offer with no session: it waits, and the next Claude session gets it from pending.
		account, err := s.claudeAccount(rec.Target, s.targets.Projects[ProjectOf(key)], "")
		if err != nil {
			copy.State, copy.Reason = wire.ArtifactRefused, err.Error()
			next = wire.ArtifactNext{Next: "refused", Reason: copy.Reason}
			break
		}
		copy, next, err = s.offerClaude(ctx, &rec, latest, account, fit, wire.ArtifactPut{Key: key, Name: name, To: rec.Target, Agent: agent})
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
	in := wire.ArtifactPut{Key: key, Dir: "", Name: name, To: rec.Target, Agent: agent}
	s.publishEvent(ctx, in, rec.Key, rec.Tier, copy, reason)
	s.changed(rec.Key, rec.Name)
	return wire.ArtifactAnswer{Artifact: s.row(rec), Version: latest, Next: next}, nil
}

// Targets gives the project targets that the app pushed.
func (s *Service) Targets() wire.ArtifactTargets {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.targets
	t.Trebi = s.trebi.Installed()
	return t
}

// SetTargets keeps the project targets that the app pushed.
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

// CommentAdded keeps the new count of the comments of an artifact and writes the event.
func (s *Service) CommentAdded(id string, count int) {
	key, name, _ := strings.Cut(id, ".")
	rec, ok := s.book.Get(key, name)
	if !ok {
		return
	}
	now := s.now().UTC()
	rec.Comments = count
	rec.UpdatedAt = now
	if err := s.book.Put(rec); err != nil {
		return
	}
	latest := 0
	for _, v := range rec.Versions {
		if v.N > latest {
			latest = v.N
		}
	}
	s.event(context.Background(), wire.ArtifactPut{Key: rec.Key, Name: rec.Name}, "artifact.commented", wire.ActorHuman, "you", "web",
		fmt.Sprintf("Commented %s v%d of %s (%d comments)", rec.Name, latest, rec.Key, count),
		map[string]any{"name": rec.Name, "version": latest, "target": rec.Target, "tier": rec.Tier, "count": count})
	s.changed(rec.Key, rec.Name)
}

// linkTicket writes the link of an artifact and a target on the ticket. One link for each
// artifact and target: the title has no version. A failed call keeps the entry empty, so the
// next put or publish tries again.
func (s *Service) linkTicket(ctx context.Context, rec *Record, target, url, agent string) {
	if rec.Tracker[target] == url {
		return
	}
	args, err := json.Marshal(map[string]string{"key": rec.Key, "url": url, "title": "Artifact " + rec.Name + " · " + TargetTitle(target)})
	if err != nil {
		return
	}
	if _, err := s.app.Do(ctx, wire.AppCall{Action: "item.link", Args: args, Agent: agent, Command: "item link"}); err != nil {
		return
	}
	rec.Tracker[target] = url
}

// publishEvent writes the event of the state of a copy after a put or a publish: refused,
// waiting (a Claude offer) or published. reason is the reason of the format table.
func (s *Service) publishEvent(ctx context.Context, in wire.ArtifactPut, key, tier string, copy wire.ArtifactCopy, reason string) {
	switch copy.State {
	case wire.ArtifactRefused, wire.ArtifactFailed:
		if reason == "" {
			reason = copy.Reason
		}
		s.event(ctx, in, "artifact.refused", wire.ActorSystem, s.machine, "daemon", fmt.Sprintf("Refused %s v%d of %s for %s: %s", in.Name, copy.Version, key, copy.Target, reason), map[string]any{
			"name": in.Name, "version": copy.Version, "target": copy.Target, "tier": tier, "reason": reason,
		})
	case wire.ArtifactWaiting:
		account := strings.TrimPrefix(copy.Target, "claude:")
		s.event(ctx, in, wire.KindArtifactWaiting, wire.ActorSystem, s.machine, "daemon",
			fmt.Sprintf("Waiting %s v%d of %s for %s: %s", in.Name, copy.Version, key, copy.Target, lowerFirst(copy.Reason)),
			map[string]any{"name": in.Name, "version": copy.Version, "account": account, "reason": copy.Reason})
	default:
		s.event(ctx, in, "artifact.published", wire.ActorSystem, s.machine, "daemon", fmt.Sprintf("Published %s v%d of %s to %s", in.Name, copy.Version, key, copy.Target), map[string]any{
			"name": in.Name, "version": copy.Version, "target": copy.Target, "tier": tier,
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

func (s *Service) event(ctx context.Context, in wire.ArtifactPut, kind string, actorType wire.ActorType, actor, via, summary string, payload map[string]any) {
	if s.events == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	now := s.now().UTC()
	s.events.Add(in.Session, wire.EventDraft{
		ID:        fmt.Sprintf("%s:%s:%s:%d", kind, strings.ToLower(in.Key), in.Name, now.UnixNano()),
		At:        now,
		Kind:      kind,
		Item:      in.Key,
		Project:   ProjectOf(in.Key),
		Machine:   s.machine,
		Session:   in.Session,
		ActorType: actorType,
		Actor:     actor,
		Via:       via,
		Summary:   summary,
		Payload:   raw,
	})
}

func (s *Service) changed(key, name string) {
	if s.notify != nil {
		s.notify(wire.ArtifactFrame{Type: "artifact", Key: key, Name: name})
	}
}

// row makes the wire row of a record.
func (s *Service) row(rec Record) wire.ArtifactRow {
	latest := 0
	for _, v := range rec.Versions {
		if v.N > latest {
			latest = v.N
		}
	}
	copy := rec.Copies[rec.Target]
	return wire.ArtifactRow{
		Key: rec.Key, Name: rec.Name, Machine: s.machine, Kind: rec.Kind, Tier: rec.Tier, Uses: rec.Uses,
		Latest: latest, Target: rec.Target, Copy: copy, Local: s.stableLocal(rec),
		Path: s.versionPath(rec, latest), Comments: rec.Comments, UpdatedAt: rec.UpdatedAt,
	}
}

func (s *Service) versionPath(rec Record, n int) string {
	if n == 0 {
		return ""
	}
	return filepath.Join(s.root, "store", ID(rec.Key, rec.Name), strconv.Itoa(n))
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

// TargetTitle gives the name of a target for a person: This Mac, Claude, Claude · <account> or Trebi.
func TargetTitle(target string) string {
	kind, account, _ := wire.ParseArtifactTarget(target)
	switch kind {
	case "mac":
		return "This Mac"
	case "trebi":
		return "Trebi"
	case "claude":
		if account != "" {
			return "Claude · " + account
		}
		return "Claude"
	}
	return target
}
