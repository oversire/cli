// : oversire-hook=__OVERSIRE_VERSION__ written by oversire hooks install. Do not edit.
const OVERSIRE_EXE = __OVERSIRE_EXE__;
const TIMEOUT_MS = __OVERSIRE_TIMEOUT_MS__;
import { spawn } from "node:child_process";

// call runs `oversire hook omp` for one payload. It gives the first stdout line as JSON, or null.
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
      child = spawn(OVERSIRE_EXE, ["hook", "omp"], { stdio: ["pipe", "pipe", "ignore"], env: process.env });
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

const sessionID = (ctx) => ctx?.sessionManager?.getSessionId?.();

// omp blocks a call when a handler throws, so each failure here allows the call. The gate reads each tool: the pace
// gate refuses each kind of tool near the reserve of the account.
export default function (pi) {
  pi.on("tool_call", async (event, ctx) => {
    try {
      const input = event?.input;
      const tool = event?.toolName;
      if (typeof tool !== "string" || (tool === "bash" && typeof input?.command !== "string")) return undefined;
      const reply = await call({
        hook_event_name: "PreToolUse",
        session_id: sessionID(ctx),
        cwd: input?.cwd || ctx?.cwd,
        tool_name: tool,
        tool_input: input,
      });
      const out = reply?.hookSpecificOutput;
      if (out?.permissionDecision === "deny") return { block: true, reason: out.permissionDecisionReason };
      return undefined;
    } catch {
      return undefined;
    }
  });

  // A sign of life for the stale check. It needs no answer.
  pi.on("agent_start", (event, ctx) => {
    try {
      call({ hook_event_name: "UserPromptSubmit", session_id: sessionID(ctx), cwd: ctx?.cwd });
    } catch {}
  });
}
