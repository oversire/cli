package verify

import (
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	webserver "github.com/oversire/cli/internal/server"
)

// node is one test daemon: a broker with its ledger, target and routes behind an httptest server.
type node struct {
	name   string
	srv    *lateServer
	group  *fakeGroup
	ledger *Ledger
	b      *Broker
	target *Target
	outbox *Outbox
	rows   *endRows
	take   atomic.Bool
	dir    string
}

// newNode makes a daemon. The group is set up by the caller; it needs the address of each server, so the caller makes the servers first.
func newNode(t *testing.T, name string, srv *lateServer, g *fakeGroup, runner Runner, git Git, clock func() time.Time) *node {
	t.Helper()
	if clock == nil {
		clock = time.Now
	}
	n := &node{name: name, srv: srv, group: g, rows: &endRows{}, dir: t.TempDir()}
	var err error
	if n.ledger, err = OpenLedger(filepath.Join(n.dir, "verify.db"), clock); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.ledger.Close() })
	client := &http.Client{}
	home := testHome(g, srv.URL)
	n.outbox = NewOutbox(n.ledger, home, quiet)
	o := Options{Machine: name, Slots: 2, Timeout: time.Minute, Background: true, EnvNames: func() []string { return []string{"MODE"} },
		TakeRemote: n.take.Load, TmpDir: filepath.Join(n.dir, "tmp")}
	k := NewKeyer(git, nil, filepath.Join(n.dir, "keys"))
	n.b = NewBroker(o, k, n.ledger, NewLogs(filepath.Join(n.dir, "logs"), MaxLog), NewQueue(2), runner, n.rows, nil, clock, quiet,
		home, NewPlacer(g, n.ledger, testPeer{}, clock), n.outbox)
	t.Cleanup(n.b.Close)
	n.target = NewTarget(filepath.Join(n.dir, "target"), n.b, NewGit(), quiet)
	o.Warm = n.target.Warm
	n.b.o.Warm = n.target.Warm
	srv.Mount(n.b.Routes(), n.target.Routes(), NewLedgerRoutes(n.ledger, webserver.NewForward(g, client), func() string { return name }, clock).Routes())
	return n
}

// trio is one home, one member and the member group view of each.
func pair(t *testing.T, runner Runner) (home, member *node) {
	t.Helper()
	hs, ms := newLateServer(t), newLateServer(t)
	hg := &fakeGroup{self: "mbp", home: "mbp"}
	mg := &fakeGroup{self: "mba", home: "mbp", homeBase: hs.URL, homeToken: "tok-mba"}
	hg.addMember("mba", ms.URL)
	mg.addMember("mbp", hs.URL)
	now := time.Now()
	mg.members[0].LastSeen = &now
	home = newNode(t, "mbp", hs, hg, runner, NewGit(), nil)
	member = newNode(t, "mba", ms, mg, runner, NewGit(), nil)
	return home, member
}

func (n *node) request(t *testing.T, dir string, full bool, argv ...string) checks.VerifyRunAnswer {
	t.Helper()
	a, err := n.b.Request(t.Context(), checks.VerifyRequest{Argv: argv, Dir: dir, Env: map[string]string{"PATH": "/usr/bin:/bin"}, Full: full})
	if err != nil {
		t.Fatal(err)
	}
	return a
}
