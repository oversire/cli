package hooks

import (
	"strings"
	"testing"
)

const ompDriverHead = `
import { appendFileSync, readFileSync, existsSync } from "node:fs";
const ext = (await import(process.env.PLUGIN)).default;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const lines = () => (existsSync(process.env.LOG) ? readFileSync(process.env.LOG, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l)) : []);
async function until(n) {
  for (let i = 0; i < 400 && lines().length < n; i++) await sleep(10);
  return lines().length >= n;
}
const handlers = {};
ext({ on: (name, fn) => { handlers[name] = fn; } });
const ctx = { cwd: "/work", sessionManager: { getSessionId: () => "S1" } };
const bad = { cwd: "/work", sessionManager: { getSessionId() { throw new Error("boom"); } } };
const bash = (command, c = ctx, extra = {}) => handlers.tool_call({ toolName: "bash", input: { command, ...extra } }, c);
const nul = (v) => (v === undefined ? null : v);
`

const ompGateDriver = ompDriverHead + `
const out = {};
out.registered = Object.keys(handlers).sort();
out.deny = nul(await bash("go test ./..."));
out.allow = nul(await bash("ls"));
out.cwd = nul(await bash("ls", ctx, { cwd: "/other" }));
out.other = nul(await handlers.tool_call({ toolName: "read", input: { path: "x" } }, ctx));
out.noCommand = nul(await handlers.tool_call({ toolName: "bash", input: {} }, ctx));
out.noInput = nul(await handlers.tool_call({ toolName: "bash" }, ctx));
out.noEvent = nul(await handlers.tool_call(undefined, undefined));
out.throwing = nul(await bash("go test ./...", bad));
const t0 = Date.now();
out.slow = nul(await bash("slowcmd"));
out.slowMs = Date.now() - t0;
out.start = nul(handlers.agent_start({}, ctx));
out.startBad = nul(handlers.agent_start({}, bad));
await until(5);
out.lines = lines();
console.log(JSON.stringify(out));
`

const ompMissingDriver = ompDriverHead + `
console.log(JSON.stringify({ r: nul(await bash("go test ./...")) }));
`

func TestOMPExtensionBlocks(t *testing.T) {
	var out struct {
		Registered                                                     []string
		Deny, Allow, Cwd, Other, NoCommand, NoInput, NoEvent, Throwing any
		Slow                                                           any
		SlowMs                                                         int
		Start, StartBad                                                any
		Lines                                                          []map[string]any
	}
	runPluginOf(t, ompPlugin, "", ompGateDriver, &out)
	if got := strings.Join(out.Registered, " "); got != "agent_start tool_call" {
		t.Errorf("handlers %s", got)
	}
	if d, _ := out.Deny.(map[string]any); d["block"] != true || d["reason"] != "use verify" {
		t.Errorf("deny %v", out.Deny)
	}
	for name, v := range map[string]any{"allow": out.Allow, "cwd": out.Cwd, "other": out.Other, "no command": out.NoCommand,
		"no input": out.NoInput, "no event": out.NoEvent, "throwing": out.Throwing, "slow": out.Slow, "start": out.Start, "start throwing": out.StartBad} {
		if v != nil {
			t.Errorf("%s gave %v, want undefined", name, v)
		}
	}
	if out.SlowMs < 900 || out.SlowMs > 4000 {
		t.Errorf("the timeout took %d ms", out.SlowMs)
	}
	// Calls: deny, allow, cwd, slow, agent_start. The throwing context makes none.
	if len(out.Lines) != 5 {
		t.Fatalf("lines %v", out.Lines)
	}
	first := out.Lines[0]
	in, _ := first["tool_input"].(map[string]any)
	if first["hook_event_name"] != "PreToolUse" || first["tool_name"] != "bash" || first["cwd"] != "/work" || first["session_id"] != "S1" || in["command"] != "go test ./..." {
		t.Errorf("first payload %v", first)
	}
	if out.Lines[2]["cwd"] != "/other" {
		t.Errorf("cwd of the input: %v", out.Lines[2])
	}
	if last := out.Lines[4]; last["hook_event_name"] != "UserPromptSubmit" || last["session_id"] != "S1" {
		t.Errorf("agent_start payload %v", last)
	}
}

func TestOMPExtensionExeMissing(t *testing.T) {
	var out struct{ R any }
	runPluginOf(t, ompPlugin, "/gone/oversire", ompMissingDriver, &out)
	if out.R != nil {
		t.Fatalf("a missing exe gave %v", out.R)
	}
}
