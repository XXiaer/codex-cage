#!/usr/bin/python3
"""Open external links in the current Linux Desktop's own display and network."""
from contextlib import closing
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

DESKTOP_UPDATE_LOCALE_RE = re.compile(r"^[A-Za-z0-9-]+$")
DESKTOP_UPDATE_OPENER = "/usr/local/bin/xdg-open"


def claude_desktop_update(url):
    if url.scheme != "https" or url.username or url.password or url.port not in (None, 443):
        return False
    if (url.hostname or "").lower() != "code.claude.com" or url.fragment != "update":
        return False
    path = url.path.rstrip("/")
    if path == "/docs/desktop-linux":
        return True
    if path.startswith("/docs/") and path.endswith("/desktop-linux"):
        locale = path[len("/docs/"):-len("/desktop-linux")]
        return bool(DESKTOP_UPDATE_LOCALE_RE.fullmatch(locale))
    return False


def request_workbench(*args):
    # Direct delivery succeeds in the shared network namespace. Account Desktops
    # running in an isolated network namespace cross into PID 1's netns to reach
    # the local workbench event stream, matching account-routes/*/open.
    commands = [
        [DESKTOP_UPDATE_OPENER, *args],
        [
            "sudo", "-n", "nsenter", "--net=/proc/1/ns/net",
            "setpriv", f"--reuid={os.getuid()}", f"--regid={os.getgid()}", "--init-groups",
            DESKTOP_UPDATE_OPENER, *args,
        ],
    ]
    for command in commands:
        try:
            result = subprocess.run(
                command,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                timeout=5,
            )
            if result.returncode == 0:
                return True
        except (OSError, subprocess.SubprocessError):
            continue
    return False


def firefox_profile():
    return Path.home() / ".mozilla/firefox/default"


STYLESHEET = 'user_pref("toolkit.legacyUserProfileCustomizations.stylesheets", true);'

# Only for upgrading profiles. Firefox copies user.js entries to prefs.js.
# Match the former values, never erase a preference by name alone.
OLD_STARTUP = {
    "browser.shell.checkDefaultBrowser": False,
    "browser.aboutwelcome.enabled": False,
    "browser.startup.homepage_override.mstone": "ignore",
    "browser.startup.page": 0,
    "browser.startup.couldRestoreSession.count": -1,
    "browser.sessionstore.resume_from_crash": False,
    "network.trr.mode": 5,
    "network.http.http3.enable": False,
    "media.peerconnection.enabled": False,
    "focusmanager.testmode": False,
    "extensions.startupScanScopes": 8,
    "extensions.enabledScopes": 13,
    "browser.tabs.closeWindowWithLastTab": False,
    "browser.tabs.warnOnClose": False,
}

# A terminated WebDriver session can leave Firefox ESR's automation
# preferences on disk, including disabled security checks. This frozen
# migration list only applies with Firefox's own "applied" marker present.
OLD_AUTOMATION = {
    "app.normandy.api_url": "",
    "app.update.disabledForTesting": True,
    "apz.axis_lock.mode": 0,
    "apz.content_response_timeout": 60000,
    "browser.backup.enabled": False,
    "browser.contentblocking.introCount": 99,
    "browser.discovery.enabled": False,
    "browser.dom.window.dump.enabled": True,
    "browser.download.panel.shown": True,
    "browser.http.blank_page_with_error_response.enabled": True,
    "browser.ml.enable": False,
    "browser.newtabpage.activity-stream.asrouter.userprefs.cfr.features": False,
    "browser.newtabpage.activity-stream.showSponsoredTopSites": False,
    "browser.newtabpage.activity-stream.testing.shouldInitializeFeeds": False,
    "browser.pagethumbnails.capturing_disabled": True,
    "browser.region.network.url": "",
    "browser.safebrowsing.blockedURIs.enabled": False,
    "browser.safebrowsing.downloads.enabled": False,
    "browser.safebrowsing.malware.enabled": False,
    "browser.safebrowsing.phishing.enabled": False,
    "browser.search.update": False,
    "browser.sessionstore.resume_from_crash": False,
    "browser.shell.checkDefaultBrowser": False,
    "browser.startup.couldRestoreSession.count": -1,
    "browser.startup.homepage_override.mstone": "ignore",
    "browser.tabs.remote.unloadDelayMs": 0,
    "browser.tabs.unloadOnLowMemory": False,
    "browser.tabs.warnOnClose": False,
    "browser.tabs.warnOnCloseOtherTabs": False,
    "browser.tabs.warnOnOpen": False,
    "browser.toolbars.bookmarks.visibility": "never",
    "browser.topsites.contile.enabled": False,
    "browser.translations.enable": False,
    "browser.urlbar.merino.endpointURL": "",
    "browser.urlbar.merino.ohttpConfigURL": "",
    "browser.urlbar.merino.ohttpRelayURL": "",
    "browser.urlbar.suggest.searches": False,
    "browser.usedOnWindows10.introURL": "",
    "browser.warnOnQuit": False,
    "datareporting.healthreport.documentServerURI": "http://%(server)s/dummy/healthreport/",
    "datareporting.healthreport.logging.consoleEnabled": False,
    "datareporting.healthreport.service.enabled": False,
    "datareporting.healthreport.service.firstRun": False,
    "datareporting.healthreport.uploadEnabled": False,
    "datareporting.policy.dataSubmissionEnabled": False,
    "datareporting.policy.dataSubmissionPolicyAccepted": False,
    "datareporting.policy.dataSubmissionPolicyBypassNotification": True,
    "datareporting.usage.uploadEnabled": False,
    "dom.disable_open_during_load": False,
    "dom.file.createInChild": True,
    "dom.input_events.security.minNumTicks": 0,
    "dom.input_events.security.minTimeElapsedInMS": 0,
    "dom.ipc.processPriorityManager.enabled": False,
    "dom.ipc.reportProcessHangs": False,
    "dom.max_chrome_script_run_time": 0,
    "dom.max_script_run_time": 0,
    "dom.navigation.navigationRateLimit.count": 0,
    "dom.permissions.testing.enabled": True,
    "dom.push.connection.enabled": False,
    "dom.screenorientation.allow-lock": True,
    "dom.successive_dialog_time_limit": 0,
    "extensions.autoDisableScopes": 0,
    "extensions.blocklist.detailsURL": "http://%(server)s/extensions-dummy/blocklistDetailsURL",
    "extensions.blocklist.itemURL": "http://%(server)s/extensions-dummy/blocklistItemURL",
    "extensions.enabledScopes": 5,
    "extensions.formautofill.addresses.enabled": False,
    "extensions.formautofill.creditCards.enabled": False,
    "extensions.getAddons.cache.enabled": False,
    "extensions.getAddons.discovery.api_url": "data:, ",
    "extensions.getAddons.get.url": "http://%(server)s/extensions-dummy/repositoryGetURL",
    "extensions.getAddons.search.browseURL": "http://%(server)s/extensions-dummy/repositoryBrowseURL",
    "extensions.hotfix.url": "http://%(server)s/extensions-dummy/hotfixURL",
    "extensions.installDistroAddons": False,
    "extensions.systemAddon.update.enabled": False,
    "extensions.update.background.url": "http://%(server)s/extensions-dummy/updateBackgroundURL",
    "extensions.update.enabled": False,
    "extensions.update.notifyUser": False,
    "extensions.update.url": "http://%(server)s/extensions-dummy/updateURL",
    "focusmanager.testmode": True,
    "general.useragent.updates.enabled": False,
    "geo.prompt.open_system_prefs": False,
    "geo.provider.network.url": "",
    "geo.provider.testing": True,
    "geo.wifi.scan": False,
    "identity.fxaccounts.auth.uri": "https://{server}/dummy/fxa",
    "mousewheel.allow_scrolling_more_than_one_page": True,
    "network.captive-portal-service.enabled": False,
    "network.connectivity-service.enabled": False,
    "network.http.prompt-temp-redirect": False,
    "network.manage-offline-status": False,
    "network.sntp.pools": "%(server)s",
    "permissions.isolateBy.userContext": True,
    "places.semanticHistory.featureGate": False,
    "privacy.trackingprotection.enabled": False,
    "privacy.trackingprotection.pbmode.enabled": False,
    "remote.prefs.recommended.applied": True,
    "security.certerrors.mitm.priming.enabled": False,
    "security.fileuri.strict_origin_policy": False,
    "security.notification_enable_delay": 0,
    "security.remote_settings.intermediates.enabled": False,
    "security.webauthn.related_origin_requests_mode": 1,
    "services.settings.loglevel": "off",
    "services.settings.server": "data:,#remote-settings-dummy/v1",
    "signon.autofillForms": False,
    "signon.management.page.breach-alerts.enabled": False,
    "signon.management.page.vulnerable-passwords.enabled": False,
    "signon.rememberSignons": False,
    "startup.homepage_welcome_url": "about:blank",
    "startup.homepage_welcome_url.additional": "",
    "telemetry.fog.test.localhost_port": -1,
    "termsofuse.bypassNotification": True,
    "threads.lower_mainthread_priority_in_background.enabled": False,
    "toolkit.startup.max_resumed_crashes": -1,
    "toolkit.telemetry.server": "https://%(server)s/telemetry-dummy/",
    "widget.windows.window_occlusion_tracking.enabled": False,
}


def pref_lines(values):
    return {f'user_pref("{key}", {json.dumps(value)});' for key, value in values.items()}


def replace_prefs(path, original, lines):
    content = "".join(lines)
    if content == original:
        return
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as out:
        out.write(content)
    os.replace(out.name, path)


def prepare_profile(profile, tabs=False):
    profile.mkdir(mode=0o700, parents=True, exist_ok=True)
    startup = profile / "user.js"
    saved = profile / "prefs.js"
    original = startup.read_text() if startup.exists() else ""
    entries = set(original.splitlines())
    needs_style = tabs and STYLESHEET not in entries
    legacy = set()
    if ('user_pref("browser.startup.page", 0);' in entries and
            'user_pref("network.trr.mode", 5);' in entries):
        legacy = pref_lines(OLD_STARTUP)
        locale = re.search(r'^user_pref\("intl\.locale\.requested", "([A-Za-z0-9-]+)"\);$', original, re.M)
        if locale:
            lang = locale[1]
            legacy.update(pref_lines({
                "intl.locale.requested": lang,
                "intl.accept_languages": ",".join(dict.fromkeys([lang, lang.split("-")[0]])),
            }))
        legacy.intersection_update(entries)

    # Update prefs.js before removing the old startup entries, so a failed
    # migration can safely run again. Never replace the Firefox profile.
    if saved.exists() and (legacy or needs_style):
        content = saved.read_text()
        obsolete = legacy.copy()
        if 'user_pref("remote.prefs.recommended.applied", true);' in content:
            obsolete.update(pref_lines(OLD_AUTOMATION))
        if tabs:
            # Old profiles may have only this stale system-extension restriction.
            obsolete.add('user_pref("extensions.enabledScopes", 5);')
            # Firefox skips system extension discovery if it already scanned
            # this build. Expire just that cache key once on upgrade.
            obsolete.update(line for line in content.splitlines()
                            if line.startswith('user_pref("extensions.lastAppBuildId",'))
        replace_prefs(saved, content, [line for line in content.splitlines(keepends=True)
                                       if line.strip() not in obsolete])

    lines = [line for line in original.splitlines(keepends=True) if line.strip() not in legacy]
    if needs_style:
        if lines and not lines[-1].endswith("\n"):
            lines.append("\n")
        lines.append(STYLESHEET + "\n")
    replace_prefs(startup, original, lines)


def clean_environment(env=None):
    source = os.environ if env is None else env
    return {k: v for k, v in source.items() if not k.upper().startswith("CAGE_")}


def browser_flags(profile_dir):
    # Firefox forwards subsequent URLs to this same profile over the
    # account's D-Bus session. Do not enable remote debugging here.
    return ["--profile", str(profile_dir)]


def sign_in(url):
    if url.scheme != "https" or url.username or url.password or url.port not in (None, 443):
        return False
    path = url.path.removeprefix("/cai/")
    if not path.startswith("/"):
        path = "/" + path
    official = {"chatgpt.com", "auth.openai.com", "openai.com", "platform.openai.com", "claude.ai", "claude.com", "platform.claude.com", "platform.anthropic.com", "console.anthropic.com"}
    if url.hostname in official:
        roots = ("/login", "/auth", "/oauth", "/authorize", "/sso", "/sso-callback", "/magic-link", "/desktop/authorize", "/desktop/callback", "/api/auth", "/codex/device")
        return any(path == root or path.startswith(root + "/") for root in roots)
    provider = ((url.hostname == "api.workos.com" and path.startswith("/sso/")) or
                (url.hostname == "accounts.google.com" and path.startswith("/o/oauth2/")))
    redirects = parse_qs(url.query, keep_blank_values=True).get("redirect_uri", [])
    if not provider or len(redirects) != 1:
        return False
    try:
        callback = urlsplit(redirects[0])
        return (callback.scheme == "https" and not callback.username and not callback.password
                and callback.port in (None, 443) and callback.hostname in official)
    except ValueError:
        return False


MAX_ADDRESS = 8192
CONTROLLER_OPEN_TIMEOUT = 20


def browser_address(address):
    if len(address.encode("utf-8")) > MAX_ADDRESS or any(c.isspace() or ord(c) < 32 for c in address):
        raise ValueError("invalid browser address")
    if address in ("", "about:blank", "about:newtab"):
        return address
    url = urlsplit(address)
    if url.scheme not in ("http", "https") or not url.hostname or url.username is not None or url.password is not None:
        raise ValueError("invalid browser address")
    return address


def send_account_address(path, address, login_id="", action="open"):
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
        connection.settimeout(5)
        connection.connect(str(path))
        data = browser_address(address).encode("utf-8")
        if login_id:
            data = (login_id + "\0" + action + "\0").encode("ascii") + data
        connection.sendall(data)
        connection.shutdown(socket.SHUT_WR)
        # Desktop starts Firefox on the first link. Let the controller report
        # startup failure or success before the caller times out. Live tab
        # commands still have their own five-second deadline.
        if action != "--finish-login" and not path.with_name("browser-only").is_file():
            connection.settimeout(CONTROLLER_OPEN_TIMEOUT + 1)
        return 0 if connection.recv(1) == b"1" else 1


def browser_failure_time(account):
    # A failed unit loses its runtime directory. Only a new failure
    # of this display counts, even if it happened during request_workbench.
    marker = Path.home() / ".local/share/desktop-profiles" / account / "browser-start.failed"
    try:
        return marker.stat().st_mtime_ns
    except FileNotFoundError:
        return None


def account_opener(args):
    if len(args) < 2 or not re.fullmatch(r"[a-f0-9]{24}", args[0]):
        return 2
    account, *args = args
    login_id = ""
    if args[0] == "--login-id":
        if len(args) < 3 or not re.fullmatch(r"[a-f0-9]{24}", args[1]):
            return 2
        login_id = args[1]
        args = args[2:]
    if len(args) != 1:
        return 2
    # The interactive CLI also inherits xdg-open for project files and
    # installed application protocols. Leave those to the system opener.
    if not login_id and not args[0].startswith(("-", "http://", "https://", "about:")):
        os.execv(DESKTOP_UPDATE_OPENER, [DESKTOP_UPDATE_OPENER, args[0]])
    path = Path("/run", "desktop-" + account, "account-browser.sock")
    if args[0] in ("--finish-login", "--resume-login"):
        if not login_id:
            return 2
        if args[0] == "--finish-login" and not path.exists():
            return 0
        return send_account_address(path, "", login_id, args[0])
    data = sys.stdin.buffer.read(MAX_ADDRESS + 1).decode("utf-8") if args[0] == "--stdin" else args[0]
    # The host has already started a browser for explicit logins and stdin
    # opens. An interactive /login can outlive that browser by hours.
    if args[0] != "--stdin" and (not path.exists() or not login_id and sign_in(urlsplit(data))):
        browser_address(data)
        previous_failure = browser_failure_time(account)
        requested = request_workbench("--account-id", account, "--account-browser")
        if requested and not path.exists():
            deadline = time.monotonic() + 45
            while not path.exists() and time.monotonic() < deadline:
                failure = browser_failure_time(account)
                if failure is not None and failure != previous_failure:
                    return 1
                time.sleep(0.1)
    return send_account_address(path, data, login_id)


def close_browser_windows(children):
    # Closing a top-level window lets Firefox flush cookies on normal exit.
    # The same display can also contain Electron and other applications.
    from Xlib import X, display, error, protocol
    try:
        with closing(display.Display()) as connection:
            root = connection.screen().root
            clients = root.get_full_property(connection.intern_atom("_NET_CLIENT_LIST"), X.AnyPropertyType)
            windows = ([connection.create_resource_object("window", wid) for wid in clients.value]
                       if clients else root.query_tree().children)
            pids = {child.pid for child in children}
            wm_pid = connection.intern_atom("_NET_WM_PID")
            protocols = connection.intern_atom("WM_PROTOCOLS")
            close = connection.intern_atom("WM_DELETE_WINDOW")
            for window in windows:
                try:
                    owner = window.get_full_property(wm_pid, X.AnyPropertyType)
                    if owner and owner.value[0] in pids and close in (window.get_wm_protocols() or []):
                        window.send_event(protocol.event.ClientMessage(
                            window=window, client_type=protocols, data=(32, [close, X.CurrentTime, 0, 0, 0])))
                except error.BadWindow:
                    continue
            connection.sync()
    except (error.DisplayError, error.ConnectionClosedError):
        pass


def serve_account_browser(browser_only, tabs=False):
    # This process inherits the selected Desktop display, keyring and network
    # namespace. Only its workspace user can reach this filesystem socket.
    runtime = Path(os.environ["XDG_RUNTIME_DIR"])
    profile = firefox_profile()
    browser = shutil.which("firefox-esr")
    if not browser:
        return 1
    env = clean_environment()
    env.pop("CLAUDE_CONFIG_DIR", None)
    flags = browser_flags(profile)
    children = []
    if tabs:
        # Only the opener can submit a saved login URL. It stays off argv and
        # never enters the display's tab stream.
        prepare_profile(profile, tabs=True)
        hosts = Path.home() / ".mozilla/native-messaging-hosts"
        hosts.mkdir(mode=0o700, parents=True, exist_ok=True)
        manifest = hosts / "desktop.tabs.json"
        manifest.write_text(json.dumps({
            "name": "desktop.tabs", "description": "Tab controls", "type": "stdio",
            "path": str(Path(__file__).resolve().with_name("tab-host.mjs")),
            "allowed_extensions": ["tabs@desktop.local"],
        }))
        controller = subprocess.Popen(
            ["/usr/bin/node", str(Path(__file__).with_name("account-tabs.mjs")),
             "browser" if browser_only else "desktop"],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, env=env,
        )
        children.append(controller)

    def open_address(address):
        nonlocal children
        address = browser_address(address)
        if tabs:
            import select
            controller.stdin.write((json.dumps(address) + "\n").encode())
            controller.stdin.flush()
            if not select.select([controller.stdout], [], [], CONTROLLER_OPEN_TIMEOUT)[0] or controller.stdout.readline() != b"1\n":
                raise OSError("browser could not open the page")
            return
        children = [child for child in children if child.poll() is None]
        if not children:
            prepare_profile(profile)
        elif not address and browser_only:
            return
        child = subprocess.Popen(
            [browser, *flags, "--new-tab" if children else "--new-window", address or "about:newtab"], env=env,
            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        )
        # Firefox normally forwards a new tab to its profile's existing
        # process and exits. Report an immediate startup or forwarding error.
        try:
            code = child.wait(timeout=0.5)
        except subprocess.TimeoutExpired:
            children.append(child)
        else:
            if code:
                raise OSError("browser could not open the page")

    # Only an explicit Code login may be resumed. Never write its URL to a
    # workbench event, profile metadata or log. The CLI releases it on exit.
    pending = {}

    def handle_request(message):
        if "\0" not in message:
            open_address(message)
            return
        key, action, address = message.split("\0", 2)
        if not re.fullmatch("[a-f0-9]{24}", key):
            raise ValueError("invalid login")
        if action == "--finish-login":
            pending.pop(key, None)
            return
        if action == "--resume-login":
            if key not in pending:
                raise ValueError("login unavailable")
            address = pending[key][0]
        elif action != "open":
            raise ValueError("invalid browser request")
        elif sign_in(urlsplit(address)):
            # Both BROWSER and xdg-open can be invoked for one request.
            if key in pending and pending[key][0] == address:
                return
            open_address(address)
            pending[key] = (address, time.monotonic() + 900)
            return
        open_address(address)

    def stop(_signum, _frame):
        raise SystemExit(0)

    path = runtime / "account-browser.sock"
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as server:
        bound = False
        try:
            signal.signal(signal.SIGTERM, stop)
            # The socket signals readiness to both systemd's launcher and
            # interactive logins. Don't start a page request's 5s timeout
            # while Firefox is still loading its tab extension.
            if browser_only:
                open_address("")
            server.bind(str(path))
            bound = True
            path.chmod(0o600)
            server.listen(8)
            server.settimeout(0.5)
            while (not tabs and not browser_only) or any(child.poll() is None for child in children):
                for key, (_, deadline) in list(pending.items()):
                    if deadline <= time.monotonic():
                        del pending[key]
                try:
                    connection, _ = server.accept()
                except TimeoutError:
                    continue
                with connection:
                    connection.settimeout(2)
                    try:
                        with connection.makefile("rb") as incoming:
                            handle_request(incoming.read(MAX_ADDRESS + 64).decode("utf-8"))
                        connection.sendall(b"1")
                    except (OSError, ValueError):
                        # A failed open closes this request without exposing its URL.
                        pass
        finally:
            signal.signal(signal.SIGTERM, signal.SIG_IGN)
            if bound:
                path.unlink(missing_ok=True)
            running = [child for child in children if child.poll() is None]
            if running:
                try:
                    if tabs:
                        controller.stdin.close()
                    else:
                        close_browser_windows(running)
                    deadline = time.monotonic() + 3
                    for child in running:
                        child.wait(timeout=max(0, deadline - time.monotonic()))
                except (OSError, ImportError, subprocess.TimeoutExpired):
                    pass
                finally:
                    for child in running:
                        if child.poll() is None:
                            child.terminate()
                    deadline = time.monotonic() + 2
                    for child in running:
                        try:
                            child.wait(timeout=max(0, deadline - time.monotonic()))
                        except subprocess.TimeoutExpired:
                            break
    return 0


def main(address):
    if len(address) > 8192 or any(ord(c) < 32 for c in address):
        return 2
    url = urlsplit(address)
    if url.scheme not in ("http", "https") or not url.hostname:
        return 2
    if claude_desktop_update(url) and request_workbench("--desktop-update"):
        return 0
    browser = shutil.which("firefox-esr")
    if not browser:
        return 1
    temporary = os.environ["XDG_RUNTIME_DIR"]
    env = clean_environment(os.environ)
    regular = firefox_profile()
    if Path(temporary, "account-browser").is_file():
        return send_account_address(Path(temporary, "account-browser.sock"), address)
    try:
        prepare_profile(regular)
    except OSError:
        pass
    os.execve(browser, [browser, *browser_flags(regular), address], env)


if __name__ == "__main__":
    try:
        args = sys.argv[1:]
        if len(args) == 2 and args[0] in ("--serve", "--serve-tabs") and args[1] in ("browser", "start"):
            sys.exit(serve_account_browser(args[1] == "browser", args[0] == "--serve-tabs"))
        if args and args[0] == "--account-id":
            result = account_opener(args[1:])
            if result == 1:
                raise OSError("browser unavailable")
            sys.exit(result)
        sys.exit(main(args[0]) if len(args) == 1 else 2)
    except (OSError, ValueError):
        if len(sys.argv) > 1 and sys.argv[1] == "--account-id":
            print("浏览器未能打开页面，请检查 Firefox 后重试。", file=sys.stderr)
        sys.exit(1)
