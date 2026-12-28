package launch_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/internal/tracker/source"
)

// upload puts a file where POST /v1/files of this daemon puts it.
func (r *rig) upload(name, data string) string {
	r.t.Helper()
	dir := filepath.Join(r.files, app.RandomHex(4))
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

// runtimeSettings replaces the runtime settings: the default agent is claude.
func (r *rig) runtimeSettings() {
	r.edit(settings.Projects, func(v map[string]any) {
		v["runtime"] = map[string]any{"agent": "claude", "sessionFilesPrompt": "{text}\nfiles:\n{paths}",
			"sessionIntakePrompt": "{text}\n{key} {project} {workspace}\nfiles of {item}"}
	})
}

// free is the launch of a session with no item.
func free(title, prompt string, change ...func(*session.LaunchRequest)) session.LaunchRequest {
	p := session.LaunchRequest{Repo: repoDir, Title: title, InPlace: true, Prompt: prompt, Agent: "claude", Profile: "claude",
		Command: "claude -n " + title}
	for _, f := range change {
		f(&p)
	}
	return p
}

func TestSessionNew(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(*rig)
		args   map[string]any
		files  []string // the names of the uploaded files of the call
		agent  string   // the calling agent
		on     string   // the machine of the start
		want   func(paths []string) session.LaunchRequest
		intake string // the title of the new intake item
		attach []string
		copied []string // what the member got
		text   string   // a refusal, as a regular expression
	}{
		{name: "a prompt", args: map[string]any{"project": "fake", "prompt": "  Fix the door now, please\nThen oil it. "},
			want: func([]string) session.LaunchRequest {
				return free("claude-fix-the-door", "Fix the door now, please\nThen oil it.")
			}},
		{name: "the agent and the model of the project",
			setup: func(r *rig) { r.project(map[string]any{"agent": "reviewer", "agentModel": "sonnet"}) },
			args:  map[string]any{"project": "FAKE", "prompt": "Ünïcode only: é"},
			want: func([]string) session.LaunchRequest {
				return free("reviewer-n-code-only", "Ünïcode only: é", func(p *session.LaunchRequest) {
					p.Profile, p.Model, p.Effort = "reviewer", "sonnet", "high"
					p.Env = map[string]string{"ITEM": "FAKE"}
				})
			}},
		{name: "files on this machine", setup: (*rig).runtimeSettings, args: map[string]any{"project": "FAKE"}, files: []string{"a.txt", "b.txt"},
			want: func(p []string) session.LaunchRequest {
				return free("claude-session", "files:\n"+p[0]+"\n"+p[1])
			}},
		{name: "files go to the machine of the start", setup: (*rig).runtimeSettings, on: "mini",
			args: map[string]any{"project": "FAKE", "prompt": "See", "machine": "mini"}, files: []string{"a.txt"},
			want:   func([]string) session.LaunchRequest { return free("claude-see", "See\nfiles:\n/up/a.txt") },
			copied: []string{"file a.txt data of a.txt"}},
		{name: "an intake item with a file", setup: (*rig).runtimeSettings,
			args: map[string]any{"project": "FAKE", "prompt": "The window sticks\nTry it.", "intake": true}, files: []string{"a.txt"},
			want: func([]string) session.LaunchRequest {
				return free("claude-the-window-sticks", "The window sticks\nTry it.\nKEY FAKE fake\nfiles of ITEM")
			},
			intake: "The window sticks", attach: []string{"a.txt"}},
		{name: "an intake item with a title and no file", setup: (*rig).runtimeSettings,
			args: map[string]any{"project": "FAKE", "prompt": "Look", "title": "Window", "intake": true},
			want: func([]string) session.LaunchRequest { return free("claude-look", "Look\nKEY FAKE fake") }, intake: "Window"},
		{name: "no project", args: map[string]any{"project": "", "prompt": "x"}, text: `^Track a project first\.$`},
		{name: "intake is off", setup: func(r *rig) {
			r.read.Intake = nil
			if err := r.docs.PutProject(r.t.Context(), r.read, nil); err != nil {
				r.t.Fatal(err)
			}
		}, args: map[string]any{"project": "FAKE", "prompt": "x", "intake": true}, text: `^Intake is off for FAKE\.$`},
		{name: "no prompt and no file", args: map[string]any{"project": "FAKE", "prompt": " "}, text: `^Type a prompt or attach a file\.$`},
		{name: "files over the limit", setup: func(r *rig) {
			r.edit(settings.Projects, func(v map[string]any) {
				v["capture"] = map[string]any{"session": map[string]any{"maxBytes": json.Number("1048576")}}
			})
		}, args: map[string]any{"project": "FAKE", "prompt": "x"}, files: []string{"big"},
			text: `^Files are over 1 MB\. Turn on intake to send them\.$`},
		{name: "no folder", setup: func(r *rig) { r.edit(settings.Projects, func(v map[string]any) { delete(v, "orca") }) },
			args: map[string]any{"project": "FAKE", "prompt": "x"}, text: `^Set the folder of FAKE in the project settings\.$`},
		{name: "a path that is not an upload", args: map[string]any{"project": "FAKE", "files": []string{"/etc/hosts"}},
			text: `^/etc/hosts is not an uploaded file\.$`},
		{name: "no such machine", args: map[string]any{"project": "FAKE", "prompt": "x", "machine": "nas"},
			text: `^No machine nas in the group\.$`},
		{name: "an agent calls", args: map[string]any{"project": "FAKE", "prompt": "x"}, agent: "claude",
			text: `^An agent cannot run session\.new\. Ask the user to run it\.$`},
		{name: "a start that fails after the intake item", setup: func(r *rig) { r.sessionsOn("gone") },
			args: map[string]any{"project": "FAKE", "prompt": "x", "intake": true}, intake: "x",
			text: `^FAKE-\w+ is in the intake, but the session did not start: No OverSire daemon runs on the sessions machine\.`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			// The fake tracker counts its ids. A new intake item must not get the key of a loaded item.
			for range 5 {
				if _, err := r.tracker.Create(t.Context(), r.read.Summary.Ref, source.ItemDraft{Title: "x"}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setup != nil {
				tc.setup(r)
			}
			var paths []string
			for _, name := range tc.files {
				data := "data of " + name
				if name == "big" {
					data = string(make([]byte, 2<<20))
				}
				paths = append(paths, r.upload(name, data))
			}
			if paths != nil {
				tc.args["files"] = paths
			}
			args, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			res := r.call("session.new", string(args), tc.agent)

			made, err := r.tracker.Intake(t.Context(), r.read.Summary.Ref)
			if err != nil {
				t.Fatal(err)
			}
			if tc.intake == "" && len(made) != 0 || tc.intake != "" && (len(made) != 1 || made[0].Name != tc.intake) {
				t.Fatalf("intake %+v", made)
			}
			var item session.ItemRef
			key := ""
			if len(made) == 1 {
				item = session.ItemRef{Project: r.read.Summary.Ref, ID: made[0].WorkItemID}
				key = "FAKE-" + item.ID[1:]
			}
			if tc.text != "" {
				if res.Status == app.AppCallOK || !regexp.MustCompile(tc.text).MatchString(res.Summary) || len(r.self.starts)+len(r.mini.starts) != 0 {
					t.Fatalf("%s %q", res.Status, res.Summary)
				}
				return
			}
			on, d := "mbp", r.self
			if tc.on != "" {
				on, d = tc.on, r.mini
			}
			if res.Status != app.AppCallOK || res.Summary != "A session starts in fake." || len(d.starts) != 1 {
				t.Fatalf("%s %q, %d starts on %s", res.Status, res.Summary, len(d.starts), on)
			}
			want := tc.want(paths)
			want.Prompt = regexp.MustCompile(`\bKEY\b`).ReplaceAllString(want.Prompt, key)
			want.Prompt = regexp.MustCompile(`\bITEM\b`).ReplaceAllString(want.Prompt, item.ID)
			if got := d.starts[0]; !reflect.DeepEqual(got, want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(want)
				t.Fatalf("got  %s\nwant %s", g, w)
			}
			if !slices.Equal(d.calls, tc.copied) {
				t.Error(d.calls)
			}
			if key != "" {
				files, err := r.tracker.Attachments(t.Context(), item)
				if err != nil {
					t.Fatal(err)
				}
				var names []string
				for _, f := range files {
					names = append(names, f.Name)
				}
				if !slices.Equal(names, tc.attach) {
					t.Error(names)
				}
			}
		})
	}
}

// A new session makes its intake item and its file in the built-in tracker.
func TestFreeSessionBuiltin(t *testing.T) {
	home, _, _, _ := builtintest.Open(t, "APP")
	r := newRig(t)
	r.home = home
	projects, err := home.Projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	appProject := projects[0]
	if err := r.docs.PutProject(t.Context(), source.TrackerRead{Summary: appProject, FetchedAt: now, Intake: []source.IntakeItem{}}, nil); err != nil {
		t.Fatal(err)
	}
	r.edit(settings.Projects, func(v map[string]any) {
		v["orca"] = map[string]any{"roots": map[string]any{appProject.Ref.StoreKey(): repoDir}}
	})
	args, err := json.Marshal(map[string]any{"project": "APP", "prompt": "The window sticks", "intake": true,
		"files": []string{r.upload("a.txt", "data of a.txt")}})
	if err != nil {
		t.Fatal(err)
	}
	if res := r.call("session.new", string(args), ""); res.Status != app.AppCallOK || len(r.self.starts) != 1 ||
		!strings.Contains(r.self.starts[0].Prompt, "APP-1") {
		t.Fatalf("%s %q %+v", res.Status, res.Summary, r.self.starts)
	}
	made, err := home.(source.IntakeTriager).Intake(t.Context(), appProject.Ref)
	if err != nil || len(made) != 1 {
		t.Fatalf("intake %+v %v", made, err)
	}
	files, err := home.(source.AttachmentReader).Attachments(t.Context(), session.ItemRef{Project: appProject.Ref, ID: made[0].WorkItemID})
	if err != nil || len(files) != 1 || files[0].Name != "a.txt" {
		t.Errorf("files %+v %v", files, err)
	}
}

func TestSessionOptions(t *testing.T) {
	r := newRig(t)
	res := r.call("session.options", `{}`, "")
	var got launch.SessionOptions
	if err := json.Unmarshal(res.Data, &got); err != nil {
		t.Fatal(res.Summary, err)
	}
	want := launch.SessionProject{Key: "FAKE", Name: "Fake project", Folder: repoDir, Agent: "claude", Intake: true}
	if len(got.Projects) != 1 || got.Projects[0] != want || got.Machine != "mbp" || !got.Intake || got.MaxBytes != 10<<20 {
		t.Fatalf("%+v", got)
	}
	machines := []launch.SessionMachine{{ID: "gone", Name: "gone"}, {ID: "mbp", Name: "mbp", Online: true}, {ID: "mini", Name: "mini", Online: true}}
	if !slices.Equal(got.Machines, machines) || !slices.Contains(got.Agents, "codex") || !slices.Contains(got.Agents, "reviewer") {
		t.Fatalf("%+v %v", got.Machines, got.Agents)
	}
}

// The session of a snap basket: the checks come before its item exists.
func TestInCheckout(t *testing.T) {
	r := newRig(t)
	r.runtimeSettings()
	if _, err := r.desk.InCheckout(t.Context(), source.ProjectSnapshot{TrackerRead: source.TrackerRead{Summary: source.Project{Identifier: "WEB"}}}, "A basket"); err == nil ||
		err.Error() != "Set the folder of WEB in the project settings." {
		t.Fatal(err)
	}
	start, err := r.desk.InCheckout(t.Context(), source.ProjectSnapshot{TrackerRead: r.read}, "A basket")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(t.Context(), "FAKE-9", "Look"); err != nil {
		t.Fatal(err)
	}
	want := free("", "Look", func(p *session.LaunchRequest) { p.Title, p.Command = "snap-FAKE-9", "claude -n snap-fake" })
	if len(r.self.starts) != 1 || !reflect.DeepEqual(r.self.starts[0], want) {
		t.Errorf("starts: %+v", r.self.starts)
	}
	if _, ok := r.desk.Linked("FAKE-9"); !ok {
		t.Error("the item has no link")
	}
}
