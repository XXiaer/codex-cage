import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import test from "node:test";
import { defaultBrowserExecutable, stopFailedBrowser } from "./browser-launch.mjs";
import { hideFirefoxBars } from "./firefox.mjs";

const token = "local-popup-regression-fixture"; // Public fixture value, not a user credential.
const headers = { Authorization: "Bearer " + token, "Content-Type": "application/json" };
const base = "http://127.0.0.1:18500/";

async function call(route, input) {
  const response = await fetch(base + route, {
    headers, signal: AbortSignal.timeout(5000),
    ...(input && { method: "POST", body: JSON.stringify(input) }),
  });
  const value = await response.json();
  if (!response.ok) throw new Error(value.error || "Controller request failed");
  return value;
}

async function startAgent(t) {
  await writeFile("/etc/workbench/browser-control.json", JSON.stringify({ token }), { flag: "wx" });
  const agent = spawn(process.execPath, [new URL("./browser-agent.mjs", import.meta.url).pathname], { stdio: "inherit" });
  t.after(() => stopFailedBrowser(agent));
  const deadline = Date.now() + 30000;
  while (agent.exitCode === null && Date.now() < deadline) {
    if (await call("health").catch(() => false)) return;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  throw new Error("Browser service did not start");
}

test("Linux forwards web links once and keeps the popup and its opener out of the editor", {
  skip: process.env.CAGE_POPUP_FIXTURE !== "1", timeout: 90000,
}, async t => {
  assert.equal(process.platform, "linux");
  assert.ok(process.env.DISPLAY, "Run this headed test under xvfb-run");
  assert.deepEqual(Object.keys(os.networkInterfaces()), ["lo"], "requires a loopback-only network namespace");
  const wm = spawn("openbox", ["--sm-disable"], { stdio: "ignore" });
  t.after(() => wm.kill());
  let visits = 0;
  const fixture = http.createServer((request, response) => {
    const url = new URL(request.url, "http://localhost");
    response.setHeader("Content-Type", "text/html");
    if (url.pathname === "/home") {
      visits++;
      response.end(`<!doctype html><script>
        const popup = window.open('/popup', '', 'popup,width=500,height=400');
        const check = setInterval(() => {
          if (!popup?.closed || !document.hasFocus()) return;
          clearInterval(check);
          fetch('/returned?display=' + screen.height + '&content=' + innerHeight);
        }, 50);
      </script>`);
    } else if (url.pathname === "/popup") {
      response.end("<!doctype html><script>fetch('/ready').then(() => window.close())</script>");
    } else if (url.pathname === "/ready") {
      fixture.emit("popup", () => response.end("ok"));
    } else {
      if (url.pathname === "/returned") fixture.emit("returned", url.searchParams);
      response.end();
    }
  });
  await new Promise(resolve => fixture.listen(0, "127.0.0.1", resolve));
  t.after(() => { fixture.closeAllConnections(); fixture.close(); });
  const url = "http://127.0.0.1:" + fixture.address().port + "/home";
  await startAgent(t);
  await call("homepage", { url });
  assert.equal(JSON.parse(await readFile("/home/cage-browser/homepage.json", "utf8")).url, url);
  assert.deepEqual((await call("tabs")).tabs, []);
  const stream = await fetch(base + "events", { headers, signal: AbortSignal.timeout(15000) });
  await call("new", { url });
  let handle, pending = "";
  for await (const chunk of stream.body.pipeThrough(new TextDecoderStream())) {
    const events = (pending + chunk).split("\n\n");
    pending = events.pop();
    const linkEvent = events.find(event => event.startsWith("event: browser-link\ndata: "));
    if (linkEvent) {
      handle = JSON.parse(linkEvent.split("data: ")[1]);
      break;
    }
  }
  assert.ok(handle, "missing browser link");
  assert.deepEqual(Object.keys(handle), ["id"]);
  const link = await call("take-link", handle);
  assert.equal(link.url, url);
  await assert.rejects(call("take-link", handle), /Expired link/);
  assert.equal(visits, 0, "the editor must not open the homepage or consume the link");

  // Use a separate, disposable Firefox profile for the receiver. Only the
  // loopback fixture may open scripted popups without a user gesture.
  const profile = "/home/cage-browser/test-receiver";
  await mkdir(profile);
  await hideFirefoxBars(profile);
  await writeFile(profile + "/user.js", [
    'user_pref("dom.disable_open_during_load", false);',
    'user_pref("toolkit.legacyUserProfileCustomizations.stylesheets", true);',
    'user_pref("browser.shell.checkDefaultBrowser", false);',
    'user_pref("browser.aboutwelcome.enabled", false);',
    'user_pref("browser.startup.homepage_override.mstone", "ignore");',
  ].join("\n"));
  const signal = AbortSignal.timeout(30000);
  const popup = once(fixture, "popup", { signal });
  const browser = spawn(defaultBrowserExecutable, ["--no-remote", "--profile", profile, "--kiosk", link.url]);
  t.after(() => stopFailedBrowser(browser));
  const [close] = await popup;
  assert.deepEqual((await call("tabs")).tabs, []);
  const returned = once(fixture, "returned", { signal });
  close();
  const [size] = await returned;
  assert.ok(Number(size.get("display")) > 0);
  assert.equal(size.get("content"), size.get("display"), "the opener must fill the display after the popup closes");
  assert.equal(visits, 1);
  assert.deepEqual((await call("tabs")).tabs, []);
});
