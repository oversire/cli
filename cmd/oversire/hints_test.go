package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/server/servertest"
)

// The hints use the sign-in of the account first, then the pairing of the config.
func TestHintsAccountBeforePairing(t *testing.T) {
	hits := make(chan string, 100)
	hit := func(name string) {
		select {
		case hits <- name:
		default:
		}
	}
	// The account hub is https, so a plain listener sees each dial.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			hit("account")
			conn.Close()
		}
	}()
	pairing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit("pairing")
		http.NotFound(w, r)
	}))
	t.Cleanup(pairing.Close)
	o, _ := testOptions(t, "")
	if err := o.Paths.SaveConfig(config.Config{Hub: pairing.URL, Device: "P"}); err != nil {
		t.Fatal(err)
	}
	if err := o.Secrets.Set(context.Background(), "P", "pairing-token"); err != nil {
		t.Fatal(err)
	}
	account := servertest.Account(t, hub.Caller{HTTP: http.DefaultClient}, "https://"+ln.Addr().String())
	hints := &homeHints{creds: hubCredentials{o.Paths, o.Secrets}, log: o.Log, account: account, home: func() bool { return true }, changed: func() {}, kick: make(chan struct{}, 1)}
	account.Watch(hints.restart)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = hints.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	next := func() string {
		select {
		case name := <-hits:
			return name
		case <-time.After(5 * time.Second):
			return "nothing"
		}
	}
	if got := next(); got != "account" {
		t.Fatal(got)
	}
	if err := account.Logout(context.Background(), event.Actor{Type: event.ActorHuman, Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	got := next()
	for got == "account" {
		got = next()
	}
	if got != "pairing" {
		t.Fatal(got)
	}
}

// The daemon with a sign-in syncs only while it owns the automatic work, and it reads before its jobs start.
func TestCloudStateSync(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("builds and runs the daemon")
	}
	dir, err := os.MkdirTemp("", "cloud-sync")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	data := filepath.Join(dir, "data")

	// The fake cloud: a real store, and the socket of the hints.
	log := fleettest.Records(t, t.TempDir(), webserver.RecordShapes(), time.Now)
	var mu sync.Mutex
	var calls []string
	var sock *websocket.Conn
	held := make(chan struct{}) // the first read waits for it
	mux := http.NewServeMux()
	for _, r := range webserver.StoreRoutes(log, cloudHome{}) {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			mu.Lock()
			calls = append(calls, req.Method)
			first := len(calls) == 1
			mu.Unlock()
			if first {
				<-held
			}
			r.Handle(w, req)
		})
	}
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"hooks":[]}`) })
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"events":[],"next":0,"head":0}`) })
	mux.HandleFunc("GET /v1/connect", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		mu.Lock()
		sock = c
		mu.Unlock()
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				return
			}
		}
	})
	cloud := httptest.NewServer(mux)
	t.Cleanup(cloud.Close)
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	storeCalls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	// An app used this home before and quit, so the daemon has no mark. The sign-in is there.
	leases, _ := json.Marshal(map[string]fleet.Lease{"automations": {Name: "automations", Holder: "app-1", HolderName: "mbp", Epoch: 1,
		Until: time.Now().Add(-time.Hour).UTC()}})
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"config.json":      fmt.Sprintf(`{"roles":["serve"],"serve":{"port":%d,"tailscale":false}}`, port),
		"data/leases.json": string(leases),
		"data/cloud.json":  `{"v":1,"hub":"` + cloud.URL + `","device":"A","on":true}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	vault := secret.NewKeychain(nil, "", "oversire.cloud", filepath.Join(data, "cloud-secrets"), func(string) (string, error) { return "", exec.ErrNotFound })
	if err := vault.Set(context.Background(), "A", "account-token"); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(dir, "oversire")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	logs := &bytes.Buffer{}
	cmd := exec.CommandContext(ctx, bin, "daemon", "run")
	cmd.Env = append(os.Environ(), "OVERSIRE_DAEMON_HOME="+dir, "HOME="+dir, "USERPROFILE="+dir, "SHELL=")
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("cloud calls %v\nlog:\n%s", storeCalls(), logs)
		}
	})
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	call := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(25 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no " + what)
			}
		}
	}
	pin := func(id string) fleet.StoreOp {
		return fleet.StoreOp{Schema: fleet.StoreSchema, Collection: "pins", ID: id, Op: fleet.StorePut, Device: "mba",
			HLC: fmt.Sprintf("%015d-000000-mba", time.Now().UnixMilli()), Record: json.RawMessage(`{}`)}
	}
	inCloud := func(id string) bool { _, ok, _ := log.Record("pins", id); return ok }
	homeWrites := func(id string) {
		body, _ := json.Marshal(fleet.StoreOps{Ops: []fleet.StoreOp{pin(id)}})
		if code, text := call("POST", "/v1/store/ops", string(body)); code != http.StatusOK {
			t.Fatal(code, text)
		}
	}
	atHome := func(id string) bool {
		_, text := call("GET", "/v1/store/ops", "")
		return strings.Contains(text, `"id":"`+id+`"`)
	}
	var telemetry *corestore.DB // the daemon makes the file at its start
	catalogDoc := func() bool {
		var doc json.RawMessage
		ok, err := telemetry.Docs("code.catalog").Get(context.Background(), "home", &doc)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	until("daemon", func() bool { code, _ := call("GET", "/v1/whoami", ""); return code == http.StatusOK })
	telemetry, err = corestore.Open(context.Background(), filepath.Join(data, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Close() })
	until("socket of the hints", func() bool { mu.Lock(); defer mu.Unlock(); return sock != nil })
	time.Sleep(cloudSoonAndMore)
	if got := storeCalls(); len(got) != 0 {
		t.Fatal("no mark, so no call", got)
	}

	if _, err := log.Apply([]fleet.StoreOp{pin("old-app")}); err != nil {
		t.Fatal(err)
	}
	if code, text := call("POST", "/v1/state-owner", ""); code != http.StatusOK {
		t.Fatal(code, text)
	}
	until("read of the cloud", func() bool { return len(storeCalls()) == 1 })
	time.Sleep(time.Second)
	if catalogDoc() {
		t.Fatal("a job ran before the read ended")
	}
	release()
	until("catalog of the job", catalogDoc)
	until("record of the cloud at home", func() bool { return atHome("old-app") })
	homeWrites("from-home")
	until("record of the home in the cloud", func() bool { return inCloud("from-home") })
	// The frame of the socket starts a read. The next round by time comes much later.
	if _, err := log.Apply([]fleet.StoreOp{pin("poked")}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	conn := sock
	mu.Unlock()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"store","head":3}`)); err != nil {
		t.Fatal(err)
	}
	until("record after the frame", func() bool { return atHome("poked") })
	o, out := testOptions(t, "")
	c := cli.New(o)
	if err := o.Paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
	until("status", func() bool {
		out.Reset()
		return c.Dispatch(context.Background(), []string{"cloud", "status"}) == nil && strings.Contains(out.String(), "State sync: up to date.")
	})

	time.Sleep(cloudSoonAndMore) // the rounds of the last writes end
	if code, text := call("POST", "/v1/leases/automations", `{"holder":"app-1","holderName":"mbp","ttlSeconds":600}`); code != http.StatusOK {
		t.Fatal(code, text)
	}
	before := len(storeCalls())
	homeWrites("after-app")
	time.Sleep(cloudSoonAndMore)
	if got := len(storeCalls()); got != before || inCloud("after-app") {
		t.Fatal("an app has the lease, so no call", before, got)
	}
}

// cloudHome is the group of the fake cloud: it serves the store.
type cloudHome struct{}

// cloudSoonAndMore is longer than the wait from a change to its round.
const cloudSoonAndMore = 3 * time.Second

func (cloudHome) Snapshot() (fleet.Group, bool) { return fleet.Group{Home: "cloud"}, true }

func (cloudHome) Self() fleet.GroupMember { return fleet.GroupMember{Machine: "cloud"} }
