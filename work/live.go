package work

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	optionsKept = 10 * time.Minute
	imageKept   = 50 * time.Minute // a signed link of an image ends after an hour
	logLines    = 2000
)

// Repos gives the adapters of the repos that the daemon reads.
type Repos interface {
	CI(repo string) (provider.CIProvider, bool)
	Host(repo string) (provider.CodeHost, bool)
}

// JobLogs gives the clean log of a CI job.
type JobLogs interface {
	Get(ctx context.Context, repo, jobID string, lines int, fresh bool) (wire.CILogView, error)
}

// Live answers the reads of a client app that the mirror does not hold, and its refresh (OVERSIRE-1261).
type Live struct {
	b     *Board
	rel   *Relations
	repos Repos
	logs  JobLogs
	// changed gives the items that changed after the last Groom of a project.
	changed func(ctx context.Context, project string) ([]string, error)

	mu      sync.Mutex
	choices map[string]keptOptions // by store key
	images  map[string]keptImage   // by store key and asset id
}

type itemOptions struct {
	Labels  []provider.StatusOption `json:"labels"`
	Members []provider.StatusOption `json:"members"`
}

type keptOptions struct {
	at      time.Time
	options itemOptions
}

type keptImage struct {
	at  time.Time
	url string
}

func NewLive(b *Board, rel *Relations, repos Repos, logs JobLogs, changed func(context.Context, string) ([]string, error)) *Live {
	return &Live{b: b, rel: rel, repos: repos, logs: logs, changed: changed, choices: map[string]keptOptions{}, images: map[string]keptImage{}}
}

// liveArgs are the args of all words of mirror.read.
type liveArgs struct {
	What        string                `json:"what"`
	Project     string                `json:"project"`
	Item        string                `json:"item"`
	Items       []string              `json:"items"`
	Fresh       bool                  `json:"fresh"`
	Intake      *provider.IntakeItem  `json:"intake"`
	IntakeItems []provider.IntakeItem `json:"intakeItems"`
	Ref         *wire.ItemRef         `json:"ref"`
	Attachment  *provider.Attachment  `json:"attachment"`
	Markdown    string                `json:"markdown"`
	Repo        string                `json:"repo"`
	Number      int                   `json:"number"`
	Sha         string                `json:"sha"`
	RunID       string                `json:"runId"`
	JobID       string                `json:"jobId"`
	Jobs        []wire.CIJob          `json:"jobs"`
}

// liveWords has the method of each word of mirror.read. The method gives the rows of the answer.
var liveWords = map[string]func(*Live, context.Context, liveArgs) (any, error){
	"comments":        (*Live).comments,
	"timeline":        (*Live).timeline,
	"options":         (*Live).options,
	"labels":          (*Live).labels,
	"links":           (*Live).links,
	"item":            (*Live).item,
	"intakeDetail":    (*Live).intakeDetail,
	"intakeDetails":   (*Live).intakeDetails,
	"intakeKeys":      (*Live).intakeKeys,
	"projectSettings": (*Live).projectSettings,
	"attachments":     (*Live).attachments,
	"attachmentLink":  (*Live).attachmentLink,
	"images":          (*Live).resolveImages,
	"commitMessage":   (*Live).commitMessage,
	"run":             (*Live).run,
	"jobs":            (*Live).jobs,
	"failures":        (*Live).failures,
	"jobLog":          (*Live).jobLog,
	"changeFiles":     (*Live).changeFiles,
	"groomChanged":    (*Live).groomChanged,
	"relations":       (*Live).relations,
}

// Actions gives the entries of the table.
func (l *Live) Actions() []action.Spec {
	arg := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help}
	}
	what := arg("what", action.String, "The read: "+strings.Join(slices.Sorted(maps.Keys(liveWords)), ", ")+".")
	what.Required = true
	return []action.Spec{
		{ID: "mirror.read", Title: "Read from the tracker", Kind: action.Read, AppOnly: "member only", Run: l.read,
			Help: "Reads for a client app what the mirror does not hold: details of an item or a project from the tracker, " +
				"and the files of a change, the commit message, the jobs, the failures or a job log of a selected repo. " +
				"Returns {rows}.",
			Args: []action.Arg{what,
				arg("project", action.String, "The store key of the project."),
				arg("item", action.String, "The key or id of the item."),
				arg("items", action.Strings, "The item keys, for relations."),
				arg("fresh", action.Bool, "For relations: read again, after a change."),
				arg("intake", action.Object, "The intake item, for intakeDetail."),
				arg("intakeItems", action.Objects, "The intake items, for intakeDetails."),
				arg("ref", action.Object, "The item ref, for attachments and attachmentLink."),
				arg("attachment", action.Object, "The file, for attachmentLink."),
				arg("markdown", action.String, "The text with asset ids, for images."),
				arg("repo", action.String, "The repo, for changeFiles, commitMessage, run, jobs, failures and jobLog."),
				arg("number", action.Int, "The number of the change, for changeFiles."),
				arg("sha", action.String, "The commit, for commitMessage."),
				arg("runId", action.String, "The run id, for run, jobs and failures."),
				arg("jobId", action.String, "The job id, for jobLog."),
				arg("jobs", action.Objects, "The jobs of the run, for failures."),
			}},
		{ID: "app.refresh", Title: "Refresh the app", Kind: action.Read, AppOnly: "member only", Run: l.refresh,
			Help: "Reads all projects and repos again from the providers, for a client app."},
	}
}

func (l *Live) read(ctx context.Context, c action.Call) (action.Answer, error) {
	var in liveArgs
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	word, ok := liveWords[in.What]
	if !ok {
		return action.Answer{}, action.NotAllowed("mirror.read has no read %s.", in.What)
	}
	rows, err := word(l, provider.WithUser(ctx), in)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: "Read.", Data: map[string]any{"rows": rows}}, nil
}

func (l *Live) refresh(ctx context.Context, _ action.Call) (action.Answer, error) {
	catalog, _ := l.b.o.Docs.Catalog()
	plan := docs.PlanOf(l.b.o.Settings.Now(), catalog, nil, func(string) bool { return false })
	var r wire.VendorRefresh
	for _, p := range plan.Projects {
		r.Projects = append(r.Projects, p.Ref)
	}
	for _, repo := range plan.Repos {
		r.Repos = append(r.Repos, repo.Path)
	}
	if _, err := l.b.o.Refresh(ctx, r); err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: "Loaded again."}, nil
}

// nonNil keeps an empty list a list on the wire.
func nonNil[T any](s []T) []T { return append([]T{}, s...) }

// loaded finds a loaded item by its id, else by its key.
func (l *Live) loaded(ref string) (Item, Snap, error) {
	projects, err := l.b.Projects()
	if err != nil {
		return Item{}, Snap{}, err
	}
	for _, s := range projects {
		if i, ok := s.item(ref); ok {
			return Item{Project: s.ProjectSnapshot, Item: i}, s, nil
		}
	}
	it, err := l.b.Item(ref)
	if err != nil {
		return Item{}, Snap{}, err
	}
	return it, withCategories(it.Project, l.b.o.Settings.Now()), nil
}

// of gives the loaded project and its tracker.
func (l *Live) of(ctx context.Context, project string) (Snap, provider.Tracker, error) {
	s, err := l.b.Project(project)
	if err != nil {
		return Snap{}, nil, err
	}
	t, err := l.b.Tracker(ctx, s.Summary.Ref.Account)
	return s, t, err
}

func (l *Live) comments(ctx context.Context, in liveArgs) (any, error) {
	it, err := l.b.Item(in.Item)
	if err != nil {
		return nil, err
	}
	t, err := l.b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		return nil, err
	}
	list, err := t.Comments(ctx, it.Ref())
	return nonNil(list), err
}

func (l *Live) timeline(ctx context.Context, in liveArgs) (any, error) {
	it, s, err := l.loaded(in.Item)
	if err != nil {
		return nil, err
	}
	t, err := l.b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return nil, err
	}
	timeline, err := Need[provider.TimelineReader](l.b, t, "timeline")
	if err != nil {
		return nil, err
	}
	present, _ := s.option(it.Item.StatusOptionID)
	all, err := timeline.Timeline(ctx, it.Ref(), s.StatusOptions, present.Name)
	if err != nil {
		return nil, err
	}
	all = nonNil(all)
	slices.SortStableFunc(all, func(a, b provider.ActivityEntry) int { return a.At.Compare(b.At) })
	all = all[max(0, len(all)-historyKept):]
	for n := range all {
		all[n].ProjectKey, all[n].ItemID = s.Summary.Ref.StoreKey(), it.Item.ID
	}
	return all, nil
}

// options gives the labels and the members for the menus of an item. A failed part is empty.
func (l *Live) options(ctx context.Context, in liveArgs) (any, error) {
	out := itemOptions{Labels: []provider.StatusOption{}, Members: []provider.StatusOption{}}
	s, t, err := l.of(ctx, in.Project)
	if err != nil {
		return out, nil
	}
	key, now := s.Summary.Ref.StoreKey(), l.b.o.Now()
	l.mu.Lock()
	kept, ok := l.choices[key]
	l.mu.Unlock()
	if ok && now.Sub(kept.at) < optionsKept {
		return kept.options, nil
	}
	if lm, ok := t.(provider.LabelManager); ok {
		if list, err := lm.Labels(ctx, s.Summary.Ref); err == nil {
			out.Labels = nonNil(list)
		}
	}
	if ml, ok := t.(provider.MemberLister); ok {
		if list, err := ml.Members(ctx); err == nil {
			for _, p := range list {
				out.Members = append(out.Members, provider.StatusOption{ID: p.ID, Name: p.Name})
			}
		}
	}
	slices.SortStableFunc(out.Members, func(a, b provider.StatusOption) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.choices[key] = keptOptions{now, out}
	return out, nil
}

func (l *Live) labels(ctx context.Context, in liveArgs) (any, error) {
	s, t, err := l.of(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	lm, err := Need[provider.LabelManager](l.b, t, "labels")
	if err != nil {
		return nil, err
	}
	list, err := lm.Labels(ctx, s.Summary.Ref)
	return nonNil(list), err
}

// links gives no link for a tracker with no links, and for a failed read.
func (l *Live) links(ctx context.Context, in liveArgs) (any, error) {
	it, s, err := l.loaded(in.Item)
	if err != nil {
		return nil, err
	}
	var urls []string
	if t, err := l.b.Tracker(ctx, s.Summary.Ref.Account); err == nil {
		if lm, ok := t.(provider.LinkManager); ok {
			if list, err := lm.Links(ctx, it.Ref()); err == nil {
				urls = list
			}
		}
	}
	return nonNil(urls), nil
}

// item reads one item from the tracker: a loaded item, or one that is only in the index.
func (l *Live) item(ctx context.Context, in liveArgs) (any, error) {
	it, err := l.b.Item(in.Item)
	ref := it.Ref()
	if err != nil {
		var ok bool
		if ref, ok = l.stub(in.Item); !ok {
			return nil, err
		}
	}
	t, err := l.b.Tracker(ctx, ref.Project.Account)
	if err != nil {
		return nil, err
	}
	return t.Item(ctx, ref)
}

// stub gives the ref of an item past the item limit. The tracker reads it by id.
func (l *Live) stub(key string) (wire.ItemRef, bool) {
	projects, err := l.b.Projects()
	if err != nil {
		return wire.ItemRef{}, false
	}
	for _, s := range projects {
		for _, i := range s.Index {
			if i.Key != "" && strings.EqualFold(i.Key, key) {
				return wire.ItemRef{Project: s.Summary.Ref, ID: i.ID, Key: i.Key, URL: s.Summary.URL}, true
			}
		}
	}
	return wire.ItemRef{}, false
}

func (l *Live) intakeDetail(ctx context.Context, in liveArgs) (any, error) {
	if in.Intake == nil {
		return nil, action.NotAllowed("Give the intake item.")
	}
	s, err := l.b.Project(in.Project)
	if err != nil {
		return nil, err
	}
	t, err := l.b.triager(ctx, s)
	if err != nil {
		return nil, err
	}
	return t.IntakeDetail(ctx, s.Summary.Ref, *in.Intake)
}

// intakeDetails gives the details by work item id. An item that the tracker cannot read is left out.
func (l *Live) intakeDetails(ctx context.Context, in liveArgs) (any, error) {
	s, err := l.b.Project(in.Project)
	if err != nil {
		return nil, err
	}
	if in.IntakeItems == nil {
		return nil, action.NotAllowed("Give the intake items.")
	}
	out := map[string]provider.IntakeDetail{}
	t, err := l.b.triager(ctx, s)
	if err != nil {
		return out, nil
	}
	if listed, err := t.IntakeDetails(ctx, s.Summary.Ref); err == nil {
		maps.Copy(out, listed)
	}
	for _, i := range in.IntakeItems {
		if _, ok := out[i.WorkItemID]; ok {
			continue
		}
		if d, err := t.IntakeDetail(ctx, s.Summary.Ref, i); err == nil {
			out[i.WorkItemID] = d
		}
	}
	return out, nil
}

func (l *Live) intakeKeys(ctx context.Context, in liveArgs) (any, error) {
	s, err := l.b.Project(in.Project)
	if err != nil {
		return nil, err
	}
	t, err := l.b.triager(ctx, s)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	found, err := t.IntakeNumbers(ctx, s.Summary.Ref)
	maps.Copy(out, found)
	return out, err
}

func (l *Live) projectSettings(ctx context.Context, in liveArgs) (any, error) {
	s, t, err := l.of(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	reader, err := Need[provider.SettingsReader](l.b, t, "project settings")
	if err != nil {
		return nil, err
	}
	settings, err := reader.Settings(ctx, s.Summary.Ref)
	if err != nil {
		return nil, err
	}
	editable := []provider.SettingsField{}
	if e, ok := t.(provider.SettingsEditor); ok {
		editable = nonNil(e.EditableSettings())
	}
	return map[string]any{"settings": settings, "editable": editable}, nil
}

// files gives the attachment reader of the project of the ref in the args.
func (l *Live) files(ctx context.Context, in liveArgs) (provider.AttachmentReader, error) {
	if in.Ref == nil {
		return nil, action.NotAllowed("Give the item ref.")
	}
	_, t, err := l.of(ctx, in.Ref.Project.StoreKey())
	if err != nil {
		return nil, err
	}
	return Need[provider.AttachmentReader](l.b, t, "attachments")
}

func (l *Live) attachments(ctx context.Context, in liveArgs) (any, error) {
	files, err := l.files(ctx, in)
	if err != nil {
		return nil, err
	}
	list, err := files.Attachments(ctx, *in.Ref)
	return nonNil(list), err
}

// attachmentLink gives a signed link. It is short, so nothing keeps it.
func (l *Live) attachmentLink(ctx context.Context, in liveArgs) (any, error) {
	files, err := l.files(ctx, in)
	if err != nil {
		return nil, err
	}
	if in.Attachment == nil {
		return nil, action.NotAllowed("Give the file.")
	}
	return files.AttachmentURL(ctx, *in.Ref, *in.Attachment)
}

// resolveImages puts signed download links in the place of the asset ids of the images.
func (l *Live) resolveImages(ctx context.Context, in liveArgs) (any, error) {
	s, t, err := l.of(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	out := in.Markdown
	assets, ok := t.(provider.AssetResolver)
	if !ok {
		return out, nil
	}
	now := l.b.o.Now()
	for _, id := range assets.AssetIDs(in.Markdown) {
		key := s.Summary.Ref.StoreKey() + "/" + id
		l.mu.Lock()
		kept, ok := l.images[key]
		l.mu.Unlock()
		if !ok || now.Sub(kept.at) > imageKept {
			url, err := assets.AssetURL(ctx, id)
			if err != nil {
				continue
			}
			kept = keptImage{now, url}
			l.mu.Lock()
			l.images[key] = kept
			l.mu.Unlock()
		}
		out = strings.ReplaceAll(out, "]("+id+")", "]("+kept.url+")")
	}
	return out, nil
}

// untracked refuses a repo that the daemon does not read.
func untracked(repo string) error { return action.NotAllowed("%s is not a repo of OverSire.", repo) }

func (l *Live) ci(repo, runID string) (provider.CIProvider, wire.RunRef, error) {
	c, ok := l.repos.CI(repo)
	if !ok {
		return nil, wire.RunRef{}, untracked(repo)
	}
	ref := c.RepoRef(repo)
	return c, wire.RunRef{Account: ref.Account, Repo: &ref, ID: runID}, nil
}

func (l *Live) changeFiles(ctx context.Context, in liveArgs) (any, error) {
	h, ok := l.repos.Host(in.Repo)
	if !ok {
		return nil, untracked(in.Repo)
	}
	files, err := Need[provider.ChangeFilesReader](l.b, h, "changed files")
	if err != nil {
		return nil, err
	}
	list, err := files.ChangeFiles(ctx, wire.ChangeRef{Repo: h.RepoRef(in.Repo), Number: in.Number})
	return nonNil(list), err
}

// commitMessage gives an empty text for a failed read.
func (l *Live) commitMessage(ctx context.Context, in liveArgs) (any, error) {
	h, ok := l.repos.Host(in.Repo)
	if !ok {
		return nil, untracked(in.Repo)
	}
	if in.Sha == "" {
		return "", nil
	}
	text, err := h.CommitMessage(ctx, h.RepoRef(in.Repo), in.Sha)
	if err != nil {
		return "", nil
	}
	return text, nil
}

func (l *Live) jobs(ctx context.Context, in liveArgs) (any, error) {
	c, run, err := l.ci(in.Repo, in.RunID)
	if err != nil {
		return nil, err
	}
	list, err := c.Jobs(ctx, run)
	return nonNil(list), err
}

func (l *Live) run(ctx context.Context, in liveArgs) (any, error) {
	c, ref, err := l.ci(in.Repo, in.RunID)
	if err != nil {
		return nil, err
	}
	return c.Run(ctx, ref)
}

// failures gives no failure for a failed read.
func (l *Live) failures(ctx context.Context, in liveArgs) (any, error) {
	c, run, err := l.ci(in.Repo, in.RunID)
	if err != nil {
		return nil, err
	}
	if in.Jobs == nil {
		return nil, action.NotAllowed("Give the jobs.")
	}
	list, err := c.Failures(ctx, run, in.Jobs)
	if err != nil {
		list = nil
	}
	return nonNil(list), nil
}

func (l *Live) jobLog(ctx context.Context, in liveArgs) (any, error) {
	if _, ok := l.repos.CI(in.Repo); !ok {
		return nil, untracked(in.Repo)
	}
	v, err := l.logs.Get(ctx, in.Repo, in.JobID, logLines, false)
	return strings.Join(v.Lines, "\n"), err
}

// groomChanged is the read of an older app. A new app runs groom.last.
func (l *Live) groomChanged(ctx context.Context, in liveArgs) (any, error) {
	return l.changed(ctx, in.Project)
}

// relations gives the relations of the items that have a record, by upper-case key.
func (l *Live) relations(ctx context.Context, in liveArgs) (any, error) {
	if in.Fresh {
		l.rel.Forget(in.Items...)
	}
	if err := l.rel.Load(ctx, in.Items); err != nil {
		return nil, err
	}
	out := map[string][]wire.ItemRelation{}
	for _, k := range in.Items {
		if list, ok := l.rel.Of(k); ok {
			out[strings.ToUpper(k)] = nonNil(list)
		}
	}
	return out, nil
}
