// : oversire-hook=__OVERSIRE_VERSION__ written by oversire hooks install. Do not edit.
const OVERSIRE_EXE = __OVERSIRE_EXE__;
const TIMEOUT_MS = __OVERSIRE_TIMEOUT_MS__;
const TICK_MS = 60000;
import { spawn } from "node:child_process";

const HARNESS = process.env.ORCA_OPENCODE_AGENT === "opencode2" ? "opencode2" : "opencode";

// send posts one PaneSession call and does not wait for an answer.
function send(sessionID) {
  try {
    const child = spawn(OVERSIRE_EXE, ["hook", HARNESS], { stdio: ["pipe", "ignore", "ignore"], env: process.env });
    const timer = setTimeout(() => {
      try {
        child.kill();
      } catch {}
    }, TIMEOUT_MS);
    timer.unref?.();
    const done = () => clearTimeout(timer);
    child.on("error", done);
    child.on("close", done);
    child.stdin.on("error", () => {});
    child.unref?.();
    child.stdin.end(JSON.stringify({ hook_event_name: "PaneSession", session_id: sessionID }));
  } catch {}
}

function setup(ctx) {
  const noop = async () => {};
  try {
    if (!process.env.ORCA_PANE_KEY) return noop;
    if (typeof ctx?.ui?.router?.current !== "function" || typeof ctx?.data?.listen !== "function") return noop;
    if (/^1\./.test(String(ctx.app?.version || ""))) return noop;
    if (typeof ctx?.data?.session?.root !== "function") return noop;
    let disposed = false;
    let lastRoot = "";
    let lastAt = 0;
    const post = () => {
      if (disposed) return;
      try {
        const route = ctx.ui.router.current();
        if (route?.type !== "session" || typeof route.sessionID !== "string") return;
        const root = ctx.data.session.root(route.sessionID) || route.sessionID;
        if (!root) return;
        const now = Date.now();
        if (root === lastRoot && now - lastAt < TICK_MS) return;
        lastRoot = root;
        lastAt = now;
        send(root);
      } catch {}
    };
    let unsubscribe;
    try {
      unsubscribe = ctx.data.listen(() => post());
    } catch {}
    const timer = setInterval(post, TICK_MS);
    timer.unref?.();
    post();
    return async () => {
      disposed = true;
      clearInterval(timer);
      try {
        if (typeof unsubscribe === "function") unsubscribe();
      } catch {}
    };
  } catch {
    return noop;
  }
}

export default { id: "oversire-hook-tui", setup };
