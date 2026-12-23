package provider_test

import (
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

func TestStuckRuns(t *testing.T) {
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	run := func(id, status, branch string, created, updated time.Duration) wire.CIRun {
		return wire.CIRun{ID: id, Name: "CI", Status: status, HeadBranch: branch, CreatedAt: at(created), UpdatedAt: at(updated)}
	}
	for name, tt := range map[string]struct {
		runs []wire.CIRun
		want []string // "<id> <reason> <newer id>"
	}{
		"too long, after 1 hour": {runs: []wire.CIRun{run("1", "queued", "main", 61*time.Minute, 0), run("2", "pending", "main", time.Hour, 0)},
			want: []string{"1 queued-too-long "}},
		"the start wins over the creation": {runs: []wire.CIRun{
			{ID: "1", Status: "requested", CreatedAt: at(3 * time.Hour), StartedAt: at(time.Minute)}}},
		"a run that waits for approval": {runs: []wire.CIRun{run("1", "waiting", "main", 48*time.Hour, 0)}},
		"superseded, also when it waits for approval": {runs: []wire.CIRun{
			run("1", "waiting", "main", 30*time.Minute, 0), run("2", "completed", "main", 20*time.Minute, 10*time.Minute),
			run("3", "completed", "main", 15*time.Minute, 5*time.Minute)},
			want: []string{"1 superseded 3"}},
		"a higher number is newer": {runs: []wire.CIRun{
			{ID: "1", Name: "CI", Status: "queued", Number: 1, StartedAt: at(30 * time.Minute)},
			{ID: "2", Name: "CI", Status: "completed", Number: 2, UpdatedAt: at(0)}},
			want: []string{"1 superseded 2"}},
		"a different branch, workflow or age": {runs: []wire.CIRun{
			run("1", "queued", "main", 30*time.Minute, 0), run("2", "completed", "other", 20*time.Minute, 0),
			{ID: "3", Name: "Release", Status: "completed", HeadBranch: "main", CreatedAt: at(0), UpdatedAt: at(0)},
			run("4", "completed", "main", time.Hour, 0)}},
		"no valid time":     {runs: []wire.CIRun{{ID: "1", Status: "queued", CreatedAt: "x"}}},
		"a run in progress": {runs: []wire.CIRun{run("1", "in_progress", "main", 48*time.Hour, 0)}},
		"the longest wait first": {runs: []wire.CIRun{run("1", "queued", "main", 2*time.Hour, 0), run("2", "queued", "main", 3*time.Hour, 0)},
			want: []string{"2 queued-too-long ", "1 queued-too-long "}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, s := range provider.StuckRuns(tt.runs, now) {
				newer := ""
				if s.Newer != nil {
					newer = s.Newer.ID
				}
				got = append(got, s.Run.ID+" "+s.Reason+" "+newer)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("%q", got)
			}
		})
	}
}
