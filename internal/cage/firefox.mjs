// Shared Firefox WebDriver BiDi transport. Each display owns its process and profile.
import { spawn } from "node:child_process";
import { mkdir, readFile, writeFile, rename } from "node:fs/promises";
import { join } from "node:path";
import { stopFailedBrowser } from "./browser-launch.mjs";

// Openbox focus can change without a navigation or a tab command.
export function watchActiveWindow(changed) {
  const watch = spawn("xprop", ["-root", "-spy", "_NET_ACTIVE_WINDOW"], { stdio: ["ignore", "pipe", "ignore"] });
  watch.stdout.on("data", () => changed().catch(() => {}));
  watch.on("error", () => console.error("Window focus notifications unavailable"));
  return watch;
}

const allocated = new Set();
function allocate() {
  // This small range is restricted to the browser UID by browser-session.
  for (let port = 18510; port < 18530; port++) {
    if (allocated.has(port)) continue;
    allocated.add(port);
    return port;
  }
  throw new Error("Firefox 会话已满");
}

export async function prepareFirefox(profile, language, proxyPort, downloadPath) {
  await mkdir(profile, { recursive: true, mode: 0o700 });
  const prefs = {
    "intl.accept_languages": [...new Set([language, language.split("-")[0]])].join(","),
    "intl.locale.requested": language,
    "browser.shell.checkDefaultBrowser": false,
    "browser.aboutwelcome.enabled": false,
    "browser.startup.homepage_override.mstone": "ignore",
    "browser.startup.page": proxyPort ? 0 : 3,
    "browser.sessionstore.resume_from_crash": !proxyPort,
    // The desktop controller already replaces the last tab across all
    // windows. Only the phone's separate session keeps its window alive.
    "browser.tabs.closeWindowWithLastTab": !proxyPort,
    "browser.tabs.warnOnClose": false,
    "browser.newtabpage.enabled": false,
    "browser.warnOnQuitShortcut": false,
    "browser.fullscreen.animate": false,
    "browser.startup.couldRestoreSession.count": -1,
    "signon.rememberSignons": false,
    "network.trr.mode": 5,
    "network.http.http3.enable": false,
    "media.peerconnection.enabled": false,
    "webgl.disabled": false,
    "network.proxy.allow_hijacking_localhost": true,
    ...(downloadPath && {
      "browser.download.folderList": 2,
      "browser.download.dir": downloadPath,
      "browser.download.useDownloadDir": true,
      "browser.download.alwaysOpenPanel": false,
    }),
    ...(proxyPort && {
      "network.proxy.type": 1,
      "network.proxy.socks": "127.0.0.1",
      "network.proxy.socks_port": proxyPort,
      "network.proxy.socks_version": 5,
      "network.proxy.socks_remote_dns": true,
      "network.proxy.no_proxies_on": "",
      "network.proxy.failover_direct": false,
      "network.dns.disablePrefetch": true,
    }),
  };
  if (!proxyPort) {
    // BiDi's simulated focus leaves the old Openbox window on screen.
    prefs["focusmanager.testmode"] = false;
    prefs["toolkit.legacyUserProfileCustomizations.stylesheets"] = true;
    await hideFirefoxBars(profile);
  }
  const file = join(profile, "user.js");
  await writeFile(
    file + ".next",
    Object.entries(prefs)
      .map(([key, value]) => "user_pref(" + JSON.stringify(key) + ", " + JSON.stringify(value) + ");\n")
      .join(""),
    { mode: 0o600 },
  );
  await rename(file + ".next", file);
}

// Only profiles displayed with a workbench header use this stylesheet.
export async function hideFirefoxBars(profile) {
  const dir = join(profile, "chrome");
  await mkdir(dir, { recursive: true, mode: 0o700 });
  const path = join(dir, "userChrome.css");
  const rule = "#TabsToolbar, #nav-bar, #PersonalToolbar { visibility: collapse !important; }";
  const old = await readFile(path, "utf8").catch(error => {
    if (error.code !== "ENOENT") throw error;
    return "";
  });
  if (!old.includes(rule)) {
    await writeFile(path + ".next", old + "\n" + rule + "\n", { mode: 0o600 });
    await rename(path + ".next", path);
  }
}

export class Firefox {
  static async start(binary, args, env, signal, port = allocate()) {
    const instance = new Firefox();
    try {
      const child = (instance.process = spawn(
        binary,
        ["--no-remote", "--remote-debugging-port", String(port), ...args],
        { env, stdio: ["ignore", "ignore", "pipe"] },
      ));
      instance.closed = new Promise((resolve) =>
        child.once("close", () => {
          allocated.delete(port);
          instance.disconnect();
          resolve();
        }),
      );
      await new Promise((resolve, reject) => {
        const timeout = setTimeout(() => reject(new Error("Firefox 启动超时")), 18000);
        const abort = () => reject(new Error("Firefox 启动取消"));
        const done = (fn) => (value) => {
          clearTimeout(timeout);
          signal?.removeEventListener("abort", abort);
          fn(value);
        };
        signal?.addEventListener("abort", abort, { once: true });
        if (signal?.aborted) abort();
        child.once("error", done(reject));
        child.once(
          "exit",
          done(() => reject(new Error("Firefox 启动时已退出"))),
        );
        let buffer = "";
        child.stderr.on("data", (data) => {
          buffer = (buffer + data).slice(-4096);
          const listening = /WebDriver BiDi listening on ws:\/\/(?:localhost|127\.0\.0\.1):(\d+)/.exec(
            buffer,
          );
          if (instance.socket || Number(listening?.[1]) !== port) return;
          const ws = (instance.socket = new WebSocket("ws://127.0.0.1:" + port + "/session"));
          ws.onopen = done(resolve);
          ws.onmessage = (e) => instance.receive(JSON.parse(e.data));
          ws.onerror = done(() => reject(new Error("Firefox 控制连接失败")));
          ws.onclose = () => {
            instance.disconnect();
            if (child.exitCode === null && !instance.stopping) child.kill();
          };
        });
      });
      const { capabilities } = await instance.request(
        "session.new",
        { capabilities: { alwaysMatch: { acceptInsecureCerts: false } } },
        12000,
      );
      instance.capabilities = capabilities;
      await instance.request("session.subscribe", {
        events: [
          "browsingContext.contextCreated",
          "browsingContext.contextDestroyed",
          "browsingContext.navigationStarted",
          "browsingContext.navigationFailed",
          "browsingContext.domContentLoaded",
          "browsingContext.load",
          "browsingContext.fragmentNavigated",
          "browsingContext.historyUpdated",
          "browsingContext.downloadWillBegin",
          "browsingContext.downloadEnd",
          "input.fileDialogOpened",
          "browsingContext.userPromptOpened",
          "script.message",
        ],
      });
      signal?.throwIfAborted();
      return instance;
    } catch (error) {
      if (instance.process) await stopFailedBrowser(instance.process);
      allocated.delete(port);
      throw error;
    }
  }
  sequence = 0;
  pending = new Map();
  documents = new Map();
  async close() {
    if (this.stopping) return this.closed;
    this.stopping = true;
    await this.request("browser.close", {}, 2000).catch(() => {});
    const force = setTimeout(() => this.process.kill(), 3000);
    await this.closed;
    clearTimeout(force);
  }
  disconnect() {
    for (const entry of this.pending.values()) entry.reject(new Error("Firefox 已断开"));
    this.pending.clear();
  }
  request(method, params = {}, timeout = 6000, acceptStart = false) {
    return new Promise((resolve, reject) => {
      if (this.socket?.readyState !== 1) return reject(new Error("Firefox 连接不可用"));
      const id = ++this.sequence;
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(Object.assign(new Error("Firefox " + method + " timeout"), { code: "cdp_timeout", method }));
      }, timeout);
      const done = (fn) => (value) => {
        clearTimeout(timer);
        this.pending.delete(id);
        fn(value);
      };
      const entry = { resolve: done(resolve), reject: done(reject) };
      // Firefox ESR can defer a wait:none reply until HTTP headers arrive.
      // A matching start event already confirms that Firefox took the URL.
      if (acceptStart) entry.navigation = params;
      this.pending.set(id, entry);
      this.socket.send(JSON.stringify({ id, method, params }));
    });
  }
  receive({ id, type, result, error, method, params: p }) {
    if (type !== "event") {
      const entry = this.pending.get(id);
      if (!entry) return;
      // Error text from the remote end can include URLs or page content.
      if (error) entry.reject(new Error("Firefox: " + error));
      else entry.resolve(result);
      return;
    }
    if (method === "browsingContext.navigationStarted") {
      this.documents.set(p.context, p.navigation);
      for (const entry of this.pending.values()) {
        const nav = entry.navigation;
        if (nav && nav.context === p.context && (nav.url === undefined || nav.url === p.url)) {
          entry.resolve({ navigation: p.navigation, url: p.url });
          break;
        }
      }
    }
    if (method === "browsingContext.contextDestroyed") this.documents.delete(p.context);
    this.onSignal?.(method, p);
    if (method === "browsingContext.contextCreated" && p.parent === null)
      this.onEvent?.({ method: "Target.targetCreated", params: { targetInfo: this.target(p) } });
    if (method === "browsingContext.userPromptOpened")
      this.onEvent?.({ method: "Page.javascriptDialogOpening", sessionId: p.context });
  }
  target(t) {
    return {
      type: "page",
      targetId: t.context,
      openerId: t.originalOpener || undefined,
      url: t.url,
      title: "",
      browserContextId: t.userContext === "default" ? undefined : t.userContext,
      windowId: t.clientWindow,
    };
  }
  async focusedTab(tabs, activeId) {
    // X11 can announce the new window before Firefox has focused it.
    // Only recheck the brief gap with no active window. The caller drops
    // observations superseded by another focus event or a tab selection.
    let windowId;
    for (const delay of [0, 50, 100]) {
      if (delay) await new Promise(resolve => setTimeout(resolve, delay));
      const { clientWindows } = await this.request("browser.getClientWindows", {});
      windowId = clientWindows.find(w => w.active)?.clientWindow;
      if (windowId) break;
    }
    if (!windowId || tabs.get(activeId)?.windowId === windowId) return;
    const candidates = [...tabs.values()].filter(t => t.windowId === windowId);
    if (candidates.length === 1) return candidates[0].targetId;
    for (const tab of candidates) {
      if (await this.evaluate(tab.targetId, 'document.visibilityState === "visible"', 1800)) return tab.targetId;
    }
  }
  async tree() {
    return (await this.request("browsingContext.getTree", { maxDepth: 0 })).contexts.map((t) =>
      this.target(t),
    );
  }
  async evaluate(context, expression, timeout, sandbox = "document") {
    const result = await this.request(
      "script.evaluate",
      {
        target: { context, sandbox },
        expression: "(async () => JSON.stringify(await (" + expression + "\n)))()",
        awaitPromise: true,
      },
      timeout,
    );
    if (result.type === "exception") throw new Error("Firefox 脚本执行失败");
    return result.result.value === undefined ? undefined : JSON.parse(result.result.value);
  }
  async info(tab) {
    // A navigation can commit after getTree. Read the title and URL from
    // the same document so login redaction applies to the right title.
    const meta = await this.evaluate(
      tab.targetId,
      '({url:document.URL,title:document.title,visible:document.visibilityState==="visible",back:window.navigation?.canGoBack,forward:window.navigation?.canGoForward})',
      1800,
    ).catch(() => ({}));
    return { ...tab, ...meta };
  }
  // Preserve the command vocabulary shared by the existing host services.
  // All commands terminate here, with BiDi as the only wire protocol.
  async send(method, p = {}, context, timeout = 6000) {
    const call = (name, args) => this.request(name, args, timeout);
    const partition = p.browserContextId
      ? { type: "storageKey", userContext: p.browserContextId }
      : undefined;
    switch (method) {
      case "Target.getTargets":
        return { targetInfos: await this.tree() };
      case "Target.getTargetInfo": {
        const tab = (await this.tree()).find((t) => t.targetId === p.targetId);
        if (!tab) throw new Error("标签页已关闭");
        return { targetInfo: await this.info(tab) };
      }
      case "Target.attachToTarget":
        return { sessionId: p.targetId };
      case "Target.createTarget": {
        const { context: id } = await call("browsingContext.create", {
          type: p.newWindow ? "window" : "tab",
          background: !!p.background,
          userContext: p.browserContextId,
        });
        try {
          if (p.url && p.url !== "about:blank")
            await call("browsingContext.navigate", { context: id, url: p.url, wait: "complete" });
          return { targetId: id };
        } catch (error) {
          await call("browsingContext.close", { context: id }).catch(() => {});
          throw error;
        }
      }
      case "Target.createBrowserContext": {
        const { userContext } = await call("browser.createUserContext", {});
        return { browserContextId: userContext };
      }
      case "Target.disposeBrowserContext":
        return call("browser.removeUserContext", { userContext: p.browserContextId });
      case "Target.activateTarget":
        return call("browsingContext.activate", { context: p.targetId });
      case "Target.closeTarget":
        return call("browsingContext.close", { context: p.targetId });
      case "Browser.getVersion":
        return { product: "Firefox/" + this.capabilities.browserVersion, protocolVersion: "WebDriver BiDi" };
      case "Browser.close":
        return this.close();
      case "Browser.getWindowForTarget":
      case "Browser.getWindowBounds": {
        const windowId = p.windowId || (await this.tree()).find((t) => t.targetId === p.targetId)?.windowId;
        const win = (await call("browser.getClientWindows", {})).clientWindows.find(
          (w) => w.clientWindow === windowId,
        );
        if (!win) throw new Error("Firefox 窗口已关闭");
        return { windowId, bounds: { windowState: win.state } };
      }
      case "Browser.setWindowBounds":
        return call("browser.setClientWindowState", {
          clientWindow: p.windowId,
          state: p.bounds.windowState,
        });
      case "Browser.setDownloadBehavior":
        return call("browser.setDownloadBehavior", {
          downloadBehavior:
            p.behavior === "deny"
              ? { type: "denied" }
              : { type: "allowed", destinationFolder: p.downloadPath },
          userContexts: p.browserContextId ? [p.browserContextId] : undefined,
        });
      case "Page.navigate":
        return this.request("browsingContext.navigate", { context, url: p.url, wait: "none" }, timeout, p.acceptStart);
      case "Page.reload":
        return this.request("browsingContext.reload", { context, wait: "none" }, timeout, p.acceptStart);
      case "Page.getNavigationHistory": {
        const { back, forward, url } = await this.evaluate(
          context,
          "({back:navigation.canGoBack,forward:navigation.canGoForward,url:location.href})",
        );
        return {
          currentIndex: 1,
          entries: [back ? { id: -1, url } : null, { id: 0, url }, forward ? { id: 1, url } : null],
        };
      }
      case "Page.navigateToHistoryEntry":
        return call("browsingContext.traverseHistory", { context, delta: p.entryId });
      case "Page.getFrameTree": {
        const {
          contexts: [frame],
        } = await call("browsingContext.getTree", { root: context, maxDepth: 0 });
        const failed = await this.evaluate(
          context,
          'document.documentURI.startsWith("about:neterror")',
        ).catch(() => false);
        return {
          frameTree: {
            frame: { id: context, loaderId: this.documents.get(context) || context, url: frame.url, failed },
          },
        };
      }
      case "Page.addScriptToEvaluateOnNewDocument":
        return call("script.addPreloadScript", {
          contexts: [context],
          sandbox: p.worldName,
          functionDeclaration: "() => {" + p.source + "}",
        });
      case "Runtime.addBinding":
        return call("script.callFunction", {
          target: { context, sandbox: p.executionContextId },
          awaitPromise: false,
          functionDeclaration: "send => {globalThis[" + JSON.stringify(p.name) + "]=send}",
          arguments: [{ type: "channel", value: { channel: p.name } }],
        });
      case "Page.createIsolatedWorld":
        return { executionContextId: p.worldName || "document" };
      case "Runtime.evaluate":
        return { result: { value: await this.evaluate(context, p.expression, timeout, p.contextId) } };
      case "Page.captureScreenshot":
        return call("browsingContext.captureScreenshot", {
          context,
          format: { type: "image/jpeg", quality: p.quality / 100 },
        });
      case "Emulation.setDeviceMetricsOverride":
        return call("browsingContext.setViewport", {
          context,
          viewport: { width: p.width, height: p.height },
          devicePixelRatio: p.deviceScaleFactor,
        });
      case "Page.getLayoutMetrics": {
        const view = await this.evaluate(
          context,
          "({clientWidth:innerWidth,clientHeight:innerHeight,density:devicePixelRatio,scale:visualViewport.scale,offsetX:visualViewport.offsetLeft,offsetY:visualViewport.offsetTop})",
        );
        return {
          layoutViewport: { clientWidth: view.clientWidth * view.density },
          cssVisualViewport: view,
          cssLayoutViewport: view,
        };
      }
      case "Page.handleJavaScriptDialog":
        return call("browsingContext.handleUserPrompt", { context, accept: p.accept });
      case "DOM.setFileInputFiles":
        return call("input.setFiles", { context, element: { sharedId: p.backendNodeId }, files: p.files });
      case "Input.insertText": {
        const actions = [...p.text].flatMap((value) => [
          { type: "keyDown", value },
          { type: "keyUp", value },
        ]);
        return call("input.performActions", { context, actions: [{ id: "keyboard", type: "key", actions }] });
      }
      case "Input.dispatchKeyEvent": {
        const key = {
          Enter: 7,
          Tab: 4,
          Escape: 12,
          Backspace: 3,
          Delete: 23,
          ArrowLeft: 18,
          ArrowUp: 19,
          ArrowRight: 20,
          ArrowDown: 21,
        }[p.key];
        if (!key) throw new Error("无效按键");
        return call("input.performActions", {
          context,
          actions: [
            {
              id: "keyboard",
              type: "key",
              actions: [{ type: p.type, value: String.fromCodePoint(0xe000 + key) }],
            },
          ],
        });
      }
      case "Input.dispatchMouseEvent": {
        const x = Math.round(p.x),
          y = Math.round(p.y);
        const source =
          p.type === "mouseMoved"
            ? { id: "pointer", type: "pointer", actions: [{ type: "pointerMove", x, y, duration: 0 }] }
            : p.type === "mouseWheel"
              ? {
                  id: "wheel",
                  type: "wheel",
                  actions: [
                    {
                      type: "scroll",
                      x,
                      y,
                      deltaX: Math.round(p.deltaX),
                      deltaY: Math.round(p.deltaY),
                      duration: 0,
                    },
                  ],
                }
              : {
                  id: "pointer",
                  type: "pointer",
                  actions: [
                    { type: "pointerMove", x, y, duration: 0 },
                    { type: p.type === "mousePressed" ? "pointerDown" : "pointerUp", button: 0 },
                  ],
                };
        return call("input.performActions", { context, actions: [source] });
      }
      case "Storage.getCookies": {
        const { cookies } = await call("storage.getCookies", { partition });
        return {
          cookies: cookies.map((c) => ({
            ...c,
            value: c.value.value,
            sameSite: c.sameSite?.[0].toUpperCase() + c.sameSite?.slice(1),
            session: !c.expiry,
            expires: c.expiry || -1,
          })),
        };
      }
      case "Storage.setCookies":
        for (const c of p.cookies)
          await call("storage.setCookie", {
            partition,
            cookie: {
              name: c.name,
              value: { type: "string", value: c.value },
              domain: c.domain || new URL(c.url).hostname,
              path: c.path || "/",
              secure: c.secure,
              httpOnly: c.httpOnly,
              sameSite: c.sameSite?.toLowerCase(),
              expiry: c.expires > 0 ? Math.floor(c.expires) : undefined,
            },
          });
        return {};
      case "Storage.clearCookies":
        return call("storage.deleteCookies", { partition });
      case "Network.deleteCookies":
        return call("storage.deleteCookies", {
          partition: {
            type: "storageKey",
            userContext:
              (await this.tree()).find((t) => t.targetId === context)?.browserContextId || "default",
          },
          filter: { name: p.name, domain: p.domain, path: p.path },
        });
      default:
        throw new Error("Firefox 不支持该操作 " + method);
    }
  }
}
