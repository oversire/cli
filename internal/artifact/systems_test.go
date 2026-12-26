package artifact_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	webserver "github.com/oversire/cli/internal/server"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

// designSystem makes a design system with one saved version, from the starter.
func designSystem(t *testing.T, e *env, name string) artifact.Record {
	t.Helper()
	out, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: name, Kind: "design-system", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	ans := e.put(artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	if ans.Artifact.Kind != "design-system" {
		t.Fatalf("kind %q", ans.Artifact.Kind)
	}
	rec, _ := e.svc.Book().Get(out.Artifact.ID)
	return rec
}

func systemFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, en := range entries {
		out = append(out, en.Name())
	}
	slices.Sort(out)
	return out
}

// sortedSystemFiles gives the files of a system in the order of a folder listing.
func sortedSystemFiles() []string { return slices.Sorted(slices.Values(artifact.SystemFiles())) }

func canvasSystems(t *testing.T, draft string) (map[string]json.RawMessage, []artifact.CanvasSystem) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(draft, "canvas.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var systems []artifact.CanvasSystem
	if d, ok := doc["designSystems"]; ok {
		if err := json.Unmarshal(d, &systems); err != nil {
			t.Fatal(err)
		}
	}
	return doc, systems
}

func TestScaffoldSystemPassesCheckSystem(t *testing.T) {
	dir := scaffoldDir(t, "design-system", "ACME")
	if errs := artifact.CheckSystem(os.DirFS(dir)); len(errs) != 0 {
		t.Fatalf("CheckSystem: %v", errs)
	}
	rep, err := artifacts.Check(context.Background(), os.DirFS(dir), artifacts.CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tier != artifacts.TierA {
		t.Fatalf("report %+v", rep)
	}
	// Each missing file is one failure that names the file.
	for _, name := range artifact.SystemFiles() {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if errs := artifact.CheckSystem(os.DirFS(dir)); len(errs) != 3 {
		t.Fatalf("CheckSystem: %v", errs)
	}
	for _, e := range artifact.CheckSystem(os.DirFS(dir)) {
		if !slices.Contains(artifact.SystemFiles(), e.Field) || !strings.Contains(e.Message, "missing") {
			t.Errorf("%+v", e)
		}
	}
	dir = scaffoldDir(t, "design-system", "ACME")
	if err := os.WriteFile(filepath.Join(dir, "tokens.json"), []byte(`[1]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if errs := artifact.CheckSystem(os.DirFS(dir)); len(errs) != 1 || errs[0].Field != "tokens.json" || !strings.Contains(errs[0].Message, "JSON object") {
		t.Fatalf("CheckSystem: %v", errs)
	}
}

func TestPutSystemRefusesMissingTokens(t *testing.T) {
	e := newEnv(t, 0)
	out, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "acme-ds", Kind: "design-system", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(out.Draft, "tokens.json")); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Put(context.Background(), artifact.ArtifactPut{ID: out.Artifact.ID, Agent: "claude"})
	if !app.Invalid.Of(err) || !strings.Contains(err.Error(), "tokens.json") {
		t.Fatalf("a design system with no tokens.json gave %v", err)
	}
	rec, _ := e.svc.Book().Get(out.Artifact.ID)
	if len(rec.Versions) != 0 {
		t.Fatalf("the refused put stored a version: %+v", rec.Versions)
	}
	if len(e.events.of("artifact.saved")) != 0 {
		t.Fatal("the refused put wrote artifact.saved")
	}
}

func TestPutKeepsSystemKind(t *testing.T) {
	e := newEnv(t, 0)
	rec := designSystem(t, e, "acme-ds")
	// The second put changes a file, so it makes v2.
	draftWrite(t, e.svc.DraftDir(rec.ID), "README.md", "# acme-ds\n\nSecond version.\n")
	ans := e.put(artifact.ArtifactPut{ID: rec.ID, Agent: "claude"})
	if ans.Version != 2 || ans.Artifact.Kind != "design-system" {
		t.Fatalf("second put: %+v", ans.Artifact)
	}
	got, _ := e.svc.Book().Get(rec.ID)
	if got.Kind != "design-system" || len(got.Versions) != 2 {
		t.Fatalf("record %+v", got)
	}
}

func TestInstallCopiesAndMergesCanvas(t *testing.T) {
	e := newEnv(t, 0)
	sys := designSystem(t, e, "acme-ds")
	canvas := newArtifact(t, e, "flow")
	draftWrite(t, canvas.Draft, "canvas.json", `{"v":3,"title":"Flow","boards":{},"order":[],"notes":{},"pages":{"a.html":{"x":0}}}`)
	row, err := e.svc.Install(context.Background(), canvas.Artifact.ID, artifact.ArtifactInstall{System: sys.ID}, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ds := filepath.Join(canvas.Draft, "ds", "acme-ds")
	if got := systemFiles(t, ds); !slices.Equal(got, sortedSystemFiles()) {
		t.Fatalf("files %v", got)
	}
	if b, err := os.ReadFile(filepath.Join(ds, "README.md")); err != nil || !strings.Contains(string(b), "acme-ds") {
		t.Fatalf("README.md: %v %s", err, b)
	}
	doc, systems := canvasSystems(t, canvas.Draft)
	var pages map[string]any
	if err := json.Unmarshal(doc["pages"], &pages); err != nil || len(pages) != 1 || pages["a.html"] == nil {
		t.Fatalf("canvas.json lost pages: %s %v", doc["pages"], err)
	}
	if len(systems) != 1 || systems[0] != (artifact.CanvasSystem{ID: sys.ID, Name: "acme-ds", Version: 1, Folder: "ds/acme-ds"}) {
		t.Fatalf("designSystems %+v", systems)
	}
	if !slices.Equal(row.Systems, []string{sys.ID}) {
		t.Fatalf("row.systems %v", row.Systems)
	}
	rows := e.events.of("artifact.system_installed")
	if len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude" ||
		!strings.Contains(string(rows[0].Payload), `"system":"`+sys.ID+`"`) {
		t.Fatalf("events %+v %s", rows, rows[0].Payload)
	}
	// A page draft has no canvas.json: the install copies the files and writes nothing else.
	page := newArtifact(t, e, "page")
	if _, err := e.svc.Install(context.Background(), page.Artifact.ID, artifact.ArtifactInstall{System: sys.ID}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(page.Draft, "canvas.json")); err == nil {
		t.Fatal("the install made a canvas.json")
	}
	if got := systemFiles(t, filepath.Join(page.Draft, "ds", "acme-ds")); !slices.Equal(got, sortedSystemFiles()) {
		t.Fatalf("files %v", got)
	}
	if rows := e.events.of("artifact.system_installed"); len(rows) != 2 || rows[1].ActorType != event.ActorHuman {
		t.Fatalf("events %+v", rows)
	}
}

func TestInstallTwiceReplaces(t *testing.T) {
	e := newEnv(t, 0)
	sys := designSystem(t, e, "acme-ds")
	canvas := newArtifact(t, e, "flow")
	draftWrite(t, canvas.Draft, "canvas.json", `{"v":3,"title":"Flow","boards":{},"order":[],"notes":{}}`)
	if _, err := e.svc.Install(context.Background(), canvas.Artifact.ID, artifact.ArtifactInstall{System: sys.ID}, ""); err != nil {
		t.Fatal(err)
	}
	// v2 of the system changes its README.
	if err := os.WriteFile(filepath.Join(e.svc.DraftDir(sys.ID), "README.md"), []byte("# acme-ds v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ans := e.put(artifact.ArtifactPut{ID: sys.ID, Agent: "claude"}); ans.Version != 2 {
		t.Fatalf("version %d", ans.Version)
	}
	row, err := e.svc.Install(context.Background(), canvas.Artifact.ID, artifact.ArtifactInstall{System: sys.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(row.Systems, []string{sys.ID}) {
		t.Fatalf("row.systems %v", row.Systems)
	}
	if b, err := os.ReadFile(filepath.Join(canvas.Draft, "ds", "acme-ds", "README.md")); err != nil || string(b) != "# acme-ds v2\n" {
		t.Fatalf("README.md: %v %q", err, b)
	}
	_, systems := canvasSystems(t, canvas.Draft)
	if len(systems) != 1 || systems[0].Version != 2 {
		t.Fatalf("designSystems %+v", systems)
	}
	if got := systemFiles(t, filepath.Join(canvas.Draft, "ds")); !slices.Equal(got, []string{"acme-ds"}) {
		t.Fatalf("an older copy stays: %v", got)
	}
}

func TestInstallRefusesNonSystem(t *testing.T) {
	e := newEnv(t, 0)
	page := newArtifact(t, e, "page")
	draftWrite(t, page.Draft, "index.html", plainHTML)
	e.put(artifact.ArtifactPut{ID: page.Artifact.ID, Agent: "claude"})
	canvas := newArtifact(t, e, "flow")
	if _, err := e.svc.Install(context.Background(), canvas.Artifact.ID, artifact.ArtifactInstall{System: page.Artifact.ID}, ""); !app.Conflict.Of(err) ||
		!strings.Contains(err.Error(), "not a design system") {
		t.Fatalf("a page as a system gave %v", err)
	}
	// A design system with no version, and an unknown system or artifact.
	fresh, _ := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "fresh-ds", Kind: "design-system"})
	if _, err := e.svc.Install(context.Background(), canvas.Artifact.ID, artifact.ArtifactInstall{System: fresh.Artifact.ID}, ""); !app.Conflict.Of(err) ||
		!strings.Contains(err.Error(), "Save fresh-ds one time") {
		t.Fatalf("a system with no version gave %v", err)
	}
	if _, err := e.svc.Install(context.Background(), canvas.Artifact.ID, artifact.ArtifactInstall{System: "nope-7k2q"}, ""); !app.NotFound.Of(err) {
		t.Fatalf("an unknown system gave %v", err)
	}
	if _, err := e.svc.Install(context.Background(), "nope-7k2q", artifact.ArtifactInstall{System: fresh.Artifact.ID}, ""); !app.NotFound.Of(err) {
		t.Fatalf("an unknown artifact gave %v", err)
	}
	// An install into a design system is Invalid.
	sys := designSystem(t, e, "acme-ds")
	other := designSystem(t, e, "other-ds")
	if _, err := e.svc.Install(context.Background(), sys.ID, artifact.ArtifactInstall{System: other.ID}, ""); !app.Invalid.Of(err) {
		t.Fatalf("an install into a design system gave %v", err)
	}
}

func TestInstallRefusesNinth(t *testing.T) {
	e := newEnv(t, 0)
	canvas := newArtifact(t, e, "flow")
	var first artifact.Record
	for i := range 8 {
		sys := designSystem(t, e, "ds-"+string(rune('a'+i)))
		if i == 0 {
			first = sys
		}
		if _, err := e.svc.Install(context.Background(), canvas.Artifact.ID, artifact.ArtifactInstall{System: sys.ID}, ""); err != nil {
			t.Fatalf("install %d: %v", i+1, err)
		}
	}
	ninth := designSystem(t, e, "ds-ninth")
	_, err := e.svc.Install(context.Background(), canvas.Artifact.ID, artifact.ArtifactInstall{System: ninth.ID}, "")
	if !app.Invalid.Of(err) || !strings.Contains(err.Error(), "at most 8 design systems") {
		t.Fatalf("a ninth system gave %v", err)
	}
	// A new install of one of the eight replaces its copy.
	if row, err := e.svc.Install(context.Background(), canvas.Artifact.ID, artifact.ArtifactInstall{System: first.ID}, ""); err != nil || len(row.Systems) != 8 {
		t.Fatalf("a repeat install gave %v %v", err, row.Systems)
	}
}

func TestSetSettingsRefusesNoVersion(t *testing.T) {
	e := newEnv(t, 0)
	fresh, _ := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "fresh-ds", Kind: "design-system"})
	if _, err := e.svc.SetSettings(context.Background(), artifact.ArtifactSettings{DesignSystem: fresh.Artifact.ID}, ""); !app.Conflict.Of(err) ||
		!strings.Contains(err.Error(), "Save fresh-ds one time before you make it the default") {
		t.Fatalf("a system with no version gave %v", err)
	}
	if got := e.svc.Settings().DesignSystem; got != "" {
		t.Fatalf("the setting changed to %q", got)
	}
	page := newArtifact(t, e, "page")
	draftWrite(t, page.Draft, "index.html", plainHTML)
	e.put(artifact.ArtifactPut{ID: page.Artifact.ID, Agent: "claude"})
	if _, err := e.svc.SetSettings(context.Background(), artifact.ArtifactSettings{DesignSystem: page.Artifact.ID}, ""); !app.Conflict.Of(err) {
		t.Fatalf("a page as the default gave %v", err)
	}
	if _, err := e.svc.SetSettings(context.Background(), artifact.ArtifactSettings{DesignSystem: "nope-7k2q"}, ""); !app.NotFound.Of(err) {
		t.Fatalf("an unknown default gave %v", err)
	}
}

func TestSetSettingsNone(t *testing.T) {
	e := newEnv(t, 0)
	sys := designSystem(t, e, "acme-ds")
	if out, err := e.svc.SetSettings(context.Background(), artifact.ArtifactSettings{DesignSystem: sys.ID}, "claude"); err != nil || out.DesignSystem != sys.ID {
		t.Fatalf("%v %+v", err, out)
	}
	if e.svc.Settings().DesignSystem != sys.ID {
		t.Fatal("the setting did not persist")
	}
	// The setting survives a new service over the same root: it is in <root>/settings.json.
	if b, err := os.ReadFile(filepath.Join(e.svc.Root(), "settings.json")); err != nil || !strings.Contains(string(b), sys.ID) {
		t.Fatalf("settings.json: %v %s", err, b)
	}
	out, err := e.svc.SetSettings(context.Background(), artifact.ArtifactSettings{}, "")
	if err != nil || out.DesignSystem != "" || e.svc.Settings().DesignSystem != "" {
		t.Fatalf("none: %v %+v", err, out)
	}
	rows := e.events.of("artifact.default_system_set")
	if len(rows) != 2 || rows[0].ActorType != event.ActorAgent || strings.Contains(string(rows[1].Payload), "system") {
		t.Fatalf("events %+v %s", rows, rows[1].Payload)
	}
}

func TestDefaultAppliesToNewCanvas(t *testing.T) {
	e := newEnv(t, 0)
	sys := designSystem(t, e, "acme-ds")
	if _, err := e.svc.SetSettings(context.Background(), artifact.ArtifactSettings{DesignSystem: sys.ID}, ""); err != nil {
		t.Fatal(err)
	}
	canvas, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "flow", Kind: "canvas", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if got := systemFiles(t, filepath.Join(canvas.Draft, "ds", "acme-ds")); !slices.Equal(got, sortedSystemFiles()) {
		t.Fatalf("the new canvas has no system: %v", got)
	}
	if _, systems := canvasSystems(t, canvas.Draft); len(systems) != 1 || systems[0].ID != sys.ID {
		t.Fatalf("designSystems %+v", systems)
	}
	if !slices.Equal(canvas.Artifact.Systems, []string{sys.ID}) {
		t.Fatalf("row.systems %v", canvas.Artifact.Systems)
	}
	plain, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "plain", Kind: "canvas", NoSystem: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(plain.Draft, "ds")); !os.IsNotExist(err) {
		t.Fatalf("noSystem got a system: %v", err)
	}
	if _, systems := canvasSystems(t, plain.Draft); len(systems) != 0 {
		t.Fatalf("designSystems %+v", systems)
	}
	doc, err := e.svc.New(context.Background(), artifact.ArtifactNew{Name: "notes", Kind: "doc"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(doc.Draft, "ds")); !os.IsNotExist(err) {
		t.Fatalf("a doc got a system: %v", err)
	}
}

func TestListByKind(t *testing.T) {
	e := newEnv(t, 0)
	designSystem(t, e, "acme-ds")
	pg := newArtifact(t, e, "page")
	draftWrite(t, pg.Draft, "index.html", plainHTML)
	e.put(artifact.ArtifactPut{ID: pg.Artifact.ID, Agent: "claude"})
	mux := http.NewServeMux()
	for _, rt := range webserver.NewArtifactRoutes(e.svc).Routes() {
		mux.Handle(rt.Pattern, rt.Handle)
	}
	var page artifact.ArtifactsPage
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/artifacts?kind=design-system", nil))
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK || len(page.Artifacts) != 1 || page.Artifacts[0].Name != "acme-ds" {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/artifacts?kind=html", nil))
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Artifacts) != 1 || page.Artifacts[0].Name != "page" {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/artifacts?kind=poster", nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "poster") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// The settings routes.
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/artifact-settings", nil))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	sys, _ := e.svc.Book().ByName("acme-ds")
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/v1/artifact-settings", strings.NewReader(`{"designSystem":"`+sys.ID+`"}`)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), sys.ID) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// The install route takes an id and answers the row.
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/artifacts/"+pg.Artifact.ID+"/systems", strings.NewReader(`{"designSystem":"`+sys.ID+`"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("a body with an unknown field: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/artifacts/"+pg.Artifact.ID+"/systems", strings.NewReader(`{"system":"`+sys.ID+`"}`)))
	var row artifact.ArtifactRow
	if err := json.Unmarshal(w.Body.Bytes(), &row); err != nil || w.Code != http.StatusOK || !slices.Equal(row.Systems, []string{sys.ID}) {
		t.Fatalf("install: %d %v %s", w.Code, err, w.Body)
	}
}
