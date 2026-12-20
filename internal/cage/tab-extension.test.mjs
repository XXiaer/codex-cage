import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { runInNewContext } from "node:vm";

const source = await readFile(new URL("./tab-extension/background.js", import.meta.url), "utf8");

test("Firefox reports activation before the next title refresh and never rolls back to a late snapshot", async () => {
  const events = {}, messages = [], timers = new Set();
  const event = name => ({ addListener: fn => { events[name] = fn; } });
  const port = {
    onMessage: event("message"), onDisconnect: event("disconnect"),
    postMessage: data => messages.push(data),
  };
  const tabs = { onActivated: event("activate"), onUpdated: event("update"),
    onCreated: event("create"), onRemoved: event("remove"), onMoved: event("move") };
  const webNavigation = Object.fromEntries(["onCommitted", "onBeforeNavigate", "onHistoryStateUpdated",
    "onReferenceFragmentUpdated", "onErrorOccurred"].map(name => [name, event(name)]));
  const windows = { onFocusChanged: event("focus"), getLastFocused: async () => ({ id: 5 }) };
  const view = id => [{ windowId: 5, active: true, id, status: "complete", title: "Tab " + id }];
  const old = Promise.withResolvers();
  tabs.query = () => old.promise;
  runInNewContext(source, {
    browser: { tabs, webNavigation, windows, runtime: { connectNative: () => port } },
    setTimeout(fn) { timers.add(fn); return fn; }, clearTimeout(fn) { timers.delete(fn); },
  });
  const tick = () => new Promise(resolve => setImmediate(resolve));
  events.message({ ready: true });
  for (const fn of [...timers]) { timers.delete(fn); fn(); }
  await tick();
  tabs.query = async () => view(2);
  events.update();
  events.activate({ tabId: 2, windowId: 5 });
  await tick();
  assert.equal(messages.at(-1)?.active, "2");
  old.resolve(view(1));
  await tick();
  assert.deepEqual(messages.map(m => m.active), ["2"]);
});
