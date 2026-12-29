package server_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
)

func TestProjectActions(t *testing.T) {
	r := newRig(t)
	root := t.TempDir()
	for _, repo := range []string{"app", "lib"} {
		dir := filepath.Join(root, "ws", repo)
		for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", "git@github.com:acme/" + repo + ".git"}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
	}
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "ws")
	// quote makes a JSON string: a Windows path has backslashes.
	quote := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	r.add(server.NewProjectActions(r.book, server.ProjectSources{
		Projects: func() []settings.Project {
			return []settings.Project{{Identifier: "ACME", ID: "p1"}, {Identifier: "BETA", ID: "p2"}}
		},
		Agents: func(context.Context) []string { return []string{"claude", "orca:opencode"} },
		Accounts: func() []server.AccountLabel {
			return []server.AccountLabel{{ID: "claude:btd", Label: "Claude · Work"}}
		},
		Branch: func(_ context.Context, repo string) string { return map[string]string{"acme/app": "main"}[repo] },
	}).Actions())

	for _, tc := range []struct {
		id, args string
		want     string // a part of the summary or the data, or the text of the error
		fields   string // of the project.settings_changed row; empty: no row
	}{
		{"project.links", `{"project":"nope"}`, "No project matches nope. Pass --project.", ""},
		{"project.links", `{"dirs":["/x"]}`, "No project matches /x. Pass --project.", ""},
		{"project.review", `{"key":"acme-12"}`, "- Review: unknown. Set the workspace folder", ""},
		{"project.setLinks", `{"project":"nope","add":["a"]}`, "OverSire has no loaded project nope.", ""},
		{"project.setLinks", `{"project":"ACME"}`, "Give a change.", ""},
		{"project.setLinks", `{"project":"ACME","set":["a"],"add":["b"]}`, "Give set, or add and remove. Not both.", ""},
		{"project.setLinks", `{"project":"ACME","add":["a/b/c"]}`, "a/b/c is not an org or owner/repo.", ""},
		{"project.setLinks", `{"project":"ACME","add":["a b"]}`, "a b is not an org or owner/repo.", ""},
		{"project.setLinks", `{"project":"ACME","root":"ws"}`, "The workspace folder ws is not an absolute path.", ""},
		{"project.setLinks", `{"project":"ACME","remove":["x"]}`, "ACME has no GitHub link x. Links: none.", ""},
		{"project.setLinks", `{"project":"acme","add":[" acme/app/ ","ACME/APP"],"root":` + quote(ws+"/") + `,"branchTemplate":" {key} "}`,
			"ACME links: acme/app. Workspace: " + ws + ". Not linked: acme/lib.", "github,orcaRoot,branchTemplate"},
		{"project.setLinks", `{"project":"ACME","add":["acme/app"],"root":` + quote(ws) + `}`, "ACME links: acme/app.", ""},
		{"project.setLinks", `{"project":"ACME","remove":["ACME/app"],"add":["acme"],"branchTemplate":""}`,
			"ACME links: acme. Workspace: " + ws + ".", "github,branchTemplate"},
		{"project.links", `{"dirs":[` + quote(ws+"/app/src") + `]}`, `"root":` + quote(ws) + `,"missing":[]`, ""},
		{"project.links", `{"dirs":[` + quote(ws+"-other") + `]}`, "No project matches", ""},

		{"project.setReview", `{"project":"nope","mode":"pr"}`, "OverSire has no loaded project nope.", ""},
		{"project.setReview", `{"project":"ACME","mode":"both"}`, "mode is auto, local or pr.", ""},
		{"project.setReview", `{"project":"ACME","merge":"fast"}`, "merge is squash, merge or rebase.", ""},
		{"project.setReview", `{"project":"ACME","bases":{"app":1}}`, "bases maps a folder name to a branch.", ""},
		{"project.setReview", `{"project":"ACME"}`, "Give a change.", ""},
		{"project.setReview", `{"project":"ACME","mode":"auto","shipMerges":true,"cleanup":true,"merge":"squash"}`,
			"- Review: in OverSire. Ship merges locally. No push.", ""},
		{"project.setReview", `{"project":"ACME","mode":"pr","bases":{"lib":" dev "},"merge":"merge","landMerges":false,"cleanup":false}`,
			"- Review: pull request. Base: app main, lib dev. Merge: merge commit. Ship merges: no.",
			"reviewMode,reviewBases,reviewMerge,reviewShipMerges,reviewCleanup"},
		{"project.setReview", `{"project":"ACME","shipMerges":true,"landMerges":false,"bases":{"lib":""}}`,
			"Base: app main, lib GitHub default. Merge: merge commit. Ship merges: yes.", "reviewBases,reviewShipMerges"},
		{"project.review", `{"project":"ACME"}`, `"githubDefault":"main"}`, ""},
		{"project.review", `{"project":"ACME"}`, `"detected":"The workspace folder holds many repos."`, ""},
		{"project.review", `{"project":"ACME"}`, `"cleanup":false`, ""},
		{"project.review", `{"project":"ACME"}`, `"landMerges":true`, ""},

		{"project.sessions", `{"project":"BETA"}`, "BETA sessions open as tabs: one tab for each epic. Code goes to .wt/{key}.", ""},
		{"project.setSessions", `{"project":"ACME"}`, "Give a change.", ""},
		{"project.setSessions", `{"project":"ACME","openIn":"card"}`, "openIn is tab or workspace.", ""},
		{"project.setSessions", `{"project":"ACME","agent":"orca:nope"}`, "There is no agent orca:nope. The agents: claude, orca:opencode.", ""},
		{"project.setSessions", `{"project":"ACME","openIn":"Workspace","agent":"orca:opencode","model":"m1"}`,
			"ACME sessions open in an own Orca workspace in " + ws + " for each item. Code goes to .wt/{key}. Sessions use orca:opencode with model m1.",
			"sessionsIn,agent,agentModel"},
		{"project.setSessions", `{"project":"ACME","openIn":"workspace"}`, "own Orca workspace", ""},
		{"project.setSessions", `{"project":"ACME","openIn":"tab","agent":" ","model":""}`, "one tab for each epic. Code goes to .wt/{key}.", "sessionsIn,agent,agentModel"},

		{"project.artifacts", `{"project":"nope"}`, "OverSire has no loaded project nope.", ""},
		{"project.setArtifacts", `{"project":"ACME","to":"claude"}`, "to is mac, claude:<name> or none.", ""},
		{"project.setArtifacts", `{"project":"ACME","to":"claude:login"}`, "to is mac, claude:<name> or none.", ""},
		{"project.setArtifacts", `{"project":"ACME","to":"claude:btd"}`,
			"New artifacts of ACME go to Claude · Work. Run oversire artifact move --project ACME --to claude:btd to move the old ones.", "artifacts"},
		{"project.setArtifacts", `{"project":"ACME","to":"claude:other"}`, "Claude · Other (no account)", "artifacts"},
		{"project.setArtifacts", `{"project":"ACME","to":"none"}`, "New artifacts of ACME go to This Mac.", "artifacts"},
		{"project.artifacts", `{"project":"ACME"}`, `"target":null,"label":"This Mac"`, ""},

		{"project.setLook", `{"project":"nope","icon":"auto"}`, "OverSire has no loaded project nope.", ""},
		{"project.setLook", `{"project":"ACME"}`, "Give a change.", ""},
		{"project.setLook", `{"project":"ACME","icon":"repo:acme"}`, "The icon is auto, upload, tracker, letter, repo:owner/name or org:name.", ""},
		{"project.setLook", `{"project":"ACME","icon":"org:a/b"}`, "The icon is auto", ""},
		{"project.setLook", `{"project":"ACME","color":"red"}`, "The color is #RRGGBB or none.", ""},
		{"project.setLook", `{"project":"ACME","icon":"repo:acme/app","color":"#0072B2","hidden":true,"muted":true,"favorite":true}`, `"fields":["icon","color","hidden","muted","favorite"]`, "icon,color,hidden,muted,favorite"},
		{"project.setLook", `{"project":"ACME","icon":"repo:acme/app","hidden":true,"favorite":true}`, "ACME", ""},
		{"project.setLook", `{"project":"ACME","icon":"auto","color":"none","hidden":false,"muted":false,"favorite":false}`, "ACME", "icon,color,hidden,muted,favorite"},
	} {
		before := len(r.rows)
		a, err := r.run(person, tc.id, tc.args)
		data, _ := json.Marshal(a.Data)
		got := a.Summary + " " + string(data)
		if err != nil {
			got = err.Error()
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s %s: %s", tc.id, tc.args, got)
		}
		fields := ""
		for _, row := range r.rows[before:] {
			var p struct{ Fields []string }
			if row.Kind != settings.KindProjectSettingsChanged || row.Project != "ACME" || json.Unmarshal(row.Payload, &p) != nil {
				t.Errorf("%s %s: row %+v", tc.id, tc.args, row)
			}
			fields = strings.Join(p.Fields, ",")
		}
		if fields != tc.fields || len(r.rows)-before > 1 {
			t.Errorf("%s %s: fields %q, %d rows", tc.id, tc.args, fields, len(r.rows)-before)
		}
	}
}
