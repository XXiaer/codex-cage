import assert from "node:assert/strict";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { runInNewContext } from "node:vm";
import { defaultBrowserExecutable } from "./browser-launch.mjs";
import { prepareFirefox, Firefox } from "./firefox.mjs";

test("Firefox startup preserves saved profiles and applies the selected language", async (t) => {
  assert.equal(defaultBrowserExecutable, "/usr/bin/firefox-esr");
  const profile = await mkdtemp(join(tmpdir(), "browser-profile-"));
  t.after(() => rm(profile, { recursive: true, force: true }));
  await writeFile(join(profile, "prefs.js"), 'user_pref("browser.zoom.siteSpecific", false);');
  for (const language of ["fr-FR", "ja", "zh-TW", "en-US"]) {
    await prepareFirefox(profile, language);
    const prefs = await readFile(join(profile, "user.js"), "utf8");
    const expected = [...new Set([language, language.split("-")[0]])].join(",");
    assert.ok(prefs.includes('user_pref("intl.accept_languages", "' + expected + '");'));
    assert.ok(prefs.includes('user_pref("signon.rememberSignons", false);'));
    assert.equal(
      await readFile(join(profile, "prefs.js"), "utf8"),
      'user_pref("browser.zoom.siteSpecific", false);',
    );
  }
});

test("failed Firefox startup releases control ports without trying other engines", async () => {
  for (let i = 0; i < 22; i++)
    await assert.rejects(Firefox.start(join(tmpdir(), "unavailable-firefox"), []), { code: "ENOENT" });
});

test("a login callback title is always paired with the URL used to redact it", async () => {
  const browser = new Firefox();
  const url = "http://127.0.0.1/callback?code=private-value";
  // The tab tree was read before navigation committed. The document changed
  // before the viewer could read its title.
  browser.evaluate = async (_, expression) => runInNewContext(expression, {
    document: { title: "Callback code=private-value", URL: url, visibilityState: "visible" },
    window: {},
  });
  const info = await browser.info({ targetId: "login", url: "about:blank" });
  assert.equal(info.url, url);
});

test("only a matching account tab can acknowledge navigation before the response", async () => {
  const browser = new Firefox();
  const sent = [];
  browser.socket = { readyState: 1, send: line => sent.push(JSON.parse(line)) };
  const url = "https://example.org/";
  const start = (context, target) => browser.receive({
    type: "event", method: "browsingContext.navigationStarted",
    params: { context, url: target, navigation: context },
  });
  const open = browser.send("Page.navigate", { url, acceptStart: true }, "account");
  const probe = browser.send("Page.navigate", { url }, "probe");
  start("other", url);
  start("account", "https://other.example/");
  start("probe", url);
  browser.receive({ id: sent[1].id, error: "unknown error" });
  await assert.rejects(probe, /unknown error/);
  start("account", url);
  assert.deepEqual(await open, { navigation: "account", url });
  const reload = browser.send("Page.reload", { acceptStart: true }, "account");
  browser.receive({ id: sent[0].id, result: {} });
  browser.receive({ id: sent[2].id, error: "no such frame" });
  await assert.rejects(reload, /no such frame/);
});

test("a native window switch selects its visible tab when Firefox reports focus late", async () => {
  const browser = new Firefox();
  const tabs = new Map([
    ["private", { targetId: "private", windowId: "private-window" }],
    ["first", { targetId: "first", windowId: "normal-window" }],
    ["sibling", { targetId: "sibling", windowId: "normal-window" }],
  ]);
  // Openbox has switched windows. Firefox briefly has no active client
  // window and does not emit another X11 focus change when it catches up.
  let switching = true;
  browser.request = async () => {
    const clientWindows = [
      { clientWindow: "private-window", active: false },
      { clientWindow: "normal-window", active: !switching },
    ];
    switching = false;
    return { clientWindows };
  };
  browser.evaluate = async id => id === "sibling";
  assert.equal(await browser.focusedTab(tabs, "private"), "sibling");
});
