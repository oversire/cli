package settings_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
)

type rows []wire.EventDraft

func (r *rows) Add(_ context.Context, d wire.EventDraft) { *r = append(*r, d) }

// peers answers the calls of TakeHome.
type peers func(url, token string, out any) error

func (p peers) Do(_ context.Context, _, url, token string, _, out any) error {
	return p(url, token, out)
}

var (
	person = server.Who{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}
	click  = server.Who{Type: wire.ActorHuman, Via: "app@mba", Machine: "mba"}
	agent  = server.Who{Type: wire.ActorAgent, Name: "claude s1", Via: "cli", Machine: "mbp"}
)

type rig struct {
	t     *testing.T
	path  string
	book  *settings.Book
	acts  *action.Book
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
	r.acts = action.NewBook(action.Options{Machine: "mbp"})
	r.acts.Add(b.Actions()...)
}

func (r *rig) run(who server.Who, id, args string) (action.Answer, error) {
	return r.acts.Run(context.Background(), id, action.Call{Who: who, Args: json.RawMessage(args)})
}

// section gives the value and the hash of a section, as settings.show gives them.
func (r *rig) section(name string) (string, string) {
	r.t.Helper()
	a, err := r.run(person, "settings.show", `{"section":"`+name+`"}`)
	if err != nil {
		r.t.Fatal(err)
	}
	var out struct {
		Sections map[string]struct {
			Value json.RawMessage
			Hash  string
		}
	}
	raw, _ := json.Marshal(a.Data)
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return string(out.Sections[name].Value), out.Sections[name].Hash
}

func (r *rig) patch(who server.Who, name, value string) error {
	r.t.Helper()
	_, hash := r.section(name)
	_, err := r.run(who, "settings.patch", `{"section":"`+name+`","value":`+value+`,"baseHash":"`+hash+`"}`)
	return err
}

func TestBook(t *testing.T) {
	catalog, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		who     server.Who
		id      string
		args    string // HASH is the hash of the section now
		section string
		answer  string // the summary, or the text of the error
		value   string // a part of the value after a new Open
		keys    string // of the row; empty: no row
	}{
		{name: "show", who: person, id: "settings.show", args: `{"section":"ci"}`, section: "ci",
			answer: "The settings of mbp.", value: `"runsPerRepo":10`},
		{name: "show unknown", who: person, id: "settings.show", args: `{"section":"x"}`, section: "ci", answer: "Unknown section."},
		{name: "patch", who: person, id: "settings.patch", args: `{"section":"ci","value":{"runsPerRepo":20},"baseHash":"HASH"}`, section: "ci",
			answer: "CI settings saved on mbp.", value: `"runsPerRepo":20`, keys: `["runsPerRepo"]`},
		{name: "conflict", who: person, id: "settings.patch", args: `{"section":"ci","value":{"runsPerRepo":20},"baseHash":"x"}`, section: "ci",
			answer: "Changed on mbp. Look again.", value: `"runsPerRepo":10`},
		{name: "no hash", who: person, id: "settings.patch", args: `{"section":"ci","value":{"runsPerRepo":20},"baseHash":""}`, section: "ci",
			answer: "Changed on mbp. Look again."},
		{name: "no change", who: person, id: "settings.patch", args: `{"section":"ci","value":{"runsPerRepo":10},"baseHash":"HASH"}`, section: "ci",
			answer: "CI settings did not change."},
		{name: "no value", who: person, id: "settings.patch", args: `{"section":"ci","value":3,"baseHash":"HASH"}`, section: "ci",
			answer: "Give the new value of the section."},
		{name: "not valid", who: person, id: "settings.patch", args: `{"section":"ci","value":{"runsPerRepo":"ten"},"baseHash":"HASH"}`,
			section: "ci", answer: "The value of CI is not valid."},
		{name: "not the type of the app", who: person, id: "settings.set", args: `{"section":"aiJobs","values":{"digest":"yes"}}`,
			section: "aiJobs", answer: "The value of AI jobs is not valid."},
		{name: "unknown key of a body stays", who: person, id: "settings.patch",
			args: `{"section":"linking","value":{"newRule":1},"baseHash":"HASH"}`, section: "linking",
			answer: "Linking settings saved on mbp.", value: `"newRule":1`, keys: `["newRule"]`},
		{name: "set by path", who: person, id: "settings.set", args: `{"section":"agents","values":{"ci.approve":true}}`, section: "agents",
			answer: "Agents settings saved on mbp.", value: `"ci":{"approve":true,"cancel":true}`, keys: `["ci"]`},
		{name: "wrong last word", who: person, id: "settings.set", args: `{"section":"agents","values":{"ci.aprove":true}}`, section: "agents",
			answer: "Agents has no setting ci.aprove."},
		{name: "unknown parent", who: person, id: "settings.set", args: `{"section":"projects","values":{"settings.APP.agent":"x"}}`,
			section: "projects", answer: "Projects has no setting settings.APP.agent."},
		{name: "new key in a map", who: person, id: "settings.set", args: `{"section":"projects","values":{"settings.APP":{"muted":true}}}`,
			section: "projects", answer: "Projects settings saved on mbp.", value: `"settings":{"APP":{"muted":true}}`, keys: `["settings"]`},
		{name: "a key of the typed view", who: person, id: "settings.set", args: `{"section":"sessions","values":{"sessions":"mini"}}`,
			section: "sessions", answer: "Sessions settings saved on mbp.", value: `{"sessions":"mini"}`, keys: `["sessions"]`},
		{name: "agent changes agents", who: agent, id: "settings.set", args: `{"section":"agents","values":{"pr.merge":true}}`, section: "agents",
			answer: "Agents settings saved on mbp.", value: `"merge":true`, keys: `["pr"]`},
		{name: "agent adds a runbook", who: agent, id: "settings.set",
			args:    `{"section":"projects","values":{"runtime.runbooks":[{"id":"plan"},{"id":"ship"},{"id":"fix"},{"id":"new"}]}}`,
			section: "projects", answer: "Projects settings saved on mbp.", value: `{"id":"new"}`, keys: `["runtime"]`},
		{name: "agent removes a runbook", who: agent, id: "settings.set",
			args: `{"section":"projects","values":{"runtime.runbooks":[{"id":"plan"}]}}`, section: "projects",
			answer: "An agent cannot delete a runbook. Ask the user to run oversire runbook rm.", value: `"name":"Ship"`},
		{name: "agent removes a runbook with a patch", who: agent, id: "settings.patch",
			args: `{"section":"projects","value":{"runtime":{"runbooks":[{"id":"plan"}]}},"baseHash":"HASH"}`, section: "projects",
			answer: "An agent cannot delete a runbook. Ask the user to run oversire runbook rm.", value: `"name":"Ship"`},
		{name: "agent changes a runbook", who: agent, id: "settings.set",
			args:    `{"section":"projects","values":{"runtime.runbooks":[{"id":"plan","name":"P"},{"id":"ship"},{"id":"fix"}]}}`,
			section: "projects", answer: "Projects settings saved on mbp.", value: `"name":"P"`, keys: `["runtime"]`},
		{name: "a person removes a runbook", who: person, id: "settings.set",
			args: `{"section":"projects","values":{"runtime.runbooks":[{"id":"plan"}]}}`, section: "projects",
			answer: "Projects settings saved on mbp.", value: `"runbooks":[{"id":"plan"}]`, keys: `["runtime"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			_, hash := r.section(tc.section)
			a, err := r.run(tc.who, tc.id, strings.Replace(tc.args, "HASH", hash, 1))
			answer := a.Summary
			if err != nil {
				answer = err.Error()
			}
			conflict, _ := json.Marshal(a.Data)
			if answer != tc.answer || strings.HasPrefix(answer, "Changed on") && string(conflict) != `{"conflict":true}` {
				t.Fatalf("answer %q %s", answer, conflict)
			}
			r.open()
			if value, _ := r.section(tc.section); !strings.Contains(value, tc.value) {
				t.Errorf("value %s", value)
			}
			if tc.keys == "" {
				if len(r.rows) != 0 {
					t.Fatalf("rows %+v", r.rows)
				}
				return
			}
			want := `{"from":"mbp","keys":` + tc.keys + `,"section":"` + tc.section + `"}`
			if len(r.rows) != 1 || string(r.rows[0].Payload) != want || r.rows[0].ActorType != tc.who.Type || r.rows[0].Actor != tc.who.Name ||
				!strings.HasSuffix(r.rows[0].Summary, " settings changed from mbp") {
				t.Fatalf("rows %+v", r.rows)
			}
			if p := catalog.Problems(r.rows[0]); len(p) > 0 {
				t.Error(p)
			}
		})
	}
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

func TestEngineAddress(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct {
		name string
		who  server.Who
		set  string
		want string // format and address, empty: none
	}{
		{name: "agent", who: agent, set: `{"baseURL":"https://agent.example"}`},
		{name: "a person changes the format of an address of an agent", who: person, set: `{"format":"anthropic"}`},
		{name: "person", who: click, set: `{"baseURL":"https://ai.example"}`, want: "anthropic https://ai.example"},
		{name: "person changes the format", who: person, set: `{"format":"openai"}`, want: "openai https://ai.example"},
		{name: "agent after a person", who: agent, set: `{"baseURL":"https://agent.example","format":"anthropic"}`, want: "openai https://ai.example"},
	} {
		if _, err := r.run(tc.who, "settings.set", `{"section":"engine","values":`+tc.set+`}`); err != nil {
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
			do: func() error { return r.patch(person, "ci", `{"runsPerRepo":40}`) }},
		{name: "a new app, a command, then an old app with the value of the new app", doc: doc("50", ""), runs: 60,
			do: func() error {
				value, _ := r.section("ci")
				if err := r.patch(click, "ci", strings.Replace(value, `"runsPerRepo":40`, `"runsPerRepo":50`, 1)); err != nil {
					return err
				}
				return r.patch(person, "ci", `{"runsPerRepo":60}`)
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
	if _, err := old.run(person, "settings.set", `{"section":"engine","values":{"baseURL":"https://ai.example"}}`); err != nil {
		t.Fatal(err)
	}
	if err := old.patch(person, "ci", `{"runsPerRepo":20}`); err != nil {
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
