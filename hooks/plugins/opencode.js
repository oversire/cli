// : oversire-hook=__OVERSIRE_VERSION__ written by oversire hooks install. Do not edit.
const OVERSIRE_EXE = __OVERSIRE_EXE__;
const TIMEOUT_MS = __OVERSIRE_TIMEOUT_MS__;
const TICK_MS = __OVERSIRE_TICK_MS__;
import { spawn } from "node:child_process";

const HARNESS = process.env.ORCA_OPENCODE_AGENT === "opencode2" ? "opencode2" : "opencode";
const INSTANCE = `${process.pid}-${Date.now()}`;
const PENDING_MS = 10 * 60 * 1000;
const MAX_BODY = 4096;
const SHELL_TOOLS = new Set(["shell", "bash", "Bash"]);
const PARKED = "Parked by pace";
const MAX_DEPTH = 8;
const MAX_CACHE = 128;

// call runs `oversire hook` for one payload. It gives the first stdout line as JSON, or null.
function call(payload) {
  return new Promise((resolve) => {
    let child;
    let timer;
    let done = false;
    let out = "";
    const finish = (value) => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      try {
        child?.unref();
        child?.stdout?.unref?.();
        child?.stdin?.unref?.();
      } catch {}
      resolve(value);
    };
    const parse = (line) => {
      try {
        return JSON.parse(line);
      } catch {
        return null;
      }
    };
    try {
      child = spawn(OVERSIRE_EXE, ["hook", HARNESS], { stdio: ["pipe", "pipe", "ignore"], env: process.env });
      child.on("error", () => finish(null));
      child.stdin.on("error", () => {});
      child.stdout.on("data", (chunk) => {
        out += chunk;
        const end = out.indexOf("\n");
        if (end >= 0) finish(parse(out.slice(0, end)));
      });
      child.on("close", () => finish(parse(out.split("\n")[0])));
      timer = setTimeout(() => {
        finish(null);
        try {
          child.kill();
        } catch {}
      }, TIMEOUT_MS);
      child.stdin.end(JSON.stringify(payload));
    } catch {
      finish(null);
    }
  });
}

// One ordered queue sends the events that need no answer.
let queue = Promise.resolve();
function send(payload) {
  queue = queue.then(() => call(payload)).catch(() => {});
}

// gate asks the Go gate about each call and throws its reason when it refuses. A shell call needs a string
// input.command. The pace gate refuses each kind of tool near the reserve of the account.
async function gate(sessionID, cwd, tool, input, extra = {}) {
  if (SHELL_TOOLS.has(tool) && typeof input?.command !== "string") return;
  const reply = await call({
    hook_event_name: "PreToolUse",
    session_id: sessionID,
    cwd,
    tool_name: tool,
    tool_input: input,
    ...extra,
  });
  const out = reply?.hookSpecificOutput;
  if (out?.permissionDecision === "deny") throw new Error(out.permissionDecisionReason);
}

function text(content) {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content
    .filter((part) => part?.type === "text" && typeof part.text === "string")
    .map((part) => part.text)
    .join("\n");
}

async function setup(ctx) {
  if (typeof ctx?.tool?.hook !== "function") return async () => {};

  const parents = new Map();
  const roots = new Map();
  const refused = new Set();
  // parks counts the park refusals of a session. At the third, the plugin stops the session.
  const parks = new Map();
  const idle = new Set();
  const limited = new Set();
  const own = new Set();
  const known = new Set(); // the root sessions that can take a feedback text
  let model = "";
  let provider = "";
  const baseDir = () => ctx.location?.directory || process.cwd();
  const remember = (map, key, value) => {
    if (map.size >= MAX_CACHE) map.delete(map.keys().next().value);
    map.set(key, value);
  };
  let tickTimer = null;
  let ticking = false;
  let pendingTimer = null;

  function startTick() {
    if (tickTimer) return;
    tickTimer = setInterval(() => {
      tick().catch(() => {});
    }, TICK_MS);
    tickTimer.unref?.();
  }

  // The tick runs while a session is limited or a root session can take a feedback text.
  function stopTick() {
    if (!tickTimer || limited.size > 0 || known.size > 0) return;
    clearInterval(tickTimer);
    tickTimer = null;
  }

  function addLimited(id) {
    if (!id) return;
    limited.add(id);
    startTick();
  }

  function dropLimited(id) {
    limited.delete(id);
    stopTick();
  }

  function know(id) {
    if (!id || known.has(id)) return;
    known.add(id);
    startTick();
  }

  async function parentOf(id) {
    if (parents.has(id)) return parents.get(id);
    try {
      const reply = await ctx.session.get({ sessionID: id });
      const record = reply?.data ?? reply;
      if (record?.id !== id) return undefined;
      remember(parents, id, record.parentID || "");
      return record.parentID || "";
    } catch {
      return undefined;
    }
  }

  // identify gives the root session and, for a child session, the child id.
  async function identify(id) {
    if (!id) return { session_id: "", agent_id: "" };
    if (roots.has(id)) return roots.get(id);
    let current = id;
    let settled = true;
    for (let step = 0; step < MAX_DEPTH; step++) {
      const parent = await parentOf(current);
      if (parent === undefined) {
        settled = false;
        break;
      }
      if (!parent) break;
      current = parent;
    }
    const found = { session_id: current, agent_id: current === id ? "" : id };
    if (settled) remember(roots, id, found);
    return found;
  }

  function payload(name, who, cwd, fields) {
    const out = { hook_event_name: name, session_id: who.session_id, cwd: cwd || baseDir(), ...fields };
    if (who.agent_id) out.agent_id = who.agent_id;
    if (model) out.model = model;
    if (provider) out.provider = provider;
    return out;
  }

  function limitError(error) {
    const v1 = error?.data && typeof error.data === "object" ? error.data : null;
    const type = error?.type ?? error?.name ?? "";
    const message = error?.message ?? v1?.message ?? "";
    const status = Number(error?.status ?? v1?.statusCode ?? 0) || 0;
    let body = error?.response?.body ?? v1?.responseBody ?? "";
    if (typeof body !== "string") {
      try {
        body = JSON.stringify(body);
      } catch {
        body = "";
      }
    }
    return { type, message, status, body: body.slice(0, MAX_BODY) };
  }

  // abort stops the turn of a parked session. The API names of OpenCode 1.x and 2.x differ, so a failure lets the refusals end the turn.
  async function abort(sessionID) {
    try {
      if (typeof ctx.session?.abort === "function") {
        await ctx.session.abort({ sessionID });
        return;
      }
      await ctx.client?.session?.abort?.({ path: { id: sessionID } });
    } catch {}
  }

  async function promptSession(sessionID, text) {
    if (typeof ctx.session?.prompt === "function") {
      await ctx.session.prompt({ sessionID, text, delivery: "queue" });
      return;
    }
    if (typeof ctx.client?.session?.prompt === "function") {
      await ctx.client.session.prompt({ sessionID, text, delivery: "queue" });
      return;
    }
    if (typeof ctx.client?.session?.promptAsync === "function") {
      await ctx.client.session.promptAsync({ sessionID, parts: [{ type: "text", text }] });
      return;
    }
    throw new Error("no prompt API");
  }

  // pullFeedback asks the daemon for a text of a session, prompts the session, then confirms.
  async function pullFeedback(sessionID) {
    const reply = await call({ hook_event_name: "FeedbackPending", session_id: sessionID, instance: INSTANCE });
    const order = reply?.feedback;
    if (!order?.batch) return;
    let ok = true;
    let error = "";
    try {
      await promptSession(order.sessionId || sessionID, order.text);
    } catch (err) {
      ok = false;
      error = String(err?.message ?? err);
    }
    send({ hook_event_name: "FeedbackSettled", session_id: sessionID, batch: order.batch, ok, ...(error ? { error } : {}) });
  }

  // One pass asks each limited session, then each known session. Two passes never run at once.
  async function tick() {
    if (ticking) return;
    if (limited.size === 0 && known.size === 0) {
      stopTick();
      return;
    }
    ticking = true;
    try {
      for (const sessionID of [...limited]) {
        if (!limited.has(sessionID)) continue;
        const reply = await call({ hook_event_name: "LimitResume", session_id: sessionID, instance: INSTANCE });
        const order = reply?.resume;
        if (!order) continue;
        if (order.drop) {
          dropLimited(sessionID);
          continue;
        }
        if (!order.go) continue;
        let ok = true;
        let error = "";
        own.add(sessionID);
        try {
          await promptSession(order.sessionId || sessionID, order.text);
        } catch (err) {
          own.delete(sessionID);
          ok = false;
          error = String(err?.message ?? err);
        }
        send({
          hook_event_name: "LimitResumed",
          session_id: order.sessionId || sessionID,
          resume_id: order.id,
          ok,
          ...(error ? { error } : {}),
        });
      }
      for (const sessionID of [...known]) await pullFeedback(sessionID);
    } finally {
      ticking = false;
    }
    stopTick();
  }

  async function refreshPending() {
    const reply = await call({
      hook_event_name: "LimitPending",
      session_id: "",
      instance: INSTANCE,
      directory: baseDir(),
    });
    for (const id of reply?.sessions ?? []) addLimited(id);
  }

  const regs = await Promise.all([
    ctx.tool.hook("execute.before", async (c) => {
      const tool = typeof c.tool === "string" ? c.tool : c.tool?.id;
      idle.delete(c.sessionID);
      let who;
      try {
        who = await identify(c.sessionID);
      } catch {
        who = { session_id: c.sessionID, agent_id: "" };
      }
      const cwd = c.input?.workdir || baseDir();
      try {
        await gate(who.session_id, cwd, tool, c.input, {
          ...(who.agent_id ? { agent_id: who.agent_id } : {}),
          ...(model ? { model } : {}),
          tool_use_id: c.id,
        });
      } catch (err) {
        if (c.id) refused.add(c.id);
        // The daemon interrupts a session of the oversire runtime. Each other OpenCode session stops here, one time.
        if (String(err?.message ?? err).startsWith(PARKED)) {
          const n = (parks.get(c.sessionID) || 0) + 1;
          parks.set(c.sessionID, n);
          if (n === 3 && !process.env.OVERSIRE_SESSION) await abort(c.sessionID);
        }
        throw err;
      }
    }),
    ctx.tool.hook("execute.after", async (c) => {
      try {
        const tool = typeof c.tool === "string" ? c.tool : c.tool?.id;
        if (c.id && refused.delete(c.id)) return;
        const who = await identify(c.sessionID);
        idle.delete(c.sessionID);
        const failed = c.status === "error";
        send(
          payload("PostToolUse", who, c.input?.workdir, {
            tool_name: tool,
            tool_input: c.input,
            tool_use_id: c.id,
            tool_response: {
              stdout: failed ? "" : text(c.result?.content) || (typeof c.result?.output === "string" ? c.result.output : ""),
              is_error: failed,
              error: failed ? (c.error?.message ?? String(c.error ?? "")) : undefined,
            },
          }),
        );
      } catch {}
    }),
    ctx.session?.hook?.("prompt", async (p) => {
      try {
        const who = await identify(p?.sessionID);
        if (who.agent_id) return;
        idle.delete(p.sessionID);
        parks.delete(p.sessionID);
        know(p.sessionID);
        if (own.delete(p.sessionID)) {
          // The resume prompt of the plugin keeps the limit plan.
        } else {
          dropLimited(p.sessionID);
        }
        send(payload("UserPromptSubmit", who, "", { prompt: p?.prompt?.text ?? p?.text ?? "" }));
      } catch {}
    }),
  ]);

  refreshPending().catch(() => {});
  pendingTimer = setInterval(() => {
    refreshPending().catch(() => {});
  }, PENDING_MS);
  pendingTimer.unref?.();

  const controller = new AbortController();
  (async () => {
    for await (const input of ctx.event.subscribe({ signal: controller.signal })) {
      if (controller.signal.aborted) break;
      try {
        await onEvent(input);
      } catch {}
    }
  })().catch(() => {});

  async function onEvent(input) {
    const type = input?.type;
    const data = input?.data ?? input?.properties ?? {};
    const id = data.sessionID ?? data.info?.sessionID ?? data.info?.id;
    if (type === "message.updated") {
      const info = data.info;
      if (info?.role === "assistant") {
        model = info.modelID ?? info.model?.modelID ?? model;
        provider = info.providerID ?? info.provider?.providerID ?? info.model?.providerID ?? provider;
      }
      return;
    }
    if (!id) return;
    if (type === "session.created") {
      const parent = data.parentID ?? data.info?.parentID ?? "";
      remember(parents, id, parent);
      if (parent) return;
      know(id);
      const who = await identify(id);
      send(payload("SessionStart", who, data.directory ?? data.info?.directory, { source: "startup" }));
      return;
    }
    if (type === "session.step.started") {
      const m = data.model;
      if (m?.id) model = m.id;
      if (m?.providerID) provider = m.providerID;
      return;
    }
    const who = await identify(id);
    const root = !who.agent_id;
    if (root) know(id);
    switch (type) {
      case "permission.asked": {
        const tool = data.permission ?? data.action ?? "";
        const names = data.patterns ?? data.resources ?? [];
        const key = SHELL_TOOLS.has(tool) ? "command" : "path";
        send(payload("PermissionRequest", who, "", { tool_name: tool, tool_input: { [key]: names.join(" ") } }));
        return;
      }
      case "session.status":
        if (data.status?.type !== "idle") return;
      // falls through
      case "session.idle":
      case "session.execution.succeeded":
      case "session.execution.interrupted":
        if (!root || idle.has(id)) return;
        idle.add(id);
        send(payload("Stop", who, "", { is_interrupt: type === "session.execution.interrupted" }));
        // The pace refused this root session in the turn: it is limited now, and the tick asks the daemon to continue it.
        // A child session does not join: its conductor continues it.
        if (parks.has(id)) addLimited(id);
        // The turn ended: a feedback text goes in now, not at the next tick.
        await pullFeedback(id);
        return;
      case "session.error":
      case "session.execution.failed":
        if (!root) return;
        if (data.error?.name === "MessageAbortedError") {
          if (idle.has(id)) return;
          idle.add(id);
          send(payload("Stop", who, "", { is_interrupt: true }));
          return;
        }
        idle.add(id);
        const reply = await call(
          payload("StopFailure", who, "", { limit_error: limitError(data.error), instance: INSTANCE }),
        );
        if (reply?.limited === true) addLimited(id);
        return;
      case "session.compacted":
        if (root) send(payload("PreCompact", who, "", { trigger: "auto" }));
        return;
      case "session.deleted":
        if (root) {
          send(payload("SessionEnd", who, "", { reason: "other" }));
          idle.delete(id);
        }
        roots.delete(id);
        parents.delete(id);
        parks.delete(id);
        known.delete(id);
        stopTick();
        return;
    }
  }

  return async () => {
    controller.abort();
    stopTick();
    if (pendingTimer) clearInterval(pendingTimer);
    for (const reg of regs) await reg?.dispose?.();
  };
}

// The 1.x plugin API gives the gate only.
function server(input) {
  return {
    "tool.execute.before": (i, o) => gate(i.sessionID, input?.directory, i.tool, o.args),
  };
}

export default process.env.ORCA_OPENCODE_PLUGIN_API === "v1" ? server : { id: "oversire-hook", server, setup };
