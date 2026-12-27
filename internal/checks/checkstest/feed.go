package checkstest

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// SHA1 is the head commit of the documents of JobsDoc.
const SHA1 = "9d1e07a2c4b85f10e3a6d7b9c1f2e4a8b0d3c5e7"

// T0 is the time of the documents.
func T0() time.Time { return time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC) }

// TS is the time d after T0, as a vendor writes it.
func TS(d time.Duration) string { return T0().Add(d).Format(time.RFC3339) }

// Feed is a fake of the documents that the CI index reads.
type Feed struct {
	mu     sync.Mutex
	live   map[[2]string]bool // by kind and id
	unread []checks.FeedDoc
}

// NewFeed makes an empty Feed.
func NewFeed() *Feed { return &Feed{live: map[[2]string]bool{}} }

// Put writes docs.
func (f *Feed) Put(docs ...checks.FeedDoc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range docs {
		f.live[[2]string{d.Kind, d.ID}] = true
		f.unread = append(f.unread, d)
	}
}

// Drop drops all docs.
func (f *Feed) Drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.live {
		f.unread = append(f.unread, checks.FeedDoc{Kind: k[0], ID: k[1]})
	}
	clear(f.live)
}

// Unread gives the docs that were written or dropped after the last call.
func (f *Feed) Unread() ([]checks.FeedDoc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.unread
	f.unread = nil
	return out, nil
}

// Doc is one document of the feed.
func Doc(kind, id string, body any) checks.FeedDoc {
	b, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return checks.FeedDoc{Kind: kind, ID: id, Body: b}
}

// StateDoc is the state document of the tracked repos.
func StateDoc(repos ...string) checks.FeedDoc {
	var rs []checks.CIRepoState
	for _, r := range repos {
		rs = append(rs, checks.CIRepoState{Repo: r, CI: "GitHub Actions", Capabilities: []string{"logs"}})
	}
	return Doc("checks.state", "home", checks.CIStateDoc{AsOf: T0(), Source: checks.CISourcePoll, Repos: rs})
}

// Run is a run of a push that started one minute before T0.
func Run(id, workflow, status, conclusion, sha, branch string) checks.CIRun {
	return checks.CIRun{ID: id, Name: workflow, WorkflowName: workflow, Status: status, Conclusion: conclusion, HeadSha: sha, HeadBranch: branch,
		Event: "push", URL: "https://github.com/o/r/actions/runs/" + id, UpdatedAt: TS(0), CreatedAt: TS(-time.Minute), StartedAt: TS(-time.Minute),
		Number: 1, Attempt: 1}
}

// RunsDoc is the runs document of a repo.
func RunsDoc(repo string, runs ...checks.CIRun) checks.FeedDoc {
	return Doc("checks.runs", repo, checks.CIRunsDoc{Runs: runs})
}

// JobsDoc is the jobs document of a run attempt.
func JobsDoc(repo, runID string, attempt int, final bool, jobs ...checks.CIJob) checks.FeedDoc {
	return Doc("checks.jobs", fmt.Sprintf("%s/%s/%d", repo, runID, attempt), checks.CIJobsDoc{Repo: repo, Run: runID, Attempt: attempt,
		Status: "completed", HeadSha: SHA1, HeadBranch: "main", Event: "push", URL: "u", Jobs: jobs, Failures: []checks.CIFailureView{}, Final: final, FetchedAt: T0()})
}
