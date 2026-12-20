"""Run on an isolated Linux X display with Openbox, Firefox ESR, Node and
the packaged tab extension mounted as in linux-account-desktop.sh.
"""
import http.server
import json
import os
from pathlib import Path
import runpy
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest


class Page(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        if self.path == "/retry?code=private-value":
            self.server.retried.set()
        if self.path == "/one":
            self.server.session_preserved = "session=fixture" in self.headers.get("Cookie", "")
            self.server.login_started.set()
            self.server.login_release.wait(12)
        if self.path == "/slow":
            self.server.requested.set()
            self.server.release.wait(12)
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        if self.path == "/seed":
            self.send_header("Set-Cookie", "session=fixture; Max-Age=600; Path=/; HttpOnly")
        self.end_headers()
        if self.path == "/input":
            self.wfile.write(b"""<title>Input</title><input autofocus><input type=password>
                <script>let pastes=0; onpaste=()=>pastes++;
                oninput=()=>document.title=Array.from(document.querySelectorAll("input"),
                    field=>field.value.length).join("-")+"-"+pastes;</script>""")
        else:
            self.wfile.write(("<title>Sample " + self.path[1:] + "</title><body style=background:#123456>ok").encode())


class BrowserControls(unittest.TestCase):
    def setUp(self):
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Page)
        self.site = server
        self.login_started = server.login_started = threading.Event()
        self.login_release = server.login_release = threading.Event()
        self.addCleanup(self.login_release.set)
        self.requested = server.requested = threading.Event()
        self.release = server.release = threading.Event()
        self.addCleanup(self.release.set)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.url = f"http://127.0.0.1:{server.server_port}"
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.runtime = Path(directory.name)

    def wait_for_opener(self, process):
        # Standalone Firefox now publishes the socket after the first snapshot.
        deadline = time.monotonic() + 20
        while not (self.runtime / "account-browser.sock").exists():
            self.assertIsNone(process.poll(), "browser exited before accepting links")
            self.assertLess(time.monotonic(), deadline, "browser did not accept links")
            time.sleep(0.05)

    def open(self, address):
        opener = runpy.run_path(str(Path(__file__).with_name("desktop-auth-browser.py")))
        self.assertEqual(opener["send_account_address"](self.runtime / "account-browser.sock", address), 0)

    def command(self, action, tab="", url=""):
        message = json.dumps({"action": action, "id": tab, "url": url})
        self.viewer.sendall((message + "\n").encode())

    def history(self, mode="list", **args):
        message = {"action": "history", "requestId": 1, "history": {"mode": mode, **args}}
        self.viewer.sendall((json.dumps(message) + "\n").encode())
        while True:
            line = self.stream.readline()
            self.assertNotIn("private-value", line)
            response = json.loads(line)
            self.assertNotIn("error", response)
            if response.get("requestId") == 1:
                return response["history"]

    def wait(self, matches):
        deadline = time.monotonic() + 8
        while time.monotonic() < deadline:
            line = self.stream.readline()
            self.assertTrue(line)
            self.assertNotIn("private-value", line)
            state = json.loads(line)
            self.assertNotIn("error", state)
            active = next((t for t in state["tabs"] if t["id"] == state["active"]), {})
            if matches(state, active):
                return state
        self.fail("Firefox did not show the expected page")

    def check_viewport(self):
        # Measure the client area inside the window, excluding WM decorations.
        # A second toolbar would paint over the page at this location.
        from Xlib import X, display
        x = display.Display()
        try:
            root = x.screen().root
            atom = x.intern_atom("_NET_ACTIVE_WINDOW")
            window = x.create_resource_object("window", root.get_full_property(atom, X.AnyPropertyType).value[0])
            for _ in range(50):
                pixel = window.get_image(120, 12, 1, 1, X.ZPixmap, 0xffffff).data
                if int.from_bytes(pixel, sys.byteorder) & 0xffffff == 0x123456:
                    return
                time.sleep(.05)
            self.fail("Firefox toolbars obscure the top of the page")
        finally:
            x.close()

    def exercise(self, mode):
        opener = Path(__file__).with_name("desktop-auth-browser.py")
        env = dict(os.environ, HOME=str(self.runtime), XDG_RUNTIME_DIR=str(self.runtime))
        profile = self.runtime / ".mozilla/firefox/default"
        if mode == "browser":
            (self.runtime / "browser-only").touch()
            # Existing accounts opened under WebDriver can retain this scope
            # after an upgrade. New profiles don't reproduce that failure.
            profile.mkdir(parents=True)
            (profile / "prefs.js").write_text('user_pref("extensions.enabledScopes", 5);\n')
            (profile / "user.js").write_text(
                'user_pref("browser.startup.page", 0);\n'
                'user_pref("network.trr.mode", 5);\n'
                'user_pref("toolkit.legacyUserProfileCustomizations.stylesheets", true);\n')
            # Populate Firefox's add-on cache and a persistent site session
            # before testing an upgrade with the system extension enabled.
            subprocess.run(["firefox-esr", "--headless", "--no-remote", "--profile", str(profile),
                            "--screenshot", str(self.runtime / "seed.png"), self.url + "/seed"],
                           env=env, check=True, timeout=20)
            self.assertTrue((profile / "extensions.json").is_file())
        process = subprocess.Popen(
            [sys.executable, "-I", str(opener), "--serve-tabs", mode],
            env=env,
        )
        try:
            self.wait_for_opener(process)
            self.open(self.url + "/one")
            self.assertEqual((profile / "user.js").read_text(),
                             'user_pref("toolkit.legacyUserProfileCustomizations.stylesheets", true);\n')
            self.assertTrue(self.login_started.wait(2))
            self.assertEqual(self.site.session_preserved, mode == "browser")
            with socket.socket(socket.AF_UNIX) as self.viewer:
                self.viewer.settimeout(8)
                self.viewer.connect(str(self.runtime / "tabs.sock"))
                with self.viewer.makefile(encoding="utf8") as self.stream:
                    # Until headers arrive the first login tab can still be
                    # reported as about:newtab. Delayed home must not replace it.
                    initial = self.wait(lambda _, tab: tab.get("loading") and tab.get("url") == self.url + "/one")
                    # Account tabs must work with a regular Firefox process.
                    pid = subprocess.check_output(["xdotool", "getactivewindow", "getwindowpid"], text=True).strip()
                    args = Path(f"/proc/{pid}/cmdline").read_bytes().split(b"\0")
                    self.assertNotIn(b"--remote-debugging-port", args)
                    first = initial["active"]
                    self.command("home", first, self.url + "/wrong")
                    self.command("new", url=self.url + "/two")
                    second = self.wait(lambda _, tab: tab.get("title") == "Sample two")["active"]
                    self.assertNotEqual(first, second)
                    self.login_release.set()
                    self.command("select", first)
                    self.wait(lambda _, tab: tab.get("id") == first and tab.get("title") == "Sample one")
                    self.check_viewport()
                    # A native window also appears in the single workbench tab strip.
                    subprocess.run(["xdotool", "key", "ctrl+n"], check=True)
                    extra = self.wait(lambda state, tab: len(state["tabs"]) == len(initial["tabs"]) + 2
                                      and tab.get("id") not in (None, first, second))["active"]
                    self.command("close", extra)
                    self.wait(lambda state, tab: len(state["tabs"]) == len(initial["tabs"]) + 1
                              and tab.get("id") == first)
                    # A native messaging worker can die independently of the
                    # browser. The same tabs must remain controllable.
                    if mode == "browser":
                        host = str(opener.with_name("tab-host.mjs").resolve()).encode()
                        manifest = str(self.runtime / ".mozilla/native-messaging-hosts/desktop.tabs.json").encode()
                        workers = []
                        for child in subprocess.check_output(["pgrep", "-u", str(os.getuid()), "-f",
                                                              "^/usr/bin/node .*/tab-host.mjs"], text=True).split():
                            args = Path(f"/proc/{child}/cmdline").read_bytes().split(b"\0")
                            if host in args and manifest in args:
                                workers.append(child)
                        self.assertEqual(len(workers), 1)
                        os.kill(int(workers[0]), signal.SIGTERM)
                        self.wait(lambda state, _: not state["tabs"])
                        self.wait(lambda _, tab: tab.get("id") == first)
                    # Reserve a port without listening, then bring the same
                    # site up so reload must recover the original request.
                    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Page, bind_and_activate=False) as site:
                        site.server_bind()
                        dest = f"http://127.0.0.1:{site.server_port}/retry"
                        self.command("navigate", first, dest + "?code=private-value")
                        failed = self.wait(lambda _, tab: tab.get("failure") == "connectionFailure")
                        active = next(t for t in failed["tabs"] if t["id"] == first)
                        self.assertEqual(active["url"], dest)
                        self.assertTrue(active["login"])
                        site.retried = threading.Event()
                        site.server_activate()
                        threading.Thread(target=site.serve_forever, daemon=True).start()
                        try:
                            self.command("reload", first)
                            self.assertTrue(site.retried.wait(3))
                            self.wait(lambda _, tab: tab.get("url") == dest and not tab.get("failure") and not tab.get("loading"))
                        finally:
                            site.shutdown()
                    self.command("navigate", first, self.url + "/one")
                    self.wait(lambda _, tab: tab.get("title") == "Sample one")
                    self.command("navigate", first, self.url + "/three")
                    self.wait(lambda _, tab: tab.get("title") == "Sample three")
                    self.command("back", first)
                    self.wait(lambda _, tab: tab.get("title") == "Sample one")
                    self.command("forward", first)
                    self.wait(lambda state, tab: state["back"] and tab.get("title") == "Sample three")
                    self.command("close", second)
                    self.wait(lambda state, _: len(state["tabs"]) == len(initial["tabs"]))
                    if mode == "start":
                        self.command("desktop", first)
                        self.wait(lambda state, _: not state["tabs"])
                        self.open("")
                        self.wait(lambda _, tab: tab.get("id") == first)
                    for action, page in (("new", "newtab"), ("downloads", "downloads"),
                                         ("extensions", "addons"), ("privacy", "preferences#privacy"),
                                         ("general", "preferences")):
                        self.command(action, first)
                        try:
                            current = self.wait(lambda _, tab: tab.get("url") == "about:" + page and tab["id"] != first)
                        except TimeoutError:
                            self.fail(f"Firefox did not activate about:{page}")
                        if action == "new":
                            self.command("home", current["active"], self.url + "/home")
                            self.wait(lambda _, tab: tab.get("title") == "Sample home")
                    self.open(self.url + "/callback?code=private-value")
                    self.wait(lambda _, tab: tab.get("url") == self.url + "/callback")
                    # The login opener must acknowledge a started navigation
                    # and a subsequent tab must work before any HTTP headers.
                    self.open(self.url + "/slow")
                    self.assertTrue(self.requested.wait(2))
                    self.command("select", first)
                    self.wait(lambda _, tab: tab.get("id") == first)
                    self.release.set()
                    self.wait(lambda state, _: any(t.get("title") == "Sample slow" for t in state["tabs"]))
                    # Closed pages remain searchable in this Firefox profile.
                    # A login callback must never travel back as a suggestion.
                    urls = {item["url"] for item in self.history()["items"]}
                    self.assertIn(self.url + "/two", urls)
                    self.assertNotIn(self.url + "/callback", urls)
                    found = self.history(query="Sample two")["items"]
                    self.assertEqual([item["url"] for item in found], [self.url + "/two"])
                    self.assertGreater(found[0]["lastVisitTime"], 0)
                    self.history("delete", url=found[0]["url"])
                    self.assertFalse(self.history(query="Sample two")["items"])
                    self.assertTrue(self.history(query="Sample three")["items"])
                    self.history("clear", range="hour")
                    self.assertFalse(self.history()["items"])
        finally:
            process.terminate()
            process.wait(timeout=10)
        self.assertFalse((self.runtime / "tabs.sock").exists())
        self.assertFalse((self.runtime / "extension.sock").exists())

    def test_browser(self):
        self.exercise("browser")

    def test_shared_desktop(self):
        self.exercise("start")

    @unittest.skipUnless(Path("/usr/local/libexec/input-session").is_file(), "requires installed IBus bridge")
    def test_account_input(self):
        env = dict(os.environ, HOME=str(self.runtime), XDG_RUNTIME_DIR=str(self.runtime))
        opener = Path(__file__).with_name("desktop-auth-browser.py")
        process = subprocess.Popen(["/usr/local/libexec/input-session", sys.executable, "-I",
                                    str(opener), "--serve-tabs", "browser"], env=env)
        def request(**message):
            return json.loads(subprocess.check_output(
                ["/usr/local/libexec/native-input", "--request"], env=env, timeout=4,
                text=True, input=json.dumps(message) + "\n"))

        def wait_for_title(prefix):
            for _ in range(100):
                title = subprocess.check_output(["xdotool", "getactivewindow", "getwindowname"], text=True)
                if title.startswith(prefix):
                    return
                time.sleep(.05)
            self.fail(f"expected {prefix}, got {title}")

        try:
            self.wait_for_opener(process)
            self.open(self.url + "/input")
            wait_for_title("Input")
            for _ in range(12):
                state = request(mode="status")
                if state["available"] and state.get("rect") and state["rect"][3] > 0:
                    break
            else:
                self.fail("Firefox did not expose its editable caret to the account input method")
            session = "a" * 32
            self.assertTrue(request(mode="begin", context=state["context"], session=session, sequence=0)["available"])
            self.assertTrue(request(mode="update", text="zh", session=session, sequence=1)["available"])
            self.assertTrue(request(mode="commit", text="中文", session=session, sequence=2)["available"])
            wait_for_title("2-0-0")
            subprocess.run(["xdotool", "key", "Tab"], check=True)
            subprocess.run(["xdotool", "type", "a@b."], check=True)
            wait_for_title("2-4-0")
            self.assertFalse(request(mode="status")["available"], "password must not expose preedit")
        finally:
            process.terminate()
            process.wait(timeout=10)
        self.assertFalse((self.runtime / ".cache/input-method/input.sock").exists())


if __name__ == "__main__":
    unittest.main()
