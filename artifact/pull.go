package artifact

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
// files of the page, with the steps that read a Claude Design canvas and the command that
// imports them; nothing is stored. With Dir it checks the folder (a Tier A page, or a Design
// canvas that normalizeDesign maps first), stores a new version, records the Claude page as the
// published copy of the artifact (a Design canvas stays on This Mac, with the Claude link as
// its source), writes the tracker link and artifact.saved, and removes the inbox folder.
// Errors: Invalid for a bad link, ticket or name, a folder that is not absolute or not under
// the inbox of the daemon, a page of another tier, or a file of the inbox that the daemon
// cannot map; the error of Check.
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
// empty, steps reads a Claude Design canvas (OVERSIRE-1011), and then is the pull that imports
// the files that the agent saves there.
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
		Steps: pullSteps(),
	}
	return wire.ArtifactAnswer{Next: next}, nil
}

// pullSteps gives the steps of the read of a Claude Design canvas, in order (OVERSIRE-1010):
// read_artifact does not serve it, so the agent lists its files and reads each one where the
// pull expects it, then its uploads. A plain page has one file, so the steps read it too. An
// agent that reads no steps still has tool.
func pullSteps() []wire.ArtifactReadStep {
	return []wire.ArtifactReadStep{
		{Tool: "list_files", Note: "A Claude Design canvas is not read with read_artifact: run these steps in order."},
		{Tool: "read_file", For: "each file", SaveAs: "<save_to>/<path>"},
		{Tool: "list_assets"},
		{Tool: "read_asset", For: "each upload", SaveAs: "<save_to>/assets/blob-<id>"},
	}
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

// pullStore imports the files that the agent saved in the inbox folder. A caller links the
// artifact to the session of the caller, as Put does.
func (s *Service) pullStore(ctx context.Context, in wire.ArtifactPull, slug string, tickets []string, name string) (wire.ArtifactAnswer, error) {
	dir, err := s.inboxFolder(in.Dir)
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	// A Claude Design canvas comes in its project folder: the daemon maps it into a canvas first.
	_, warnings, err := normalizeDesign(dir)
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	for _, w := range warnings {
		log.Printf("artifact: pull %s: %s", name, w)
	}
	rep, err := s.checkBundle(ctx, dir)
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	if rep.Tier != artifacts.TierA && !rep.Design {
		return wire.ArtifactAnswer{Next: wire.ArtifactNext{Next: "refused", Reason: "Pull imports plain HTML pages and Claude Design canvases only."}}, nil
	}
	project := ""
	if len(tickets) > 0 {
		project = ProjectOf(tickets[0])
	}
	target, unchecked, err := s.pullTarget(in, project, rep.Design)
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	rec, err := s.pullRecord(name)
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	v, err := s.store.Put(ctx, rec.ID, os.DirFS(dir))
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	now := s.now().UTC()
	ver := wire.ArtifactVersion{N: v.N, At: now, By: byOf(wire.ArtifactPut{Harness: in.Harness}), Files: rep.Files, Bytes: rep.Bytes, Tier: string(rep.Tier)}
	ver.Local = s.versionLink(rec.LinkToken, v.N)
	rec.addVersion(ver)
	rec.Name = name
	rec.Tickets = tickets
	rec.Project = project
	rec.takeReport(v, rep)
	// A pull sets the kind also for a design system.
	rec.Kind = kindOf(v, rep)
	rec.UpdatedAt = now
	rec.Target = target
	var made wire.ArtifactCopy
	if rep.Design {
		rec.Source = strings.TrimSpace(in.Link)
		made = s.publishMac(&rec, v.N)
		if made.State != wire.ArtifactPublished {
			return wire.ArtifactAnswer{}, server.Refuse(server.Unavailable, "This Mac did not publish %s: %s", name, made.Reason)
		}
	} else {
		made = wire.ArtifactCopy{Target: target, State: wire.ArtifactPublished, Version: v.N, URL: "https://claude.ai/artifact/" + slug, Unchecked: unchecked, At: now}
	}
	rec.Copies[target] = made
	note, err := s.keepPull(ctx, &rec, in, target, v.N)
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return wire.ArtifactAnswer{}, err
	}
	return wire.ArtifactAnswer{Artifact: s.row(rec), Version: v.N, Next: wire.ArtifactNext{Next: "done", Link: made.URL}, SessionLink: note}, nil
}

// inboxFolder gives the clean path of a folder of the inbox of this daemon.
func (s *Service) inboxFolder(in string) (string, error) {
	dir := filepath.Clean(in)
	if !filepath.IsAbs(dir) {
		return "", server.Refuse(server.Invalid, "The folder %q is not an absolute path on this machine.", in)
	}
	if !strings.HasPrefix(dir+string(os.PathSeparator), filepath.Join(s.root, "inbox")+string(os.PathSeparator)) {
		return "", server.Refuse(server.Invalid, "The folder %q is not in the inbox of this daemon.", in)
	}
	return dir, nil
}

// pullTarget gives the target of a pull. unchecked tells that the daemon did not check the Claude account.
func (s *Service) pullTarget(in wire.ArtifactPull, project string, design bool) (target string, unchecked bool, err error) {
	// A Design canvas stays on This Mac: its format changed, so the daemon does not publish it back.
	if design {
		return "mac", false, nil
	}
	account, unchecked := s.pullAccount(in, project)
	if account == "" {
		return "", false, server.Refuse(server.Invalid, "Give the account: run pull from a Claude session on that account.")
	}
	return "claude:" + account, unchecked, nil
}

// pullRecord gives the record that a pull writes: the one with the name, else a new one, with a link token.
func (s *Service) pullRecord(name string) (Record, error) {
	rec, ok := s.book.ByName(name)
	if !ok {
		id, err := NewID(Slug(name), s.book.IDs(), rand.Reader)
		if err != nil {
			return Record{}, err
		}
		rec = Record{ID: id, Name: name}
	}
	if rec.Tracker == nil {
		rec.Tracker = map[string]map[string]string{}
	}
	err := rec.prepare()
	return rec, err
}

// keepPull writes the record of a pull of version, then the ticket links, the events and the frames. It gives what
// the pull did to the session link.
func (s *Service) keepPull(ctx context.Context, rec *Record, in wire.ArtifactPull, target string, version int) (*wire.ArtifactLinkNote, error) {
	s.linkTicket(ctx, rec, target, s.trackerURL(*rec, target), "")
	by := agentOf(wire.ArtifactPut{Harness: in.Harness})
	prev, note := s.autoLink(rec, in.Caller, by, "pull")
	if err := s.book.Put(*rec); err != nil {
		return nil, err
	}
	if note.Linked() {
		s.linkEvent(ctx, *rec, prev, Actor{Type: wire.ActorAgent, Name: by, Via: "cli"})
	}
	s.event(ctx, *rec, wire.ArtifactPut{Session: in.Session, Harness: in.Harness}, "artifact.saved", wire.ActorAgent,
		by, "cli", fmt.Sprintf("Saved %s v%d of %s (tier %s)", rec.Name, version, firstTicket(*rec), rec.Tier),
		map[string]any{"id": rec.ID, "name": rec.Name, "version": version, "target": target, "tier": rec.Tier})
	s.changed(*rec)
	s.pushTimeline(*rec)
	s.reanchor.Kick(rec.ID)
	return note, nil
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

// normalizeDesign maps the inbox of a Claude Design canvas into a canvas of This Mac
// (OVERSIRE-1011). The canvas comes in a project folder: project/canvas.json, the boards
// *.dc.html, ds/<system>/ and support.js, the runtime of claude.ai. The agent saved the
// uploads of the canvas in assets/ (pullSteps). The function moves each file of project/ up
// one level, drops each support.js, writes trebi.json when the folder has none, and points
// each /_blob/<id> of canvas.json, of the boards and of the styles to the file of the upload.
// A reference whose upload is not there stays, with a warning. design is true when the folder
// held a Design canvas; else nothing changed. It checks each entry before it moves one, so a
// refusal leaves the folder as it was. Errors: Invalid for a link or a path that leaves dir,
// or a name that exists at the top already; the error of a file.
func normalizeDesign(dir string) (design bool, warnings []string, err error) {
	project := filepath.Join(dir, "project")
	if _, err := os.Stat(filepath.Join(project, "canvas.json")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil, nil
		}
		return false, nil, err
	}
	if err := checkDesign(dir, project); err != nil {
		return false, nil, err
	}
	if err := moveDesign(dir, project); err != nil {
		return false, nil, err
	}
	if err := os.RemoveAll(project); err != nil {
		return false, nil, err
	}
	manifest := filepath.Join(dir, "trebi.json")
	if _, err := os.Stat(manifest); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(manifest, []byte("{\"type\":\"canvas\"}\n"), 0o600); err != nil {
			return false, nil, err
		}
	} else if err != nil {
		return false, nil, err
	}
	warnings, err = rewriteBlobs(dir)
	return true, warnings, err
}

// checkDesign checks each entry of the project folder of a Design canvas before moveDesign moves one.
func checkDesign(dir, project string) error {
	return filepath.WalkDir(project, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(project, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		return checkDesignEntry(dir, rel, d)
	})
}

// checkDesignEntry checks the entry at rel of the project folder: it can move to the same place under dir.
func checkDesignEntry(dir, rel string, d fs.DirEntry) error {
	if d.Type()&fs.ModeSymlink != 0 {
		return server.Refuse(server.Invalid, "%s is a link: pull reads plain files only.", filepath.ToSlash(rel))
	}
	if d.IsDir() {
		return nil
	}
	if !d.Type().IsRegular() {
		return server.Refuse(server.Invalid, "%s is not a plain file.", filepath.ToSlash(rel))
	}
	if d.Name() == "support.js" {
		return nil
	}
	dest := filepath.Join(dir, rel)
	if inside, err := filepath.Rel(dir, dest); err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(os.PathSeparator)) {
		return server.Refuse(server.Invalid, "%s leaves the inbox folder.", filepath.ToSlash(rel))
	}
	if _, err := os.Lstat(dest); err == nil {
		return server.Refuse(server.Invalid, "%s exists already at the top of the folder: pull does not overwrite it.", filepath.ToSlash(rel))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// moveDesign moves each file of the project folder up one level and drops each support.js.
func moveDesign(dir, project string) error {
	return filepath.WalkDir(project, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(project, path)
		if err != nil {
			return err
		}
		if d.Name() == "support.js" {
			return os.Remove(path)
		}
		dest := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		return os.Rename(path, dest)
	})
}

// blobRef is a reference to an upload of claude.ai in a file of a Design canvas: /_blob/<id>.
// The id is 1 to 128 characters of A-Z, a-z, 0-9, - and _.
var blobRef = regexp.MustCompile(`/_blob/([A-Za-z0-9_-]{1,128})`)

// blobRefs gives each reference /_blob/<id> of a file of a Design canvas, as the file holds
// it, once for each. It changes nothing.
func blobRefs(b []byte) [][]byte {
	refs := blobRef.FindAll(b, -1)
	slices.SortFunc(refs, bytes.Compare)
	out := refs[:0]
	for i, ref := range refs {
		if i == 0 || !bytes.Equal(ref, refs[i-1]) {
			out = append(out, ref)
		}
	}
	return out
}

// blobFile gives the name of the upload of a /_blob/<id> reference in the assets folder of the
// inbox: blob-<id>, or blob-<id>.<ext> when the agent added the type of the upload. Empty when
// the agent saved no such file.
func blobFile(assets, id string) (string, error) {
	entries, err := os.ReadDir(assets)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	prefix := "blob-" + id
	for _, e := range entries {
		if e.Name() == prefix || strings.HasPrefix(e.Name(), prefix+".") {
			return e.Name(), nil
		}
	}
	return "", nil
}

// rewriteBlobs points each /_blob/<id> of canvas.json, of each board and of each style of the
// folder to the file of the upload in assets/, as a path from the folder of the file. A
// reference with no upload stays and gives a warning.
func rewriteBlobs(dir string) ([]string, error) {
	var warnings []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := strings.ToLower(d.Name())
		if name != "canvas.json" && !strings.HasSuffix(name, ".dc.html") && !strings.HasSuffix(name, ".css") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		refs := blobRefs(raw)
		if len(refs) == 0 {
			return nil
		}
		out := raw
		for _, ref := range refs {
			id := strings.TrimPrefix(string(ref), "/_blob/")
			file, err := blobFile(filepath.Join(dir, "assets"), id)
			if err != nil {
				return err
			}
			if file == "" {
				warnings = append(warnings, fmt.Sprintf("%s keeps /_blob/%s: the agent saved no upload for it", filepath.Base(path), id))
				continue
			}
			rel, err := filepath.Rel(filepath.Dir(path), filepath.Join(dir, "assets", file))
			if err != nil {
				return err
			}
			out = bytes.ReplaceAll(out, ref, []byte(filepath.ToSlash(rel)))
		}
		if bytes.Equal(out, raw) {
			return nil
		}
		return os.WriteFile(path, out, 0o600)
	})
	return warnings, err
}
