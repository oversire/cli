package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

// fakeGH answers "gh api -i -X <method> <path>". The file "ended" ends the run.
const fakeGH = `#!/bin/sh
dir=$(dirname "$0")
ok() { printf 'HTTP/2.0 200 OK\r\nContent-Type: application/json\r\n\r\n%s' "$1"; exit 0; }
status=in_progress conclusion= updated=$(cat "$dir/started")
[ -f "$dir/ended" ] && status=completed conclusion=success updated=$(cat "$dir/ended")
run='{"id":1,"name":"test","display_title":"test","status":"'$status'","conclusion":"'$conclusion'","head_sha":"9d1e07a2c4b85f10e3a6d7b9c1f2e4a8b0d3c5e7","head_branch":"main","event":"push","run_number":1,"run_attempt":1,"created_at":"'$(cat "$dir/started")'","run_started_at":"'$(cat "$dir/started")'","updated_at":"'$updated'"}'
case "$5" in
user) ok '{"id":1,"login":"ada","name":"Ada"}' ;;
repos/o/r/actions/runs/1/jobs*) ok '{"total_count":1,"jobs":[{"id":7,"name":"go test","status":"'$status'","conclusion":"'$conclusion'","steps":[]}]}' ;;
repos/o/r/actions/runs/1*) ok "$run" ;;
repos/o/r/actions/runs*) ok '{"total_count":1,"workflow_runs":['"$run"']}' ;;
repos/o/r/commits/*/check-runs*) ok '{"total_count":1,"check_runs":[{"id":3,"name":"lint","status":"completed","conclusion":"success","head_sha":"9d1e07a2c4b85f10e3a6d7b9c1f2e4a8b0d3c5e7","app":{"slug":"lint-app","name":"Lint"}}]}' ;;
repos/o/r/commits/*/status) ok '{"total_count":0,"statuses":[]}' ;;
graphql) ok '{"data":{"repository":{"pullRequests":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}}' ;;
*) echo "$*" >>"$dir/unknown"; ok '[]' ;;
esac
`

// The daemon reads with a real handler, mirror, keepers and CI index. Only gh is a fake.
func TestVendorDataEndToEnd(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("builds and runs the daemon")
	}
	dir, err := os.MkdirTemp("", "vendor-data")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin := filepath.Join(dir, "oversire")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	now := func() []byte { return []byte(time.Now().UTC().Format(time.RFC3339)) }
	for name, data := range map[string][]byte{
		"config.json": fmt.Appendf(nil, `{"roles":["serve"],"serve":{"port":%d,"tailscale":false}}`, port),
		"gh":          []byte(fakeGH),
		"started":     now(),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	logs := &bytes.Buffer{}
	cmd := exec.CommandContext(ctx, bin, "daemon", "run")
	cmd.Env = append(os.Environ(), "OVERSIRE_DAEMON_HOME="+dir, "HOME="+dir, "USERPROFILE="+dir, "SHELL=",
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			unknown, _ := os.ReadFile(filepath.Join(dir, "unknown"))
			t.Logf("unknown gh calls:\n%s\nlog:\n%s", unknown, logs)
		}
	})

	call := func(method, path string, body, out any) (int, string) {
		var in io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			in = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), in)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if out != nil && resp.StatusCode == 200 {
			if err := json.Unmarshal(data, out); err != nil {
				t.Fatal(path, err, string(data))
			}
		}
		return resp.StatusCode, string(data)
	}
	must := func(method, path string, body, out any) string {
		t.Helper()
		code, text := call(method, path, body, out)
		if code != 200 {
			t.Fatal(method, path, code, text)
		}
		return text
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(25 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no " + what)
			}
		}
	}
	until("daemon", func() bool { code, _ := call("GET", "/v1/whoami", nil, nil); return code == 200 })

	account := func(vendor string) wire.VendorAccountSecret {
		return wire.VendorAccountSecret{Account: wire.AccountID{Provider: vendor, ID: "o"}, Values: map[string]string{"owner": "o"}}
	}
	must("PUT", "/v1/vendor-accounts", wire.VendorAccountsSync{Accounts: []wire.VendorAccountSecret{account("github"), account("github-actions")}}, nil)
	lease := func(query string) {
		must("POST", "/v1/leases/automations"+query, wire.LeaseRequest{Holder: "app-1", HolderName: "mbp", TTLSeconds: 600}, nil)
	}
	var head wire.MirrorHead
	put := func(docs ...wire.MirrorDoc) (res wire.MirrorPutResult) {
		must("GET", "/v1/mirror", nil, &head)
		must("PUT", "/v1/mirror/docs", wire.MirrorPut{Epoch: head.Epoch, Source: "app-1", SourceName: "mbp", Docs: docs}, &res)
		return res
	}
	doc := func(kind wire.MirrorKind, id, body string) wire.MirrorDoc {
		return wire.MirrorDoc{Kind: kind, ID: id, V: 1, At: time.Now().UTC(), Body: json.RawMessage(body)}
	}
	lease("?reads=daemon")
	put(doc(wire.MirrorSettings, "home", `{"repos":["o/r"]}`), doc(wire.MirrorCatalog, "home", `{}`))

	var state wire.VendorDataState
	until("poller", func() bool { must("GET", "/v1/vendor-data", nil, &state); return state.Polling })
	docsNow := func() string { return must("GET", "/v1/mirror/docs?with=ci&limit=1000", nil, nil) }
	until("ready feed", func() bool { must("GET", "/v1/mirror", nil, &head); return head.Ready })
	until("run in ci status", func() bool {
		_, text := call("GET", "/v1/ci/status?repo=o/r&ref=main", nil, nil)
		return strings.Contains(text, `"running"`)
	})

	waited := make(chan wire.CIRollup, 1)
	go func() {
		var roll wire.CIRollup
		for !roll.Done {
			if code, _ := call("GET", "/v1/ci/wait?repo=o/r&ref=main&timeout=60&since="+roll.Rev, nil, &roll); code != 200 {
				break
			}
		}
		waited <- roll
	}()
	if err := os.WriteFile(filepath.Join(dir, "ended"), now(), 0o600); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	must("POST", "/v1/vendor-data/refresh", wire.VendorRefresh{Repos: []string{"o/r"}, Wait: 10}, nil)
	select {
	case roll := <-waited:
		if roll.State != wire.CISuccess || time.Since(began) > 20*time.Second {
			t.Fatal(roll.State, time.Since(began))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("ci wait did not end")
	}
	for _, kind := range []string{`"kind":"runs"`, `"kind":"ciState"`, `"kind":"ciJobs"`, `"kind":"ciChecks"`} {
		until(kind, func() bool { return strings.Contains(docsNow(), kind) })
	}
	until("event row", func() bool { return strings.Contains(must("GET", "/v1/events/rows", nil, nil), "gha:1:1:completed") })

	// An old app comes back: the mirror takes its docs and no doc of the daemon comes after them.
	lease("")
	until("app reader", func() bool {
		must("GET", "/v1/vendor-data", nil, &state)
		return state.Reader == "app" && !state.Polling
	})
	if res := put(doc(wire.MirrorRuns, "o/r", `{"runs":[]}`)); res.Applied != 1 {
		t.Fatalf("%+v", res)
	}
	must("GET", "/v1/mirror", nil, &head)
	was := head.Head
	time.Sleep(time.Second)
	if must("GET", "/v1/mirror", nil, &head); head.Head != was {
		t.Fatal("a doc came after the docs of the app", was, head.Head)
	}
	// The old app writes its settings, quits and gives its state: the daemon writes the settings doc with its values.
	put(doc(wire.MirrorSettings, "home", `{"repos":["o/r"],"runsPerRepo":25}`))
	if code, text := call("DELETE", "/v1/leases/automations?holder=app-1", nil, nil); code != http.StatusNoContent {
		t.Fatal(code, text)
	}
	must("POST", "/v1/state-owner", nil, nil)
	until("settings doc of the daemon", func() bool {
		text := docsNow()
		return strings.Contains(text, `"hashes"`) && strings.Contains(text, `"runsPerRepo":25`)
	})
}
