package questions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/peertest"
)

type groupSecrets map[string]string

func (s groupSecrets) Set(_ context.Context, account, value string) error {
	s[account] = value
	return nil
}
func (s groupSecrets) Get(_ context.Context, account string) (string, error) {
	return s[account], nil
}
func (s groupSecrets) Delete(_ context.Context, account string) { delete(s, account) }

func (r *rig) serve(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	for _, rt := range r.ch.Routes() {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestBoard has two daemons, mbp and mini, and a member that is offline.
func TestBoard(t *testing.T) {
	mbp, mini := newRig(t), newRig(t)
	mbp.session(session.PhaseWaiting, "Bash", "")
	mbp.ch.OnHook(hookEvent(t, "PermissionRequest"))
	mini.book.Apply(session.Patch{ID: pane, Source: session.FromHook, At: t0.Add(-time.Minute), Runtime: ptr(agent.RuntimeOrca), Harness: ptr("claude"),
		Terminal: ptr(term), State: ptr(session.PhaseDone), LastMessage: ptr("Added it.\n\nShall I go on?")})
	mini.ch.Check(context.Background(), pane)
	mini.book.Apply(session.Patch{ID: "cli1", Source: session.FromHook, At: t0.Add(time.Minute), Runtime: ptr(agent.RuntimeCLI),
		Harness: ptr("claude"), State: ptr(session.PhaseWaiting)})
	mini.ch.Check(context.Background(), "cli1")

	self := fleet.GroupMember{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}
	_, port, err := net.SplitHostPort(strings.TrimPrefix(mbp.serve(t), "http://"))
	if err != nil {
		t.Fatal(err)
	}
	self.Port, _ = strconv.Atoi(port)
	g := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), groupSecrets{}, peertest.Remote{}, nil)
	if err := g.EnsureCreated(self); err != nil {
		t.Fatal(err)
	}
	if err := g.Adopt(fleet.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: fleet.Group{ID: "g1", Home: "mbp",
		Members: []fleet.GroupMember{self, {Machine: "mini", Host: mini.serve(t), Roles: []string{"serve"}},
			{Machine: "gone", Host: "127.0.0.1:1", Roles: []string{"serve"}}},
		Devices: []fleet.GroupDevice{{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: fleet.DeviceDaemon, Machine: "mbp"}}}}); err != nil {
		t.Fatal(err)
	}
	board := NewBoard(g, func(s session.DaemonSession) string { return s.Key }, func(context.Context) []session.DaemonSession {
		return []session.DaemonSession{{ID: pane, Machine: "mini", Key: "A-1"}}
	})
	acts := action.NewBook(action.Options{Machine: "mbp"})
	acts.Add(board.Actions()...)
	run := func(id, args string) (action.Answer, error) {
		return acts.Run(context.Background(), id, action.Call{Args: json.RawMessage(args)})
	}
	rows := func(args string) []session.QuestionRow {
		t.Helper()
		a, err := run("question.list", args)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(a.Data)
		var out struct{ Questions []session.QuestionRow }
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		return out.Questions
	}
	ids := func(list []session.QuestionRow) (out []string) {
		for _, r := range list {
			out = append(out, r.ID+" "+r.State)
		}
		return out
	}

	list := rows(`{}`)
	perm := "daemon:mbp:" + mbp.ch.Open()[0].ID
	turn := "daemon:mini:" + mini.ch.Open()[0].ID
	wait := "daemon:mini:" + mini.ch.Open()[1].ID
	if want := []string{turn + " open", perm + " open", wait + " open"}; !reflect.DeepEqual(ids(list), want) {
		t.Fatalf("list %v, want %v", ids(list), want)
	}
	first := list[0]
	if first.Key == nil || *first.Key != "A-1" || list[1].Key != nil || first.AskedAt.Format(time.RFC3339) != "2026-10-22T08:59:00Z" ||
		list[2].Via != session.ViaWaiting || !reflect.DeepEqual(list[1].Items[0].Options, []string{"Allow", "Deny"}) {
		t.Fatalf("rows: %+v", list)
	}

	for _, tc := range []struct{ name, id, args, want string }{
		{"unknown", "question.answer", `{"id":"daemon:mbp:nope","answer":"x"}`, "No open question daemon:mbp:nope."},
		{"offline", "question.answer", `{"id":"daemon:gone:x","answer":"x"}`, "gone does not answer."},
		{"no session to type into", "question.answer", `{"id":"` + wait + `","answer":"x"}`, "This question takes no answer here. Open the session."},
		{"no answer", "question.answer", `{"id":"` + perm + `"}`, "Give an answer for item permission: rm -rf build"},
		{"not an option", "question.answer", `{"id":"` + perm + `","answer":"maybe"}`, "Item permission takes only: Allow, Deny."},
		{"two options", "question.answer", `{"id":"` + perm + `","answers":{"permission":["allow","Deny"]}}`, "Item permission takes one option."},
		{"no id", "question.dismiss", `{}`, "Give the question id."},
	} {
		if _, err := run(tc.id, tc.args); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}

	// The id of one machine alone finds its machine. A dismissed question leaves the list and keeps its answer.
	for _, id := range []string{perm, "daemon:mbp:nope"} {
		if a, err := run("question.dismiss", `{"id":"`+id+`"}`); err != nil || a.Summary != "The question is hidden." {
			t.Fatalf("dismiss %s: %+v %v", id, a, err)
		}
	}
	if got := ids(rows(`{"all":true}`)); !reflect.DeepEqual(got, []string{turn + " open", wait + " open"}) {
		t.Fatalf("after dismiss: %v", got)
	}
	for _, want := range []string{"The answer is sent.", "Another client answered this question already."} {
		a, err := run("question.answer", `{"id":"`+mini.ch.Recent()[0].ID+`","answer":"Yes"}`)
		if err != nil || a.Summary != want {
			t.Fatalf("answer: %+v %v, want %q", a, err, want)
		}
	}
	if got := mini.screen.sent(); !reflect.DeepEqual(got, []string{"Yes"}) {
		t.Errorf("mini got %q", got)
	}
	if got := ids(rows(`{"all":true}`)); !reflect.DeepEqual(got, []string{turn + " answered", wait + " open"}) {
		t.Errorf("all: %v", got)
	}
}
