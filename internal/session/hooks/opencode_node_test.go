package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeExe records each payload that it gets on stdin and answers like the hook command.
const fakeExe = `#!/bin/sh
IN=$(cat)
printf '%s\n' "$IN" >> "$LOG"
case "$IN" in
*slowcmd*) exec sleep 5 ;;
*PreToolUse*"go test"*) printf '%s\n' '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"use verify"}}' ;;
esac
if [ "$FAKE_PARK" = "1" ]; then
  case "$IN" in
  *'"hook_event_name":"PreToolUse"'*) printf '%s\n' '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Parked by pace until 01:23. End your turn with PARKED."}}' ;;
  esac
fi
if [ "$FAKE_LIMITED" = "1" ]; then
  case "$IN" in
  *'"hook_event_name":"StopFailure"'*) printf '%s\n' '{"limited":true}'; exit 0 ;;
  esac
fi
if [ "$FAKE_SESSIONS" ]; then
  case "$IN" in
  *'"hook_event_name":"LimitPending"'*) printf '{"sessions":[%s]}\n' "$FAKE_SESSIONS"; exit 0 ;;
  esac
fi
if [ "$FAKE_FEEDBACK" = "1" ] && [ ! -f "$LOG.fb" ]; then
  case "$IN" in
  *'"hook_event_name":"FeedbackPending"'*)
    touch "$LOG.fb"
    printf '%s\n' '{"feedback":{"batch":"b7","sessionId":"R","text":"Feedback b7"}}'
    exit 0 ;;
  esac
fi
case "$IN" in
*'"hook_event_name":"LimitResume"'*)
  if [ "$FAKE_DROP" = "1" ]; then printf '%s\n' '{"resume":{"id":"plan-1","sessionId":"R","drop":true}}'; exit 0; fi
  if [ "$FAKE_GO" = "1" ] && [ ! -f "$LOG.go" ]; then
    touch "$LOG.go"
    printf '%s\n' '{"resume":{"id":"plan-1","sessionId":"R","text":"continue","go":true}}'
    exit 0
  fi
  printf '%s\n' '{"resume":{"id":"plan-1","sessionId":"R","go":false}}'
  exit 0 ;;
esac
printf '%s\n' '{}'
`

const driverHead = `
import { appendFileSync, readFileSync, existsSync } from "node:fs";
const plugin = (await import(process.env.PLUGIN)).default;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const allLines = () => (existsSync(process.env.LOG) ? readFileSync(process.env.LOG, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l)) : []);
// lines leaves out the polls of the plugin: they repeat on each tick.
const lines = () => allLines().filter((l) => l.hook_event_name !== "LimitPending" && l.hook_event_name !== "FeedbackPending");
async function until(n) {
  for (let i = 0; i < 4000 && lines().length < n; i++) await sleep(10);
  return lines().length >= n;
}
function channel() {
  const buf = [];
  let wake = null;
  return {
    push(v) { buf.push(v); wake?.(); },
    iter: { async *[Symbol.asyncIterator]() { for (;;) { if (buf.length) { yield buf.shift(); continue; } await new Promise((r) => { wake = r; }); wake = null; } } },
  };
}
const tree = { R: "", C: "R" };
function fake(chan, disposed) {
  const reg = () => async (event, fn) => { hooks[event] = fn; return { dispose() { disposed.push(event); } }; };
  return {
    location: { directory: "/work" },
    tool: { hook: reg() },
    session: { hook: reg(), get: async ({ sessionID }) => ({ id: sessionID, parentID: tree[sessionID] || undefined }) },
    event: { subscribe: () => chan.iter },
  };
}
const hooks = {};
`

const gateDriver = driverHead + `
const disposed = [];
const ctx = fake(channel(), disposed);
const dispose = await plugin.setup(ctx);
const out = {};
const before = async (cmd, id) => {
  try { await hooks["execute.before"]({ tool: "shell", sessionID: "R", id, input: { command: cmd } }); return "resolved"; } catch (e) { return e.message; }
};
out.deny = await before("go test ./...", "c1");
await hooks["execute.after"]({ tool: "shell", sessionID: "R", id: "c1", input: { command: "go test ./..." }, status: "error", error: new Error("x") });
out.allow = await before("ls", "c2");
await hooks["execute.after"]({ tool: "shell", sessionID: "R", id: "c2", input: { command: "ls" }, status: "completed", result: { content: [{ type: "text", text: "a.go" }] } });
const t0 = Date.now();
out.slow = await before("slowcmd", "c3");
out.slowMs = Date.now() - t0;
out.noop = typeof (await plugin.setup({})) === "function";
await dispose();
out.disposed = disposed;
await until(4);
out.lines = lines();
console.log(JSON.stringify(out));
`

const missingDriver = driverHead + `
const ctx = fake(channel(), []);
await plugin.setup(ctx);
let r = "resolved";
try { await hooks["execute.before"]({ tool: "shell", sessionID: "R", id: "c1", input: { command: "go test ./..." } }); } catch (e) { r = e.message; }
console.log(JSON.stringify({ r }));
`

const lifecycleDriver = driverHead + `
const chan = channel();
const ctx = fake(chan, []);
const dispose = await plugin.setup(ctx);
const ok = [];
const step = async (n, fn) => { await fn(); ok.push(await until(n)); };
await step(1, async () => chan.push({ type: "session.created", data: { sessionID: "R" } }));
chan.push({ type: "session.created", data: { sessionID: "C", parentID: "R" } });
await step(2, () => hooks.prompt({ sessionID: "R", prompt: { text: "hi" } }));
await step(3, () => hooks["execute.before"]({ tool: "shell", sessionID: "R", id: "a", input: { command: "ls" } }));
await step(4, () => hooks["execute.before"]({ tool: "shell", sessionID: "C", id: "b", input: { command: "ls" } }));
await step(5, () => hooks["execute.after"]({ tool: "shell", sessionID: "R", id: "a", input: { command: "ls" }, status: "completed", result: { content: [{ type: "text", text: "x" }] } }));
await step(6, () => hooks["execute.after"]({ tool: "edit", sessionID: "C", id: "b", input: { path: "/work/a.go" }, status: "completed", result: {} }));
chan.push({ type: "session.status", data: { sessionID: "C", status: { type: "idle" } } });
await step(7, async () => chan.push({ type: "session.status", data: { sessionID: "R", status: { type: "idle" } } }));
chan.push({ type: "session.idle", data: { sessionID: "R" } });
await step(8, async () => chan.push({ type: "session.deleted", data: { sessionID: "R" } }));
await sleep(100);
await dispose();
console.log(JSON.stringify({ ok, lines: lines() }));
`

// TestOpenCodePluginGatesAllTools: each tool goes through the gate, so the park of the pace gate refuses an edit and
// a task (the subagent tool) too. A deny throws the reason of the gate.
func TestOpenCodePluginGatesAllTools(t *testing.T) {
	var out struct {
		Edit, Task string
		Lines      []map[string]any
	}
	runPluginEnv(t, openCodePlugin, "", driverHead+`
const out = {};
const ctx = fake(channel(), []);
const dispose = await plugin.setup(ctx);
const before = async (tool, input) => {
  try { await hooks["execute.before"]({ tool, sessionID: "R", id: "x", input }); return "resolved"; } catch (e) { return e.message; }
};
out.edit = await before("edit", { path: "/work/a.go" });
out.task = await before("task", { description: "x", prompt: "y" });
await dispose();
out.lines = lines();
console.log(JSON.stringify(out));
`, &out, "FAKE_PARK=1")
	parked := "Parked by pace until 01:23. End your turn with PARKED."
	if out.Edit != parked || out.Task != parked {
		t.Fatalf("edit %q task %q", out.Edit, out.Task)
	}
	if len(out.Lines) != 2 || out.Lines[0]["tool_name"] != "edit" || out.Lines[1]["tool_name"] != "task" {
		t.Fatalf("the gate got %v", out.Lines)
	}
}

// TestOpenCodePluginAbortsAfterThreeParks: the third park refusal of a session aborts it one time. Two do not, and
// a prompt of the session starts the count again.
func TestOpenCodePluginAbortsAfterThreeParks(t *testing.T) {
	var out struct {
		Results      map[string]string
		Aborts       []map[string]any
		ClientAborts []map[string]any
	}
	runPluginEnv(t, openCodePlugin, "", driverHead+`
const parkedDriver = async (ctx, tag, out) => {
  const dispose = await plugin.setup(ctx);
  const before = async (sessionID, id) => {
    try { await hooks["execute.before"]({ tool: "shell", sessionID, id, input: { command: "ls" } }); return "resolved"; } catch (e) { return e.message; }
  };
  out[tag + "1"] = await before("R", "a");
  out[tag + "2"] = await before("R", "b");
  await hooks.prompt({ sessionID: "R", prompt: { text: "go on" } });
  out[tag + "3"] = await before("R", "c");
  out[tag + "4"] = await before("R", "d");
  out[tag + "5"] = await before("R", "e");
  out[tag + "6"] = await before("R", "f");
  out[tag + "7"] = await before("R", "g");
  await dispose();
};
const out = { results: {}, aborts: [], clientAborts: [] };
const ctx = fake(channel(), []);
ctx.session.abort = async (args) => { out.aborts.push(args); };
await parkedDriver(ctx, "r", out.results);
// The 1.x API: the client takes the session id in the path.
const old = fake(channel(), []);
old.client = { session: { abort: async (args) => { out.clientAborts.push(args); } } };
await parkedDriver(old, "c", out.results);
console.log(JSON.stringify(out));
`, &out, "FAKE_PARK=1")
	parked := "Parked by pace until 01:23. End your turn with PARKED."
	for _, prefix := range []string{"r", "c"} {
		for n := 1; n <= 7; n++ {
			if got := out.Results[fmt.Sprintf("%s%d", prefix, n)]; got != parked {
				t.Errorf("%s%d: %q", prefix, n, got)
			}
		}
	}
	// r1, r2: no abort. The prompt clears the count. r3, r4: no abort. r5: the abort. r6, r7: no second abort.
	if len(out.Aborts) != 1 || out.Aborts[0]["sessionID"] != "R" {
		t.Fatalf("aborts %v", out.Aborts)
	}
	if len(out.ClientAborts) != 1 || out.ClientAborts[0]["path"].(map[string]any)["id"] != "R" {
		t.Fatalf("client aborts %v", out.ClientAborts)
	}
}

// TestOpenCodePluginNoAbortInOversireSession: the daemon interrupts a session of the oversire runtime, so the plugin
// does not abort it.
func TestOpenCodePluginNoAbortInOversireSession(t *testing.T) {
	var out struct {
		Aborts []map[string]any
	}
	runPluginEnv(t, openCodePlugin, "", driverHead+`
const ctx = fake(channel(), []);
const out = { aborts: [] };
ctx.session.abort = async (args) => { out.aborts.push(args); };
const dispose = await plugin.setup(ctx);
for (const id of ["a", "b", "c", "d"]) {
  try { await hooks["execute.before"]({ tool: "shell", sessionID: "R", id, input: { command: "ls" } }); } catch {}
}
await dispose();
console.log(JSON.stringify(out));
`, &out, "FAKE_PARK=1", "OVERSIRE_SESSION=s1")
	if len(out.Aborts) != 0 {
		t.Fatalf("aborts %v", out.Aborts)
	}
}

// feedbackDriver holds the tick of the plugin and starts each pass by hand, so that each pull has one cause.
const feedbackDriver = driverHead + waitForScript + `
const timers = [];
globalThis.setInterval = (fn, ms) => { const t = { fn, ms }; timers.push(t); return t; };
globalThis.clearInterval = (t) => { t.cleared = true; };
const chan = channel();
const ctx = fake(chan, []);
const prompts = [];
ctx.session.prompt = async (args) => {
  if (process.env.FAIL_PROMPT) throw new Error("boom");
  prompts.push(args);
};
const dispose = await plugin.setup(ctx);
chan.push({ type: "session.created", data: { sessionID: "R" } });
chan.push({ type: "session.idle", data: { sessionID: "R" } });
await waitFor("FeedbackSettled");
const named = (name) => allLines().filter((l) => l.hook_event_name === name);
const afterIdle = named("FeedbackPending").length;
const tick = timers.find((t) => t.ms < 1000);
tick.fn();
tick.fn();
await waitFor("FeedbackPending", 2);
await sleep(200);
const afterPass = named("FeedbackPending").length;
chan.push({ type: "session.deleted", data: { sessionID: "R" } });
await sleep(50);
await dispose();
console.log(JSON.stringify({ prompts, settled: named("FeedbackSettled"), afterIdle, afterPass, tickMs: tick.ms, cleared: tick.cleared }));
`

func TestOpenCodePluginFeedback(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			var out struct {
				Prompts              []map[string]any
				Settled              []map[string]any
				AfterIdle, AfterPass int
				TickMs               int
				Cleared              bool
			}
			env := []string{"FAKE_FEEDBACK=1"}
			if fail {
				env = append(env, "FAIL_PROMPT=1")
			}
			runPluginEnv(t, openCodePlugin, "", feedbackDriver, &out, env...)
			// The idle pull came before any tick, two passes gave one pass, and the timer stops with the last session.
			if out.AfterIdle != 1 || out.AfterPass != 2 || out.TickMs != 20 || !out.Cleared {
				t.Fatalf("pulls: %+v", out)
			}
			want := map[string]any{"hook_event_name": "FeedbackSettled", "session_id": "R", "batch": "b7", "ok": !fail}
			if fail {
				want["error"] = "boom"
			}
			if len(out.Settled) != 1 || !reflect.DeepEqual(out.Settled[0], want) {
				t.Fatalf("settled %v, want %v", out.Settled, want)
			}
			if fail {
				if len(out.Prompts) != 0 {
					t.Fatalf("a failed prompt was recorded: %v", out.Prompts)
				}
				return
			}
			if want := map[string]any{"sessionID": "R", "text": "Feedback b7", "delivery": "queue"}; len(out.Prompts) != 1 || !reflect.DeepEqual(out.Prompts[0], want) {
				t.Fatalf("prompts %v, want %v", out.Prompts, want)
			}
		})
	}
}

// runPlugin renders the plugin with the fake exe, runs the driver in node and gives its JSON output.
func runPlugin(t *testing.T, exe, driver string, v any) {
	t.Helper()
	runPluginOf(t, openCodePlugin, exe, driver, v)
}

// runPluginOf is runPlugin for any plugin.
func runPluginOf(t *testing.T, p plugin, exe, driver string, v any) {
	t.Helper()
	runPluginEnv(t, p, exe, driver, v)
}

// runPluginEnv is runPluginOf with extra env for the node process and the fake exe.
func runPluginEnv(t *testing.T, p plugin, exe, driver string, v any, extra ...string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("node is not on PATH")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "oversire")
	if exe == "" {
		exe = fake
	}
	if err := os.WriteFile(fake, []byte(fakeExe), 0o755); err != nil {
		t.Fatal(err)
	}
	// macOS checks a new program at its first start. On a busy machine this takes longer than the limit of the plugin.
	warm := exec.Command(fake)
	warm.Env = []string{"PATH=" + os.Getenv("PATH"), "LOG=" + os.DevNull}
	if err := warm.Run(); err != nil {
		t.Fatal(err)
	}
	limit := 20 * time.Second // a busy machine is slow
	if strings.Contains(driver, "slowcmd") {
		limit = time.Second // the driver measures it
	}
	plug := filepath.Join(dir, "p.mjs")
	if err := os.WriteFile(plug, p.render(exe, limit, 20*time.Millisecond), 0o644); err != nil {
		t.Fatal(err)
	}
	drv := filepath.Join(dir, "driver.mjs")
	if err := os.WriteFile(drv, []byte(driver), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, drv)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "LOG=" + filepath.Join(dir, "log"), "PLUGIN=" + plug}, extra...)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("node: %v\n%s", err, stderr.String())
		}
	case <-time.After(2 * time.Minute):
		_ = cmd.Process.Kill()
		t.Fatal("node timed out")
	}
	if err := json.Unmarshal(out.Bytes(), v); err != nil {
		t.Fatalf("output %q: %v\n%s", out.String(), err, stderr.String())
	}
}

func names(lines []map[string]any) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l["hook_event_name"].(string))
	}
	return out
}

func TestOpenCodePluginGate(t *testing.T) {
	var out struct {
		Deny, Allow string
		Slow        string
		SlowMs      int
		Noop        bool
		Disposed    []string
		Lines       []map[string]any
	}
	runPlugin(t, "", gateDriver, &out)
	if out.Deny != "use verify" {
		t.Errorf("deny: %q", out.Deny)
	}
	if out.Allow != "resolved" || out.Slow != "resolved" {
		t.Errorf("allow %q slow %q", out.Allow, out.Slow)
	}
	if out.SlowMs < 900 || out.SlowMs > 4000 {
		t.Errorf("the timeout took %d ms", out.SlowMs)
	}
	if !out.Noop {
		t.Error("a context with no tool.hook must give a no-op disposer")
	}
	if len(out.Disposed) != 3 {
		t.Errorf("disposed %v", out.Disposed)
	}
	// The gate calls and the post of the allowed call. The refused call has no post.
	if got := strings.Join(names(out.Lines), " "); strings.Count(got, "PreToolUse") != 3 || strings.Count(got, "PostToolUse") != 1 {
		t.Errorf("events %s", got)
	}
	first := out.Lines[0]
	in, _ := first["tool_input"].(map[string]any)
	if first["tool_name"] != "shell" || first["cwd"] != "/work" || first["session_id"] != "R" || in["command"] != "go test ./..." {
		t.Errorf("first payload %v", first)
	}
}

func TestOpenCodePluginExeMissing(t *testing.T) {
	var out struct{ R string }
	runPlugin(t, "/gone/oversire", missingDriver, &out)
	if out.R != "resolved" {
		t.Fatalf("a missing exe gave %q", out.R)
	}
}

func TestOpenCodePluginLifecycle(t *testing.T) {
	var out struct {
		Ok    []bool
		Lines []map[string]any
	}
	runPlugin(t, "", lifecycleDriver, &out)
	for i, ok := range out.Ok {
		if !ok {
			t.Fatalf("step %d got no call in time", i+1)
		}
	}
	want := "SessionStart UserPromptSubmit PreToolUse PreToolUse PostToolUse PostToolUse Stop SessionEnd"
	if got := strings.Join(names(out.Lines), " "); got != want {
		t.Fatalf("events\n got %s\nwant %s", got, want)
	}
	for i, l := range out.Lines {
		if l["session_id"] != "R" {
			t.Errorf("line %d: session_id %v", i, l["session_id"])
		}
		_, child := l["agent_id"]
		if wantChild := i == 3 || i == 5; child != wantChild || (child && l["agent_id"] != "C") {
			t.Errorf("line %d: agent_id %v", i, l["agent_id"])
		}
	}
	if l := out.Lines[1]; l["prompt"] != "hi" {
		t.Errorf("prompt %v", l)
	}
	post := out.Lines[5]
	resp, _ := post["tool_response"].(map[string]any)
	if post["tool_name"] != "edit" || resp["is_error"] != false {
		t.Errorf("child post %v", post)
	}
}
