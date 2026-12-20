// No content scripts. Only the browser's own tab and top-level navigation
// events are needed, even when a page is still waiting for response headers.
const { tabs, windows, webNavigation } = browser;
let port;
const requests = new Map();
const failures = new Map();
const histories = new Map();
let timer, revision = 0;

async function snapshot() {
  const version = ++revision;
  const [all, focused] = await Promise.all([tabs.query({}), windows.getLastFocused()]);
  if (version !== revision) return;
  const current = all.find(t => t.active && t.windowId === focused.id);
  if (!current) return;
  const history = histories.get(current.id);
  port.postMessage({
    active: String(current.id),
    back: history?.index > 0,
    forward: !!history && history.index < history.entries.length - 1,
    tabs: all.map(t => ({
      id: String(t.id), url: requests.get(t.id) || failures.get(t.id)?.url || t.url,
      // Firefox can publish the callback URL as the provisional title
      // while the tab URL is still about:blank or the previous document.
      title: t.status === "complete" && t.url !== "about:blank" ? t.title : "",
      loading: requests.has(t.id), failure: failures.get(t.id)?.reason,
    })),
  });
}

function refreshNow() {
  clearTimeout(timer);
  timer = null;
  snapshot().catch(() => {}); // The last window may have just closed.
}

function refresh() {
  // Batch metadata changes, but never hold a switch behind a title update.
  timer ??= setTimeout(refreshNow, 40);
}

// tabs.goBack/goForward perform the actual traversal. Firefox does not expose
// canGoBack/canGoForward, so track committed visits for the button states.
function committed({ tabId, frameId, url, transitionQualifiers, transitionType }) {
  if (frameId !== 0) return;
  requests.delete(tabId);
  // Firefox commits its error document under the failed URL after
  // onErrorOccurred. Keep that failure until a new navigation starts.
  if (failures.get(tabId)?.url !== url) failures.delete(tabId);
  const h = histories.get(tabId) || { entries: [], index: -1 };
  if (transitionQualifiers?.includes("forward_back")) {
    const previous = h.index > 0 ? h.entries.lastIndexOf(url, h.index - 1) : -1;
    const next = h.entries.indexOf(url, h.index + 1);
    h.index = next >= 0 && (h.direction === "forward" || previous < 0) ? next : previous;
  }
  if (h.index < 0 || (transitionType !== "reload" && h.entries[h.index] !== url)) {
    h.entries.splice(++h.index, Infinity, url);
    if (h.entries.length > 50) {
      h.entries.shift();
      h.index--;
    }
  }
  delete h.direction;
  histories.set(tabId, h);
  refresh();
}

webNavigation.onBeforeNavigate.addListener(({ tabId, frameId, url }) => {
  if (frameId !== 0 || !/^https?:/.test(url)) return;
  requests.set(tabId, url);
  failures.delete(tabId);
  refresh();
});
webNavigation.onCommitted.addListener(committed);
webNavigation.onHistoryStateUpdated.addListener(committed);
webNavigation.onReferenceFragmentUpdated.addListener(committed);
webNavigation.onErrorOccurred.addListener(({ tabId, frameId, url, error }) => {
  if (frameId !== 0 || !/^https?:/.test(url)) return;
  if (requests.has(tabId) && requests.get(tabId) !== url) return;
  requests.delete(tabId);
  // Gecko reports numeric nsresults for network errors on ESR.
  const code = Number(error.match(/\d+$/)?.[0]);
  if (!/ABORT|CANCEL/i.test(error) && code !== 0x804b0002 && code !== 0x80004004) {
    failures.set(tabId, { url, reason: code === 0x804b000e || /TIMEOUT/i.test(error) ? "netTimeout" : "connectionFailure" });
  }
  refresh();
});
tabs.onRemoved.addListener(id => {
  requests.delete(id);
  histories.delete(id);
  failures.delete(id);
  refresh();
});
tabs.onUpdated.addListener(refresh);
tabs.onActivated.addListener(refreshNow);
tabs.onCreated.addListener(refresh);
tabs.onMoved.addListener(refresh);
windows.onFocusChanged.addListener(refreshNow);

// Firefox owns the profile's visits, including pages closed before this session.
async function historyRequest({ mode, query, limit, startTime, endTime, url, range }) {
  const { history } = browser;
  if (mode === "list") {
    const hits = await history.search({ text: query, startTime, endTime, maxResults: limit });
    return { items: hits.map(({ id, url, title, lastVisitTime, visitCount }) =>
      ({ id, url, title: title?.slice(0, 300), lastVisitTime, visitCount })) };
  }
  if (mode === "delete") await history.deleteUrl({ url });
  else if (mode === "clear" && range === "all") await history.deleteAll();
  else if (mode === "clear") await history.deleteRange({ startTime, endTime });
  else throw new Error();
  return { ok: true };
}

async function command({ action, id, url }) {
  if (action === "new") return tabs.create(url ? { url } : {});
  if (action === "select") {
    const [selected, focused] = await Promise.all([
      tabs.update(Number(id), { active: true }), windows.getLastFocused(),
    ]);
    if (selected.windowId !== focused.id) await windows.update(selected.windowId, { focused: true });
    return;
  }
  const tab = await tabs.get(Number(id));
  switch (action) {
    case "close":
      if ((await tabs.query({})).length === 1) await tabs.create({});
      return tabs.remove(tab.id);
    case "home":
      if (!tab.active || tab.url !== "about:newtab" || requests.has(tab.id) || failures.has(tab.id)) return;
      return tabs.update(tab.id, { url });
    case "navigate": return tabs.update(tab.id, { url });
    case "reload": return tabs.reload(tab.id);
    case "back":
    case "forward":
      if (histories.has(tab.id)) histories.get(tab.id).direction = action;
      return action === "back" ? tabs.goBack(tab.id) : tabs.goForward(tab.id);
    default: throw new Error();
  }
}

function connect() {
  const channel = port = browser.runtime.connectNative("desktop.tabs");
  let connected = false;
  channel.onMessage.addListener(async message => {
    if (message.ready) {
      connected = true;
      refreshNow();
      return;
    }
    try {
      if (message.action === "history") {
        channel.postMessage({ reply: message.seq, history: await historyRequest(message.history) });
        return;
      }
      await command(message);
      channel.postMessage({ reply: message.seq });
      if (message.action === "select") return; // Activation/focus events publish the result.
    } catch {
      channel.postMessage({ reply: message.seq, error: true });
    }
    refresh();
  });
  // Restore a lost worker without reloading any pages. If the controller
  // itself has exited, the new worker gets no handshake and stops here.
  channel.onDisconnect.addListener(() => {
    if (connected) connect();
  });
}
connect();
