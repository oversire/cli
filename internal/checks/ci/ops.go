package ci

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/vendors"
)

const (
	// rerunWindow and dispatchWindow are how long a second call gets the answer of the first one.
	rerunWindow    = 60 * time.Second
	dispatchWindow = 30 * time.Second
	maxInputs      = 25 // GitHub takes at most 25 inputs of a workflow_dispatch
	maxIgnored     = 500
	writeWait      = 60 * time.Second // the most that a write takes (server.actionWait)
)

// OpsOptions are functions where the type of the daemon makes an import cycle.
type OpsOptions struct {
	// Provider gives the adapter of the CI account of a tracked repo.
	Provider func(ctx context.Context, repo string) (checks.CIProvider, error)
	// Rights tells what an agent can do.
	Rights func() (cancel, approve bool)
	// Events takes the row of a write.
	Events Events
	// Refresh starts a read of repo after a write. It does not wait for the read. marks name the actor of a change.
	Refresh func(ctx context.Context, repo string, marks []vendors.VendorMark) error
	ItemOf  func(repo string, r checks.CIRun) string
	Index   *Index
	Logs    *Logs
	Read    Reader
	Ignored fleet.Collection[checks.IgnoredFailure]
	Outputs OutputReader
	Now     func() time.Time
}

// Events takes event rows (session.Writer).
type Events interface {
	Add(ctx context.Context, d event.Draft)
}

// Ops sends the CI writes of the daemon.
type Ops struct {
	o OpsOptions

	mu     sync.Mutex
	writes map[string]*opsWrite // by the key of the write
	marks  sync.Mutex           // one change of the ignored set at a time
}

// opsWrite is a write that runs, or one that worked a short time ago. done closes at its end.
type opsWrite struct {
	done chan struct{}
	at   time.Time
	res  checks.CIActionResult
	err  error
}

func NewOps(o OpsOptions) *Ops { return &Ops{o: o, writes: map[string]*opsWrite{}} }

// RunAsk names a run to run again. A job runs only that job. Failed runs only the failed jobs.
type RunAsk struct {
	Repo, Run, Job string
	Failed         bool
}

// DispatchAsk starts a workflow by hand. Workflow is its id, name or file name.
type DispatchAsk struct {
	Repo, Workflow, Ref string
	Inputs              map[string]any
}

// ApproveAsk approves the deployments of a run. No environment names all that wait.
type ApproveAsk struct {
	Repo, Run    string
	Environments []string
	Comment      string
}

// opsRepo is a tracked repo with its CI adapter.
type opsRepo struct {
	name, ci string // ci is the name of the CI for the user
	p        checks.CIProvider
}

func (o *Ops) repo(ctx context.Context, repo string) (opsRepo, error) {
	st, err := o.o.Index.Repo(repo)
	if err != nil {
		return opsRepo{}, refuse(err, ErrUntracked, ErrNoCIData)
	}
	p, err := o.o.Provider(ctx, st.Repo)
	if err != nil {
		owner, _, _ := strings.Cut(st.Repo, "/")
		return opsRepo{}, app.Refuse(app.NotFound, "OverSire has no CI account for %s.", owner)
	}
	return opsRepo{name: st.Repo, ci: st.CI, p: p}, nil
}

func (r opsRepo) need(c vendors.Capability, what string) error {
	if !has(r.p, c) {
		return app.Refuse(app.Invalid, "%s has no %s.", r.ci, what)
	}
	return nil
}

// has tells if p has the capability c.
func has(p checks.CIProvider, c vendors.Capability) bool {
	ok := false
	switch c {
	case checks.CapRerunJob:
		_, ok = p.(checks.JobRerunner)
	case checks.CapDispatch:
		_, ok = p.(checks.Dispatcher)
	case checks.CapGates:
		_, ok = p.(checks.GateApprover)
	default:
		ok = slices.Contains(p.Flags(), c)
	}
	return ok
}

func (r opsRepo) run(id string) checks.RunRef {
	ref := r.p.RepoRef(r.name)
	return checks.RunRef{Account: r.p.Account(), Repo: &ref, ID: id, Attempt: 1}
}

// read gives a run live from the vendor.
func (r opsRepo) read(ctx context.Context, ref checks.RunRef) (checks.CIRun, checks.CIActionResult, error) {
	run, err := r.p.Run(ctx, ref)
	if err != nil {
		return run, checks.CIActionResult{}, err
	}
	view := runView(run)
	return run, checks.CIActionResult{OK: true, Run: &view, URL: run.URL}, nil
}

func noop(res checks.CIActionResult, summary string) checks.CIActionResult {
	res.OK, res.Noop, res.Summary = true, true, summary
	return res
}

// once runs write when no write of the key runs and none worked in the window. A second call gets the run and the URL
// of the first one. wait: a call that comes while the first one runs waits for its end.
func (o *Ops) once(ctx context.Context, key string, window time.Duration, wait bool, again, moment string,
	write func(context.Context) (checks.CIActionResult, error)) (checks.CIActionResult, error) {
	o.mu.Lock()
	if f := o.writes[key]; f != nil {
		select {
		case <-f.done:
			if o.o.Now().Sub(f.at) < window {
				o.mu.Unlock()
				return noop(f.res, moment), nil
			}
		default:
			o.mu.Unlock()
			if !wait {
				return noop(checks.CIActionResult{}, moment), nil
			}
			select {
			case <-f.done:
			case <-ctx.Done():
				return checks.CIActionResult{}, ctx.Err()
			}
			if f.err != nil || f.res.Noop {
				return f.res, f.err
			}
			return noop(f.res, again), nil
		}
	}
	f := &opsWrite{done: make(chan struct{})}
	o.writes[key] = f
	o.mu.Unlock()

	// The write goes on when the caller leaves, so its row and its key stay correct.
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeWait)
	defer cancel()
	res, err := write(work)

	o.mu.Lock()
	defer o.mu.Unlock()
	f.res, f.err, f.at = res, err, o.o.Now()
	if err != nil || res.Noop {
		delete(o.writes, key)
	}
	close(f.done)
	return res, err
}

// wrote records a write that worked, then starts the read of the repo. The answer does not fail with it. A nil row
// writes none.
func (o *Ops) wrote(ctx context.Context, row *event.Draft, repo string, marks ...vendors.VendorMark) {
	if row != nil {
		o.o.Events.Add(ctx, *row)
	}
	if err := o.o.Refresh(ctx, repo, marks); err != nil {
		slog.WarnContext(ctx, "ci: no read after a write", "repo", repo, "err", err)
	}
}

// Rerun runs a run, its failed jobs or one job again.
func (o *Ops) Rerun(ctx context.Context, who event.Actor, a RunAsk) (checks.CIActionResult, error) {
	ctx = vendors.WithUser(ctx)
	r, err := o.repo(ctx, a.Repo)
	if err != nil {
		return checks.CIActionResult{}, err
	}
	need, what, done := checks.CapRerun, "rerun", "Run "+a.Run+" runs again."
	if a.Job != "" {
		need, what, done = checks.CapRerunJob, "job rerun", "Job "+a.Job+" runs again."
	}
	if err := r.need(need, what); err != nil {
		return checks.CIActionResult{}, err
	}
	// One key for the run: a rerun of failed jobs and a job rerun start the same attempt.
	return o.once(ctx, "rerun|"+r.name+"|"+a.Run, rerunWindow, true,
		"Run "+a.Run+" is already rerun. No new rerun.", "Run "+a.Run+" was rerun a moment ago. No new rerun.",
		func(ctx context.Context) (checks.CIActionResult, error) {
			ref := r.run(a.Run)
			before, res, err := r.read(ctx, ref)
			if err != nil {
				return res, err
			}
			attempt := res.Run.Attempt
			if before.Status != "completed" {
				return noop(res, fmt.Sprintf("Run %s attempt %d is already running. No new rerun.", a.Run, attempt)), nil
			}
			switch {
			case a.Job != "":
				err = r.p.(checks.JobRerunner).RerunJob(ctx, checks.JobRef{Run: ref, ID: a.Job})
			case !a.Failed:
				err = r.p.Perform(ctx, ref, checks.RunRerun)
			case before.Conclusion == "success":
				err = app.Refuse(app.Invalid, "Run %s has no failed jobs.", a.Run)
			default:
				err = r.p.Perform(ctx, ref, checks.RunRerunFailed)
			}
			if err != nil {
				return checks.CIActionResult{}, err
			}
			res.Summary = done
			o.o.Index.ExpectAttempt(r.name, a.Run, attempt+1)
			// No row here: the poll writes ci.rerun, and the mark names its actor.
			o.wrote(ctx, nil, r.name, vendors.VendorMark{Kind: "run", ID: a.Run, Attempt: attempt + 1,
				ActorType: who.Type, Actor: who.Name, Via: who.Via})
			return res, nil
		})
}

// Cancel stops a run that runs now.
func (o *Ops) Cancel(ctx context.Context, who event.Actor, repo, run string) (checks.CIActionResult, error) {
	ctx = vendors.WithUser(ctx)
	r, err := o.repo(ctx, repo)
	if err != nil {
		return checks.CIActionResult{}, err
	}
	if cancel, _ := o.o.Rights(); who.Type == event.ActorAgent && !cancel {
		return checks.CIActionResult{}, app.Refuse(app.Invalid, "Agents may not cancel runs. Turn it on in Settings › Agents › CI.")
	}
	if err := r.need(checks.CapCancel, "cancel"); err != nil {
		return checks.CIActionResult{}, err
	}
	ref := r.run(run)
	before, res, err := r.read(ctx, ref)
	if err != nil {
		return checks.CIActionResult{}, err
	}
	if before.Status == "completed" {
		return noop(res, "Run "+run+" is finished already. Nothing to cancel."), nil
	}
	if err := r.p.Perform(ctx, ref, checks.RunCancel); err != nil {
		return checks.CIActionResult{}, err
	}
	res.Summary = "Run " + run + " is cancelled."
	p := rowPayload(before)
	o.wrote(ctx, o.row(who, r, &before, "ci.cancelled", "cancelled", runTitle(r.name, before)+" cancelled", p), r.name)
	return res, nil
}

// Dispatch starts a workflow by hand on a ref.
func (o *Ops) Dispatch(ctx context.Context, who event.Actor, d DispatchAsk) (checks.CIActionResult, error) {
	ctx = vendors.WithUser(ctx)
	r, err := o.repo(ctx, d.Repo)
	if err != nil {
		return checks.CIActionResult{}, err
	}
	if err := r.need(checks.CapDispatch, "dispatch"); err != nil {
		return checks.CIActionResult{}, err
	}
	if d.Ref == "" {
		return checks.CIActionResult{}, app.Refuse(app.Invalid, "Give the ref (a branch or a tag).")
	}
	inputs, keys, err := d.inputs()
	if err != nil {
		return checks.CIActionResult{}, err
	}
	repoRef := r.p.RepoRef(r.name)
	list, err := r.p.Workflows(ctx, repoRef)
	if err != nil {
		return checks.CIActionResult{}, err
	}
	wf, ok := findWorkflow(d.Workflow, list)
	if !ok {
		names := make([]string, len(list))
		for i, w := range list {
			names[i] = w.Name
		}
		return checks.CIActionResult{}, app.Refuse(app.NotFound, "%s has no workflow %s. Workflows: %s.", r.name, d.Workflow, strings.Join(names, ", "))
	}
	sent, err := json.Marshal([]any{r.name, wf.ID, d.Ref, inputs})
	if err != nil {
		return checks.CIActionResult{}, err
	}
	moment := "Workflow " + wf.Name + " was dispatched on " + d.Ref + " a moment ago. No new dispatch."
	return o.once(ctx, "dispatch|"+string(sent), dispatchWindow, false, moment, moment, func(ctx context.Context) (checks.CIActionResult, error) {
		started, err := r.p.(checks.Dispatcher).Dispatch(ctx, repoRef, wf.ID, d.Ref, inputs)
		if err != nil {
			return checks.CIActionResult{}, err
		}
		res := checks.CIActionResult{OK: true, Summary: "Workflow " + wf.Name + " is dispatched on " + d.Ref + "."}
		title, id := repoName(r.name)+" "+wf.Name, fmt.Sprintf("dispatch:%s:%s:%d", r.name, wf.Name, o.o.Now().UnixMilli())
		p := map[string]any{"workflow": wf.Name, "ref": d.Ref, "inputKeys": keys}
		var run checks.CIRun
		if started != nil {
			res.Summary += " Run " + started.ID + "."
			id = "dispatch:" + started.ID
			// The read of the new run is best effort: the workflow runs already.
			if got, read, err := r.read(ctx, *started); err == nil {
				run, res.Run, res.URL = got, read.Run, read.URL
				title = runTitle(r.name, run)
				p["run"], p["attempt"], p["url"] = run.Number, max(run.Attempt, 1), run.URL
			}
		}
		source, vendor := r.source()
		row := &event.Draft{ID: source + ":" + id, Kind: "ci.dispatched", Repo: r.name, Provider: vendor}
		if res.Run != nil {
			row.Item = o.o.ItemOf(r.name, run)
		}
		o.wrote(ctx, o.fill(row, who, title+" dispatched on "+d.Ref, p), r.name)
		return res, nil
	})
}

// inputs gives the inputs as text, and their names in order.
func (d DispatchAsk) inputs() (values map[string]string, names []string, err error) {
	if len(d.Inputs) > maxInputs {
		return nil, nil, app.Refuse(app.Invalid, "A workflow takes at most %d inputs. This call has %d.", maxInputs, len(d.Inputs))
	}
	values, names = map[string]string{}, []string{}
	for k, v := range d.Inputs {
		switch v := v.(type) {
		case string:
			values[k] = v
		case bool, float64, int, json.Number:
			values[k] = fmt.Sprint(v)
		default:
			return nil, nil, app.Refuse(app.Invalid, "The input %s must be a string.", k)
		}
		names = append(names, k)
	}
	slices.Sort(names)
	return values, names, nil
}

// findWorkflow gives a workflow by its id, its name or its file name.
func findWorkflow(name string, list []checks.CIWorkflow) (checks.CIWorkflow, bool) {
	for _, match := range []func(checks.CIWorkflow) bool{
		func(w checks.CIWorkflow) bool { return w.ID == name },
		func(w checks.CIWorkflow) bool { return strings.EqualFold(w.Name, name) },
		func(w checks.CIWorkflow) bool {
			return strings.EqualFold(w.Path, name) || strings.EqualFold(path.Base(w.Path), name)
		},
	} {
		if i := slices.IndexFunc(list, match); i >= 0 {
			return list[i], true
		}
	}
	return checks.CIWorkflow{}, false
}

// Approve approves the deployments of a run that wait for a review of the user.
func (o *Ops) Approve(ctx context.Context, who event.Actor, a ApproveAsk) (checks.CIActionResult, error) {
	ctx = vendors.WithUser(ctx)
	r, err := o.repo(ctx, a.Repo)
	if err != nil {
		return checks.CIActionResult{}, err
	}
	if _, approve := o.o.Rights(); who.Type == event.ActorAgent && !approve {
		return checks.CIActionResult{}, app.Refuse(app.Invalid, "Agents may not approve deployments. Turn it on in Settings › Agents › CI.")
	}
	if err := r.need(checks.CapGates, "deployment approval"); err != nil {
		return checks.CIActionResult{}, err
	}
	ref, gating := r.run(a.Run), r.p.(checks.GateApprover)
	gates, err := gating.DeployGates(ctx, ref)
	if err != nil {
		return checks.CIActionResult{}, err
	}
	ids, names := a.pick(gates)
	before, res, err := r.read(ctx, ref)
	if err != nil {
		return checks.CIActionResult{}, err
	}
	if len(ids) == 0 {
		return noop(res, "Run "+a.Run+" waits for no deployment that you can approve."), nil
	}
	list := strings.Join(names, ", ")
	if err := gating.ApproveGates(ctx, ref, ids, a.comment(who)); errors.Is(err, vendors.ErrForbidden) {
		return checks.CIActionResult{}, fmt.Errorf("You are not a reviewer of %s.", list) //nolint:staticcheck // a person reads the text
	} else if err != nil {
		return checks.CIActionResult{}, err
	}
	res.Summary = "Run " + a.Run + " is approved for " + list + "."
	p := rowPayload(before)
	p["environments"] = names
	row := o.row(who, r, &before, "ci.approved", "approved:"+strings.Join(ids, ","), runTitle(r.name, before)+" approved for "+list, p)
	o.wrote(ctx, row, r.name)
	return res, nil
}

// pick gives the gates that the ask names and that the user can approve.
func (a ApproveAsk) pick(gates []checks.DeployGate) (ids, names []string) {
	for _, g := range gates {
		wanted := func(env string) bool { return strings.EqualFold(env, g.Name) }
		if g.CanApprove && (len(a.Environments) == 0 || slices.ContainsFunc(a.Environments, wanted)) {
			ids, names = append(ids, g.ID), append(names, g.Name)
		}
	}
	return ids, names
}

// comment gives the review comment. An ask with none says who approved.
func (a ApproveAsk) comment(who event.Actor) string {
	switch {
	case a.Comment != "":
		return a.Comment
	case who.Type != event.ActorAgent:
		return "Approved from OverSire"
	case who.Name == "":
		return "Approved by an agent via OverSire"
	}
	return "Approved by " + who.Name + " via OverSire"
}

// source gives the id prefix of the rows of the CI and the vendor of the rows.
func (r opsRepo) source() (source, vendor string) {
	if id := r.p.ID(); id != "github-actions" {
		return id, id
	}
	return "gha", "github"
}

// row is the row of a write on a run. verb ends its id.
func (o *Ops) row(who event.Actor, r opsRepo, run *checks.CIRun, kind, verb, summary string, p map[string]any) *event.Draft {
	source, vendor := r.source()
	d := &event.Draft{ID: source + ":" + run.ID + ":" + strconv.Itoa(max(run.Attempt, 1)) + ":" + verb, Kind: kind,
		Repo: r.name, Provider: vendor, Item: o.o.ItemOf(r.name, *run)}
	return o.fill(d, who, summary, p)
}

func (o *Ops) fill(d *event.Draft, who event.Actor, summary string, p map[string]any) *event.Draft {
	d.At, d.ActorType, d.Actor, d.Via = o.o.Now(), who.Type, who.Name, who.Via // the writer names a person
	d.Summary = app.ClipWithEllipsis(strings.Join(strings.Fields(summary), " "), event.MaxSummary)
	d.Payload, _ = json.Marshal(p) // strings, numbers and lists of them always marshal
	return d
}

// rowPayload has the fields of the rows of the poll (checks.RunRows).
func rowPayload(r checks.CIRun) map[string]any {
	p := map[string]any{"workflow": workflowOf(r), "run": r.Number, "attempt": max(r.Attempt, 1),
		"headSha": r.HeadSha[:min(len(r.HeadSha), 12)], "url": r.URL}
	if r.HeadBranch != "" {
		p["branch"] = r.HeadBranch
	}
	return p
}

func repoName(repo string) string { return repo[strings.LastIndex(repo, "/")+1:] }

func runTitle(repo string, r checks.CIRun) string {
	return fmt.Sprintf("%s %s #%d", repoName(repo), workflowOf(r), r.Number)
}

// ignoreID is the id of the mark of a run attempt. A run that is stuck has its own mark.
func ignoreID(r checks.CIRun) string {
	id := r.URL + "#" + strconv.Itoa(max(r.Attempt, 1))
	if r.Status != "completed" {
		id += "#stuck"
	}
	return id
}

// Mark gives a run of a list or a page its item, its ignore mark and its flaky mark (Index.Mark).
func (o *Ops) Mark(repo string, r checks.CIRun, v *checks.CIRunView) {
	v.Item = o.o.ItemOf(repo, r)
	_, v.Ignored, _ = o.o.Ignored.Get(ignoreID(r))
	// The id of the record that automation.Flaky writes.
	_, v.Flaky, _ = o.o.Outputs.Record(outputsKind, "ci-flaky:"+repo+"|"+cmp.Or(r.WorkflowName, r.Name))
}

// Ignore hides a failed or stuck run from the status light, or shows it again. It gives the text of the result.
func (o *Ops) Ignore(repo, run string, on bool) (string, error) {
	unknown := app.Refuse(app.NotFound, "OverSire has no loaded run %s in %s.", run, repo)
	st, err := o.o.Index.Repo(repo)
	if err != nil {
		return "", unknown
	}
	r, ok, err := o.o.Index.Stored(st.Repo, run)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", unknown
	}
	r.ID = run
	o.marks.Lock()
	defer o.marks.Unlock()
	id := ignoreID(r)
	if !on {
		if _, ok, _ := o.o.Ignored.Get(id); ok {
			if err := o.o.Ignored.Delete(id); err != nil {
				return "", err
			}
		}
		return "Run " + run + " counts again.", nil
	}
	if err := o.o.Ignored.Put(id, checks.IgnoredFailure{ID: id, At: o.o.Now().UTC().Truncate(time.Second)}); err != nil {
		return "", err
	}
	if err := o.trim(id); err != nil {
		return "", err
	}
	what := "the failure of run"
	if r.Status != "completed" {
		what = "the stuck run"
	}
	return "OverSire ignores " + what + " " + run + ".", nil
}

// trim deletes the oldest marks above the limit. keep is the new one.
func (o *Ops) trim(keep string) error {
	all, err := o.o.Ignored.All()
	if err != nil || len(all) <= maxIgnored {
		return err
	}
	old := make([]checks.IgnoredFailure, 0, len(all))
	for id, f := range all {
		if id != keep {
			f.ID = id
			old = append(old, f)
		}
	}
	slices.SortFunc(old, func(a, b checks.IgnoredFailure) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	for _, f := range old[:len(all)-maxIgnored] {
		if err := o.o.Ignored.Delete(f.ID); err != nil {
			return err
		}
	}
	return nil
}
