package artifact

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Verdict is the result of the check of the Claude account of a session against the account of
// a target.
type Verdict int

// The verdicts of Check.
const (
	VerdictMatch     Verdict = iota // the session runs the account of the target
	VerdictMismatch                 // the session runs another account
	VerdictUnknown                  // the session has no account that OverSire knows
	VerdictNoSession                // no session id came with the call
)

// Check compares the account of a harness session with the account of a target. It gives the
// verdict and the account name of the session (empty for no session and for an unknown one).
func Check(want, session string, a AccountLookup) (Verdict, string) {
	if session == "" {
		return VerdictNoSession, ""
	}
	if a == nil {
		return VerdictUnknown, ""
	}
	account, _, ok := a.Account(session)
	if !ok {
		return VerdictUnknown, ""
	}
	if account == want {
		return VerdictMatch, account
	}
	return VerdictMismatch, account
}

// claudeAccount gives the account of a Claude target. claude:<name> names it. A bare claude
// takes the account of the project target when it is a Claude target, else the account of the
// session. Without either, the put is refused: the agent has to name the account.
func (s *Service) claudeAccount(target, project, session string) (string, error) {
	kind, account, err := wire.ParseArtifactTarget(target)
	if err != nil {
		return "", server.Refuse(server.Invalid, "%s", err)
	}
	if account != "" {
		return account, nil
	}
	if kind != "claude" {
		return "", server.Refuse(server.Invalid, "The target %q is not a Claude target.", target)
	}
	if pk, pa, err := wire.ParseArtifactTarget(project); err == nil && pk == "claude" && pa != "" {
		return pa, nil
	}
	if s.accounts != nil {
		if name, _, ok := s.accounts.Account(session); ok {
			return name, nil
		}
	}
	return "", server.Refuse(server.Invalid, "Give --to claude:<name>. The project has no Claude account and OverSire does not know the account of this session.")
}

// claudeNext makes the next step of a waiting Claude offer for a session: the MCP call for a
// match or an unknown session, wrong_account for another account, waiting for no session.
func (s *Service) claudeNext(rec *Record, offer *ClaudeOffer, version int, session string) (wire.ArtifactNext, Verdict, string) {
	verdict, sessionAccount := Check(offer.Account, session, s.accounts)
	slug := offer.Slug
	if slug == "" {
		slug = "<slug>"
	}
	next := wire.ArtifactNext{
		Next: "publish_with_mcp", Account: offer.Account, Tool: "publish_files", Files: offer.Files,
		Slug: offer.Slug, BaseVersion: offer.BaseVersion, Stored: "v" + strconv.Itoa(version),
		Then: fmt.Sprintf("oversire artifact link %s %s --claude %s --version %d", rec.Key, rec.Name, slug, version),
		Key:  rec.Key, Name: rec.Name,
	}
	switch verdict {
	case VerdictUnknown:
		// The session has no account that OverSire knows, so the daemon cannot name the account
		// of the publish. The link tells it.
		next.Account = ""
		next.Unchecked = true
	case VerdictMismatch:
		next = wire.ArtifactNext{
			Next: "wrong_account", Session: sessionAccount, Project: offer.Account, Stored: "v" + strconv.Itoa(version),
			Key: rec.Key, Name: rec.Name,
			Reason: fmt.Sprintf("The Claude session runs the account %s, not %s, the account of the project. Publish from a session of %s.", sessionAccount, offer.Account, offer.Account),
		}
	case VerdictNoSession:
		next = wire.ArtifactNext{
			Next: "waiting", Reason: "No Claude session runs this put. Run oversire artifact pending in a Claude session.",
			Stored: "v" + strconv.Itoa(version), Key: rec.Key, Name: rec.Name,
		}
	}
	return next, verdict, sessionAccount
}

// claudeReason gives the reason of a waiting copy for a person, by the verdict of the session.
func claudeReason(verdict Verdict, account string) string {
	switch verdict {
	case VerdictMismatch:
		return "Waiting for Claude · " + strings.ToUpper(account)
	case VerdictNoSession:
		return "No Claude session runs this put."
	case VerdictUnknown:
		return "Waiting for the agent to publish with the claude-artifacts MCP (account not checked)."
	}
	return "Waiting for the agent to publish with the claude-artifacts MCP."
}

// offerClaude makes the offer of a Claude publish of version: the copy waits for the agent, and
// next tells the agent what to do. A Tier B bundle gets a portable build under <root>/portable;
// a refusal of the portable build refuses the copy. The record keeps the offer for link and
// pending. A failed build gives a failed copy.
func (s *Service) offerClaude(ctx context.Context, rec *Record, version int, account string, fit Fit, in wire.ArtifactPut) (wire.ArtifactCopy, wire.ArtifactNext, error) {
	now := s.now().UTC()
	copy := wire.ArtifactCopy{Target: "claude:" + account, Version: version, State: wire.ArtifactWaiting, At: now}
	refused := func(state wire.ArtifactCopyState, reason string) (wire.ArtifactCopy, wire.ArtifactNext, error) {
		copy.State, copy.Reason = state, reason
		return copy, wire.ArtifactNext{Next: "refused", Reason: reason}, nil
	}
	offer := &ClaudeOffer{Account: account}
	if rec.Offer != nil && rec.Offer.Account == account {
		offer.Slug, offer.BaseVersion = rec.Offer.Slug, rec.Offer.BaseVersion
	}
	id := ID(rec.Key, rec.Name)
	dir := filepath.Join(s.root, "store", id, strconv.Itoa(version))
	switch fit {
	case FitStatic:
		out := filepath.Join(s.root, "portable", id, "v"+strconv.Itoa(version))
		// A publish again offers the same version: the build of the first offer is in the way.
		if err := os.RemoveAll(out); err != nil {
			return refused(wire.ArtifactFailed, err.Error())
		}
		p, err := artifacts.BuildPortable(ctx, os.DirFS(dir), artifacts.PortableOptions{Out: out})
		var needs *artifacts.NeedsHostError
		var unsupported *artifacts.UnsupportedError
		switch {
		case errors.As(err, &needs), errors.As(err, &unsupported):
			return refused(wire.ArtifactRefused, err.Error())
		case err != nil:
			return refused(wire.ArtifactFailed, err.Error())
		}
		offer.Static = true
		for _, f := range p.Files {
			offer.Files = append(offer.Files, wire.ArtifactFile{As: f, Path: filepath.Join(out, filepath.FromSlash(f))})
		}
	default:
		entry, err := s.store.Version(ctx, id, version)
		if err != nil {
			return refused(wire.ArtifactFailed, err.Error())
		}
		offer.Files = bundleFiles(dir, entry.Entry)
	}
	next, verdict, _ := s.claudeNext(rec, offer, version, in.Session)
	copy.Reason = claudeReason(verdict, account)
	copy.Unchecked = verdict == VerdictUnknown
	copy.Static = offer.Static
	rec.Offer = offer
	return copy, next, nil
}

// bundleFiles gives the files of a stored version with their absolute paths, in the order of
// their names on claude.ai. An entry that is not index.html goes as index.html.
func bundleFiles(dir, entry string) []wire.ArtifactFile {
	var files []wire.ArtifactFile
	_ = fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && (p == ".build" || artifacts.Skip(p+"/")) {
				return fs.SkipDir
			}
			return nil
		}
		if artifacts.Skip(p) {
			return nil
		}
		as := p
		if p == entry && entry != "index.html" {
			as = "index.html"
		}
		files = append(files, wire.ArtifactFile{As: as, Path: filepath.Join(dir, filepath.FromSlash(p))})
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].As < files[j].As })
	return files
}

// Link records the publish that the agent of a Claude session made on claude.ai: the copy
// becomes published, the tracker gets the link, and the event says so. The session is checked
// again: a session on another account changes nothing and answers wrong_account. Errors:
// NotFound for no artifact; Conflict when no offer waits; Invalid for an empty slug or a version
// that is not v<N> or <N>, or not the version of the offer.
func (s *Service) Link(ctx context.Context, key, name string, in wire.ArtifactLink, agent string) (wire.ArtifactAnswer, error) {
	rec, ok := s.book.Get(key, name)
	if !ok {
		return wire.ArtifactAnswer{}, server.Refuse(server.NotFound, "%s has no artifact %s.", key, name)
	}
	if rec.Offer == nil {
		return wire.ArtifactAnswer{}, server.Refuse(server.Conflict, "No offer waits for %s. Run oversire artifact put first.", name)
	}
	target := "claude:" + rec.Offer.Account
	copy, ok := rec.Copies[target]
	if !ok || copy.State != wire.ArtifactWaiting {
		return wire.ArtifactAnswer{}, server.Refuse(server.Conflict, "No offer waits for %s. Run oversire artifact put first.", name)
	}
	if in.Version < 1 {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The version %d is not a version of the bundle.", in.Version)
	}
	if in.Version != copy.Version {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The offer waits for v%d; the publish says v%d. Run oversire artifact pending.", copy.Version, in.Version)
	}
	in.Claude = strings.TrimSpace(in.Claude)
	if in.Claude == "" {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "Give the slug of the claude.ai artifact with --claude.")
	}
	verdict, _ := Check(rec.Offer.Account, in.Session, s.accounts)
	if verdict == VerdictMismatch {
		next, _, _ := s.claudeNext(&rec, rec.Offer, copy.Version, in.Session)
		return wire.ArtifactAnswer{Artifact: s.row(rec), Version: copy.Version, Next: next}, nil
	}
	now := s.now().UTC()
	newPage := rec.Offer.Slug == ""
	slug, isSlug := in.Claude, !strings.Contains(in.Claude, "://")
	if isSlug {
		rec.Offer.Slug = slug
	} else {
		copy.URL = in.Claude
	}
	if copy.URL == "" {
		copy.URL = "https://claude.ai/artifact/" + rec.Offer.Slug
	}
	if newPage && !copy.Private {
		// A new page is private until a person shares it in claude.ai.
		copy.Private = true
	}
	copy.State, copy.Version, copy.At = wire.ArtifactPublished, in.Version, now
	copy.Reason, copy.Unchecked = "", verdict != VerdictMatch
	copy.Static = rec.Offer.Static
	rec.Offer.BaseVersion = "v" + strconv.Itoa(in.Version)
	rec.Copies[target] = copy
	rec.UpdatedAt = now
	s.linkTicket(ctx, &rec, target, copy.URL, agent)
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactAnswer{}, err
	}
	s.event(ctx, wire.ArtifactPut{Key: rec.Key, Name: rec.Name, Session: in.Session, Harness: in.Harness, Agent: agent}, "artifact.published",
		wire.ActorSystem, s.machine, "daemon", fmt.Sprintf("Published %s v%d of %s to %s", rec.Name, copy.Version, rec.Key, target),
		map[string]any{"name": rec.Name, "version": copy.Version, "target": target, "tier": rec.Tier})
	s.changed(rec.Key, rec.Name)
	return wire.ArtifactAnswer{Artifact: s.row(rec), Version: copy.Version, Next: wire.ArtifactNext{Next: "done", Link: copy.URL}}, nil
}

// Pending gives the next step of each artifact whose Claude copy waits, for the session: the
// offers that the session can publish come first, then the ones that wait for another account.
func (s *Service) Pending(session string) wire.ArtifactPending {
	out := wire.ArtifactPending{Items: []wire.ArtifactNext{}}
	var rest []wire.ArtifactNext
	for _, rec := range s.book.List(Filter{}) {
		if rec.Offer == nil {
			continue
		}
		copy, ok := rec.Copies["claude:"+rec.Offer.Account]
		if !ok || copy.State != wire.ArtifactWaiting {
			continue
		}
		next, _, _ := s.claudeNext(&rec, rec.Offer, copy.Version, session)
		if next.Next == "publish_with_mcp" {
			out.Items = append(out.Items, next)
			continue
		}
		rest = append(rest, next)
	}
	out.Items = append(out.Items, rest...)
	return out
}

// agentShareError says that a person, not an agent, confirms the share in claude.ai.
type agentShareError struct{}

func (agentShareError) Error() string { return "A person confirms the share in claude.ai." }

// errAgentShare is the answer of the daemon when an agent runs the shared command.
var errAgentShare error = agentShareError{}

// Shared marks the Claude copy of an artifact as shared: private goes off, and the event says
// so. A person runs it; an agent gets errAgentShare. Errors: NotFound for no artifact; Conflict
// when the current copy is not a published Claude page.
func (s *Service) Shared(key, name, agent string) (wire.ArtifactRow, error) {
	if agent != "" {
		return wire.ArtifactRow{}, errAgentShare
	}
	rec, ok := s.book.Get(key, name)
	if !ok {
		return wire.ArtifactRow{}, server.Refuse(server.NotFound, "%s has no artifact %s.", key, name)
	}
	if kind, _, _ := wire.ParseArtifactTarget(rec.Target); kind != "claude" || rec.Copies[rec.Target].State != wire.ArtifactPublished {
		return wire.ArtifactRow{}, server.Refuse(server.Conflict, "The copy of %s on %s is not a published Claude page.", name, rec.Target)
	}
	copy := rec.Copies[rec.Target]
	copy.Private = false
	rec.Copies[rec.Target] = copy
	rec.UpdatedAt = s.now().UTC()
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactRow{}, err
	}
	s.event(context.Background(), wire.ArtifactPut{Key: rec.Key, Name: rec.Name}, wire.KindArtifactShared, wire.ActorHuman, "you", "cli",
		fmt.Sprintf("Shared %s v%d of %s on %s.", rec.Name, copy.Version, rec.Key, rec.Target),
		map[string]any{"name": rec.Name, "target": rec.Target})
	s.changed(rec.Key, rec.Name)
	return s.row(rec), nil
}

// lowerFirst makes the first letter of a sentence lower case, for a summary that continues one.
func lowerFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}
