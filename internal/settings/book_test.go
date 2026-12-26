package settings_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
)

type rows []event.Draft

func (r *rows) Add(_ context.Context, d event.Draft) { *r = append(*r, d) }

// peers answers the calls of TakeHome.
type peers func(url, token string, out any) error

func (p peers) Do(_ context.Context, _, url, token string, _, out any) error {
	return p(url, token, out)
}

var (
	person = event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}
	click  = event.Actor{Type: event.ActorHuman, Via: "app@mba", Machine: "mba"}
	agent  = event.Actor{Type: event.ActorAgent, Name: "claude s1", Via: "cli", Machine: "mbp"}
)

type rig struct {
	t     *testing.T
	path  string
	book  *settings.Book
	rows  rows
	peers settings.Peers
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, path: filepath.Join(t.TempDir(), "settings.json")}
	r.open()
	return r
}

func (r *rig) open() {
	r.t.Helper()
	b, err := settings.Open(settings.Options{Path: r.path, Machine: "mbp", Rows: &r.rows, Peers: r.peers})
	if err != nil {
		r.t.Fatal(err)
	}
	r.book = b
}

func (r *rig) set(who event.Actor, section settings.Section, values string) error {
	r.t.Helper()
	v, err := settings.DecodeObject([]byte(values))
	if err != nil {
		r.t.Fatal(err)
	}
	_, err = r.book.Set(context.Background(), who, section, v)
	return err
}

// section gives the value and the hash of a section.
func (r *rig) section(name settings.Section) (string, string) {
	r.t.Helper()
	out, err := r.book.Show([]settings.Section{name})
	if err != nil {
		r.t.Fatal(err)
	}
	raw, err := json.Marshal(out[name].Value)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(raw), out[name].Hash
}

func (r *rig) patch(who event.Actor, name settings.Section, value string) error {
	r.t.Helper()
	_, hash := r.section(name)
	_, err := r.book.Patch(context.Background(), who, name, json.RawMessage(value), hash)
	return err
}

// A stored prompt that is equal to its old default gets the new default. A text of the user stays.
func TestRenewPrompts(t *testing.T) {
	const oldFiles = "Its files: oversire vendor run --project {project} -- wi attachment download {item} --dir .oversire/{key}"
	const newFiles = "Its files: oversire item attachment ls {key} lists them. " +
		"oversire item attachment get {key} ID --out .oversire/{key}/NAME saves one."
	b, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json"), Machine: "mbp", Rows: &rows{}})
	if err != nil {
		t.Fatal(err)
	}
	edit := func(change func(runtime map[string]any)) {
		t.Helper()
		if _, err := b.Edit(t.Context(), person, settings.Projects, func(v map[string]any) error {
			change(v["runtime"].(map[string]any))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	var defaults, got map[string]any
	edit(func(runtime map[string]any) {
		defaults = maps.Clone(runtime)
		refine := defaults["refinePrompt"].(string)
		if !strings.Contains(refine, newFiles) {
			t.Fatalf("the default has no %q", newFiles)
		}
		runtime["refinePrompt"] = strings.Replace(refine, newFiles, oldFiles, 1)
		runtime["sessionIntakePrompt"] = "My text. " + oldFiles
	})
	if err := b.RenewPrompts(t.Context(), person); err != nil {
		t.Fatal(err)
	}
	edit(func(runtime map[string]any) { got = maps.Clone(runtime) })
	for key, want := range map[string]any{"refinePrompt": defaults["refinePrompt"], "sessionIntakePrompt": "My text. " + oldFiles,
		"snapPrompt": defaults["snapPrompt"]} {
		if got[key] != want {
			t.Errorf("%s = %q, want %q", key, got[key], want)
		}
	}
}

// Now shows a change at once, and a caller that changes its copy changes no other copy.
func TestNowAfterAChange(t *testing.T) {
	r := newRig(t)
	for _, limit := range []int{7, 9} {
		if err := r.set(person, settings.CI, fmt.Sprintf(`{"runsPerRepo":%d}`, limit)); err != nil {
			t.Fatal(err)
		}
		if err := r.set(person, settings.Repos, fmt.Sprintf(`{"repos":["o/r%d"]}`, limit)); err != nil {
			t.Fatal(err)
		}
		got := r.book.Now()
		if got.CI.RunsPerRepo != limit || !slices.Equal(got.Repos.Repos, []string{fmt.Sprintf("o/r%d", limit)}) {
			t.Fatalf("runs %d, repos %v", got.CI.RunsPerRepo, got.Repos.Repos)
		}
		got.Repos.Repos[0] = "changed"
		if again := r.book.Now().Repos.Repos[0]; again == "changed" {
			t.Fatal("two callers share one list")
		}
	}
}

func TestEngineAddress(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct {
		name string
		who  event.Actor
		set  string
		want string // format and address, empty: none
	}{
		{name: "agent", who: agent, set: `{"baseURL":"https://agent.example"}`},
		{name: "a person changes the format of an address of an agent", who: person, set: `{"format":"anthropic"}`},
		{name: "person", who: click, set: `{"baseURL":"https://ai.example"}`, want: "anthropic https://ai.example"},
		{name: "person changes the format", who: person, set: `{"format":"openai"}`, want: "openai https://ai.example"},
		{name: "agent after a person", who: agent, set: `{"baseURL":"https://agent.example","format":"anthropic"}`, want: "openai https://ai.example"},
	} {
		if err := r.set(tc.who, settings.Engine, tc.set); err != nil {
			t.Fatal(tc.name, err)
		}
		r.open()
		got := ""
		if format, url, ok := r.book.EngineAddress(); ok {
			got = format + " " + url
		}
		if got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	// The import of the app config takes the keys of the engine one time, and sets no address.
	fresh, app := newRig(t), filepath.Join(t.TempDir(), "config.json")
	for _, config := range []string{`{"ai":{"model":"m1","baseURL":"https://app.example","verified":"x","maxTokens":99}}`, `{"ai":{"model":"m2"}}`} {
		if err := os.WriteFile(app, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fresh.book.ImportEngine(app); err != nil {
			t.Fatal(err)
		}
	}
	e := fresh.book.Now().Engine
	raw, _ := os.ReadFile(fresh.path)
	if _, _, ok := fresh.book.EngineAddress(); ok || e.Model != "m1" || e.MaxTokens != 99 || e.Format != "openai" ||
		bytes.Contains(raw, []byte("verified")) || fresh.book.Usable() {
		t.Errorf("%+v %s", e, raw)
	}
}

func TestImport(t *testing.T) {
	r := newRig(t)
	var watched []settings.Section
	r.book.Watch(func(s []settings.Section) { watched = append(watched, s...) })
	doc := func(runs, sessions string) json.RawMessage {
		return json.RawMessage(`{"v":1,"repos":["o/r"],"orgs":[],"repoColors":{},"runsPerRepo":` + runs + sessions + `}`)
	}
	ci := func() int { return r.book.Now().CI.RunsPerRepo }
	for _, step := range []struct {
		name    string
		do      func() error
		doc     json.RawMessage
		changed []settings.Section
		runs    int
	}{
		{name: "the doc of a home with no value", doc: r.book.Doc(nil), runs: 10},
		{name: "first start", doc: doc("20", `,"sessions":"mini"`), runs: 20,
			changed: []settings.Section{settings.Repos, settings.CI, settings.Sessions}},
		{name: "same doc again", doc: doc("20", `,"sessions":"mini"`), runs: 20},
		{name: "the app changes one section", doc: doc("30", `,"sessions":"mini"`), runs: 30, changed: []settings.Section{settings.CI}},
		{name: "the home runs the sessions again", doc: doc("30", ""), runs: 30, changed: []settings.Section{settings.Sessions}},
		{name: "a command, then the same doc", doc: doc("30", ""), runs: 40,
			do: func() error { return r.patch(person, settings.CI, `{"runsPerRepo":40}`) }},
		{name: "a new app, a command, then an old app with the value of the new app", doc: doc("50", ""), runs: 60,
			do: func() error {
				value, _ := r.section(settings.CI)
				if err := r.patch(click, settings.CI, strings.Replace(value, `"runsPerRepo":40`, `"runsPerRepo":50`, 1)); err != nil {
					return err
				}
				return r.patch(person, settings.CI, `{"runsPerRepo":60}`)
			}},
	} {
		if step.do != nil {
			if err := step.do(); err != nil {
				t.Fatal(step.name, err)
			}
		}
		watched = nil
		changed, err := r.book.Import(step.doc)
		if err != nil {
			t.Fatal(step.name, err)
		}
		if !slices.Equal(changed, step.changed) || !slices.Equal(watched, step.changed) || ci() != step.runs {
			t.Errorf("%s: changed %v, watched %v, runs %d", step.name, changed, watched, ci())
		}
	}
}

// The doc of the daemon has the bytes and the hashes of the doc of the app. The fixture is a recorded doc with no
// real name.
func TestDocMatchesApp(t *testing.T) {
	want, err := os.ReadFile("testdata/app_settings_doc.json")
	if err != nil {
		t.Fatal(err)
	}
	var app struct {
		Accounts []settings.AccountSummary `json:"accounts"`
	}
	if err := json.Unmarshal(want, &app); err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	if _, err := r.book.Import(want); err != nil {
		t.Fatal(err)
	}
	r.open()
	if got := r.book.Doc(app.Accounts); !bytes.Equal(got, want) {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

func TestTakeHome(t *testing.T) {
	old := newRig(t)
	if err := old.set(person, settings.Engine, `{"baseURL":"https://ai.example"}`); err != nil {
		t.Fatal(err)
	}
	if err := old.patch(person, settings.CI, `{"runsPerRepo":20}`); err != nil {
		t.Fatal(err)
	}
	home := peers(func(url, token string, out any) error {
		if url != "http://home/v1/settings" || token != "token" {
			t.Errorf("call %q %q", url, token)
		}
		stored, err := old.book.Stored()
		if err != nil {
			return err
		}
		raw, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	})
	fails := func(err error) peers { return func(string, string, any) error { return err } }
	for _, tc := range []struct {
		name    string
		peers   peers
		records int
		offline bool
		runs    int
		err     string
	}{
		{name: "copies the file", peers: home, records: 2, runs: 20},
		{name: "an old home with no route", peers: fails(&app.RemoteError{Code: 404, Status: "404 Not Found"}), runs: 10},
		{name: "a home with an error", peers: fails(&app.RemoteError{Code: 500, Status: "500 Internal Server Error"}), runs: 10,
			err: "settings: the old home answered 500 Internal Server Error"},
		{name: "no answer", peers: fails(app.ErrDown), offline: true, runs: 10},
	} {
		r := newRig(t)
		r.peers = tc.peers
		r.open()
		n, offline, err := r.book.TakeHome(context.Background(), "http://home", "token")
		text := ""
		if err != nil {
			text = err.Error()
		}
		r.open()
		_, url, ok := r.book.EngineAddress()
		if text != tc.err || n != tc.records || offline != tc.offline || r.book.Now().CI.RunsPerRepo != tc.runs ||
			ok != (tc.records > 0) || ok && url != "https://ai.example" {
			t.Errorf("%s: %d %v %v %q", tc.name, n, offline, err, url)
		}
	}
}
