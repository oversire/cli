// Package notices makes the notices of the home daemon, sends each one to one screen and runs their buttons
// (OVERSIRE-1323).
package notices

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/notify/problems"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
)

// Server gives the desk the clients of the daemon.
type Server interface {
	Screens() []notify.Screen
	SendScreen(id uint64, msg any) bool
}

// Run runs the call of a button as the person who pressed it. Its error goes to the caller as it is.
type Run func(ctx context.Context, method, path string, body []byte) error

// Item is what a notice tells about an item.
type Item struct {
	Title, Project string // Project is the name of the project
	Me             string // the user of the tracker
	Mine, Assigned bool
	Changes        bool                     // a pull request of the item is open
	Startable      bool                     // the item has a plan, and its project has a folder
	Done           func(status string) bool // the status with this name closes the item
}

// Sources are the reads of the desk. Each one is on this machine.
type Sources struct {
	Home      func() bool
	Settings  func() settings.Settings
	Needs     func(ctx context.Context) work.NeedsList
	Questions func(ctx context.Context) []session.QuestionRow
	Item      func(key string) (Item, bool)
	Problems  func() []problems.Problem
	Joins     func() []fleet.Pending
	Runs      func(ctx context.Context) []checks.VerifyRun      // queued and running
	State     func() fleet.StateOwner                           // who has the state of the automatic work
	Flaky     func(repo, run string) bool                       // the daemon runs the failed run again
	Log       *event.Log                                        // the event rows
	Sessions  func(ctx context.Context) []session.DaemonSession // of all machines
	Run       func(repo, run string) (checks.CIRun, bool)       // the stored run
	// FailLine gives the first error line of a failed run, or "".
	FailLine func(ctx context.Context, repo, run string) string
	// SessionName gives the title of the terminal of a session, or the first line of its prompt.
	SessionName func(ctx context.Context, s session.DaemonSession) string
}

const (
	fresh     = 10 * time.Minute // an older cause gives no notice, and an older notice goes to no new screen
	keepFor   = 24 * time.Hour   // a notice of an event closes after this time
	everyTick = 30 * time.Second
	debounce  = time.Second
	settle    = time.Minute     // a finish waits this long for more work of its agent
	longTurn  = 5 * time.Minute // a shorter turn ends with no notice
	readWait  = 5 * time.Second // the limit of the reads for the texts of one step
	// The cursors of the desk in the event log. They must not change.
	cursor       = "notify.notices"
	finishCursor = "notify.finishes"
)

// notice is one open notice.
type notice struct {
	Notice
	buttons []Button
	source  string // the state that keeps it open: need, problem, join, stall, queue or state. Empty: an event.
	sent    uint64 // the screen that got it, or 0
	hold    bool   // a state that only keeps an open notice, and opens none
}

func (n *notice) view(c notify.Viewer) Notice {
	out := n.Notice
	out.Buttons = View(c, n.ID, n.buttons)
	return out
}

// Desk keeps the open notices.
type Desk struct {
	s    Sources
	srv  Server
	now  func() time.Time
	wake chan struct{}

	mu      sync.Mutex
	open    map[string]*notice
	rows    map[string]string    // needs subject: the row id that the desk saw
	held    map[string][]Button  // the buttons of the popover rows
	changes map[string]*itemDiff // item key: the changes of the last 2 minutes
	known   map[string]bool      // the ids of the states that hold now, also of a closed notice
	read    bool                 // the desk read the states one time
	after   []func(context.Context, work.NeedsList)
	last    map[string]int64 // cursor: the seq of the last row that Step took. The cursor is behind it after a failed write
}

func NewDesk(s Sources, srv Server, now func() time.Time) *Desk {
	return &Desk{s: s, srv: srv, now: now, wake: make(chan struct{}, 1), open: map[string]*notice{},
		rows: map[string]string{}, held: map[string][]Button{}, changes: map[string]*itemDiff{}, known: map[string]bool{}, last: map[string]int64{}}
}

// After adds fn, which runs after each step with the rows that wait. Call it before Run.
func (d *Desk) After(fn func(context.Context, work.NeedsList)) { d.after = append(d.after, fn) }

// Open makes the cursors of a new desk. Call it before the daemon takes rows: an older row gives no notice.
func (d *Desk) Open(ctx context.Context) error {
	for _, name := range []string{cursor, finishCursor} {
		if _, _, err := d.s.Log.Unread(ctx, name, factKinds, d.now(), d.now()); err != nil {
			return err
		}
	}
	return nil
}

// unread gives the rows of the kinds that the desk did not take, that are fresh, and that the log got at until or
// before. taken moves the cursor past them.
func (d *Desk) unread(ctx context.Context, name string, kinds []string, until time.Time) (rows []event.Row, taken func()) {
	warn := func(err error) {
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "notices: the event rows", "err", err)
		}
	}
	rows, done, err := d.s.Log.Unread(ctx, name, kinds, until.Add(-fresh), until)
	if err != nil {
		warn(err)
		return nil, func() {}
	}
	rows = slices.DeleteFunc(rows, func(r event.Row) bool { return r.Seq <= d.last[name] })
	return rows, func() {
		if len(rows) > 0 {
			d.last[name] = rows[len(rows)-1].Seq
		}
		warn(done())
	}
}

// Wake runs a step soon.
func (d *Desk) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run steps after each change and each 30 s, at most one time each second.
func (d *Desk) Run(ctx context.Context) error {
	defer d.s.Log.OnRows(func([]event.Row) { d.Wake() })()
	tick := time.NewTicker(everyTick)
	defer tick.Stop()
	for {
		d.Step(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-d.wake:
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(debounce):
		}
	}
}

// Step reads the sources, and makes and closes the notices. A daemon that is not home has none.
func (d *Desk) Step(ctx context.Context) {
	rows, taken := d.unread(ctx, cursor, factKinds, d.now())
	ends, settled := d.unread(ctx, finishCursor, []string{session.KindTurnEnded}, d.now().Add(-settle))
	if !d.s.Home() {
		// A new home gives no notice of the rows from before.
		taken()
		settled()
		d.mu.Lock()
		defer d.mu.Unlock()
		d.drop(slices.Collect(maps.Keys(d.open))...)
		d.rows, d.known, d.read = map[string]string{}, map[string]bool{}, false
		return
	}
	list := d.s.Needs(ctx)
	var questions []session.QuestionRow
	if slices.ContainsFunc(list.Rows, func(r work.NeedsRow) bool { return r.Kind == work.NeedsQuestion || r.Kind == work.NeedsPermission }) {
		questions = d.s.Questions(ctx)
	}
	states := d.states(ctx)
	var sessions []session.DaemonSession
	if len(ends) > 0 {
		sessions = d.s.Sessions(ctx)
	}
	texts, cancel := context.WithTimeout(ctx, readWait)
	defer cancel()
	finishes := d.finishes(texts, ends, sessions, list)
	lines := d.failLines(texts, rows)

	d.mu.Lock()
	d.needs(list, questions)
	d.facts(rows, list, lines)
	for _, n := range finishes {
		d.put(n)
	}
	d.keep(states)
	d.expire()
	d.read = true
	d.mu.Unlock()
	// After the notices: a stop before this gives the rows again.
	taken()
	settled()

	for _, fn := range d.after {
		fn(ctx, list)
	}
}

// put opens a notice, or replaces the one with the same id, and sends it. The caller holds mu.
func (d *Desk) put(n *notice) {
	set := d.s.Settings()
	if n.At.IsZero() {
		n.At = d.now().UTC()
	}
	if n.Thread == "" {
		n.Thread = "oversire"
	}
	if set.Notices.Quiet.Covers(d.now()) {
		n.Level, n.Sound = NoticePassive, false
	}
	if _, err := fleet.ParseLinkPath(n.Route, ""); err != nil {
		n.Route = "home"
	}
	if !slices.ContainsFunc(n.buttons, func(b Button) bool { return b.Run == nil && b.Route == n.Route }) && len(n.buttons) < 4 {
		n.buttons = append(n.buttons, route("Open", n.Route))
	}
	n.buttons = n.buttons[:min(len(n.buttons), 4)]
	old := d.open[n.ID]
	if old != nil {
		n.sent = old.sent
	}
	d.open[n.ID] = n
	d.send(n)
}

// send gives the notice to the best screen that shows notices. The caller holds mu.
func (d *Desk) send(n *notice) {
	screens := d.srv.Screens()
	i := slices.IndexFunc(screens, func(s notify.Screen) bool { return s.Notices })
	if i < 0 {
		return
	}
	to := screens[i]
	if n.sent != 0 && n.sent != to.ID {
		d.srv.SendScreen(n.sent, NoticeRemovedFrame{Type: FrameNoticeRemoved, IDs: []string{n.ID}})
	}
	if d.srv.SendScreen(to.ID, NoticeFrame{Type: FrameNotice, Notice: n.view(to.Viewer)}) {
		n.sent = to.ID
	}
}

// Screen gives a client that can show notices the fresh ones that nobody got (server.NotifyClients.OnScreen).
func (d *Desk) Screen(s notify.Screen) {
	if !s.Notices {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, n := range d.list() {
		if n.sent == 0 && d.now().Sub(n.At) <= fresh {
			d.send(n)
		}
	}
}

// list gives the open notices, the oldest first. The caller holds mu.
func (d *Desk) list() []*notice {
	return slices.SortedFunc(maps.Values(d.open), func(a, b *notice) int { return cmp.Or(a.At.Compare(b.At), strings.Compare(a.ID, b.ID)) })
}

// drop closes notices and tells the screens that got them. The caller holds mu.
func (d *Desk) drop(ids ...string) {
	bySent := map[uint64][]string{}
	for _, id := range ids {
		if n := d.open[id]; n != nil {
			delete(d.open, id)
			if n.sent != 0 {
				bySent[n.sent] = append(bySent[n.sent], id)
			}
		}
	}
	for screen, gone := range bySent {
		slices.Sort(gone)
		d.srv.SendScreen(screen, NoticeRemovedFrame{Type: FrameNoticeRemoved, IDs: gone})
	}
}

func (d *Desk) expire() {
	for id, n := range d.open {
		if n.source == "" && d.now().Sub(n.At) > keepFor {
			d.drop(id)
		}
	}
	for key, c := range d.changes {
		if d.now().Sub(c.start) > changeWindow {
			delete(d.changes, key)
		}
	}
}

// Keep holds the buttons of the popover rows, by row id, in place of the ones before.
func (d *Desk) Keep(rows map[string][]Button) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.held = rows
}

// ErrReadOnly refuses a button that a "Read and answer" browser cannot press.
var ErrReadOnly = errors.New("This browser can only read and answer.") //nolint:staticcheck // a person reads the text

// Press runs one button of a notice or of a popover row for the person by.
func (d *Desk) Press(ctx context.Context, by notify.Viewer, run Run, id string, p NoticePress) error {
	d.mu.Lock()
	var buttons []Button
	n := d.open[id]
	if n != nil {
		buttons = slices.Clone(n.buttons)
	}
	buttons = append(buttons, d.held[id]...)
	d.mu.Unlock()
	if len(buttons) == 0 {
		return app.Refuse(app.Conflict, "This notice is closed.")
	}
	i := slices.IndexFunc(buttons, func(b Button) bool { return b.ID == p.Button && b.Run != nil })
	if i < 0 {
		return app.Refuse(app.Invalid, "This notice has no such button.")
	}
	b := buttons[i]
	switch {
	case by.ReadOnly && !b.Answers:
		return ErrReadOnly
	case b.Input != "" && strings.TrimSpace(p.Text) == "":
		return app.Refuse(app.Invalid, "Write a text.")
	}
	var body []byte
	if b.Run.Body != nil {
		in := maps.Clone(b.Run.Body)
		if b.Run.TextKey != "" {
			if args, ok := in["args"].(map[string]any); ok {
				args = maps.Clone(args)
				args[b.Run.TextKey], in["args"] = p.Text, args
			} else {
				in[b.Run.TextKey] = p.Text
			}
		}
		body, _ = json.Marshal(in) // the bodies of the desk always marshal
	} else {
		body = []byte("{}")
	}
	if err := run(ctx, b.Run.Method, b.Run.Path, body); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.open[id] == n && n != nil {
		d.drop(id)
	}
	d.Wake()
	return nil
}

// Page gives the open notices with the buttons of the viewer, the newest first.
func (d *Desk) Page(c notify.Viewer) NoticesPage {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := NoticesPage{Notices: []Notice{}}
	for _, n := range slices.Backward(d.list()) {
		out.Notices = append(out.Notices, n.view(c))
	}
	return out
}

// Test makes a test notice. It tells if a screen got it.
func (d *Desk) Test() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.drop("test")
	n := &notice{Notice: Notice{ID: "test", Title: "OverSire test notice", Body: "Notices work on this screen.",
		Level: NoticeActive, Route: "settings"}}
	d.put(n)
	return n.sent != 0
}
