// Package notices makes the notices of the home daemon, sends each one to one screen and runs their buttons
// (OVERSIRE-1323).
package notices

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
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
	Needs     func(ctx context.Context) wire.NeedsList
	Questions func(ctx context.Context) []wire.QuestionRow
	Item      func(key string) (Item, bool)
	Problems  func() []wire.Problem
	Joins     func() []fleet.Pending
	Runs      func(ctx context.Context) []wire.VerifyRun // queued and running
	State     func() wire.StateOwner                     // who has the state of the automatic work
	Flaky     func(repo, run string) bool                // the daemon runs the failed run again
}

const (
	fresh     = 10 * time.Minute // an older cause gives no notice, and an older notice goes to no new screen
	keepFor   = 24 * time.Hour   // a notice of an event closes after this time
	everyTick = 30 * time.Second
	debounce  = time.Second
)

// notice is one open notice.
type notice struct {
	wire.Notice
	buttons []Button
	source  string // the state that keeps it open: need, problem, join, stall, queue or state. Empty: an event.
	row     string // the needs row
	sent    uint64 // the screen that got it, or 0
	hold    bool   // a state that only keeps an open notice, and opens none
}

func (n *notice) view(c notify.Viewer) wire.Notice {
	out := n.Notice
	out.Buttons = View(c, n.ID, n.buttons)
	return out
}

// Desk keeps the open notices.
type Desk struct {
	s    Sources
	srv  Server
	now  func() time.Time
	log  *slog.Logger
	wake chan struct{}

	mu      sync.Mutex
	open    map[string]*notice
	rows    map[string]string    // needs key: the row id that the desk saw
	held    map[string][]Button  // the buttons of the popover rows
	changes map[string]*itemDiff // item key: the changes of the last 2 minutes
	events  []wire.Event
	known   map[string]bool // the ids of the states that hold now, also of a closed notice
	read    bool            // the desk read the states one time
	after   []func(context.Context, wire.NeedsList)
}

func NewDesk(s Sources, srv Server, now func() time.Time) *Desk {
	return &Desk{s: s, srv: srv, now: now, log: slog.Default(), wake: make(chan struct{}, 1), open: map[string]*notice{},
		rows: map[string]string{}, held: map[string][]Button{}, changes: map[string]*itemDiff{}, known: map[string]bool{}}
}

// After adds fn, which runs after each step with the rows that wait. Call it before Run.
func (d *Desk) After(fn func(context.Context, wire.NeedsList)) { d.after = append(d.after, fn) }

// Events takes new event rows (events.Store.Subscribe). It does not block.
func (d *Desk) Events(rows []wire.Event) {
	d.mu.Lock()
	d.events = append(d.events, rows...)
	d.mu.Unlock()
	d.Wake()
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
	if !d.s.Home() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.drop(slices.Collect(maps.Keys(d.open))...)
		d.events, d.rows, d.known, d.read = nil, map[string]string{}, map[string]bool{}, false
		return
	}
	list := d.s.Needs(ctx)
	var questions []wire.QuestionRow
	if slices.ContainsFunc(list.Rows, func(r wire.NeedsRow) bool { return r.Kind == wire.NeedsQuestion || r.Kind == wire.NeedsPermission }) {
		questions = d.s.Questions(ctx)
	}
	states := d.states(ctx)

	d.mu.Lock()
	events := d.events
	d.events = nil
	d.needs(list, questions)
	d.facts(events, list)
	d.keep(states)
	d.expire()
	d.read = true
	d.mu.Unlock()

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
		n.Level, n.Sound = wire.NoticePassive, false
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
		d.srv.SendScreen(n.sent, wire.NoticeRemovedFrame{Type: wire.FrameNoticeRemoved, IDs: []string{n.ID}})
	}
	if d.srv.SendScreen(to.ID, wire.NoticeFrame{Type: wire.FrameNotice, Notice: n.view(to.Viewer)}) {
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
		d.srv.SendScreen(screen, wire.NoticeRemovedFrame{Type: wire.FrameNoticeRemoved, IDs: gone})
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

// refused is a press that the daemon does not run.
type refused struct {
	status int
	msg    string
}

func (e *refused) Error() string { return e.msg }

// Press runs one button of a notice or of a popover row for the person by.
func (d *Desk) Press(ctx context.Context, by notify.Viewer, run Run, id string, p wire.NoticePress) error {
	d.mu.Lock()
	var buttons []Button
	n := d.open[id]
	if n != nil {
		buttons = slices.Clone(n.buttons)
	}
	buttons = append(buttons, d.held[id]...)
	d.mu.Unlock()
	if len(buttons) == 0 {
		return &refused{http.StatusConflict, "This notice is closed."}
	}
	i := slices.IndexFunc(buttons, func(b Button) bool { return b.ID == p.Button && b.Run != nil })
	if i < 0 {
		return &refused{http.StatusBadRequest, "This notice has no such button."}
	}
	b := buttons[i]
	switch {
	case by.ReadOnly && !b.Answers:
		return &refused{http.StatusForbidden, "This browser can only read and answer."}
	case b.Input != "" && strings.TrimSpace(p.Text) == "":
		return &refused{http.StatusBadRequest, "Write a text."}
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
func (d *Desk) Page(c notify.Viewer) wire.NoticesPage {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := wire.NoticesPage{Notices: []wire.Notice{}}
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
	n := &notice{Notice: wire.Notice{ID: "test", Title: "OverSire test notice", Body: "Notices work on this screen.",
		Level: wire.NoticeActive, Route: "settings"}}
	d.put(n)
	return n.sent != 0
}

// Routes gives the notice routes. do runs a request of this daemon, and wrap sends the call of a member to the home.
func (d *Desk) Routes(do func(ctx context.Context, by server.Caller, method, path string, body []byte) (int, []byte),
	wrap func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	press := func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get(server.AgentHeader)) != "" {
			server.WriteError(w, http.StatusForbidden, "A person presses a notice button.")
			return
		}
		var p wire.NoticePress
		if !server.Decode(w, r, 64<<10, "notice: ", &p) {
			return
		}
		by, _ := server.CallerFrom(r.Context())
		run := func(ctx context.Context, method, path string, body []byte) error {
			status, out := do(ctx, by, method, path, body)
			if status < http.StatusMultipleChoices {
				return nil
			}
			var e struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(out, &e)
			return &refused{status, cmp.Or(e.Error, http.StatusText(status))}
		}
		if err := d.Press(r.Context(), by.Viewer(), run, r.PathValue("id"), p); err != nil {
			status := http.StatusInternalServerError
			if e, ok := err.(*refused); ok {
				status = e.status
			}
			server.WriteError(w, status, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	return []server.Route{
		{Pattern: "GET /v1/notices", Access: server.Member, Handle: wrap(func(w http.ResponseWriter, r *http.Request) {
			c, _ := server.CallerFrom(r.Context())
			server.WriteJSON(w, http.StatusOK, d.Page(c.Viewer()))
		})},
		{Pattern: "POST /v1/notices/{id}/press", Access: server.Member,
			Handle: wrap(server.RefuseDaemonUnlessForwarded("A daemon does not press a notice button.", press))},
		{Pattern: "POST /v1/notices/test", Access: server.Member, Handle: wrap(func(w http.ResponseWriter, r *http.Request) {
			if !d.Test() {
				server.WriteError(w, http.StatusServiceUnavailable, "No client can show a notice now. `oversire notice ls` shows the notice.")
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})},
	}
}
