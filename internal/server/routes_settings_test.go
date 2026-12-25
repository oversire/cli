package server_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
)

type rows []event.Draft

func (r *rows) Add(_ context.Context, d event.Draft) { *r = append(*r, d) }

var (
	person = event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}
	agent  = event.Actor{Type: event.ActorAgent, Name: "claude s1", Via: "cli", Machine: "mbp"}
)

// rig runs the settings actions on a book in a temporary folder.
type rig struct {
	t    *testing.T
	path string
	book *settings.Book
	acts map[string]server.Action
	rows rows
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, path: filepath.Join(t.TempDir(), "settings.json")}
	r.open()
	return r
}

func (r *rig) open() {
	r.t.Helper()
	b, err := settings.Open(settings.Options{Path: r.path, Machine: "mbp", Rows: &r.rows})
	if err != nil {
		r.t.Fatal(err)
	}
	r.book, r.acts = b, map[string]server.Action{}
	r.add(server.SettingsActions(b))
}

func (r *rig) add(actions []server.Action) {
	for _, a := range actions {
		r.acts[a.ID] = a
	}
}

func (r *rig) run(who event.Actor, id, args string) (server.Answer, error) {
	return r.acts[id].Run(context.Background(), server.Call{Who: who, Args: json.RawMessage(args)})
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

func TestSettingsActions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		who     event.Actor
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
		})
	}
}
