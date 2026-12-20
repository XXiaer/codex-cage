// One controller per display. Only the opener (stdin) can start Firefox.
// Viewers get redacted tab state, never the extension's native connection.
import { spawn, execFile } from "node:child_process";
import { chmod, unlink } from "node:fs/promises";
import { createServer } from "node:net";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { promisify } from "node:util";
import { defaultBrowserExecutable, stopFailedBrowser } from "./browser-launch.mjs";
import { hideFirefoxBars, watchActiveWindow } from "./firefox.mjs";
import { isAccountLogin } from "./browser-login.mjs";
import { accountHistory } from "./browser-history.mjs";
import { createActivitySignal } from "./browser-wheel.mjs";

const only = process.argv[2] === "browser";
const profile = join(process.env.HOME, ".mozilla/firefox/default");
const socket = join(process.env.XDG_RUNTIME_DIR, "tabs.sock");
const bridge = join(process.env.XDG_RUNTIME_DIR, "extension.sock");
const displayActivity = createActivitySignal({ path: join(process.env.XDG_RUNTIME_DIR, "activity.sock") });
const viewers = new Set();
const run = promisify(execFile);
let browser, host, state, watch, closing, queue = Promise.resolve();
let foreground = only;
let focusChange = 0;
let minimized;
let seq = 0;
let pending;

function schedule(fn, fail) {
  queue = queue.then(fn).catch(fail);
}

function send(client, data) {
  if (client.writableLength > 1024 * 1024) return client.destroy();
  client.write(JSON.stringify(data) + "\n");
}

function tabView({ id, url = "", title, failure, loading }) {
  if (/^about:(neterror|certerror)\?/.test(url)) {
    const params = new URL(url).searchParams;
    try { url = address(params.get("u")); } catch { url = ""; }
    failure = params.get("e") === "netTimeout" ? "netTimeout" : "connectionFailure";
  }
  const auth = isAccountLogin(url);
  const safe = auth ? url.split(/[?#]/, 1)[0] : /^(https?:|about:)/.test(url) ? url : "";
  title = failure || loading ? "" : auth ? "Claude" : title?.slice(0, 160);
  return { id, kind: "web", url: safe, failure, loading, title, login: !!auth };
}

function refresh() {
  const data = foreground && state ? state : { tabs: [] };
  for (const client of viewers) send(client, data);
}

// Commands are serialized by schedule(). A first snapshot acknowledges
// startup only after Firefox has loaded the extension and its first tab.
function expect(reply, timeout) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => pending?.finish(true), timeout);
    pending = { reply, finish(error, result) {
      clearTimeout(timer);
      pending = null;
      if (error) reject(new Error("Tab command failed"));
      else resolve(result);
    }};
  });
}

const native = createServer(client => {
  if (!browser || host || closing) return client.destroy();
  host = client;
  send(client, { ready: true });
  client.on("error", () => client.destroy());
  client.on("close", () => {
    if (host !== client) return;
    host = null;
    state = null;
    pending?.finish(true);
    refresh();
  });
  createInterface({ input: client }).on("line", line => {
    if (client !== host) return;
    try {
      const message = JSON.parse(line);
      if (message.reply) {
        if (pending?.reply === message.reply) pending.finish(message.error, message.history);
        return;
      }
      const { tabs, active, back, forward } = message;
      state = { tabs: tabs.map(tabView), active, back, forward };
      if (pending?.reply === 0) pending.finish(false);
      refresh();
    } catch { client.destroy(); }
  });
});

function request(action, id, url, history) {
  if (!host) throw new Error();
  const reply = expect(++seq, 5000);
  send(host, { seq, action, id, url, history });
  return reply;
}

async function updateFocus() {
  const change = ++focusChange;
  const { stdout } = await run("xdotool", ["getactivewindow", "getwindowpid"]).catch(() => ({ stdout: "" }));
  if (change !== focusChange) return;
  foreground = Number(stdout) === browser?.pid;
  refresh();
}

function address(raw) {
  if (raw === "about:newtab" || raw === "about:blank") return raw;
  if (typeof raw !== "string" || raw.length > 8192) throw new Error();
  const url = new URL(raw);
  if (!["http:", "https:"].includes(url.protocol) || url.username || url.password) throw new Error();
  return url.href;
}

// Only fixed Firefox settings pages go through D-Bus. Web addresses,
// including login parameters, stay off the command line.
const pages = {
  extensions: "about:addons", privacy: "about:preferences#privacy",
  general: "about:preferences", downloads: "about:downloads",
};

async function open(raw) {
  const url = raw && address(raw);
  displayActivity.acted();
  if (!browser) {
    await hideFirefoxBars(profile);
    const child = browser = spawn(defaultBrowserExecutable, ["--profile", profile, "--new-window", "about:newtab"], { stdio: "ignore" });
    const ready = expect(0, 18000);
    child.on("error", () => pending?.finish(true));
    child.once("close", () => {
      if (child !== browser) return;
      browser = null;
      host?.destroy();
      host = null;
      state = null;
      pending?.finish(true);
      minimized = null;
      if (only) void shutdown();
      else refresh();
    });
    try { await ready; } catch (error) {
      await stopFailedBrowser(child);
      throw error;
    }
    if (url && url !== "about:newtab") await request("navigate", state.active, url);
  } else if (url) {
    await request("new", undefined, url === "about:newtab" ? undefined : url);
  }
  if (!only) {
    if (minimized) {
      await run("xdotool", ["windowactivate", minimized]);
      minimized = null;
    } else {
      await run("xdotool", ["search", "--onlyvisible", "--pid", String(browser.pid),
        "--class", "firefox", "windowactivate"]).catch(() => {});
    }
    await updateFocus();
  }
}

async function command({ action, id, url }) {
  if (!browser || !foreground) throw new Error();
  if (action === "new") return open(url || "about:newtab");
  // The workbench header lives outside X11. Its input must wake the
  // display too, before Firefox starts painting the selected page.
  displayActivity.acted();
  if (action === "desktop" && !only) {
    const { stdout } = await run("xdotool", ["getactivewindow"]);
    const window = stdout.trim();
    const pid = await run("xdotool", ["getwindowpid", window]);
    if (Number(pid.stdout) !== browser?.pid) return;
    await run("xdotool", ["windowminimize", window]);
    minimized = window;
    return;
  }
  if (!state?.tabs.some(tab => tab.id === id)) throw new Error();
  if (Object.hasOwn(pages, action)) {
    return run(defaultBrowserExecutable, ["--profile", profile, "--new-tab", pages[action]], { timeout: 5000 });
  }
  if (action === "close" && state.tabs.length === 1 && !only) return stopFailedBrowser(browser);
  switch (action) {
    case "select": case "close": case "reload": case "back": case "forward":
      return request(action, id);
    case "home": case "navigate":
      return request(action, id, address(url));
    default: throw new Error();
  }
}

const server = createServer(client => {
  viewers.add(client);
  client.on("error", () => client.destroy());
  client.on("close", () => viewers.delete(client));
  client.setEncoding("utf8");
  let buffer = "";
  client.on("data", chunk => {
    buffer += chunk;
    if (buffer.length > 65536) return client.destroy();
    const lines = buffer.split("\n");
    buffer = lines.pop();
    for (const line of lines) {
      let requestId;
      schedule(async () => {
        const message = JSON.parse(line);
        if (message.action !== "history") return command(message);
        // History is a private reply to this viewer, never part of a tab snapshot.
        requestId = message.requestId;
        if (!Number.isSafeInteger(requestId) || !foreground || client.destroyed) throw new Error();
        const history = await accountHistory(message.history, payload =>
          request("history", undefined, undefined, payload));
        send(client, { requestId, history });
      }, () => {
        send(client, { requestId, error: true });
        if (requestId === undefined) refresh();
      });
    }
  });
  refresh();
});
async function shutdown() {
  if (closing) return;
  closing = true;
  displayActivity.close();
  watch?.kill();
  server.close();
  native.close();
  for (const client of viewers) client.destroy();
  if (browser) await stopFailedBrowser(browser);
  process.exit(0);
}
for (const [listener, path] of [[native, bridge], [server, socket]]) {
  await unlink(path).catch(error => { if (error.code !== "ENOENT") throw error; });
  await new Promise(resolve => listener.listen(path, resolve));
  await chmod(path, 0o600);
}
if (!only) watch = watchActiveWindow(updateFocus);
process.on("SIGTERM", shutdown);
const input = createInterface({ input: process.stdin });
input.on("line", line => schedule(async () => {
  await open(JSON.parse(line));
  process.stdout.write("1\n");
}, () => process.stdout.write("0\n")));
input.on("close", shutdown);
