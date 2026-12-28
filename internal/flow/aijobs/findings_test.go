package aijobs_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/finding"
	"github.com/oversire/cli/internal/flow/aijobs"
	webserver "github.com/oversire/cli/internal/server"
)

// rankHome is a home with the findings a.yml and b.yml. It gives their ids.
func rankHome(t *testing.T) (*jobsHome, *aijobs.Findings, string, string) {
	t.Helper()
	h := newJobsHome(t, time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), 0)
	var ids []string
	for _, c := range []finding.Candidate{{Subject: "a.yml", Minutes30d: 20}, {Subject: "b.yml", Minutes30d: 10}} {
		c.Detector, c.Repo, c.Title, c.Severity, c.Fix = "noTimeout", "o/r", "T "+c.Subject, checks.SeverityHigh, checks.FixWorkOrder
		f, _, err := h.found.Upsert(c)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, f.ID)
	}
	stats := func(context.Context, int) (cur, prev checks.CITotals, since, until time.Time, err error) {
		cur.Minutes = 4699
		return cur, prev, h.Now().Add(-7 * 24 * time.Hour), h.Now(), nil
	}
	return h, aijobs.NewFindings(h.Options, h.found, stats, func(checks.VerifyFinding) {}), ids[0], ids[1]
}

func TestRank(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply string // $a and $b are the ids
		note  string
		ranks string // the ids in the order of the rank
		why   string // of the first
		shape checks.VerifyFixShape
		steps []string
		text  string // of the note
		err   string
	}{
		{name: "unknown id and repeat id",
			reply: "```json\n" + `{"findings":[{"id":"x","rank":1,"why":"No.","fix":"item"},
				{"id":"$b","rank":3,"why":"B costs less.","fix":"item","fixShape":"timeout","steps":["a",""]},
				{"id":"$a","rank":2,"why":"A hangs.","fix":"workOrder","fixShape":"timeout"},
				{"id":"$a","rank":1,"why":"Again.","fix":"item"}]}` + "\n```",
			note: "- Minutes went up 2.2x.\n\n* The release hung twice.\n", ranks: "$a $b", why: "A hangs.", shape: checks.FixShapeTimeout,
			text: "Minutes went up 2.2x.\nThe release hung twice."},
		{name: "two sentences", reply: `{"findings":[{"id":"$a","why":"One is v1.2 here. Two!\nThree. Four.","fix":"item","steps":["a",""]}]}`,
			note: "Fine.", ranks: "$a", why: "One is v1.2 here. Two!", steps: []string{"a"}, text: "Fine."},
		{name: "wrong fix kind", reply: `{"findings":[{"id":"$a","rank":1,"why":"x","fix":"magic"}]}`, note: "Fine.", text: "Fine."},
		{name: "no JSON", reply: "I rank a first.", note: "Fine.", text: "Fine."},
		{name: "no reply", reply: "I rank a first.", note: "  \n", err: "The AI reply had no rank."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, f, a, b := rankHome(t)
				ids := strings.NewReplacer("$a", a, "$b", b)
				h.reply = func(body string) string {
					if strings.Contains(body, noteTask) {
						return tc.note
					}
					return ids.Replace(tc.reply)
				}
				_, err := f.Rank(context.Background())
				got := ""
				if err != nil {
					got = err.Error()
				}
				if got != tc.err {
					t.Fatal(err)
				}
				page, err := h.found.List(finding.Query{})
				if err != nil {
					t.Fatal(err)
				}
				ranked := slices.DeleteFunc(page.Findings, func(x checks.VerifyFinding) bool { return x.Rank == 0 })
				slices.SortFunc(ranked, func(a, b checks.VerifyFinding) int { return a.Rank - b.Rank })
				var order []string
				for _, x := range ranked {
					order = append(order, x.ID)
				}
				if strings.Join(order, " ") != ids.Replace(tc.ranks) {
					t.Fatalf("ranks %v", order)
				}
				if len(ranked) > 0 {
					if x := ranked[0]; x.Why != tc.why || x.FixShape != tc.shape || !slices.Equal(x.Steps, tc.steps) || x.AIModel != "m" {
						t.Errorf("%+v", x)
					}
				}
				if note, _, err := h.found.Note(); err != nil || note.Text != tc.text {
					t.Errorf("note %q %v", note.Text, err)
				}
			})
		})
	}
}

func TestRankAction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, f, a, _ := rankHome(t)
		h.reply = func(body string) string { return `{"findings":[{"id":"` + a + `","why":"x.","fix":"item"}]}` }
		book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: h.Log})
		book.Add(f.Actions()...)
		got, err := book.Run(context.Background(), "finding.rank", webserver.Call{})
		if err != nil || got.Summary != "Ranked 1 findings." {
			t.Fatalf("%q %v", got.Summary, err)
		}
		if n := h.count("CI minutes: 4,699"); n != 2 {
			t.Errorf("%d tasks with the facts", n)
		}
	})
}
