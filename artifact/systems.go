package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// KindDesignSystem is the kind of an artifact that holds a design system (OVERSIRE-986).
const KindDesignSystem = "design-system"

// MaxSystems is the number of design systems that a draft holds at most: the maxItems of ArtifactRow.systems.
const MaxSystems = 8

// maxTokensJSON is the size of tokens.json at most.
const maxTokensJSON = 256 << 10

// SystemFiles are the files of a design system, at the root of its bundle.
//
//nolint:gochecknoglobals // static table, never mutated
var SystemFiles = []string{"README.md", "tokens.json", "tokens.css"}

// CheckSystem checks that fsys holds a design system: README.md, tokens.json (a JSON object of at most 256 KiB) and
// tokens.css at the root. Each failure is one artifacts.FieldError with the file name as Field.
func CheckSystem(fsys fs.FS) []artifacts.FieldError {
	var errs []artifacts.FieldError
	for _, name := range SystemFiles {
		b, err := fs.ReadFile(fsys, name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			errs = append(errs, artifacts.FieldError{Field: name, Message: "the file is missing"})
			continue
		case err != nil:
			errs = append(errs, artifacts.FieldError{Field: name, Message: "the file cannot be read: " + err.Error()})
			continue
		case name != "tokens.json":
			continue
		case len(b) > maxTokensJSON:
			errs = append(errs, artifacts.FieldError{Field: name, Message: "the file is larger than 256 KiB"})
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(b, &obj) != nil || obj == nil {
			errs = append(errs, artifacts.FieldError{Field: name, Message: "the file is not a JSON object"})
		}
	}
	return errs
}

// latestOf gives the number of the newest version of a record, 0 when it has none.
func latestOf(rec Record) int {
	latest := 0
	for _, v := range rec.Versions {
		if v.N > latest {
			latest = v.N
		}
	}
	return latest
}

// Install copies the three files of the latest version of the design system in.System into the draft of the artifact
// ref, under ds/<name of the system>. It replaces an older copy. A draft with a canvas.json gets one entry in its
// designSystems. It adds the system to the record, writes artifact.system_installed and sends the frame.
// Errors: NotFound for an unknown artifact; Conflict when the system is not a design system or has no version;
// Invalid for an install into a design system, or a 9th system.
func (s *Service) Install(ctx context.Context, ref string, in wire.ArtifactInstall, agent string) (wire.ArtifactRow, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactRow{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	sys, ok := s.book.Resolve(in.System)
	if !ok {
		return wire.ArtifactRow{}, server.Refuse(server.NotFound, "No design system %s.", in.System)
	}
	latest := latestOf(sys)
	switch {
	case sys.Kind != KindDesignSystem:
		return wire.ArtifactRow{}, server.Refuse(server.Conflict, "The artifact %s is not a design system.", sys.Name)
	case latest == 0:
		return wire.ArtifactRow{}, server.Refuse(server.Conflict, "Save %s one time before you install it.", sys.Name)
	case rec.Kind == KindDesignSystem:
		return wire.ArtifactRow{}, server.Refuse(server.Invalid, "%s is a design system. Install a system into a page or a canvas.", rec.Name)
	case len(rec.Systems) >= MaxSystems && !slices.Contains(rec.Systems, sys.ID):
		return wire.ArtifactRow{}, server.Refuse(server.Invalid, "A draft holds at most %d design systems.", MaxSystems)
	}
	if err := s.copySystem(ctx, rec, sys, latest); err != nil {
		return wire.ArtifactRow{}, err
	}
	if err := s.mergeCanvasSystems(rec, sys, latest); err != nil {
		return wire.ArtifactRow{}, err
	}
	if !slices.Contains(rec.Systems, sys.ID) {
		rec.Systems = append(rec.Systems, sys.ID)
	}
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactRow{}, err
	}
	actorType, actor := wire.ActorHuman, "you"
	if agent != "" {
		actorType, actor = wire.ActorAgent, agent
	}
	s.event(ctx, rec, wire.ArtifactPut{Agent: agent}, "artifact.system_installed", actorType, actor, "cli",
		fmt.Sprintf("Installed %s v%d into %s", sys.Name, latest, rec.Name),
		map[string]any{"id": rec.ID, "name": rec.Name, "system": sys.ID})
	s.changed(rec)
	return s.row(rec), nil
}

// systemFolder gives the folder of a system in the draft of a record, relative to the draft: ds/<name>.
func systemFolder(sys Record) string { return "ds/" + sys.Name }

// copySystem copies the files of version n of the system into ds/<name> of the draft of the artifact, through a
// temporary folder and a rename, so an older copy goes away as a whole.
func (s *Service) copySystem(ctx context.Context, rec, sys Record, n int) error {
	ds := filepath.Join(s.draftDir(rec.ID), "ds")
	dir := filepath.Join(s.draftDir(rec.ID), systemFolder(sys))
	if err := os.MkdirAll(ds, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(ds, ".ds-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp) //nolint:errcheck // the rename removes it
	for _, name := range SystemFiles {
		f, _, err := s.store.OpenFile(ctx, sys.ID, n, name)
		if err != nil {
			return fmt.Errorf("%s of %s v%d: %w", name, sys.Name, n, err)
		}
		body, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tmp, name), body, 0o600); err != nil {
			return err
		}
	}
	old := ""
	if _, err := os.Stat(dir); err == nil {
		old, err = os.MkdirTemp(ds, ".old-*")
		if err != nil {
			return err
		}
		if err := os.Rename(dir, filepath.Join(old, "ds")); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		return err
	}
	if old != "" {
		return os.RemoveAll(old)
	}
	return nil
}

// canvasSystem is one entry of designSystems in canvas.json.
type canvasSystem struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version int    `json:"version"`
	Folder  string `json:"folder"`
}

// mergeCanvasSystems adds the entry of the system to designSystems of the canvas.json of the draft, or replaces
// the entry of the same id. Each other key stays. It writes the file through a temporary file and a rename. A draft
// with no canvas.json stays as it is.
func (s *Service) mergeCanvasSystems(rec, sys Record, n int) error {
	path := filepath.Join(s.draftDir(rec.ID), "canvas.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return server.Refuse(server.Invalid, "The canvas.json of %s is not valid: %v", rec.Name, err)
	}
	var systems []canvasSystem
	if old, ok := doc["designSystems"]; ok && string(old) != "null" {
		if err := json.Unmarshal(old, &systems); err != nil {
			return server.Refuse(server.Invalid, "The designSystems of %s are not valid: %v", rec.Name, err)
		}
	}
	entry := canvasSystem{ID: sys.ID, Name: sys.Name, Version: n, Folder: systemFolder(sys)}
	replaced := false
	for i := range systems {
		if systems[i].ID == sys.ID {
			systems[i], replaced = entry, true
		}
	}
	if !replaced {
		systems = append(systems, entry)
	}
	if doc == nil {
		doc = map[string]json.RawMessage{}
	}
	encoded, err := json.Marshal(systems)
	if err != nil {
		return err
	}
	doc["designSystems"] = encoded
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeTemp(path, append(out, '\n'))
}

// settingsFile is the JSON of <root>/settings.json.
type settingsFile struct {
	DesignSystem string `json:"designSystem,omitempty"`
}

func (s *Service) settingsPath() string { return filepath.Join(s.root, "settings.json") }

// Settings gives the default design system of the daemon. A missing or bad file gives no default.
func (s *Service) Settings() wire.ArtifactSettings {
	var f settingsFile
	if b, err := os.ReadFile(s.settingsPath()); err == nil {
		_ = json.Unmarshal(b, &f)
	}
	return wire.ArtifactSettings{DesignSystem: f.DesignSystem}
}

// SetSettings keeps the default design system of the daemon in <root>/settings.json and writes
// artifact.default_system_set. An empty in clears the default. Errors: NotFound for an unknown id; Conflict when
// the id is not a design system or has no version. Why: Install copies the latest version, so a default with no
// version breaks each new page or canvas.
func (s *Service) SetSettings(ctx context.Context, in wire.ArtifactSettings, agent string) (wire.ArtifactSettings, error) {
	var rec Record
	if in.DesignSystem != "" {
		var ok bool
		if rec, ok = s.book.Resolve(in.DesignSystem); !ok {
			return wire.ArtifactSettings{}, server.Refuse(server.NotFound, "No design system %s.", in.DesignSystem)
		}
		switch {
		case rec.Kind != KindDesignSystem:
			return wire.ArtifactSettings{}, server.Refuse(server.Conflict, "The artifact %s is not a design system.", rec.Name)
		case latestOf(rec) == 0:
			return wire.ArtifactSettings{}, server.Refuse(server.Conflict, "Save %s one time before you make it the default.", rec.Name)
		}
	}
	out, err := json.Marshal(settingsFile{DesignSystem: in.DesignSystem})
	if err != nil {
		return wire.ArtifactSettings{}, err
	}
	if err := writeTemp(s.settingsPath(), append(out, '\n')); err != nil {
		return wire.ArtifactSettings{}, err
	}
	actorType, actor := wire.ActorHuman, "you"
	if agent != "" {
		actorType, actor = wire.ActorAgent, agent
	}
	summary, payload := "Cleared the default design system", map[string]any{}
	if in.DesignSystem != "" {
		summary = fmt.Sprintf("Set %s as the default design system", rec.Name)
		payload["system"] = rec.ID
	}
	s.event(ctx, rec, wire.ArtifactPut{Agent: agent}, "artifact.default_system_set", actorType, actor, "cli", summary, payload)
	return s.Settings(), nil
}

// writeTemp writes data to path through a temporary file in the same folder and a rename.
func writeTemp(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) //nolint:errcheck // the rename removes it
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// designSystemKinds names the kinds that get the default design system on a new draft.
func takesSystem(kind string) bool { return slices.Contains([]string{"page", "canvas"}, kind) }

// rowKind gives the kind of a record from the kind of the starter: a page is an HTML bundle.
func rowKind(kind string) string {
	if kind == "page" {
		return "html"
	}
	return kind
}
