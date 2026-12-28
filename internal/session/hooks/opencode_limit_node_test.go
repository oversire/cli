package hooks

import (
	"encoding/json"
	"strings"
	"testing"
)

const limitFailPush = `chan.push({ type: "session.execution.failed", data: { sessionID: "R", error: { type: "provider.quota", message: "Usage limit reached. Your limit will reset at 2026-12-21 01:44:03", status: 429, response: { body: "{\"error\":{\"code\":1308}}" } } } });`

const waitForScript = `
const waitFor = async (name, n = 1) => {
  for (let i = 0; i < 4000; i++) {
    const ls = allLines().filter((l) => l.hook_event_name === name);
    if (ls.length >= n) return ls;
    await sleep(10);
  }
  return allLines().filter((l) => l.hook_event_name === name);
};
`

func TestOpenCodePluginSendsTheError(t *testing.T) {
	driver := driverHead + waitForScript + `
const chan = channel();
const ctx = fake(chan, []);
await plugin.setup(ctx);
chan.push({ type: "message.updated", data: { info: { role: "assistant", providerID: "zai-coding-plan", modelID: "glm-5.4" } } });
chan.push({ type: "session.execution.failed", data: { sessionID: "R", error: { type: "provider.quota", message: "Usage limit reached for 5 hour. Your limit will reset at 2026-12-21 01:44:03", status: 429, response: { body: "{\"error\":{\"code\":1308}}" } } } });
const got = await waitFor("StopFailure");
console.log(JSON.stringify({ lines: got }));
`
	var out struct {
		Lines []map[string]any
	}
	runPlugin(t, "", driver, &out)
	if len(out.Lines) != 1 {
		t.Fatalf("lines %v", out.Lines)
	}
	l := out.Lines[0]
	if l["provider"] != "zai-coding-plan" || l["instance"] == "" || l["model"] != "glm-5.4" {
		t.Fatalf("line %v", l)
	}
	e, _ := l["limit_error"].(map[string]any)
	if e["type"] != "provider.quota" || e["status"] != 429.0 || e["body"] != `{"error":{"code":1308}}` || !strings.Contains(e["message"].(string), "reset at") {
		t.Fatalf("limit_error %v", e)
	}
}

func TestOpenCodePluginResumesAtTheTime(t *testing.T) {
	driver := driverHead + waitForScript + `
const chan = channel();
const ctx = fake(chan, []);
const prompts = [];
ctx.session.prompt = async (args) => { prompts.push(args); };
const dispose = await plugin.setup(ctx);
` + limitFailPush + `
const resumed = await waitFor("LimitResumed");
await sleep(80);
const resumes = allLines().filter((l) => l.hook_event_name === "LimitResume");
await dispose();
console.log(JSON.stringify({ prompts, resumed, resumes: resumes.length }));
`
	var out struct {
		Prompts []map[string]any
		Resumed []map[string]any
		Resumes int
	}
	runPluginEnv(t, openCodePlugin, "", driver, &out, "FAKE_LIMITED=1", "FAKE_GO=1")
	if len(out.Prompts) != 1 {
		t.Fatalf("prompts %v", out.Prompts)
	}
	p := out.Prompts[0]
	if p["sessionID"] != "R" || p["text"] != "continue" || p["delivery"] != "queue" {
		t.Fatalf("prompt %v", p)
	}
	if out.Resumes < 1 {
		t.Fatalf("resumes %d", out.Resumes)
	}
	if len(out.Resumed) != 1 || out.Resumed[0]["ok"] != true || out.Resumed[0]["resume_id"] != "plan-1" || out.Resumed[0]["session_id"] != "R" {
		t.Fatalf("resumed %v", out.Resumed)
	}
}

func TestOpenCodePluginNoGoSendsNothing(t *testing.T) {
	driver := driverHead + waitForScript + `
const chan = channel();
const ctx = fake(chan, []);
const prompts = [];
ctx.session.prompt = async (args) => { prompts.push(args); };
const dispose = await plugin.setup(ctx);
` + limitFailPush + `
const resumes = await waitFor("LimitResume", 3);
await sleep(40);
const resumed = allLines().filter((l) => l.hook_event_name === "LimitResumed");
await dispose();
console.log(JSON.stringify({ prompts, resumes: resumes.length, resumed: resumed.length }));
`
	var out struct {
		Prompts []map[string]any
		Resumes int
		Resumed int
	}
	runPluginEnv(t, openCodePlugin, "", driver, &out, "FAKE_LIMITED=1")
	if len(out.Prompts) != 0 || out.Resumed != 0 || out.Resumes < 2 {
		t.Fatalf("out %+v", out)
	}
}

func TestOpenCodePluginDropStopsTheTick(t *testing.T) {
	driver := driverHead + waitForScript + `
const chan = channel();
const ctx = fake(chan, []);
const prompts = [];
ctx.session.prompt = async (args) => { prompts.push(args); };
const dispose = await plugin.setup(ctx);
` + limitFailPush + `
await waitFor("LimitResume");
await sleep(120);
const resumes = allLines().filter((l) => l.hook_event_name === "LimitResume");
await dispose();
console.log(JSON.stringify({ prompts, resumes: resumes.length }));
`
	var out struct {
		Prompts []map[string]any
		Resumes int
	}
	runPluginEnv(t, openCodePlugin, "", driver, &out, "FAKE_LIMITED=1", "FAKE_DROP=1")
	if len(out.Prompts) != 0 || out.Resumes != 1 {
		t.Fatalf("out %+v", out)
	}
}

func TestOpenCodePluginUserPromptDropsThePlan(t *testing.T) {
	driver := driverHead + waitForScript + `
const chan = channel();
const ctx = fake(chan, []);
const prompts = [];
ctx.session.prompt = async (args) => { prompts.push(args); };
const dispose = await plugin.setup(ctx);
` + limitFailPush + `
await waitFor("LimitResume");
await hooks.prompt({ sessionID: "R", prompt: { text: "typing" } });
await waitFor("UserPromptSubmit");
const before = allLines().filter((l) => l.hook_event_name === "LimitResume").length;
await sleep(120);
const after = allLines().filter((l) => l.hook_event_name === "LimitResume").length;
const submitted = allLines().filter((l) => l.hook_event_name === "UserPromptSubmit");
await dispose();
console.log(JSON.stringify({ prompts, before, after, submitted }));
`
	var out struct {
		Prompts   []map[string]any
		Before    int
		After     int
		Submitted []map[string]any
	}
	runPluginEnv(t, openCodePlugin, "", driver, &out, "FAKE_LIMITED=1")
	if len(out.Prompts) != 0 || out.Before != out.After || out.Before < 1 || len(out.Submitted) != 1 || out.Submitted[0]["prompt"] != "typing" {
		t.Fatalf("out %+v", out)
	}
}

func TestOpenCodePluginRecoversPending(t *testing.T) {
	driver := driverHead + waitForScript + `
const chan = channel();
const ctx = fake(chan, []);
const prompts = [];
ctx.session.prompt = async (args) => { prompts.push(args); };
const dispose = await plugin.setup(ctx);
const resumed = await waitFor("LimitResumed");
const pending = allLines().filter((l) => l.hook_event_name === "LimitPending");
await dispose();
console.log(JSON.stringify({ prompts, resumed, pending }));
`
	var out struct {
		Prompts []map[string]any
		Resumed []map[string]any
		Pending []map[string]any
	}
	runPluginEnv(t, openCodePlugin, "", driver, &out, "FAKE_SESSIONS=\"R\"", "FAKE_GO=1")
	if len(out.Pending) == 0 || out.Pending[0]["directory"] != "/work" || out.Pending[0]["instance"] == "" {
		t.Fatalf("pending %v", out.Pending)
	}
	if len(out.Prompts) != 1 || out.Prompts[0]["sessionID"] != "R" || out.Prompts[0]["text"] != "continue" {
		t.Fatalf("prompts %v", out.Prompts)
	}
	if len(out.Resumed) != 1 || out.Resumed[0]["ok"] != true {
		t.Fatalf("resumed %v", out.Resumed)
	}
}

func TestOpenCodePluginWithoutPromptAPI(t *testing.T) {
	driver := driverHead + waitForScript + `
const chan = channel();
const ctx = fake(chan, []);
const dispose = await plugin.setup(ctx);
` + limitFailPush + `
const resumed = await waitFor("LimitResumed");
await dispose();
console.log(JSON.stringify({ resumed }));
`
	var out struct {
		Resumed []map[string]any
	}
	runPluginEnv(t, openCodePlugin, "", driver, &out, "FAKE_LIMITED=1", "FAKE_GO=1")
	if len(out.Resumed) != 1 || out.Resumed[0]["ok"] != false || out.Resumed[0]["error"] != "no prompt API" {
		b, _ := json.Marshal(out.Resumed)
		t.Fatalf("resumed %s", b)
	}
}

// TestOpenCodePluginLimitsAParkedSession: a root session that the pace refused in its turn joins the tick at its
// idle. At go, the plugin queues the text of the order. A child session does not join: its conductor continues it.
func TestOpenCodePluginLimitsAParkedSession(t *testing.T) {
	driver := driverHead + waitForScript + `
const chan = channel();
const ctx = fake(chan, []);
const prompts = [];
ctx.session.prompt = async (args) => { prompts.push(args); };
const dispose = await plugin.setup(ctx);
const before = async (sessionID, id) => {
  try { await hooks["execute.before"]({ tool: "shell", sessionID, id, input: { command: "ls" } }); return "resolved"; } catch (e) { return e.message; }
};
const parked = await before("R", "a");
await before("C", "b");
chan.push({ type: "session.idle", data: { sessionID: "C" } });
chan.push({ type: "session.idle", data: { sessionID: "R" } });
await waitFor("LimitResumed");
await sleep(80);
const resumes = {};
for (const l of allLines().filter((l) => l.hook_event_name === "LimitResume")) resumes[l.session_id] = (resumes[l.session_id] || 0) + 1;
await dispose();
console.log(JSON.stringify({ parked, prompts, resumes }));
`
	var out struct {
		Parked  string
		Prompts []map[string]any
		Resumes map[string]int
	}
	runPluginEnv(t, openCodePlugin, "", driver, &out, "FAKE_PARK=1", "FAKE_GO=1")
	if !strings.HasPrefix(out.Parked, "Parked by pace") || len(out.Prompts) != 1 || out.Prompts[0]["sessionID"] != "R" || out.Prompts[0]["text"] != "continue" {
		t.Fatalf("parked %q prompts %v", out.Parked, out.Prompts)
	}
	if out.Resumes["R"] < 1 || out.Resumes["C"] != 0 {
		t.Fatalf("the root session must ask the resume, the child must not: %v", out.Resumes)
	}
}
