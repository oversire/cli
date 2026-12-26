package checkstest

import (
	"encoding/json"
	"fmt"
	"slices"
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

// Feed is a fake of the mirror that the CI index reads. It has no source machine.
type Feed struct {
	mu    sync.Mutex
	epoch int
	seq   int64
	docs  map[string]seqDoc // by kind and id
}

type seqDoc struct {
	seq int64
	doc checks.FeedDoc
}

// NewFeed makes an empty Feed.
func NewFeed() *Feed { return &Feed{epoch: 1, docs: map[string]seqDoc{}} }

// Put writes docs. A doc with the kind and the id of an older one replaces it.
func (f *Feed) Put(docs ...checks.FeedDoc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range docs {
		f.seq++
		f.docs[d.Kind+" "+d.ID] = seqDoc{f.seq, d}
	}
}

// Reset drops the docs and starts a new epoch.
func (f *Feed) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.epoch++
	clear(f.docs)
}

// Page gives the docs of kinds after the cursor, in the order of the writes.
func (f *Feed) Page(after int64, epoch string, kinds []string) (checks.FeedPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := fmt.Sprint(f.epoch)
	page := checks.FeedPage{Epoch: now, Next: f.seq, Reset: epoch != "" && epoch != now}
	var found []seqDoc
	for _, d := range f.docs {
		if d.seq > after && slices.Contains(kinds, d.doc.Kind) {
			found = append(found, d)
		}
	}
	slices.SortFunc(found, func(a, b seqDoc) int { return int(a.seq - b.seq) })
	for _, d := range found {
		page.Docs = append(page.Docs, d.doc)
	}
	return page, nil
}

// SourceMachine is "".
func (*Feed) SourceMachine() string { return "" }

// Doc is one document of the feed.
func Doc(kind, id string, body any) checks.FeedDoc {
	b, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return checks.FeedDoc{Kind: kind, ID: id, V: 1, Body: b}
}

// StateDoc is the ciState document of the tracked repos.
func StateDoc(repos ...string) checks.FeedDoc {
	var rs []checks.CIRepoState
	for _, r := range repos {
		rs = append(rs, checks.CIRepoState{Repo: r, CI: "GitHub Actions", Capabilities: []string{"logs"}})
	}
	return Doc("ciState", "home", checks.CIStateDoc{AsOf: T0(), Source: checks.CISourcePoll, Repos: rs})
}

// Run is a run of a push that started one minute before T0.
func Run(id, workflow, status, conclusion, sha, branch string) checks.CIRun {
	return checks.CIRun{ID: id, Name: workflow, WorkflowName: workflow, Status: status, Conclusion: conclusion, HeadSha: sha, HeadBranch: branch,
		Event: "push", URL: "https://github.com/o/r/actions/runs/" + id, UpdatedAt: TS(0), CreatedAt: TS(-time.Minute), StartedAt: TS(-time.Minute),
		Number: 1, Attempt: 1}
}

// RunsDoc is the runs document of a repo.
func RunsDoc(repo string, runs ...checks.CIRun) checks.FeedDoc {
	return Doc("runs", repo, checks.CIRunsDoc{Runs: runs})
}

// JobsDoc is the ciJobs document of a run attempt.
func JobsDoc(repo, runID string, attempt int, final bool, jobs ...checks.CIJob) checks.FeedDoc {
	return Doc("ciJobs", fmt.Sprintf("%s/%s/%d", repo, runID, attempt), checks.CIJobsDoc{Repo: repo, Run: runID, Attempt: attempt,
		Status: "completed", HeadSha: SHA1, HeadBranch: "main", Event: "push", URL: "u", Jobs: jobs, Failures: []checks.CIFailureView{}, Final: final, FetchedAt: T0()})
}
