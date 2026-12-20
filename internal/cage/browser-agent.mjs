import { spawn, execFile } from "node:child_process";
import { Firefox, prepareFirefox, watchActiveWindow } from "./firefox.mjs";
import { rename, lstat } from "node:fs/promises";
import { dirname, join } from "node:path";
import { promisify } from "node:util";
const runFile = promisify(execFile);
import { readFileSync, writeFileSync, mkdirSync, existsSync, rmSync, constants } from "node:fs";
import { open } from "node:fs/promises";
import http from "node:http";
import { auditBrowser, classifyAuditFailure, waitUntilTabOpenSettles } from "./browser-audit.mjs";
import { defaultBrowserExecutable } from "./browser-launch.mjs";
import { saveHomepage } from "./browser-homepage.mjs";
import { BrowserVault } from "./browser-vault.mjs";
import { formatCDPDiagnostic } from "./browser-login.mjs";
import { navigationEntry } from "./browser-history.mjs";
import { BrowserVisibility, rememberOpener, targetAfterClose } from "./browser-visibility.mjs";
import { BrowserWheel, createActivitySignal, createPointerProbe } from "./browser-wheel.mjs";
import { nativeInput } from "./native-input.mjs";
import { createDisplaySettings, displayDensity } from "./display-density.mjs";
import { DownloadManager } from "./browser-downloads.mjs";
import { UploadManager, uploadLimit } from "./browser-uploads.mjs";
import { randomUUID, timingSafeEqual } from "node:crypto";

const config = JSON.parse(
  readFileSync("/etc/workbench/browser-control.json", "utf8"),
);
const displayScale = config.display_scale === 1.5 ? 1.5 : 2;
const themeFile = "/home/cage-browser/theme.json";
let browserTheme = "";
try {
  const saved = JSON.parse(readFileSync(themeFile, "utf8")).variant;
  if (saved === "light" || saved === "dark") browserTheme = saved;
} catch {}
// Started before Firefox, which then opens at this density.
const displaySettings = createDisplaySettings({ file: "/home/cage-browser/.cache/display/xsettings.conf", initial: displayScale, initialTheme: browserTheme });
process.on("exit", () => displaySettings.close());
const homepageFile = "/home/cage-browser/homepage.json";
const downloadPath = "/home/cage-browser/Downloads";
mkdirSync(downloadPath, { recursive: true });
// This service renders the local editor and performs network checks only.
const profile = "/home/cage-browser/.mozilla/firefox/editor";
const startup = new AbortController();
const isEditor = t => t?.url?.startsWith("http://127.0.0.1:18080/");
const documents = new Map(), favicons = new Map();
const splitView = null;
let firefox, activeId = "", ready = false, shuttingDown = false;
function isBrowserTab(t) {
  return !auditExclusions.has(t.targetId) && !auditExclusions.has(t.browserContextId) && !auditExclusions.has(t.url);
}
const events = new Set();
let navigation = { id: "", back: false, forward: false }, navigationSequence = 0;
// Context IDs and unique blank-page URLs are registered before target creation.
const auditExclusions = new Set();
const auditCreations = new Set(), deferredTargetInfo = new Map();
let openingTargets = 0;
const targets = new Map(), sessions = new Map();
const pointerProbe = createPointerProbe();
const displayActivity = createActivitySignal({ path: "/home/cage-browser/.cache/display/activity.sock" });
process.on("exit", () => { pointerProbe.close(); displayActivity.close(); });
// A scrolled distance goes to the one page that fills the window. Two panes,
// developer tools and a hidden window keep the wheel steps of the display.
const browserWheel = new BrowserWheel({
  cdp,
  pointer: pointerProbe,
  activity: displayActivity,
  target: async () => {
    if (!ready || !targets.has(activeId) || splitView || !visibility.visible) return null;
    return session(activeId).catch(() => null);
  },
});
let browserVNCViewers = false;
function canHideBrowser() {
  // Legacy viewers connect directly to the loopback VNC server. Keep their
  // window visible after the last managed workbench viewer disconnects.
  for (const file of ["/proc/net/tcp", "/proc/net/tcp6"]) {
    const entries = readFileSync(file, "utf8").trim().split("\n").slice(1);
    if (entries.some(line => {
      const fields = line.trim().split(/\s+/);
      return fields[3] === "01" && fields[1].endsWith(":3E1C");
    })) { browserVNCViewers = true; return false; }
  }
  browserVNCViewers = false;
  return true;
}
const visibility = new BrowserVisibility(cdp, () => [...targets.keys()], canHideBrowser, () => activeId);
let checkingBrowserViewers = false;
setInterval(() => {
  if (!ready || visibility.visible || checkingBrowserViewers) return;
  const previous = browserVNCViewers;
  try { canHideBrowser(); } catch { return; }
  if (previous === browserVNCViewers) return;
  checkingBrowserViewers = true;
  void visibility.sync().catch(() => {}).finally(() => { checkingBrowserViewers = false; });
}, 1000).unref();
const vault = new BrowserVault({ cdp, active: () => activeId, tab: id => targets.get(id) });
const downloads = new DownloadManager({
  directory: "/home/cage-browser",
  changed: () => broadcastState(),
  cancel: id => cdp("Browser.cancelDownload", { guid: id }),
  save: async (id, name) => {
    let output;
    try {
      output = (await runFile("/usr/bin/sudo", ["/usr/local/libexec/save-download", id, name], { maxBuffer: 16384 })).stdout;
    } catch (error) {
      output = error.stdout || '{"ok":false,"error":"下载保存未完成，请检查共享目录后重试。"}';
    }
    return JSON.parse(output);
  },
});
const uploadDirectory = "/home/cage-browser/.uploads";
rmSync(uploadDirectory, { recursive: true, force: true });
rmSync("/home/cage-browser/.cage-uploads", { recursive: true, force: true });

const uploads = new UploadManager({ directory: uploadDirectory, cdp, changed: () => broadcastState() });
function cdp(...args) {
  return firefox.send(...args);
}
function updateTargetInfo(t) {
  if (!isBrowserTab(t)) return;
  const fresh = !targets.has(t.targetId);
  const previous = targets.get(t.targetId);
  targets.set(t.targetId, rememberOpener(t, previous));
  if (fresh && !openingTargets) void session(t.targetId).catch(() => {});
  broadcastState();
  if (!activeId) activeId = t.targetId;
  if (ready && fresh && t.openerId)
    void activate(t.targetId, true).catch(() => {});
  else if (ready && fresh && !openingTargets)
    void visibility.sync().then(syncWindowFocus).catch(() => {});
}

async function auditCDP(method, params, ...args) {
  if (method !== "Target.createTarget" || params.browserContextId)
    return cdp(method, params, ...args);
  // Firefox initially announces a background tab as about:blank, before its
  // diagnostic URL or creation reply. Delay classification until its ID is known.
  let complete;
  const creating = new Promise(resolve => { complete = resolve; });
  auditCreations.add(creating);
  try {
    const result = await cdp(method, params, ...args);
    auditExclusions.add(result.targetId);
    return result;
  } finally {
    auditCreations.delete(creating);
    if (!auditCreations.size) {
      for (const t of deferredTargetInfo.values()) updateTargetInfo(t);
      deferredTargetInfo.clear();
    }
    complete();
  }
}
const transfers = new Map();
async function downloadSignal(method, p) {
  if (method === "browsingContext.downloadWillBegin") {
    const guid = randomUUID();
    transfers.set(p.navigation, guid);
    downloads.begin(guid, p.suggestedFilename || "download");
    return;
  }
  const guid = transfers.get(p.navigation);
  if (!guid) return;
  transfers.delete(p.navigation);
  try {
    if (p.status !== "complete" || !p.filepath || dirname(p.filepath) !== downloadPath) throw new Error();
    const file = await lstat(p.filepath);
    if (!file.isFile()) throw new Error();
    await rename(p.filepath, join(downloadPath,guid));
    downloads.progress({guid,state:"completed",receivedBytes:file.size,totalBytes:file.size});
  } catch {
    downloads.progress({guid,state:"canceled"});
  }
}

function removeTab(id) {
  auditExclusions.delete(id);
  deferredTargetInfo.delete(id);
  const closed = targets.get(id);
  if (!closed) return;
  targets.delete(id);
  vault.remove(id);
  sessions.delete(id);
  browserWheel.forget(id);
  favicons.delete(id);
  documents.delete(id);
  uploads.cancelTab(id);
  if (activeId === id) {
    activeId = targetAfterClose(targets,closed);
    if (activeId) void activate(activeId).catch(()=>{});
  }
  broadcastState();
}

const revisions = new Map();
async function signal(method,p) {
  const id = p.context;
  if (method.startsWith("browsingContext.download")) return downloadSignal(method,p);
  if (method === "script.message") {
    if (p.channel === "credentialFormSubmitted" && p.data.type === "string")
      vault.event({sessionId:p.source.context,method:"Runtime.bindingCalled",
        params:{name:p.channel,executionContextId:"credential-autofill",payload:p.data.value}});
    return;
  }
  if (method === "browsingContext.contextDestroyed") {
    revisions.delete(id);
    removeTab(id);
    return;
  }
  if (method === "input.fileDialogOpened") {
    if (id === activeId && p.element?.sharedId)
      await uploads.opened(id,id,{backendNodeId:p.element.sharedId,mode:p.multiple?"selectMultiple":"selectSingle"});
    return;
  }
  if (method === "browsingContext.contextCreated") {
    if (p.parent !== null) return;
    const t = firefox.target(p);
    if (auditCreations.size) deferredTargetInfo.set(id,t);
    else updateTargetInfo(t);
    return;
  }
  if (!targets.has(id)) return;
  if (method === "browsingContext.navigationStarted") {
    documents.set(id,p.navigation);
    uploads.cancelTab(id);
    return;
  }
  const revision = Symbol();
  revisions.set(id,revision);
  const target = (await firefox.tree()).find(t=>t.targetId===id);
  if (!target) return;
  const t = await firefox.info(target);
  if (!targets.has(id) || revisions.get(id)!==revision) return;
  updateTargetInfo(t);
  if (method==="browsingContext.domContentLoaded" || method==="browsingContext.load")
    vault.event({sessionId:id,method:"Page.frameNavigated",params:{frame:{id}}});
  if (id===activeId) void refreshNavigation();

}
// systemd restarts the controller after an unexpected error. Record its kind
// and source line only: error messages can carry page addresses.
const fatal = kind => error => {
  const frame = String(error?.stack || "").split("\n").find(line => line.trimStart().startsWith("at "))?.trim();
  console.error(`Browser controller ${kind}: ${error?.name || typeof error}${error?.code ? ` ${error.code}` : ""}${frame ? ` ${frame}` : ""}`);
  process.exit(1);
};
process.on("uncaughtException", fatal("uncaught exception"));
process.on("unhandledRejection", fatal("unhandled rejection"));
async function startDesktop() {
  await prepareFirefox(profile,process.env.BROWSER_LANG || "en-US",null,downloadPath);
  firefox = await Firefox.start(defaultBrowserExecutable,["--profile",profile,"about:blank"],process.env,startup.signal);
  firefox.closed.then(()=>process.exit(shuttingDown ? 0 : 1));
  firefox.onSignal = (method,p) => void signal(method,p).catch(()=>{});
}
async function session(id) {
  if (!targets.has(id)) throw new Error("Tab no longer exists");
  if (!sessions.has(id)) {
    sessions.set(id,id);
    void vault.attach(id,id).catch(()=>{});
  }
  return id;
}
let focusRevision = 0;
async function syncWindowFocus() {
  const revision = ++focusRevision;
  const current = targets.get(activeId);
  if (!ready || !visibility.visible || !current || openingTargets ||
      ![...targets.values()].some(tab => tab.windowId !== current.windowId)) return;
  const id = await firefox.focusedTab(targets, activeId);
  // Do not raise a window in response to a focus notification. A newer
  // click or a closing window can supersede the asynchronous observation.
  if (id && revision === focusRevision && targets.has(id) && visibility.visible) selectTab(id);
}
function selectTab(id, focus = false) {
  focusRevision++;
  activeId = id;
  void refreshNavigation();
  broadcastState(focus);
}
async function activate(id, focus = false) {
  focusRevision++;
  if (!targets.has(id)) throw new Error("Tab no longer exists");
  // Restored background tabs may have no live renderer until activated.
  try {
    await visibility.activate(id);
  } catch (error) {
    if (!focus) throw error;
    // A newly focused tab (such as a login page opened while the browser view
    // is hidden) must still open and navigate even if Openbox lags on window
    // state sync; the subsequent /visibility call re-syncs fullscreen state.
    console.error("Browser visibility sync deferred during focus:", formatCDPDiagnostic(error));
    await cdp("Target.activateTarget", { targetId: id }).catch(() => {});
  }
  await session(id);
  // A download popup can close during session attachment. Its opener is
  // still active, or targetDestroyed has already selected a live tab.
  if (!targets.has(id)) throw new Error("Tab no longer exists");
  selectTab(id, focus);
}
function checkedURL(value) {
  if (value === "about:blank") return value;
  if (/^https?:\/\//i.test(value)) {
    const url = new URL(value);
    if (url.username || url.password) throw new Error("Only HTTP(S) URLs without credentials are accepted");
    return url.href;
  }
  throw new Error("Only HTTP(S) URLs and supported browser pages are accepted");
}
async function openEditorTab(address) {
  openingTargets++;
  try {
    const { targetId } = await cdp("Target.createTarget", {
      url: "about:blank",
      background: false,
    }, undefined, 12000);
    // The response and discovery event may arrive in either order.
    if (!targets.has(targetId))
      targets.set(targetId, { targetId, type: "page", url: "about:blank", title: "" });
    await activate(targetId, true);
    await cdp("Page.navigate", { url: address }, await session(targetId), 12000);
    const tab = targets.get(targetId);
    if (tab && !isEditor(tab)) tab.url = address;
    broadcastState(true);
    return { id: targetId };
  } finally {
    openingTargets--;
  }
}
async function editor(workspace = config.workspace, reload = false) {
  if (typeof workspace !== "string" || !workspace.startsWith("/")) throw new Error("Invalid workspace");
  if (!existsSync("/usr/bin/code-server")) throw new Error("Editor is not installed");
  const editorURL = `http://127.0.0.1:18080/?folder=${encodeURIComponent(workspace)}`;
  const existing = [...targets.values()].find((t) =>
    t.url === editorURL,
  );
  if (existing && !reload) {
    await activate(existing.targetId);
    return { id: existing.targetId };
  }
  const response = await fetch("http://127.0.0.1:18080/login", {
    method: "POST",
    redirect: "manual",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ password: config.editorPassword }),
    // The first request also wakes an idle editor and waits for its health check.
    signal: AbortSignal.timeout(20000),
  });
  const cookies = response.headers.getSetCookie().map((raw) => {
    const first = raw.split(";")[0],
      index = first.indexOf("=");
    return {
      name: first.slice(0, index),
      value: first.slice(index + 1),
      domain: "127.0.0.1",
      path: "/",
      httpOnly: true,
      sameSite: "Lax",
    };
  });
  if (!cookies.length) throw new Error("Editor authentication is unavailable");
  await cdp("Storage.setCookies", { cookies });
  if (existing) {
    await activate(existing.targetId);
    await cdp("Page.reload", {}, await session(existing.targetId));
    return { id: existing.targetId };
  }
  return openEditorTab(editorURL);
}
async function restartEditor(workspace) {
  await runFile("/usr/bin/sudo", ["/usr/bin/systemctl", "restart", "code-editor.service"], { timeout: 18000, maxBuffer: 4096 });
  const deadline = Date.now() + 5000;
  while (Date.now() < deadline) {
    try {
      const response = await fetch("http://127.0.0.1:18080/healthz", { signal: AbortSignal.timeout(1000) });
      if (response.ok) return editor(workspace || config.workspace, true);
    } catch {}
    await new Promise(resolve => setTimeout(resolve, 200));
  }
  throw new Error("编辑器尚未恢复，请稍后重试。");
}
async function tabState() {
  await Promise.allSettled([...auditCreations]);
  const tabs = (await firefox.tree()).filter(isBrowserTab);
  for (const t of tabs) {
    const previous = targets.get(t.targetId);
    // Firefox can still list a closing popup after contextDestroyed. Only
    // contextCreated and initial discovery may add tabs, never a late snapshot.
    if (!previous) continue;
    targets.set(t.targetId, rememberOpener({ ...t, title: previous.title }, previous));
  }
  await refreshNavigation();
  return publicState();
}
function navigationState(history) {
  return { back: !!navigationEntry(history, -1), forward: !!navigationEntry(history, 1) };
}
async function refreshNavigation() {
  const id = activeId, sequence = ++navigationSequence;
  if (!targets.has(id)) return;
  try {
    const history = await cdp("Page.getNavigationHistory", {}, await session(id));
    // A slow response for an earlier navigation must not replace newer state.
    if (id !== activeId || sequence !== navigationSequence || !targets.has(id)) return;
    navigation = { id, ...navigationState(history) };
    broadcastState();
  } catch {
    // Keep the last confirmed state while the browser is temporarily unavailable.
  }
}
function displayTitle(tab) {
  const title = tab.title;
  if (
    !title ||
    title === tab.url ||
    title === tab.url.replace(/^https?:\/\//, "")
  ) {
    try {
      return new URL(tab.url).hostname;
    } catch {
      return "新标签页";
    }
  }
  return title.slice(0, 160);
}
function publicState() {
  return {
    active: isEditor(targets.get(activeId)) ? activeId : "",
    split: splitView,
    back: navigation.id === activeId && targets.has(activeId) && navigation.back,
    forward: navigation.id === activeId && targets.has(activeId) && navigation.forward,
    downloads: downloads.snapshot(),
    uploads: uploads.snapshot(),
    tabs: [...targets.values()].filter(isEditor).map((t) => ({
      id: t.targetId,
      title: displayTitle(t),
      url: t.url,
      document: documents.get(t.targetId) || "",
      favicon: favicons.get(t.targetId) || "",
      kind: "editor",
      workspace: new URL(t.url).searchParams.get("folder") || config.workspace,
    })),
  };
}
function broadcastState(focus = false, desktopFocus = false) {
  const payload =
    "data: " + JSON.stringify({ ...publicState(), focus, desktopFocus }) + "\n\n";
  for (const stream of events) stream.write(payload);
}
setInterval(() => {
  for (const stream of events) stream.write(": heartbeat\n\n");
}, 10000).unref();
let displaySize = "";
async function resizeDisplay(width, height, density) {
  // A viewer that names no density sized its display for the configured one.
  const scale = density === undefined || !displaySettings.available ? displayScale : displayDensity(density);
  if (
    scale === null ||
    !Number.isInteger(width) ||
    !Number.isInteger(height) ||
    width < 160 * scale ||
    height < 240 * scale ||
    width > 8192 ||
    height > 8192
  )
    throw new Error("Invalid display size");
  const result = { ok: true, ...(displaySettings.available ? { scale: displaySettings.set(scale) } : {}) };
  const name = `mode-${width}x${height}`;
  if (displaySize === name) {
    // A viewer attaching at an unchanged size still restores the full rate.
    // A display that restarted no longer has this mode and is set up again,
    // instead of keeping its default size behind a successful reply.
    try {
      await runFile("/usr/bin/xrandr", ["--output", "VNC-0", "--mode", name]);
      return result;
    } catch {
      displaySize = "";
    }
  }
  const { stdout } = await runFile("/usr/bin/xrandr", ["--query"]);
  if (!stdout.includes(name)) {
    const rate = (((width + 32) * (height + 8) * 60) / 1000000).toFixed(3);
    await runFile("/usr/bin/xrandr", [
      "--newmode",
      name,
      rate,
      String(width),
      String(width + 8),
      String(width + 16),
      String(width + 32),
      String(height),
      String(height + 1),
      String(height + 2),
      String(height + 8),
      "+HSync",
      "-VSync",
    ]);
    await runFile("/usr/bin/xrandr", ["--addmode", "VNC-0", name]);
  }
  await runFile("/usr/bin/xrandr", ["--output", "VNC-0", "--mode", name]);
  displaySize = name;
  for (const old of stdout.matchAll(/^\s+((?:mode|cage)-\d+x\d+)/gm))
    if (old[1] !== name) {
      await runFile("/usr/bin/xrandr", ["--delmode", "VNC-0", old[1]]).catch(
        () => {},
      );
      await runFile("/usr/bin/xrandr", ["--rmmode", old[1]]).catch(() => {});
    }
  return result;
}
let mutations = Promise.resolve();
function mutate(fn) {
  const result = mutations.then(fn);
  mutations = result.catch(() => {});
  return result;
}

function pasteImage(png) {
  if (typeof png !== "string" || png.length > 27962028) throw new Error("Image too large");
  const data = Buffer.from(png, "base64");
  if (!data.subarray(0, 8).equals(Buffer.from([137,80,78,71,13,10,26,10]))) throw new Error("Invalid PNG");
  return new Promise((resolve, reject) => {
    const child = spawn("/usr/local/libexec/image-input", ["paste"], {
      stdio: ["pipe", "ignore", "ignore"], timeout: 15000,
    });
    child.on("error", reject);
    child.stdin.on("error", reject);
    child.on("close", (code) => code === 0 ? resolve() : reject(new Error("Image paste failed")));
    child.stdin.end(data);
  });
}

// Links from xdg-open can contain authorization parameters. Only the
// controller can redeem a one-shot handle, never a workbench subscriber.
const links = new Map();
function forwardLink(input) {
  const stream = events.values().next().value;
  if (!stream || links.size >= 32) throw new Error("No workbench available");
  const id = randomUUID();
  const url = checkedURL(input.url);
  const timer = setTimeout(() => links.delete(id), 30000);
  links.set(id, { url, account: input.account, timer });
  stream.write("event: browser-link\ndata: " + JSON.stringify({ id }) + "\n\n");
}
let phoneBrowser;
const server = http.createServer(async (req, res) => {
  res.setHeader("Cache-Control", "no-store");
  res.setHeader("Content-Type", "application/json");
  const auth = Buffer.from(req.headers.authorization || ""),
    expected = Buffer.from("Bearer " + config.token);
  if (auth.length !== expected.length || !timingSafeEqual(auth, expected)) {
    res.writeHead(401);
    res.end("{}");
    return;
  }
  if (req.headers.origin) {
    res.writeHead(403);
    res.end("{}");
    return;
  }
  try {
    if (!ready) throw new Error("Browser is starting");
    const route = new URL(req.url, "http://localhost");
    if (req.method === "POST" && route.pathname === "/upload-file") {
      if (Number(req.headers["content-length"]) > uploadLimit) throw new Error("每个文件不能超过 2 GB");
      res.end(JSON.stringify(await uploads.receive(route.searchParams.get("id"), route.searchParams.get("name"), req)));
      return;
    }
    if (req.method === "GET" && route.pathname === "/download-file") {
      const source = downloads.sourceFile(route.searchParams.get("id"));
      const file = await open(source, constants.O_RDONLY | constants.O_NOFOLLOW);
      const stat = await file.stat();
      if (!stat.isFile()) { await file.close(); throw new Error("下载文件不可用"); }
      res.setHeader("Content-Type", "application/octet-stream");
      res.setHeader("Content-Length", stat.size);
      const stream = file.createReadStream();
      res.on("close", () => stream.destroy());
      stream.on("error", () => res.destroy());
      stream.pipe(res);
      return;
    }
    if (req.method === "GET" && req.url === "/health") {
      res.end('{"ready":true}');
      return;
    }
    if (req.method === "GET" && req.url === "/events") {
      res.setHeader("Content-Type", "text/event-stream");
      res.setHeader("Connection", "keep-alive");
      res.flushHeaders();
      events.add(res);
      res.write("data: " + JSON.stringify(publicState()) + "\n\n");
      res.on("close", () => events.delete(res));
      return;
    }
    if (req.method === "GET" && req.url === "/tabs") {
      res.end(JSON.stringify(await tabState()));
      return;
    }
    if (req.method !== "POST") {
      res.writeHead(404);
      res.end("{}");
      return;
    }
    let text = "";
    for await (const chunk of req) {
      text += chunk;
      if (text.length > (req.url === "/paste-image" ? 28 * 1024 * 1024 : req.url === "/paste-text" ? 12 * 1024 * 1024 + 4096 : req.url === "/cookies" ? 1 << 20 : 65536)) throw new Error("Request too large");
    }
    const input = JSON.parse(text || "{}");
    // Ahead of the queue below: a scroll does not wait for a tab operation.
    if (req.url === "/wheel") { res.end(JSON.stringify(await browserWheel.deliver(input))); return; }
    if (["/phone-desktop/open", "/phone-desktop/frame", "/phone-desktop/action", "/phone-desktop/close"].includes(req.url)) {
      const { phoneDesktop } = await import("./browser-phone-desktop.mjs");
      try { res.end(JSON.stringify(await phoneDesktop(req.url.split("/").pop(), input))); }
      catch (error) { res.writeHead(error.status || 503); res.end("{}"); }
      return;
    }
    if (["/phone-browser/open", "/phone-browser/action", "/phone-browser/frame", "/phone-browser/close", "/phone-browser/history"].includes(req.url)) {
      // Load only for a phone operation, keeping desktop startup independent.
      const { PhoneBrowser } = await import("./browser-phone.mjs");
      phoneBrowser ??= new PhoneBrowser();
      const op = req.url.slice("/phone-browser/".length);
      const controller = op === "open" ? new AbortController() : null;
      const cancel = () => controller.abort();
      if (controller) {
        if (res.destroyed) return;
        res.once("close", cancel);
      }
      try {
        res.end(JSON.stringify(op === "history" ? await phoneBrowser.history(input) : await phoneBrowser.run(op, input, controller?.signal)));
      } catch (error) {
        res.writeHead([403, 409, 410, 503].includes(error.status) ? error.status : 400);
        res.end(JSON.stringify({ error: error.message }));
      } finally { res.off("close", cancel); }
      return;
    }
    if (req.url === "/desktop-focus") {
      broadcastState(false, true);
      res.end('{"ok":true}');
      return;
    }
    if (req.url === "/account-browser") {
      // Only the display ID crosses the event stream. OAuth URLs stay local.
      if (!/^[a-f0-9]{24}$/.test(input.account) || !events.size) {
        res.writeHead(409);
        res.end("{}");
        return;
      }
      for (const stream of events) stream.write("event: account-browser\ndata: " + JSON.stringify({ id: input.account }) + "\n\n");
      res.end('{"ok":true}');
      return;
    }
    if (req.url === "/desktop-update") {
      if (events.size === 0) {
        res.writeHead(409);
        res.end('{"error":"no workbench connected"}');
        return;
      }
      const payload = "event: desktop-update\ndata: {}\n\n";
      for (const stream of events) stream.write(payload);
      res.end('{"ok":true}');
      return;
    }
    if (req.url === "/upload-start" || req.url === "/upload-finish") {
      const result = await mutate(async () => {
        const tabId = req.url === "/upload-start" ? input.id : uploads.request(input.id).tabId;
        if (!targets.has(tabId) || activeId !== tabId) throw new Error("文件接收网页已切换，请返回原网页重试");
        return req.url === "/upload-start"
          ? uploads.start(tabId, await session(tabId), input)
          : uploads.finish(input.id);
      });
      res.end(JSON.stringify(result)); return;
    }
    if (req.url === "/upload-cancel") { uploads.cancel(input.id); res.end('{"ok":true}'); return; }
    if (req.url === "/download-retry") {
      res.end(JSON.stringify(downloads.retry(input.id)));
      return;
    }
    if (req.url === "/download-discard") {
      res.end(JSON.stringify(downloads.discard(input.id)));
      return;
    }
    if (req.url === "/audit") {
      if (typeof input?.timezone !== "string" || !input.timezone || input.timezone.length > 128)
        throw new Error("诊断时区无效");
      // Settings-only monitoring reads the profile. It does not need to run
      // while a user tab is still being created; that race is what times the
      // sample out and looks like a timezone failure.
      if (input.network !== true) {
        const stillOpening = await waitUntilTabOpenSettles(
          () => openingTargets > 0,
          (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
        );
        if (stillOpening) throw Object.assign(new Error("tab open"), { code: "browser_busy" });
      }
      res.end(JSON.stringify(await auditBrowser(auditCDP, auditExclusions, input.network === true, input.timezone, input.device === true)));
      return;
    }
    const result = await mutate(async () => {
      if (req.url === "/vault") {
        try { return await vault.request(input); }
        catch (error) { return { vaultError: error.message }; }
      }
      if (req.url === "/new" || req.url === "/login-open") {
        forwardLink(input);
        return { ok: true };
      }
      if (req.url === "/take-link") {
        const link = links.get(input.id);
        if (!link) throw new Error("Expired link");
        links.delete(input.id);
        clearTimeout(link.timer);
        return { url: link.url, account: link.account };
      }
      if (req.url === "/login-finish") return { ok: true };
      if (req.url === "/homepage") {
        const url = checkedURL(input.url);
        if (url === "about:blank") throw new Error("Homepage must be an HTTP(S) URL");
        // Attach syncs this preference while outbound traffic is still
        // blocked. Only the post-check startup reload may open the page.
        saveHomepage(homepageFile, url);
        return { ok: true };
      }
      if (req.url === "/split") {
        if (input.left || input.right) throw new Error("Firefox 不支持双网页分屏");
        return { split:null };
      }
      if (req.url === "/info") {
        const { product, protocolVersion } = await cdp("Browser.getVersion");
        return { product, protocolVersion };
      }
      if (req.url === "/visibility") {
        await visibility.set(input.visible);
        return { ok: true };
      }
      if (req.url === "/theme") {
        const next = input.variant === "light" || input.variant === "dark" ? input.variant : "";
        if (input.variant !== undefined && input.variant !== "" && next === "")
          throw new Error("Invalid browser theme");
        browserTheme = next;
        if (browserTheme) {
          writeFileSync(themeFile, JSON.stringify({ variant: browserTheme }), { mode: 0o600 });
        } else {
          rmSync(themeFile, { force: true });
        }
        displaySettings.setTheme(browserTheme);
        return { ok: true, variant: browserTheme };
      }
      if (req.url === "/resize")
        return resizeDisplay(input.width, input.height, input.scale);
      if (req.url === "/editor") return editor(input.workspace || config.workspace);
      if (req.url === "/editor-restart") return restartEditor(input.workspace);
      if (req.url === "/ime") {
        if (!["browser", "desktop"].includes(input.target)) throw new Error("Input target is invalid");
        if (input.target === "browser" && input.mode !== "cancel" &&
            (input.id !== activeId || !targets.has(input.id))) throw new Error("Input target changed");
        return nativeInput(input);
      }
      const id = input.id || activeId;
      if (!targets.has(id)) throw new Error("Tab no longer exists");
      switch (req.url) {
        case "/copy-context": {
          if (!/^[a-f0-9]{32}$/.test(input.context || "") || id !== activeId)
            throw new Error("Copy target changed");
          break;
        }
        case "/paste-image":
          if (input.id !== activeId) throw new Error("Image target changed");
          await pasteImage(input.png);
          break;
        case "/paste-text": {
          if (input.id !== activeId || typeof input.text !== "string" || Buffer.byteLength(input.text) > 2 * 1024 * 1024)
            throw new Error("Input target or text is invalid");
          const field = await nativeInput({ target: "browser", mode: "status" });
          if (!field.available || field.context !== input.context || input.id !== activeId) throw new Error("Input target changed");
          await cdp("Input.insertText", { text: input.text }, await session(id));
          break;
        }
        case "/insert-text":
          if (input.id !== activeId || typeof input.text !== "string" ||
              !input.text || Buffer.byteLength(input.text, "utf8") > 8192)
            throw new Error("Input target or text is invalid");
          await cdp("Input.insertText", { text: input.text }, await session(id));
          break;
        case "/activate":
          await activate(id);
          break;
        case "/close": {
          if (targets.size === 1) await cdp("Target.createTarget", {url:"about:blank",background:true});
          await cdp("Target.closeTarget",{targetId:id});
          removeTab(id);
          break;
        }
        case "/reload":
          await cdp("Page.reload", {}, await session(id));
          break;
        case "/back":
        case "/forward": {
          const sid = await session(id),
            h = await cdp("Page.getNavigationHistory", {}, sid),
            entry = navigationEntry(h, req.url === "/back" ? -1 : 1);
          if (entry)
            await cdp(
              "Page.navigateToHistoryEntry",
              { entryId: entry.id },
              sid,
            );
          break;
        }
        default:
          throw new Error("Unknown browser action");
      }
      return { ok: true };
    });
    res.end(JSON.stringify(result));
  } catch (error) {
    if (req.url === "/homepage" && error.code === "ENOSPC") {
      res.writeHead(507);
      res.end(JSON.stringify({ code: "disk_full" }));
      return;
    }
    // Readiness and body parsing can fail before the audit route is reached.
    // Do not echo JSON parse errors: they may quote part of the request.
    const failure = classifyAuditFailure(error);
    if (req.url === "/audit" || (req.url === "/health" && !ready) || failure.code === "cdp_timeout") {
      res.writeHead(failure.status);
      res.end(JSON.stringify({ error: failure.error, stage: failure.stage, code: failure.code }));
      return;
    }
    res.writeHead(400);
    res.end(JSON.stringify({ error: error.message }));
  }
});
// The workbench keeps its connections for 30 seconds between requests and
// each new one costs it an SSH session. Node's default of 5 seconds closed
// them first, also in the middle of a request that had just been sent.
server.keepAliveTimeout = 45000;
server.listen(18500, "127.0.0.1");
(async () => {
  await startDesktop();
  await cdp("Browser.setDownloadBehavior",{behavior:"allow",downloadPath});
  for (const t of await firefox.tree()) if (isBrowserTab(t)) updateTargetInfo(await firefox.info(t));
  const editorTab = [...targets.values()].find(isEditor);
  if (editorTab) await activate(editorTab.targetId);
  const watch = watchActiveWindow(syncWindowFocus);
  process.on("exit", () => watch.kill());
  ready = true;
  broadcastState();
})().catch(error => {
  if (shuttingDown) process.exit(0);
  console.error("Browser startup failed:", error.message);
  process.exit(1);
});
process.on("SIGTERM", () => {
  shuttingDown = true;
  startup.abort();
  server.close();
  void phoneBrowser?.dispose();
  void firefox?.close().catch(() => {});
  setTimeout(() => process.exit(0), 2000).unref();
});
