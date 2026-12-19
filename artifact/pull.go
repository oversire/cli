package artifact

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// badLinkError says that a link is not the link of a claude.ai artifact.
type badLinkError struct{ link string }

func (e badLinkError) Error() string {
	return fmt.Sprintf("The link %q is not a claude.ai artifact link.", e.link)
}

// ClaudeSlug gives the id of the claude.ai page of a link: the segment that follows the last
// "artifact" of the path of an https://claude.ai link. Errors: the link is not a claude.ai
// artifact link.
func ClaudeSlug(link string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Scheme != "https" || u.Host != "claude.ai" {
		return "", badLinkError{link}
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := len(parts) - 2; i >= 0; i-- {
		if parts[i] == "artifact" && parts[i+1] != "" {
			return parts[i+1], nil
		}
	}
	return "", badLinkError{link}
}

// Pull imports a claude.ai page into an artifact. Without Dir it answers the read of the
// claude-artifacts MCP: the tool, the slug and the empty inbox folder where the agent saves the
// files of the page, with the command that imports them; nothing is stored. With Dir it checks
// the folder (a Tier A page only), stores a new version, records the Claude page as the
// published copy of the artifact, writes the tracker link and artifact.saved, and removes the
// inbox folder. Errors: Invalid for a bad link, ticket or name, a folder that is not absolute or
// not under the inbox of the daemon, or a page of another tier; the error of Check.
func (s *Service) Pull(ctx context.Context, in wire.ArtifactPull) (wire.ArtifactAnswer, error) {
	slug, err := ClaudeSlug(in.Link)
	if err != nil {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
	}
	tickets, err := normalTickets(in.Tickets)
	if err != nil {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
	}
	name, err := NormalName(in.Name, slug)
	if err != nil {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
	}
	if in.Dir == "" {
		return s.pullOffer(slug, tickets, name, strings.TrimSpace(in.Link))
	}
	return s.pullStore(ctx, in, slug, tickets, name)
}

// pullOffer answers the read of the page: save_to is the inbox folder of the artifact, made
// empty, and then is the pull that imports the files that the agent saves there.
func (s *Service) pullOffer(slug string, tickets []string, name, link string) (wire.ArtifactAnswer, error) {
	saveTo := filepath.Join(s.root, "inbox", "pull-"+Slug(name)) + "/"
	// A read that stopped halfway leaves nothing behind: the folder starts empty.
	if err := os.RemoveAll(saveTo); err != nil {
		return wire.ArtifactAnswer{}, err
	}
	if err := os.MkdirAll(saveTo, 0o700); err != nil {
		return wire.ArtifactAnswer{}, err
	}
	next := wire.ArtifactNext{
		Next: "read_with_mcp", Tool: "read_artifact", Slug: slug, SaveTo: saveTo,
		Then: pullCommand(link, saveTo, tickets, name),
		ID:   "", Name: name,
	}
	return wire.ArtifactAnswer{Next: next}, nil
}

// pullCommand gives the command that imports the files that the agent saves in the inbox.
func pullCommand(link, dir string, tickets []string, name string) string {
	cmd := fmt.Sprintf("oversire artifact pull %s --dir %s", link, dir)
	for _, k := range tickets {
		cmd += " --ticket " + k
	}
	if name != "" {
		cmd += " --name " + name
	}
	return cmd
}

// pullStore imports the files that the agent saved in the inbox folder.
func (s *Service) pullStore(ctx context.Context, in wire.ArtifactPull, slug string, tickets []string, name string) (wire.ArtifactAnswer, error) {
	dir := filepath.Clean(in.Dir)
	if !filepath.IsAbs(dir) {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The folder %q is not an absolute path on this machine.", in.Dir)
	}
	if !strings.HasPrefix(dir+string(os.PathSeparator), filepath.Join(s.root, "inbox")+string(os.PathSeparator)) {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The folder %q is not in the inbox of this daemon.", in.Dir)
	}
	rep, err := artifacts.Check(ctx, os.DirFS(dir), artifacts.CheckOptions{MaxBytes: s.max})
	if err != nil {
		var limit *artifacts.LimitError
		if errors.As(err, &limit) {
			return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
		}
		return wire.ArtifactAnswer{}, err
	}
	if rep.Tier != artifacts.TierA {
		return wire.ArtifactAnswer{Next: wire.ArtifactNext{Next: "refused", Reason: "Pull imports plain HTML pages only."}}, nil
	}
	project := ""
	if len(tickets) > 0 {
		project = ProjectOf(tickets[0])
	}
	account, unchecked := s.pullAccount(in, project)
	if account == "" {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "Give the account: run pull from a Claude session on that account.")
	}
	target := "claude:" + account
	rec, ok := s.book.ByName(name)
	if !ok {
		id, err := NewID(Slug(name), s.book.IDs(), rand.Reader)
		if err != nil {
			return wire.ArtifactAnswer{}, err
		}
		rec = Record{ID: id, Name: name, Tracker: map[string]map[string]string{}}
	}
	if rec.LinkToken == "" {
		if rec.LinkToken, err = NewToken(); err != nil {
			return wire.ArtifactAnswer{}, err
		}
	}
	if rec.Tracker == nil {
		rec.Tracker = map[string]map[string]string{}
	}
	if rec.Copies == nil {
		rec.Copies = map[string]wire.ArtifactCopy{}
	}
	v, err := s.store.Put(ctx, rec.ID, os.DirFS(dir))
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	now := s.now().UTC()
	ver := wire.ArtifactVersion{N: v.N, At: now, By: byOf(wire.ArtifactPut{Harness: in.Harness}), Files: rep.Files, Bytes: rep.Bytes, Tier: string(rep.Tier)}
	ver.Local = s.versionLink(rec.LinkToken, v.N)
	rec.Versions = append(rec.Versions, ver)
	sort.Slice(rec.Versions, func(i, j int) bool { return rec.Versions[i].N > rec.Versions[j].N })
	rec.Name = name
	rec.Tickets = tickets
	rec.Project = project
	rec.Kind = kindOf(v, rep)
	rec.Tier = string(rep.Tier)
	rec.Uses = rep.Uses
	rec.Capabilities = capabilityNames(rep.Capabilities)
	rec.UpdatedAt = now
	rec.Target = target
	copy := wire.ArtifactCopy{Target: target, State: wire.ArtifactPublished, Version: v.N, URL: "https://claude.ai/artifact/" + slug, Unchecked: unchecked, At: now}
	rec.Copies[target] = copy
	s.linkTicket(ctx, &rec, target, copy.URL, "")
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactAnswer{}, err
	}
	s.event(ctx, rec, wire.ArtifactPut{Session: in.Session, Harness: in.Harness}, "artifact.saved", wire.ActorAgent,
		agentOf(wire.ArtifactPut{Harness: in.Harness}), "cli", fmt.Sprintf("Saved %s v%d of %s (tier %s)", name, v.N, firstTicket(rec), rec.Tier),
		map[string]any{"id": rec.ID, "name": name, "version": v.N, "target": target, "tier": rec.Tier})
	s.changed(rec)
	if err := os.RemoveAll(dir); err != nil {
		return wire.ArtifactAnswer{}, err
	}
	return wire.ArtifactAnswer{Artifact: s.row(rec), Version: v.N, Next: wire.ArtifactNext{Next: "done", Link: copy.URL}}, nil
}

// pullAccount gives the Claude account of a pull: the account of the session, else the account
// of the project target. unchecked is true when the session did not name the account.
func (s *Service) pullAccount(in wire.ArtifactPull, project string) (string, bool) {
	if in.Session != "" && s.accounts != nil {
		if account, _, ok := s.accounts.Account(in.Session); ok {
			return account, false
		}
	}
	if target := s.targets.Projects[project]; target != "" {
		if kind, account, err := wire.ParseArtifactTarget(target); err == nil && kind == "claude" && account != "" {
			return account, true
		}
	}
	return "", true
}
