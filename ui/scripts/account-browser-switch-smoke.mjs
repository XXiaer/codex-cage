import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

let updateTab, onReload, showTabs;
const requests = new Map();
const display = await startDisplay(process.env.CAGE_UI_URL || "http://127.0.0.1:5198", {
  onFrameRequest(path) {
    requests.set(path, (requests.get(path) || 0) + 1);
  },
  onTabs(id, send) {
    const item = instances.find(entry => entry.id === id);
    showTabs = active => send(Buffer.from(JSON.stringify({
      tabs: [id, "second", "third"].map(key => ({ id: key, kind: "web", url: item.url, title: key })), active,
    }) + "\n"));
    updateTab = props => send(Buffer.from(JSON.stringify({
      tabs: [{ id, kind: "web", url: item.url, ...props }], active: id,
    }) + "\n"));
    const snapshot = Buffer.from(JSON.stringify({
      tabs: [{ id, kind: "web", title: item.label + " · 示例网页", url: item.url }], active: id,
    }) + "\n");
    send(snapshot.subarray(0, snapshot.indexOf("页") + 1));
    send(snapshot.subarray(snapshot.indexOf("页") + 1));
    return raw => {
      const command = { instance: id, ...JSON.parse(raw.toString()) };
      if (command.action === "history") {
        const row = { url: item.url + "read", title: item.label + "阅读记录", lastVisitTime: Date.now() };
        const items = row.title.includes(command.history.query) ? [row] : [];
        send(Buffer.from(JSON.stringify({ requestId: command.requestId, history: { items } }) + "\n"));
      } else if (command.action === "reload") onReload(command);
      else {
        commands.push(command);
        if (command.action === "navigate") {
          item.url = command.url;
          send(Buffer.from(JSON.stringify({ tabs: [{ id, kind: "web", url: item.url }], active: id }) + "\n"));
        }
      }
    };
  },
});
const instances = ["1234567890abcdef12345678", "1234567890abcdef12345679", "1234567890abcdef1234567a"].map((id, i) => ({
  id, account_id: String(i + 1).repeat(24), number: i + 1, label: ["个人", "工作", "测试"][i], generation: 1,
  url: "https://" + ["personal", "work", "test"][i] + ".example.org/",
  browser_profile: true, browser_standalone: true, browser_only: true, running: true,
}));
const accounts = instances.map(({ account_id: id, label, number }) => ({ id, label, number }));
let registered = true;
const starts = [];
const commands = [];
const { page, browser, errors, state } = await createWorkbench({
  url: display.url, mockWebSockets: false,
  beforeNavigate: async (page, state) => {
    state.status.vm_running = state.status.ready = state.status.account_desktops_supported = true;
    await page.route("**/api/desktop-instances", route => route.fulfill({ json: {
      supported: true, instances: registered ? instances : instances.slice(1), accounts, redirects: {},
    }}));
    await page.route("**/api/claude-account-browsers", route => {
      assert.deepEqual(route.request().postDataJSON(), { account_id: accounts[0].id });
      registered = true;
      return route.fulfill({ json: instances[0] });
    });
    await page.route("**/api/desktop-instances/*/browser", route => {
      starts.push(route.request().url());
      if (starts.length === 1) return route.fulfill({ json: { id: "failed-start", running: true } });
      instances[0].running = true;
      instances[0].generation++;
      return route.fulfill({ json: { running: false } });
    });
    await page.route("**/api/agent/jobs/failed-start", route => route.fulfill({ json: {
      running: false, error: "浏览器未能打开，请检查 Firefox 和环境网络。",
    }}));
    await page.route("**/api/desktop-instances/*/vnc-credentials",
      route => route.fulfill({ json: { native_input: false, display_scale: 1, browser_tabs: true } }));
  },
});
try {
  page.setDefaultTimeout(6000);
  const nav = page.getByRole("navigation", { name: "主导航" });
  const header = nav.getByRole("button", { name: "浏览器", exact: true });
  assert.equal((await header.innerText()).trim(), "浏览器");
  await header.click();
  async function select(i) {
    const pane = page.locator("#desktop-pane-" + instances[i].id);
    await nav.getByRole("button", { name: "#0" + (i + 1) + " " + instances[i].label, exact: true }).click();
    await pane.locator("canvas").waitFor();
    await pane.locator(".account-desktop-message").waitFor({ state: "hidden" });
    assert.equal(await page.locator(".account-desktop-pane:visible").count(), 1);
    await pane.locator(".browser-headers").waitFor();
    assert.equal(await pane.locator(".address-bar input").inputValue(), instances[i].url);
    return pane.locator("canvas").elementHandle();
  }
  const original = await select(0);
  // The isolated server changes the pixel value on every update. Measure
  // presented frames, not just received packets, through a sustained scroll.
  const scroll = await original.evaluate(async canvas => {
    const ctx = canvas.getContext("2d");
    const { x, y } = canvas.getBoundingClientRect();
    const start = performance.now();
    let last = start, color;
    const gaps = [];
    while (performance.now() - start < 1500) {
      await new Promise(requestAnimationFrame);
      canvas.dispatchEvent(new WheelEvent("wheel", {
        clientX: x + 50, clientY: y + 50, deltaY: 60, bubbles: true, cancelable: true,
      }));
      const next = ctx.getImageData(0, 0, 1, 1).data[0];
      if (next === color) continue;
      const now = performance.now();
      gaps.push(now - last);
      color = next;
      last = now;
    }
    gaps.push(performance.now() - last);
    gaps.sort((a, b) => a - b);
    return { changes: gaps.length - 2, p95GapMs: Math.round(gaps[Math.floor(gaps.length * .95)]), maxGapMs: Math.round(gaps.at(-1)) };
  });
  console.log({ scroll, wheelPresses: display.stats.wheelPresses });
  assert.ok(display.stats.wheelPresses > 1, "continuous wheel input did not reach the display");
  assert.ok(scroll.changes >= 10 && scroll.maxGapMs < 500, "display stalled during sustained wheel input");
  const pane = page.locator(".account-desktop-pane:visible");
  const size = await pane.locator("canvas").boundingBox();
  updateTab({ loading: true });
  await pane.getByText("正在连接…", { exact: true }).first().waitFor();
  updateTab({ failure: "netTimeout" });
  const notice = pane.getByRole("alert");
  await notice.getByText("连接超时").waitFor();
  assert.equal(await pane.locator(".address-bar input").inputValue(), instances[0].url);
  assert.deepEqual(await pane.locator("canvas").boundingBox(), size);
  const reload = new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error("Missing reload command")), 3000);
    onReload = command => { clearTimeout(timer); resolve(command); };
  });
  await notice.getByRole("button", { name: "重新加载网页" }).click();
  assert.deepEqual(await reload, { instance: instances[0].id, id: instances[0].id, action: "reload" });
  updateTab({ title: "恢复成功" });
  await notice.waitFor({ state: "hidden" });
  showTabs(instances[0].id);
  const second = pane.getByRole("tab", { name: "second" });
  await second.hover();
  await page.mouse.down();
  await assertCommand("second");
  await page.mouse.up();
  // Hold back Firefox's reply until both shortcuts have been pressed.
  await page.keyboard.press("Control+Tab");
  await page.keyboard.press("Control+Tab");
  await assertCommand(instances[0].id);
  assert.deepEqual(commands.splice(0).map(c => c.id), ["second", "third", instances[0].id]);
  updateTab({ title: "恢复成功" });
  async function assertCommand(id) {
    const deadline = Date.now() + 2000;
    while (commands.at(-1)?.id !== id && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 10));
    assert.deepEqual(commands.at(-1), { instance: instances[0].id, action: "select", id });
  }
  await page.locator(".account-desktop-screen textarea").focus();
  await page.keyboard.down("ArrowLeft");
  await select(1);
  await page.keyboard.up("ArrowLeft");
  assert.ok(!(await original.isVisible()));
  const shown = page.locator(".account-desktop-pane:visible");
  const menu = shown.getByRole("button", { name: "浏览器菜单" });
  const before = await shown.locator("canvas").boundingBox();
  await menu.press("ArrowDown");
  await shown.getByRole("menuitem", { name: "管理 Cookie" }).waitFor();
  assert.deepEqual(await shown.locator("canvas").boundingBox(), before);
  await page.keyboard.press("Escape");
  assert.ok(await menu.evaluate(node => document.activeElement === node));
  if (process.env.CAGE_TEST_CAPTURE) await page.screenshot({ path: process.env.CAGE_TEST_CAPTURE,
    clip: { x: 0, y: 0, width: 1280, height: 216 } });
  await shown.getByRole("button", { name: "新建网页" }).click();
  await page.evaluate(() => window.cageWorkbenchAction("closeTab"));
  await page.keyboard.press("Control+l");
  await shown.locator(".address-bar input:focus").waitFor();
  await page.keyboard.type("https://account.invalid/");
  await page.keyboard.press("Enter");
  assert.deepEqual(commands.map(c => [c.instance, c.id, c.action]), ["new", "close", "navigate"].map(a => [instances[1].id, instances[1].id, a]));
  assert.equal(commands[0].url, state.settings.browser_home_url);
  assert.equal(commands[2].url, "https://account.invalid/");
  await menu.click();
  await shown.getByRole("menuitem", { name: "浏览历史" }).click();
  const history = page.getByRole("dialog", { name: "浏览历史" });
  await history.getByText("工作阅读记录").waitFor();
  assert.deepEqual(await shown.locator("canvas").boundingBox(), before);
  await history.getByRole("textbox").fill("个人");
  await history.getByText("没有匹配的历史记录").waitFor();
  await history.getByRole("textbox").fill("工作");
  await history.getByText("工作阅读记录").click();
  await history.waitFor({ state: "hidden" });
  assert.deepEqual(commands.at(-1), { instance: instances[1].id, action: "new", id: instances[1].id, url: instances[1].url + "read" });
  assert.deepEqual(display.stats.keys.filter(k => k.symbol === 0xff51).map(k => k.down), [true, false],
    "the previous account must release held keys on switch");
  await page.evaluate(id => document.addEventListener("click", () => {
    const start = performance.now();
    requestAnimationFrame(function measure() {
      const canvas = document.querySelector("#desktop-pane-" + id + " canvas");
      if (canvas?.offsetWidth) window.switchTime = performance.now() - start;
      else requestAnimationFrame(measure);
    });
  }, { capture: true, once: true }), instances[0].id);
  await select(0);
  await page.waitForFunction(() => window.switchTime !== undefined);
  console.log({ firstAnimationFrameMs: await page.evaluate(() => window.switchTime) });
  console.log({ starts: starts.length, connections: display.stats.connections });
  assert.equal(starts.length, 0, "selecting a running browser launched another job");
  assert.equal(display.stats.connections, 2, "switching back reconnected the display");
  assert.ok(await original.isVisible(), "the original canvas was discarded");
  await page.keyboard.press(await page.evaluate(() => /Mac/i.test(navigator.platform)) ? "Meta+y" : "Control+h");
  await history.getByText("个人阅读记录").waitFor();
  assert.equal(await history.getByText("工作阅读记录").count(), 0);
  await page.keyboard.press("Escape");
  await history.waitFor({ state: "hidden" });
  assert.ok(await menu.evaluate(node => document.activeElement === node));
  await shown.locator(".address-bar input").fill("个人阅读");
  const suggestions = shown.getByRole("listbox", { name: "地址栏建议" });
  await suggestions.getByText("个人阅读记录").waitFor();
  assert.equal(await suggestions.getByText("工作阅读记录").count(), 0);
  await page.keyboard.press("Escape");
  await shown.locator("canvas").click();
  await page.waitForFunction(() => document.activeElement.closest(".account-desktop-pane[data-focused=true] .account-desktop-screen") !== null);
  // Work for longer than the former 5s window, then return via a third account.
  const secondPath = "/api/desktop-instances/" + instances[1].id + "/vnc";
  const backgroundRequests = requests.get(secondPath);
  await page.waitForTimeout(5200);
  assert.equal(requests.get(secondPath), backgroundRequests, "a hidden account continued requesting frames");
  await select(1);
  const deadline = Date.now() + 2000;
  while (requests.get(secondPath) === backgroundRequests && Date.now() < deadline) await page.waitForTimeout(20);
  assert.ok(requests.get(secondPath) > backgroundRequests, "a restored account did not resume drawing");
  const stale = await select(2);
  await select(0);
  console.log({ threeAccounts: display.stats.connections });
  assert.equal(display.stats.connections, 3, "returning to an open account repeated the display handshake");
  assert.ok(await original.isVisible());
  await select(1);
  assert.ok(await original.evaluate(canvas => canvas.isConnected));
  // Each idle display must release its canvas independently. Switching
  // between the other accounts must not extend its lifetime.
  await page.waitForTimeout(8000);
  await select(0);
  await select(1);
  await page.waitForFunction(canvas => !canvas.isConnected && (!canvas.width || !canvas.height), stale, { timeout: 10000 });
  assert.ok(await original.evaluate(canvas => canvas.isConnected), "a recent display was evicted with the idle one");
  // A guest lifecycle event invalidates the hidden display. Selecting a
  // stopped instance must still invoke the normal startup job.
  instances[0].running = false;
  registered = false;
  state.status.desktop_catalog_revision = 1;
  await page.locator("#desktop-pane-" + instances[0].id + " canvas").waitFor({ state: "detached", timeout: 4000 });
  assert.ok(!(await original.evaluate(canvas => canvas.isConnected)));
  // A failed cold start must show the failure and let the user retry immediately.
  await nav.getByRole("button", { name: "#01 个人", exact: true }).click();
  await page.getByText("浏览器未能打开，请检查 Firefox 和环境网络。", { exact: true }).first().waitFor();
  await select(0);
  assert.equal(registered, true, "selecting a legacy account must resolve its own display");
  assert.equal(starts.length, 2);
  assert.ok(starts[0].endsWith("/" + instances[0].id + "/browser"));
  assert.equal(display.stats.connections, 4);
  assert.deepEqual(errors, []);
  // A transient transport failure can use the standard encoder for recovery.
  // Once that connection has drawn, the next session must be eligible again.
  const path = "/api/desktop-instances/" + instances[0].id + "/vnc";
  for (const expected of [null, "copy"]) {
    const next = page.waitForEvent("websocket", ws => new URL(ws.url()).pathname === path);
    display.disconnectViewer(path);
    assert.equal(new URL((await next).url()).searchParams.get("frames"), expected);
    await page.locator("#desktop-pane-" + instances[0].id + " .account-desktop-message").waitFor({ state: "hidden" });
  }
} finally {
  await browser.close();
  await display.close();
}
