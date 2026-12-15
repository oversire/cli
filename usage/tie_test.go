package usage

import (
	"testing"
	"time"

	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

func TestItemTieOrder(t *testing.T) {
	c := newRig(t).capture()
	at := now.Add(-time.Hour)
	ledger := []ticket.SessionRecord{{Key: "L-3", At: at.Add(-time.Minute)}}
	batch := []ticket.SessionRecord{{Key: "L-3", At: at.Add(-time.Minute)}, {Key: "L-4", At: at.Add(-time.Minute + time.Millisecond)}}
	book := wire.DaemonSession{Key: "work:B-4", Cwd: "/x/.wt/W-5/cli"}
	cases := []struct {
		name string
		in   tieInput
		item string
		tie  wire.SpanTie
	}{
		{"task", tieInput{Task: "Do T-1", PromptKeys: []string{"P-2"}, Recs: ledger, Session: book, InBook: true}, "T-1", wire.TieTask},
		{"prompt", tieInput{Task: "T-1 and T-2", PromptKeys: []string{"P-2", "P-2"}, Recs: ledger}, "P-2", wire.TiePrompt},
		{"ledger", tieInput{PromptKeys: []string{"P-2", "P-3"}, Recs: ledger, Session: book, InBook: true}, "L-3", wire.TieLedger},
		{"session", tieInput{Recs: batch, Session: book, InBook: true, Cwd: "/x/.wt/C-6"}, "B-4", wire.TieSession},
		{"book cwd", tieInput{Session: wire.DaemonSession{Cwd: "/x/.wt/W-5/cli"}, InBook: true, Cwd: "/x/.wt/C-6"}, "W-5", wire.TieWorktree},
		{"not in book", tieInput{Session: book, Cwd: "/x/.wt/C-6/cli", EditKeys: []string{"E-8"}}, "C-6", wire.TieWorktree},
		{"branch", tieInput{Cwd: "/x", Branch: "oversire-7", Parent: "M-9"}, "OVERSIRE-7", wire.TieWorktree},
		{"edit", tieInput{Cwd: "/x", EditKeys: []string{"E-8", "E-8"}, Parent: "M-9"}, "E-8", wire.TieWorktree},
		{"parent", tieInput{Cwd: "/x", EditKeys: []string{"E-8", "E-9"}, Parent: "M-9"}, "M-9", wire.TieParent},
		{"none", tieInput{Cwd: "/x"}, "", ""},
	}
	for _, tc := range cases {
		tc.in.At = at
		item, tie, _ := c.itemTie(tc.in)
		if item != tc.item || tie != tc.tie {
			t.Errorf("%s: %q %q, want %q %q", tc.name, item, tie, tc.item, tc.tie)
		}
	}
}
