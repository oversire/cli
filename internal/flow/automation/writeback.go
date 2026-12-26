package automation

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

const (
	blockGap  = 2 * time.Minute     // between two writes of the block or the status of one item
	entryLife = 30 * 24 * time.Hour // an entry goes away this long after its item was open
	notedKept = 200
)

// WorkState is what the daemon knows about the work on an item with a session.
type WorkState struct {
	Session *session.DaemonSession
	Runs    []checks.CIRun // the newest of each workflow, newest first
	PRs     []PullRequest
}

// PullRequest is a pull request with its repo.
type PullRequest struct {
	Repo string
	code.ChangeRequest
}

// written is what OverSire wrote to one item. The fields are those of writeback.json of the app.
type written struct {
	Links     []string  `json:"links,omitempty"`
	Label     string    `json:"label,omitempty"`
	Block     string    `json:"block,omitempty"`
	Commented bool      `json:"commented,omitempty"`
	Seen      time.Time `json:"seen,omitzero"` // the last day with the item open
}

// writeBackMemory is writeback.json. The write-back and the session note share it.
type writeBackMemory struct {
	Since  time.Time           `json:"since,omitzero"` // a binding that changed before has no block
	Items  map[string]*written `json:"items"`          // by item key
	Active map[string]string   `json:"active"`         // session id → item key, for each session that works or waits
	Noted  []string            `json:"noted"`          // the sessions that got a summary call
}

func (m *writeBackMemory) item(key string, now time.Time) *written {
	if m.Items[key] == nil {
		m.Items[key] = &written{Seen: now.Truncate(24 * time.Hour)}
	}
	return m.Items[key]
}

// writeBack changes writeback.json, after it took the file of the app.
func (m *Memory) writeBack(now time.Time, change func(*writeBackMemory)) (writeBackMemory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := writeBackMemory{Items: map[string]*written{}, Active: map[string]string{}}
	if err := m.Load("writeback", &v); err != nil {
		return v, err
	}
	err := m.adopt("writeback", "writeback.json", &v, func(data []byte) error {
		var old map[string]written
		if err := json.Unmarshal(data, &old); err != nil {
			return err
		}
		for key, o := range old {
			have := v.item(key, now)
			have.Links = slices.Compact(slices.Sorted(slices.Values(append(have.Links, o.Links...))))
			have.Label, have.Block = cmp.Or(have.Label, o.Label), cmp.Or(have.Block, o.Block)
			have.Commented = have.Commented || o.Commented
		}
		return nil
	})
	if err != nil {
		return v, err
	}
	change(&v)
	return v, m.Save("writeback", v)
}

// SessionsByItem gives for each item key the session that works on it: a session at work, else the latest one.
func SessionsByItem(list []session.DaemonSession) map[string]session.DaemonSession {
	rank := func(s session.DaemonSession) int {
		switch s.State {
		case session.PhaseStarting, session.PhaseWorking, session.PhaseWaiting:
			return 2
		case session.PhaseLimited:
			return 1
		}
		return 0
	}
	out := map[string]session.DaemonSession{}
	for _, s := range list {
		if isAside(s) {
			continue
		}
		keys := session.PlanItems(s)
		if len(keys) == 0 {
			if k, ok := session.ItemOf(s); ok {
				keys = []string{k}
			}
		}
		for _, k := range keys {
			have, ok := out[k]
			if !ok || rank(s) > rank(have) || rank(s) == rank(have) && s.StateSince.After(have.StateSince) {
				out[k] = s
			}
		}
	}
	return out
}

// isAside tells if the session is not the agent that works on its item.
func isAside(s session.DaemonSession) bool {
	return strings.HasPrefix(s.Key, "enhance:") || strings.HasPrefix(s.Key, "refine:")
}

// WriteBack tells the tracker what an agent does: links, a label, the block in the item text and the move to review.
// It adds facts and keeps the text of other people.
type WriteBack struct {
	d        Deps
	work     func() map[string]WorkState // by item key
	bindings *binding.Index
	web      func() string
	wrote    map[string]time.Time // the last write of the block or the status, by item key
}

func NewWriteBack(d Deps, w func() map[string]WorkState, bindings *binding.Index, web func() string) *WriteBack {
	return &WriteBack{d: d, work: w, bindings: bindings, web: web, wrote: map[string]time.Time{}}
}

func (w *WriteBack) Look(ctx context.Context) error {
	now := w.d.Now()
	cfg := w.d.Settings.Now().Agents.WriteBack
	mem, err := w.d.Memory.writeBack(now, func(m *writeBackMemory) {
		if m.Since.IsZero() {
			m.Since = now.Add(-time.Hour)
		}
	})
	if err != nil || !cfg.Enabled {
		return err
	}
	snaps, err := w.d.projects()
	if err != nil {
		return err
	}
	states := w.work()
	var errs []error
	var open []string
	for _, s := range snaps {
		for _, i := range s.Items {
			if s.Closed(i.StatusOptionID) {
				continue
			}
			open = append(open, i.Key)
			st := states[i.Key]
			var bound *binding.WorktreeBinding
			if b, ok := w.bindings.Get(i.Key); ok {
				bound = &b
			}
			if st.Session == nil && bound == nil {
				continue
			}
			if err := w.item(ctx, cfg, s, work.Item{Project: s.ProjectSnapshot, Item: i}, st, bound, mem); err != nil {
				errs = append(errs, fmt.Errorf("Write-back to %s: %w", i.Key, err)) //nolint:staticcheck // a person reads the text
			}
		}
	}
	_, err = w.d.Memory.writeBack(now, func(m *writeBackMemory) {
		for _, key := range open {
			if e := m.Items[key]; e != nil {
				e.Seen = now.Truncate(24 * time.Hour)
			}
		}
		maps.DeleteFunc(m.Items, func(_ string, e *written) bool { return now.Sub(e.Seen) >= entryLife })
	})
	return errors.Join(append(errs, err)...)
}

// want is what the tracker must have of an item. An empty field needs no write.
type want struct {
	links  [][2]string // url and title
	label  string
	block  string
	review *source.StatusOption
}

func (w *WriteBack) want(cfg settings.WriteBackSettings, it work.Item, st WorkState, bound *binding.WorktreeBinding, e *written, since time.Time) want {
	key, last := it.Item.Key, written{}
	if e != nil {
		last = *e
	}
	waited := w.d.Now().Sub(w.wrote[key]) >= blockGap
	var out want
	if st.Session == nil {
		// Only a new or an other folder: the block keeps the lines of a session that ended.
		if cfg.Block && waited {
			out.block = w.folderBlock(key, st, bound, last.Block, since)
		}
		return out
	}
	if cfg.Links {
		out.links = newLinks(st, last.Links)
	}
	if name := sessionLabel(*st.Session); cfg.Labels && name != last.Label {
		out.label = name
	}
	if text := blockText(key, st, bound, w.web()); cfg.Block && waited && text != last.Block {
		out.block = text
	}
	category := w.d.Board.Category(it)
	if cfg.MoveToReview && waited && len(st.PRs) > 0 {
		out.review = w.reviewStatus(it, category)
	}
	return out
}

// folderBlock gives the block when the folder lines are not the lines of last, else "".
func (w *WriteBack) folderBlock(key string, st WorkState, bound *binding.WorktreeBinding, last string, since time.Time) string {
	lines := strings.Join(bindingLines(*bound), "\n")
	if lines != bindingPart(last) && (last != "" || bound.UpdatedAt.After(since)) {
		return blockText(key, st, bound, w.web())
	}
	return ""
}

// reviewStatus gives the review status for an item of the category todo or progress, else nil.
func (w *WriteBack) reviewStatus(it work.Item, c source.StatusCategory) *source.StatusOption {
	if c == source.StatusTodo || c == source.StatusProgress {
		if to, ok := w.d.Board.Named(it, string(source.StatusReview)); ok {
			return &to
		}
	}
	return nil
}

// newLinks gives the url and the title of each link of the work that have does not hold.
func newLinks(st WorkState, have []string) (out [][2]string) {
	for _, p := range st.PRs {
		out = append(out, [2]string{p.URL, fmt.Sprintf("PR %s #%d", p.Repo, p.Number)})
	}
	for _, r := range st.Runs[:min(2, len(st.Runs))] {
		out = append(out, [2]string{r.URL, fmt.Sprintf("CI %s #%d", cmp.Or(r.WorkflowName, r.Name), r.Number)})
	}
	return slices.DeleteFunc(out, func(l [2]string) bool { return slices.Contains(have, l[0]) })
}

func (x want) none() bool {
	return len(x.links) == 0 && x.label == "" && x.block == "" && x.review == nil
}

func (w *WriteBack) item(ctx context.Context, cfg settings.WriteBackSettings, s work.Snap, it work.Item, st WorkState, bound *binding.WorktreeBinding, mem writeBackMemory) error {
	key, ref := it.Item.Key, it.Ref()
	need := w.want(cfg, it, st, bound, mem.Items[key], mem.Since)
	if need.none() || !w.d.Owns() {
		return nil
	}
	t, err := w.d.Board.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return err
	}
	x := &itemWrite{w: w, t: t, it: it}
	x.links, _ = t.(source.LinkManager)
	x.labels, _ = t.(source.LabelManager)
	x.blocks, _ = t.(source.BlockWriter)
	var there []string // the links of the item now
	if x.links != nil && len(need.links) > 0 {
		if there, err = x.links.Links(ctx, ref); err != nil {
			return err
		}
	}
	if mem.Items[key] == nil {
		var from source.LabelManager // nil when the write has no label
		if need.label != "" {
			from = x.labels
		}
		first, err := x.first(ctx, there, from)
		if err != nil {
			return err
		}
		need = w.want(cfg, it, st, bound, first, mem.Since)
	}
	x.apply(ctx, need, there)
	return errors.Join(x.errs...)
}

// itemWrite is one write of the write-back to one item.
type itemWrite struct {
	w      *WriteBack
	t      source.Tracker
	links  source.LinkManager  // nil when the tracker has no links
	labels source.LabelManager // nil when the tracker has no labels
	blocks source.BlockWriter  // nil when the tracker has no block
	it     work.Item
	errs   []error
}

// apply does each write that need holds. there are the links that the item has now.
func (x *itemWrite) apply(ctx context.Context, need want, there []string) {
	if x.links != nil {
		x.addLinks(ctx, there, need.links)
	}
	if x.labels != nil && need.label != "" {
		x.setLabel(ctx, need.label)
	}
	if x.blocks != nil && need.block != "" {
		x.setBlock(ctx, need.block)
	}
	if need.review != nil && x.w.d.Owns() {
		x.moveToReview(ctx, *need.review)
	}
}

// first makes the entry of an item with no write yet: what is there already goes to the memory.
func (x *itemWrite) first(ctx context.Context, links []string, labels source.LabelManager) (*written, error) {
	first := &written{Links: links}
	if labels != nil {
		var err error
		if first.Label, err = sessionLabelOf(ctx, labels, x.it); err != nil {
			return nil, err
		}
	}
	return first, x.remember(func(e *written) { e.Links, e.Label = first.Links, first.Label })
}

// remember changes the entry of the item. A mark goes to the disk before the vendor call.
func (x *itemWrite) remember(change func(*written)) error {
	_, err := x.w.d.Memory.writeBack(x.w.d.Now(), func(m *writeBackMemory) { change(m.item(x.it.Item.Key, x.w.d.Now())) })
	return err
}

// mark keeps the order of each write: mark, write. A clear refusal removes the mark.
func (x *itemWrite) mark(set, unset func(*written), write func() error) {
	if !x.w.d.Owns() {
		return
	}
	if err := x.remember(set); err != nil {
		x.errs = append(x.errs, err)
		return
	}
	if err := write(); err != nil {
		x.errs = append(x.errs, err)
		if refused(err) || errors.Is(err, vendors.ErrDecoding) {
			x.errs = append(x.errs, x.remember(unset))
		}
	}
}

// addLinks adds each link. there are the links that the item has now.
func (x *itemWrite) addLinks(ctx context.Context, there []string, links [][2]string) {
	ref := x.it.Ref()
	for _, l := range links {
		url := l[0]
		add := func() error {
			if slices.Contains(there, url) {
				return nil
			}
			return x.links.AddLink(ctx, ref, url, l[1])
		}
		x.mark(func(e *written) { e.Links = append(e.Links, url) },
			func(e *written) { e.Links = slices.DeleteFunc(e.Links, func(u string) bool { return u == url }) }, add)
	}
}

func (x *itemWrite) setLabel(ctx context.Context, name string) {
	var before string
	x.mark(func(e *written) { before, e.Label = e.Label, name }, func(e *written) { e.Label = before },
		func() error { return setSessionLabel(ctx, x.t, x.labels, x.it, name) })
}

func (x *itemWrite) setBlock(ctx context.Context, text string) {
	x.w.wrote[x.it.Item.Key] = x.w.d.Now()
	var before string
	x.mark(func(e *written) { before, e.Block = e.Block, text }, func(e *written) { e.Block = before },
		func() error {
			_, err := x.blocks.SetBlock(ctx, x.it.Ref(), text)
			return err
		})
}

func (x *itemWrite) moveToReview(ctx context.Context, to source.StatusOption) {
	x.w.wrote[x.it.Item.Key] = x.w.d.Now()
	live, err := x.t.Item(ctx, x.it.Ref())
	switch {
	case err != nil:
		x.errs = append(x.errs, err)
	case live.StatusOptionID == x.it.Item.StatusOptionID: // else the feed is old: the next poll tells the state
		who := event.Actor{Type: event.ActorSystem, Name: "write-back", Via: "daemon"}
		why := source.Cause{Reason: "pull-request", Text: "a pull request is open"}
		x.errs = append(x.errs, x.w.d.Board.SetStatusFor(ctx, who, x.it, to, false, why))
	}
}

var sessionLabels = map[session.SessionPhase]struct{ name, color string }{ //nolint:gochecknoglobals // a fixed table
	session.PhaseStarting: {"session:working", "#56B4E9"},
	session.PhaseWorking:  {"session:working", "#56B4E9"},
	session.PhaseWaiting:  {"session:needs-input", "#E69F00"},
	session.PhaseDone:     {"session:done", "#009E73"},
	session.PhaseLimited:  {"session:limited", "#CC79A7"},
}

// phase is the state of a session. A question in a turn is a wait.
func phase(s session.DaemonSession) session.SessionPhase {
	if s.State == session.PhaseWorking && s.Reason == session.ReasonQuestion {
		return session.PhaseWaiting
	}
	return s.State
}

// sessionLabel is "" for a failed session.
func sessionLabel(s session.DaemonSession) string { return sessionLabels[phase(s)].name }

// ownLabel tells if OverSire made a label of this name.
func ownLabel(name string) bool {
	return strings.HasPrefix(name, "session:") || strings.HasPrefix(name, "agent:")
}

// sessionLabelOf gives the session label that the item has now, or "".
func sessionLabelOf(ctx context.Context, lm source.LabelManager, it work.Item) (string, error) {
	all, err := lm.Labels(ctx, it.Project.Summary.Ref)
	if err != nil {
		return "", err
	}
	ids, err := lm.ItemLabelIDs(ctx, it.Ref())
	for _, l := range all {
		if strings.HasPrefix(l.Name, "session:") && slices.Contains(ids, l.ID) {
			return l.Name, err
		}
	}
	return "", err
}

// setSessionLabel keeps the labels of other people. It removes only the other labels of OverSire.
func setSessionLabel(ctx context.Context, t source.Tracker, lm source.LabelManager, it work.Item, name string) error {
	all, err := lm.Labels(ctx, it.Project.Summary.Ref)
	if err != nil {
		return err
	}
	ids, mine := map[string]string{}, []string{}
	for _, l := range all {
		if ownLabel(l.Name) {
			ids[l.Name], mine = l.ID, append(mine, l.ID)
		}
	}
	if ids[name] == "" {
		color := "#9CA3AF"
		for _, l := range sessionLabels {
			if l.name == name {
				color = l.color
			}
		}
		if ids[name], err = lm.CreateLabel(ctx, it.Project.Summary.Ref, name, color); err != nil {
			return err
		}
	}
	now, err := lm.ItemLabelIDs(ctx, it.Ref())
	if err != nil {
		return err
	}
	next := slices.DeleteFunc(slices.Clone(now), func(id string) bool { return slices.Contains(mine, id) })
	next = append(next, ids[name])
	if slices.Equal(slices.Sorted(slices.Values(now)), slices.Sorted(slices.Values(next))) {
		return nil
	}
	return t.Update(ctx, it.Ref(), source.ItemPatch{Labels: next})
}

// blockText is the Markdown of the block of an item.
func blockText(key string, st WorkState, bound *binding.WorktreeBinding, web string) string {
	var lines []string
	if s := st.Session; s != nil {
		lines = append(lines, "- Session: "+sessionWords(*s))
	}
	if bound != nil {
		lines = append(lines, bindingLines(*bound)...)
	} else if s := st.Session; s != nil && s.Branch != "" {
		lines = append(lines, "- Branch: `"+s.Branch+"`")
	}
	for _, r := range st.Runs[:min(3, len(st.Runs))] {
		lines = append(lines, fmt.Sprintf("- CI: [%s #%d](%s) %s", cmp.Or(r.WorkflowName, r.Name), r.Number, r.URL, runWord(r)))
	}
	for _, p := range st.PRs[:min(2, len(st.PRs))] {
		state := strings.ToLower(p.State)
		if p.IsDraft {
			state = "draft"
		}
		lines = append(lines, fmt.Sprintf("- PR: [%s #%d](%s) %s", p.Repo, p.Number, p.URL, state))
	}
	lines = append(lines, "- Open in OverSire: oversire://item/"+key)
	if web != "" {
		lines = append(lines, "- Open (web): "+strings.TrimRight(web, "/")+"/go/item/"+key)
	}
	return strings.Join(lines, "\n")
}

func bindingLines(b binding.WorktreeBinding) []string {
	lines := []string{fmt.Sprintf("- Worktree: `%s` on %s", b.Group, b.Machine)}
	if b.Branch != "" {
		lines = append(lines, "- Branch: `"+b.Branch+"`")
	}
	if b.Parent != "" {
		lines = append(lines, "- Review in: "+b.Parent)
	}
	return lines
}

// bindingPart gives the lines of a binding in a block text.
func bindingPart(block string) string {
	_, rest, ok := strings.Cut(block, "- Worktree: ")
	if !ok {
		return ""
	}
	lines := []string{}
	for i, line := range strings.Split("- Worktree: "+rest, "\n") {
		if i > 0 && !strings.HasPrefix(line, "- Branch: ") && !strings.HasPrefix(line, "- Review in: ") {
			break
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func sessionWords(s session.DaemonSession) string {
	switch phase(s) {
	case session.PhaseStarting:
		return "Starting…"
	case session.PhaseWorking:
		return "Working since " + s.StateSince.Local().Format("2006-01-02 15:04")
	case session.PhaseWaiting:
		return "Needs input"
	case session.PhaseDone:
		return "Session done"
	case session.PhaseLimited:
		l := s.Limit
		if l == nil || l.ResetsAt == nil {
			return "Limited · reset time unknown"
		}
		text := "Limited · resets " + l.ResetsAt.Local().Format("15:04")
		if l.Resume == session.LimitPlanned && l.ResumeAt != nil {
			text += " · resumes " + l.ResumeAt.Local().Format("15:04")
		}
		return text
	}
	return "Not started"
}

func runWord(r checks.CIRun) string {
	switch r.Status {
	case "in_progress":
		return "running"
	case "queued", "waiting", "pending", "requested":
		return "queued"
	}
	switch r.Conclusion {
	case "success":
		return "passed"
	case "failure", "timed_out", "startup_failure":
		return "failed"
	case "neutral":
		return "skipped"
	}
	return cmp.Or(r.Conclusion, "done")
}
