import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const owner = { id: "a".repeat(24), number: 1, label: "个人" };
const other = { id: "b".repeat(24), number: 2, label: "工作" };
const display = { ...other, id: "c".repeat(24), account_id: other.id,
  browser_profile: true, browser_only: true, running: true, generation: 1 };
const original = { id: "default", label: "默认 Desktop" };
const initial = { id: "d".repeat(24), browser_profile: true, browser_standalone: true,
  browser_only: true, label: "浏览器", running: true, generation: 1 };
const personal = { ...initial, ...owner, id: initial.id, account_id: owner.id };
let catalog = { accounts: [], instances: [original] };
const writes = [], links = [];
let gate;
let unavailable = false;
let registryReads = 0;
const starts = [];
const { page, browser, state, errors } = await createWorkbench({
  beforeNavigate: async (page, state) => {
    state.status.account_desktops_supported = state.status.vm_running = state.status.ready = true;
    state.status.desktop_catalog_revision = 1;
    await page.route("**/api/claude-accounts*", route => {
      assert.equal(route.request().method(), "GET");
      return route.fulfill({ json: { accounts: catalog.accounts,
        detection_status: ++registryReads === 1 ? "offline" : "signed_out" } });
    });
    await page.route("**/api/desktop-instances/*/start", route => {
      starts.push(route.request().url().split("/").at(-2));
      return route.fulfill({ json: { running: false } });
    });
    await page.route("**/api/desktop-instances", async route => {
      if (gate) await gate;
      if (unavailable) return route.fulfill({ status: 502, contentType: "text/plain", body: "暂时无法读取实例记录" });
      await route.fulfill({ json: { supported: true, ...catalog } });
    });
    await page.route("**/api/claude-account-browsers", route => {
      writes.push(route.request().postDataJSON());
      return route.fulfill({ json: { ...initial, running: false } });
    });
    await page.route("**/api/desktop-instances/" + initial.id + "/browser", route => {
      catalog = { accounts: [], instances: [original, initial] };
      return route.fulfill({ json: { running: false } });
    });
    await page.route("**/api/desktop-instances/" + initial.id + "/browser-claude",
      route => route.fulfill({ json: { running: false } }));
    await page.route("**/api/browser/new", route => {
      links.push(route.request().postDataJSON());
      return route.fulfill({ json: { desktop_instance_id: initial.id } });
    });
    await page.route("**/api/claude-desktop", route => route.fulfill({ json: { installed: false, running: false } }));
    await page.route("**/api/desktop-instances/*/vnc-credentials", route => route.fulfill({ json: { display_scale: 1 } }));
  },
});
try {
  page.setDefaultTimeout(6500);
  const nav = page.getByRole("navigation", { name: "主导航" });
  const button = name => nav.getByRole("button", { name, exact: true });
  const open = button("打开浏览器");
  const desktop = button("Claude Desktop");
  const first = page.locator("#desktop-pane-" + initial.id);
  const install = page.getByRole("button", { name: "下载并安装", exact: true });
  const change = async next => {
    const loaded = page.waitForResponse(r => r.url().endsWith("/api/desktop-instances"));
    catalog = next;
    state.status.desktop_catalog_revision++;
    await loaded;
  };

  if (registryReads < 2) await page.waitForResponse(r => r.url().endsWith("/api/claude-accounts") && registryReads >= 2);
  await open.click();
  await first.waitFor();
  assert.deepEqual(writes, [{}]);
  assert.equal(registryReads, 2, "check the saved Code login once the environment is ready");
  await desktop.click();
  await install.waitFor();
  const signedIn = { ...original, ...owner, id: "default", account_id: owner.id };
  await change({ accounts: [owner], instances: [signedIn, personal] });
  await page.locator('button[title*="Claude Desktop · #01"]').waitFor();
  await open.click();
  await first.waitFor();
  assert.deepEqual(writes, [{}], "Desktop login keeps the original profile");
  await desktop.click();
  await install.waitFor();
  await page.evaluate(() => window.cageWorkbenchAction("newTab"));
  await first.waitFor();
  assert.equal(links.length, 1, "new tab outside the browser uses the same profile");

  await change({ accounts: [owner, other], instances: [signedIn, personal, display] });
  await button("浏览器").click();
  await button("#02 工作").first().click();
  const work = page.locator("#desktop-pane-" + display.id);
  await work.waitFor();
  await change({ accounts: [owner], instances: [signedIn, personal] });
  await open.click();
  await first.waitFor();
  assert.equal(links.length, 1, "returning to one account reuses the previous session");

  const shortcut = button("打开 claude.ai · #01 个人");
  await shortcut.hover();
  await page.getByRole("tooltip", { name: "打开 claude.ai · #01 个人" }).waitFor();
  await shortcut.focus();
  const opened = page.waitForResponse("**/api/desktop-instances/" + initial.id + "/browser-claude");
  await shortcut.press("Enter");
  await opened;
  await first.waitFor();

  // A click during startup must wait for the real owner, even when old web tabs exist.
  catalog = { accounts: [other], instances: [original, display] };
  const clickDuringLoad = async button => {
    let release;
    gate = new Promise(resolve => { release = resolve; });
    const pending = page.waitForRequest("**/api/desktop-instances");
    await page.reload();
    await pending;
    try { await button.click(); } finally { release(); }
  };
  await clickDuringLoad(open);
  await work.waitFor();
  assert.equal(links.length, 1);
  await clickDuringLoad(desktop);
  await work.waitFor();
  assert.deepEqual(starts, [display.id]);

  catalog = { accounts: [owner, other], instances: [signedIn, personal, display] };
  await clickDuringLoad(open);
  await button("#02 工作").waitFor();
  assert.equal(await work.isVisible(), false);
  assert.equal(links.length, 1);

  // An unreadable catalog is not proof that there are no registered profiles.
  unavailable = true;
  await clickDuringLoad(open);
  await page.getByText(/暂时无法读取实例记录/).first().waitFor();
  assert.equal(links.length, 1);
  unavailable = false;
  await open.click();
  await button("#02 工作").waitFor();
  assert.deepEqual(writes, [{}]);
  assert.deepEqual(errors, []);
  console.log("Single-account browser, Desktop discovery and delayed startup passed");
} finally {
  await browser.close();
}
