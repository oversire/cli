package hooks

import "testing"

func TestOpenCodeTUIPlugin(t *testing.T) {
	driver := `
import { readFileSync, existsSync } from "node:fs";
const plugin = (await import(process.env.PLUGIN)).default;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const lines = () => (existsSync(process.env.LOG) ? readFileSync(process.env.LOG, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l)) : []);
async function until(n) {
  for (let i = 0; i < 400 && lines().length < n; i++) await sleep(10);
  return lines().length >= n;
}
let route = { type: "session", sessionID: "C" };
let listen = null;
let unsub = 0;
const ctx = {
  app: { version: "2.1.0" },
  ui: { router: { current: () => route } },
  data: {
    listen: (fn) => { listen = fn; return () => { unsub++; }; },
    session: { root: (id) => (id === "C" ? "R" : id) },
  },
};
const dispose = await plugin.setup(ctx);
const first = await until(1);
listen();
await sleep(30);
const afterSame = lines().length;
route = { type: "session", sessionID: "C2" };
listen();
const second = await until(2);
const ids = lines().map((l) => ({ name: l.hook_event_name, session: l.session_id }));
await dispose();
route = { type: "session", sessionID: "C3" };
listen();
await sleep(50);
const afterDispose = lines().length;
const noop1 = typeof (await plugin.setup({ ...ctx, app: { version: "1.9.0" } })) === "function";
const noop2 = typeof (await plugin.setup({ ...ctx, data: { ...ctx.data, listen: undefined } })) === "function";
const saved = process.env.ORCA_PANE_KEY;
delete process.env.ORCA_PANE_KEY;
const noop3 = typeof (await plugin.setup(ctx)) === "function";
process.env.ORCA_PANE_KEY = saved;
console.log(JSON.stringify({ id: plugin.id, ok: [first, second], afterSame, afterDispose, ids, unsub, noop: [noop1, noop2, noop3] }));
`
	var out struct {
		ID           string
		Ok           []bool
		AfterSame    int
		AfterDispose int
		Ids          []struct{ Name, Session string }
		Unsub        int
		Noop         []bool
	}
	runPluginEnv(t, openCodeTUIPlugin, "", driver, &out, "ORCA_PANE_KEY=t1:l1")
	if out.ID != "oversire-hook-tui" {
		t.Fatalf("id %q", out.ID)
	}
	if len(out.Ok) != 2 || !out.Ok[0] || !out.Ok[1] {
		t.Fatalf("ok %v", out.Ok)
	}
	if out.AfterSame != 1 || out.AfterDispose != 2 {
		t.Fatalf("sends: same %d dispose %d", out.AfterSame, out.AfterDispose)
	}
	if len(out.Ids) != 2 || out.Ids[0].Name != "PaneSession" || out.Ids[0].Session != "R" ||
		out.Ids[1].Name != "PaneSession" || out.Ids[1].Session != "C2" {
		t.Fatalf("ids %+v", out.Ids)
	}
	if out.Unsub != 1 {
		t.Fatalf("unsub %d", out.Unsub)
	}
	if len(out.Noop) != 3 || !out.Noop[0] || !out.Noop[1] || !out.Noop[2] {
		t.Fatalf("guards %v", out.Noop)
	}
}
