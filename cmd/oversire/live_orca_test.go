//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversire/cli/internal/session"
)

// fakeOrca puts an orca program in the machine. It knows one repository, one workspace with one shell and one
// agent. The agent works after the first prompt and is done after the next one. findOrca gives this program.
//
// The daemon has a known race: a read that started before a send can hide the send, and the next read comes
// 30 s later. Thus a send changes the state first. Then it ends only when the read that runs has ended.
func (m *liveMachine) fakeOrca(t *testing.T) {
	t.Helper()
	const script = `#!/bin/sh
d='%[1]s'
ws='%[2]s'
echo "$*" >> "$d/orca.log"
ok() { echo "{\"ok\":true,\"result\":$1}"; }
term='{"handle":"term-1","worktreeId":"r1::'"$ws"'","worktreePath":"'"$ws"'","tabId":"tab1","leafId":"leaf1","paneKey":"tab1:leaf1","connected":true}'
case "$1 $2" in
  "status "*) ok '{"runtime":{"reachable":true}}';;
  "repo list") ok '{"repos":[{"id":"r1","path":"%[3]s","displayName":"app","kind":"git"}]}';;
  "worktree ps")
    echo ps > "$d/orca-read"
    cards=''
    if [ -e "$d/orca-workspace" ]; then
      agents=''
      if [ -e "$d/orca-agent" ]; then
        read -r state < "$d/orca-agent"
        agents='{"paneKey":"tab1:leaf1","state":"'"$state"'","agentType":"claude","prompt":"hello","lastAssistantMessage":"Orca is '"$state"'."}'
      fi
      cards='{"worktreeId":"r1::'"$ws"'","repoId":"r1","repo":"app","path":"'"$ws"'","branch":"refs/heads/t-1","displayName":"t-4","agents":['"$agents"']}'
    fi
    ok '{"worktrees":['"$cards"']}';;
  "worktree create") : > "$d/orca-workspace"; ok '{"worktree":{"id":"r1::'"$ws"'","path":"'"$ws"'"}}';;
  "terminal list") case "$*" in *--worktree*) ;; *) echo $$ > "$d/orca-read";; esac; if [ -e "$d/orca-workspace" ]; then ok '{"terminals":['"$term"']}'; else ok '{"terminals":[]}'; fi;;
  "terminal create"|"terminal show") ok '{"terminal":'"$term"'}';;
  "terminal wait") ok '{"wait":{"satisfied":true}}';;
  "terminal send")
    case "$*" in
      *--wait-submit*)
        if [ -e "$d/orca-agent" ]; then echo done > "$d/orca-agent"; else echo working > "$d/orca-agent"; fi
        # A read ends when its terminal list exits. The limit is for a read with no terminal list.
        n=0
        while [ -e "$d/orca-read" ] && [ $n -lt 200 ]; do
          p=''; read -r p < "$d/orca-read"
          case "$p" in ''|ps) ;; *) kill -0 "$p" 2>/dev/null || break;; esac
          n=$((n+1)); /bin/sleep 0.01
        done
        ok '{"send":{"prompt":{"stages":["turn_started"]}}}';;
      *) ok '{}';;
    esac;;
  *) ok '{}';;
esac
`
	m.orca = filepath.Join(m.root, "orca")
	if err := os.WriteFile(m.orca, fmt.Appendf(nil, script, m.root, m.ws, m.repo), 0o700); err != nil {
		t.Fatal(err)
	}
}

// TestLiveOrcaSession starts an agent in Orca with a work order. The daemon finds the CLI, runs the launch in
// the visor and reads the state of the agent from the polls of Orca.
func TestLiveOrcaSession(t *testing.T) {
	m := newLiveMachine(t)
	m.fakeOrca(t)
	m.start(t)
	t.Cleanup(func() {
		if t.Failed() {
			calls, _ := os.ReadFile(filepath.Join(m.root, "orca.log"))
			t.Logf("orca calls:\n%s", calls)
		}
	})

	// The env makes sure that the launch goes through the visor: Orca alone cannot set it.
	res := m.order(t, "orca", "o-t-4", session.LaunchRequest{Repo: m.repo, Name: "t-4", Agent: "claude", Prompt: "hello",
		Key: "work:t-4", Env: map[string]string{"LIVE": "1"}})
	if res.Session == nil || res.PaneKey != "tab1:leaf1" || !res.TurnStarted {
		t.Fatalf("result %+v", res)
	}
	s := m.waitState(t, res.PaneKey, liveState{state: session.PhaseWorking}, nil)
	if s.Runtime != "orca" || s.Terminal != "term-1" || s.Key != "work:t-4" || s.Harness != "claude" {
		t.Errorf("session %+v", s)
	}
	m.order(t, "orca", "o-send", session.SendPayload{Session: *res.Session, Text: "go on"})
	s = m.waitState(t, res.PaneKey, liveState{state: session.PhaseDone}, nil)
	if s.LastMessage != "Orca is done." {
		t.Errorf("last message %q", s.LastMessage)
	}
}
