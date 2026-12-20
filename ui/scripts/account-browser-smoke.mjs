import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const id = "b".repeat(24);
const browserInstance = {
  id, account_id: id, number: 1, label: "研发", proxy_node_id: "fixture-node",
  browser_profile: true, browser_standalone: false, browser_only: true, running: true, generation: 1,
};
const second = { ...browserInstance, browser_standalone: false, browser_only: true, number: 2, id: "c".repeat(24), account_id: "d".repeat(24), label: "个人" };
const actions = [];
const created = [];
let initial;
const publicLinks = [];
let verificationStatus = 400;
const { page, browser, errors, state } = await createWorkbench({
  beforeNavigate: async (page, state) => {
    await page.addInitScript(id => localStorage.setItem("cage.desktop-toolbar-collapsed:" + id, "1"), second.id);
    state.status.account_desktops_supported = true;
    state.status.safety = { gate: { mode: "open", until: new Date(Date.now() + 3600000).toISOString() } };
    await page.route("**/api/browser/new", route => {
      publicLinks.push(route.request().postDataJSON().url);
      return route.fulfill({ json: { desktop_instance_id: id } });
    });
    state.tabs = [{ id: "mail", title: "账号授权", kind: "web", emailVerification: true, url: "https://claude.ai/magic-link" }];
    state.active = "mail";
    await page.route("**/api/browser/login-status", route => {
      assert.deepEqual(route.request().postDataJSON(), { id: "mail" });
      return route.fulfill({ json: { status: verificationStatus } });
    });
    state.status.vm_running = state.status.ready = true;
    await page.route("**/api/claude-accounts*", route => route.fulfill({ json: {
      accounts: created.map(item => ({ ...item, id: item.account_id, source: "managed", status: "signed_out", browser_instance_id: item.id })),
      detection_status: "signed_out",
    }}));
    await page.route("**/api/claude-account-browsers", route => {
      if (!route.request().postDataJSON().label) {
        assert.deepEqual(route.request().postDataJSON(), {});
        initial = { ...browserInstance, account_id: "", label: "浏览器", number: 0, browser_standalone: true };
        return route.fulfill({ json: { ...initial, running: false } });
      }
      const item = [browserInstance, second][created.length];
      assert.deepEqual(route.request().postDataJSON(), { label: item.label });
      created.push(item);
      return route.fulfill({ json: { ...item, running: false } });
    });
    await page.route("**/api/desktop-instances", route => {
      if (route.request().method() === "POST") {
        if (route.request().postDataJSON().account_id === second.account_id) {
          actions.push("second-owner");
          return route.fulfill({ json: second });
        }
        assert.deepEqual(route.request().postDataJSON(), { account_id: id });
        actions.push("desktop-for-owner");
        return route.fulfill({ json: browserInstance });
      }
      return route.fulfill({ json: {
        supported: true, redirects: {},
        accounts: created.map(item => ({ id: item.account_id, label: item.label, number: item.number })),
        instances: [{ id: "default", label: "默认 Desktop" }, ...(initial && !created.length ? [initial] : []), ...created.map(item => ({
          ...item, label: "旧桌面别名", browser_label: "旧浏览器别名",
        }))],
      }});
    });
    await page.route("**/api/desktop-instances/" + id + "/start", route => {
      actions.push("desktop-start");
      browserInstance.browser_only = false;
      return route.fulfill({ json: { running: false } });
    });
    await page.route("**/api/desktop-instances/" + second.id + "/start", route => {
      actions.push("second-start");
      second.browser_only = false;
      return route.fulfill({ json: { running: false } });
    });
    await page.route("**/api/desktop-instances/" + second.id + "/browser-claude", route => {
      actions.push("second-login");
      return route.fulfill({ json: { running: false } });
    });
    await page.route("**/api/desktop-instances/" + id + "/browser*", route => {
      const action = new URL(route.request().url()).pathname.split("/").at(-1);
      if (action !== "browser" && action !== "browser-claude" && action !== "browser-resume") return route.fallback();
      actions.push(action);
      return route.fulfill({ json: { id: action, running: false } });
    });
    await page.route("**/api/desktop-instances/" + id + "/vnc-credentials",
      route => route.fulfill({ json: { native_input: false, display_scale: 1 } }));
    await page.route("**/api/desktop-instances/" + second.id + "/vnc-credentials",
      route => route.fulfill({ json: { native_input: false, display_scale: 1 } }));
    await page.route("**/api/terminals", route => {
      if (route.request().method() !== "POST") return route.fallback();
      const request = route.request().postDataJSON();
      if (request.kind === "claude") {
        assert.equal(request.claude_account_id, "login");
        state.terminals = [{ id: "project-login", title: "项目授权", workspace: request.workspace, kind: "claude-login",
          claude_account_id: id, browser_instance_id: id }];
        return route.fulfill({ json: state.terminals[0] });
      }
      if (request.claude_account_id) assert.equal(request.claude_account_id, id);
      else {
        assert.equal(request.login_proxy_node, undefined);
        assert.fail("expected the selected account");
      }
      assert.equal(request.kind, "claude-login");
      assert.equal(request.background_login, true);
      state.terminals = [{ id: "fixture-login", kind: "claude-login", background_login: true, claude_account_id: id, browser_instance_id: id }];
      actions.push("code-login");
      return route.fulfill({ json: state.terminals[0] });
    });
  },
});
try {
  const accountPage = page.getByRole("main", { name: "Claude 账号管理", exact: true });
  const navigation = page.getByRole("navigation", { name: "主导航" });
  await navigation.getByRole("button", { name: "打开浏览器", exact: true }).waitFor();
  assert.equal(await navigation.getByRole("button", { name: "浏览器", exact: true }).count(), 0);
  const desktopToggle = navigation.getByRole("button", { name: "Claude Desktop", exact: true });
  const accounts = navigation.getByRole("button", { name: "Claude 账号管理", exact: true });
  const createButtons = navigation.getByRole("button", { name: /新建浏览器|新建 Desktop/ });
  assert.equal(await createButtons.count(), 0, "only account management adds accounts");
  async function addAccount(label) {
    await accounts.click();
    await accountPage.getByRole("button", { name: "添加账号", exact: true }).click();
    await accountPage.getByLabel("账号名称", { exact: true }).fill(label);
    assert.equal(await accountPage.getByRole("button", { name: /新建浏览器|创建并打开浏览器/ }).count(), 0);
    assert.equal(await accountPage.getByRole("combobox", { name: "新账号出口" }).count(), 0);
    if (process.env.CAGE_TEST_CAPTURE) await accountPage.screenshot({ path: process.env.CAGE_TEST_CAPTURE });
    await accountPage.getByRole("button", { name: "登录 Claude", exact: true }).click();
  }
  const firstOpen = navigation.getByRole("button", { name: "打开浏览器", exact: true });
  await firstOpen.click();
  await page.locator(".account-desktop-screen").first().waitFor({ timeout: 6000 });
  assert.deepEqual(created, [], "browsing before login does not create a Claude account");
  assert.deepEqual(actions.splice(0), ["browser"]);
  await accounts.click();
  await accountPage.waitFor({ timeout: 4000 });
  await firstOpen.click();
  await page.locator(".account-desktop-screen").first().waitFor();
  assert.deepEqual(actions, [], "an open browser should be focused without another launch");
  await addAccount(browserInstance.label);

  const pane = page.getByRole("region", { name: "#01 研发" });
  async function checkBrowserArea(region) {
    await region.waitFor();
    const screen = region.locator(".account-desktop-screen");
    assert.deepEqual(await screen.boundingBox(), await region.boundingBox(),
      "the browser occupies its whole pane, even during login");
    assert.equal(await region.locator("header, .desktop-toolbar-rail").count(), 0);
  }
  await checkBrowserArea(pane);
  const dropdown = navigation.getByRole("button", { name: "浏览器", exact: true });
  assert.equal(await dropdown.count(), 0);
  assert.equal(await desktopToggle.getAttribute("aria-expanded"), null);
  const browserList = navigation.locator(".browser-nav");
  const shortcut = name => browserList.getByRole("button", { name: "打开 claude.ai · " + name, exact: true });
  assert.equal(await shortcut("#01 研发").locator("img").count(), 1);
  assert.match(await desktopToggle.getAttribute("title"), /研发/);
  assert.deepEqual(actions, ["browser-claude"]);
  if (process.env.SIDEBAR_CAPTURE) await navigation.screenshot({ animations: "disabled", path: process.env.SIDEBAR_CAPTURE + "-single.png" });
  await addAccount(second.label);
  await page.getByRole("region", { name: "#02 个人" }).waitFor();
  await dropdown.waitFor();
  assert.deepEqual(actions, ["browser-claude", "second-login"]);
  await page.getByTitle("网络与隔离检查", { exact: true }).click({ timeout: 5000 });
  await page.getByRole("button", { name: "在 Cage 中打开" }).first().click({ timeout: 5000 });
  await checkBrowserArea(pane);
  assert.deepEqual(publicLinks, ["https://ip.net.coffee/claude/"]);
  assert.equal(await createButtons.count(), 0);
  const centerX = async locator => {
    const box = await locator.boundingBox();
    return box.x + box.width / 2;
  };
  async function verifyHeaders() {
    const arrow = await centerX(dropdown.locator("svg").last());
    assert.equal(await centerX(desktopToggle.locator("svg").last()), arrow, "both arrows share the trailing column");
    const box = await dropdown.boundingBox();
    assert(arrow > box.x + box.width - 24);
  }
  await verifyHeaders();
  if (await dropdown.getAttribute("aria-expanded") !== "true") await dropdown.press("Enter");
  await desktopToggle.click();
  await verifyHeaders();
  assert.equal(await navigation.locator(".account-desktop-list").count(), 2);
  for (const list of await navigation.locator(".account-desktop-list").all()) {
    assert.equal(await list.locator(".sidebar-link").count(), 2, "no extra unassigned row");
  }
  if (process.env.SIDEBAR_CAPTURE) {
    await page.mouse.move(400, 100);
    await navigation.screenshot({ animations: "disabled", path: process.env.SIDEBAR_CAPTURE });
  }
  const viewport = page.viewportSize();
  await page.setViewportSize({ ...viewport, width: 710 });
  await verifyHeaders();
  assert(await desktopToggle.locator("span").evaluate(label => label.scrollWidth <= label.clientWidth),
    "the Desktop title fits at the narrow sidebar breakpoint");
  await page.setViewportSize(viewport);
  await desktopToggle.press("Enter");
  await verifyHeaders();
  await navigation.locator(".browser-nav").getByRole("button", { name: "#01 研发", exact: true }).click();
  await checkBrowserArea(pane);
  const first = "#01 研发";
  const menu = page.getByRole("menu", { name: first + " 的操作" });
  const trigger = name => browserList.getByRole("button", { name, exact: true });
  const row = trigger(first);
  assert.equal(await browserList.getByRole("button", { name: /的操作$/ }).count(), 0);
  await shortcut("#02 个人").click();
  await page.getByRole("region", { name: "#02 个人" }).waitFor();
  assert.equal(actions.at(-1), "second-login");
  await row.click();
  await checkBrowserArea(pane);
  const rowBox = await row.boundingBox();
  await row.focus();
  await row.press("Shift+F10");
  await menu.waitFor();
  await menu.evaluate(el => Promise.all(el.getAnimations().map(animation => animation.finished)));
  assert.equal(await menu.getByRole("menuitem", { name: "查询出口 IP" }).count(), 0);
  const navBox = await navigation.locator(".browser-nav").boundingBox();
  const bounds = await menu.boundingBox();
  assert(Math.abs(navBox.x - bounds.x) < 1 && Math.abs(navBox.width - bounds.width) < 1);
  assert.equal(await menu.getByRole("menuitem", { name: /重命名|删除实例|打开 claude/ }).count(), 0);
  assert.equal(await menu.getByRole("menuitem", { name: "默认浏览器" }).count(), 0);
  if (process.env.BROWSER_MENU_CAPTURE) await page.screenshot({ animations: "disabled", path: process.env.BROWSER_MENU_CAPTURE, clip: { x: 0, y: 0, width: Math.ceil(navBox.x + navBox.width + 14), height: Math.ceil(bounds.y + bounds.height + 44) } });

  assert.deepEqual(await row.boundingBox(), rowBox);
  await page.keyboard.press("Escape");
  await menu.waitFor({ state: "hidden" });
  assert(await row.evaluate(button => document.activeElement === button));
  assert.deepEqual(await row.boundingBox(), rowBox);
  async function choose(action, name = first) {
    await browserList.getByRole("button", { name, exact: true }).hover({ position: { x: 16, y: 16 } });
    await trigger(name).click({ button: "right", timeout: 4000 });
    await page.getByRole("menu", { name: name + " 的操作" }).getByRole("menuitem", { name: action, exact: true }).click({ timeout: 5000 });
  }
  // Opening Desktop from the account card uses the same display ID even
  // when it differs from the account ID.
  await accounts.click();
  await accountPage.getByRole("article", { name: /个人/ }).getByRole("button", {name: "打开 Desktop"}).click();
  await page.getByRole("region", { name: "#02 个人" }).waitFor();
  assert.deepEqual(actions.slice(-2), ["second-owner", "second-start"]);
  await row.click();
  await checkBrowserArea(pane);
  await navigation.getByRole("button", { name: "Claude Desktop", exact: true }).click();
  await navigation.getByRole("button", { name: "#02 个人 · 运行中" }).press("Shift+F10");
  await navigation.getByRole("group", { name: "#02 个人 的操作" }).getByRole("button", { name: "并排打开" }).click();
  const otherPane = page.getByRole("region", { name: "#02 个人" });
  await otherPane.waitFor();
  await checkBrowserArea(pane);
  assert.equal(await otherPane.locator("header, .desktop-toolbar-rail").count(), 0);
  await choose("退出分屏", "#02 个人");
  await otherPane.waitFor({ state: "hidden" });
  await checkBrowserArea(pane);
  await shortcut(first).press("Enter");
  await choose("授权 Code");
  await checkBrowserArea(pane);
  await row.press("Shift+F10");
  await menu.waitFor();
  assert.equal(await menu.getByRole("menuitem", { name: "邮箱验证" }).count(), 0);
  await page.keyboard.press("Escape");
  await page.getByRole("navigation", { name: "主导航" }).getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  await accountPage.getByRole("button", { name: "返回登录窗口" }).click();
  await checkBrowserArea(pane);
  state.terminals.push({ id: "parallel", kind: "claude-login", background_login: true,
    claude_account_id: second.account_id, browser_instance_id: second.id });
  // Closing a legacy display returns to the earlier email tab.
  const openMail = () => page.evaluate(() => window.cageWorkbenchAction("closeTab"));
  await openMail();
  const back = page.getByRole("button", { name: "返回登录窗口" });
  await back.click({ timeout: 5000 });
  const help = page.getByRole("dialog", { name: "邮箱验证" });
  await help.getByText(/HTTP 400/).waitFor();
  await help.getByText(/邮箱验证码/).waitFor();
  await page.keyboard.press("Escape");
  await help.waitFor({ state: "hidden" });
  assert(await back.evaluate(element => document.activeElement === element));
  verificationStatus = 403;
  await back.press("Enter");
  await help.getByText(/HTTP 403/).waitFor({ timeout: 5000 });
  assert.match(await help.innerText(), /无法完成登录.*停止重试/);
  assert.equal(await help.getByRole("button", { name: "取消授权" }).count(), 0);
  await help.getByRole("button", { name: "#02 个人" }).click({ timeout: 8000 });
  await checkBrowserArea(otherPane);
  await trigger("#02 个人").press("Shift+F10");
  const secondMenu = page.getByRole("menu", { name: "#02 个人 的操作" });
  await secondMenu.waitFor();
  assert.equal(await secondMenu.getByRole("menuitem", { name: "取消授权" }).count(), 0,
    "another browser must not cancel the active enrollment");
  await page.keyboard.press("Escape");
  assert.equal(actions.at(-1), "code-login");
  state.terminals = state.terminals.filter(t => t.id !== "parallel");
  await openMail();
  await back.click();
  await help.getByRole("button", { name: "#02 个人" }).waitFor({ state: "hidden", timeout: 8000 });
  await help.getByRole("button", { name: "#01 研发" }).click();
  await checkBrowserArea(pane);
  assert.equal(actions.at(-1), "code-login", "returning to email verification must not restart OAuth");
  await choose("返回 Code 授权页");
  await choose("取消授权");
  await accountPage.getByRole("button", { name: "添加账号", exact: true }).waitFor();
  assert.deepEqual(actions, ["browser-claude", "second-login", "second-login", "second-owner", "second-start", "browser-claude", "code-login", "browser-resume"]);
  await row.click();
  await checkBrowserArea(pane);
  await navigation.getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  await accountPage.getByRole("article", {name: /研发/}).getByRole("button", { name: "授权 Code", exact: true }).click();
  await checkBrowserArea(pane);
  await choose("取消授权");
  await accountPage.waitFor();
  assert.equal(state.terminals.length, 0);
  await accountPage.getByRole("button", { name: "添加账号", exact: true }).waitFor();
  assert.equal(actions.at(-1), "code-login");
  // A project login is a visible terminal, separate from account enrollment.
  await page.getByRole("button", { name: /^在 .* 新建终端$/ }).first().click();
  await page.getByRole("menuitem", { name: /Claude 终端$/ }).press("Enter");
  await page.getByRole("button", { name: "创建 Claude Code 终端" }).click();
  await checkBrowserArea(pane);
  await choose("返回 Code 授权页");
  assert.equal(actions.at(-1), "browser-resume");
  state.terminals = [{ ...state.terminals[0], kind: "claude", title: "项目继续", browser_instance_id: "" }];
  await pane.waitFor({ state: "hidden" });
  await page.locator(".xterm").first().waitFor({ state: "visible" });
  assert.equal(state.tabs.some(tab => tab.incognito), false);
  await navigation.getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  await accountPage.getByRole("article", {name: /研发/}).getByRole("button", { name: "打开 Desktop", exact: true }).click();
  await pane.waitFor();
  assert.deepEqual(actions.slice(-2), ["desktop-for-owner", "desktop-start"]);
  // Direct Code authorization with a name must use the newly registered owner.
  const third = { ...second, number: 3, id: "e".repeat(24), account_id: "f".repeat(24), label: "项目", browser_only: true };
  await page.route("**/api/claude-account-browsers", route => {
    assert.deepEqual(route.request().postDataJSON(), { label: third.label });
    created.push(third);
    return route.fulfill({ json: third });
  });
  await page.route("**/api/desktop-instances/" + third.id + "/vnc-credentials",
    route => route.fulfill({ json: { native_input: false, display_scale: 1 } }));
  await page.route("**/api/terminals", route => {
    if (route.request().method() !== "POST") return route.fallback();
    assert.equal(created.at(-1), third);
    const request = route.request().postDataJSON();
    assert.deepEqual(request, { kind: "claude-login", background_login: true, claude_account_id: third.account_id });
    state.terminals = [{ ...request, id: "third-login", browser_instance_id: third.id }];
    return route.fulfill({ json: state.terminals[0] });
  });
  await accounts.click();
  await accountPage.getByRole("button", { name: "添加账号", exact: true }).click();
  await accountPage.getByLabel("账号名称", { exact: true }).fill(third.label);
  await accountPage.locator(".claude-add-form").getByRole("button", { name: "授权 Code" }).click();
  await checkBrowserArea(page.getByRole("region", { name: "#03 项目" }));
  assert.deepEqual(errors, []);
} finally {
  await browser.close();
}
