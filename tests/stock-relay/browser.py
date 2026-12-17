"""Real DeskForge browser, real same-origin gateway, original RustDesk target.

Only HBBR changes between variants. Require screen pixels, remote input and
actual simultaneous native TCP and browser WebSocket connections at HBBR.
"""
import io
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tempfile
import time
import urllib.request

from PIL import Image
from playwright.sync_api import sync_playwright

BROWSER = Path("/tmp/browser")
EVIDENCE = Path("/tmp/browser-relay-evidence")
TARGET = "relay-e2e-target"
URL = "http://127.0.0.1:21114/webclient/ui/"


def docker(*args, check=True):
    return subprocess.run(("docker", *args), check=check, text=True,
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT)


def until(fn, timeout, label):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        value = fn()
        if value:
            return value
        time.sleep(0.25)
    raise RuntimeError("timeout: " + label)


def registered(directory):
    import sqlite3
    for path in directory.glob("*.sqlite*"):
        if path.name.endswith(("-wal", "-shm")):
            continue
        try:
            with sqlite3.connect("file:" + str(path) + "?mode=ro", uri=True) as db:
                if db.execute("SELECT COUNT(*) FROM peer WHERE id=?",
                              ("987654321",)).fetchone()[0]:
                    return True
        except sqlite3.Error:
            pass
    return False


def listening(port):
    result = subprocess.check_output(
        ["ss", "-Hltn", f"( sport = :{port} )"], text=True)
    return bool(result.strip())


def paired():
    def sockets(port):
        return subprocess.check_output(
            ["ss", "-Htn", "state", "established", f"( sport = :{port} )"],
            text=True)
    return bool(re.search(r"172\.31\.97\.10\]?:\d+", sockets(21117))
                and sockets(21119).strip())


def api_ready():
    try:
        with urllib.request.urlopen(URL, timeout=1) as response:
            return response.status == 200 and b"DeskForge" in response.read()
    except OSError:
        return False


def screen(page, expected):
    canvas = page.locator("canvas.remote-canvas__video:visible")
    if canvas.count() != 1:
        return None
    box = canvas.bounding_box()
    if not box or box["width"] < 100 or box["height"] < 100:
        return None
    image = Image.open(io.BytesIO(canvas.screenshot(timeout=5000))).convert("RGB")
    pixels = [(x, y) for y in range(0, image.height, 8)
              for x in range(0, image.width, 8)
              if all(abs(a - b) <= 32 for a, b in zip(image.getpixel((x, y)), expected))]
    count = len(range(0, image.height, 8)) * len(range(0, image.width, 8))
    if len(pixels) < 0.15 * count:
        return None
    # Click an actual matching pixel rather than assuming a fixed window position.
    x, y = pixels[len(pixels) // 2]
    return box["x"] + x, box["y"] + y


def stop(process):
    if process is not None:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()


def run(browser, label):
    docker("rm", "-f", TARGET, check=False)
    directory = Path(tempfile.mkdtemp(prefix="browser-relay-"))
    (directory / "data").mkdir()
    (directory / "runtime").mkdir()
    (directory / "resources").symlink_to(BROWSER / "api/resources", target_is_directory=True)
    evidence = EVIDENCE / label
    evidence.mkdir(parents=True, exist_ok=True)
    processes = []
    password = secrets.token_urlsafe(12)
    logs = []
    page = None
    context = None
    ws_urls = []
    page_errors = []
    try:
        env = dict(os.environ, RUST_LOG="info", ALWAYS_USE_RELAY="Y", MUST_LOGIN="N")
        env.pop("DESKFORGE_NATIVE_STATE_FILE", None)

        def start(name, argv, process_env):
            log = (evidence / (name + ".log")).open("w")
            logs.append(log)
            process = subprocess.Popen(argv, cwd=directory, env=process_env,
                                       stdout=log, stderr=subprocess.STDOUT)
            processes.append(process)

        start("hbbs", ["/tmp/hbbs", "-r", "172.31.97.1:21117", "-k", "-"], env)
        pub = directory / "id_ed25519.pub"
        until(lambda: pub.is_file() and pub.stat().st_size > 0, 30, "HBBS public key")
        key = pub.read_text().strip()
        start("hbbr", ["/tmp/hbbr-" + label, "-k", key], env)
        until(lambda: listening(21117) and listening(21119), 30, "HBBR listeners")
        api_env = dict(env, DESKFORGE_WS_PROXY="1", DESKFORGE_NATIVE_STARTUP="1",
                       RUSTDESK_API_GIN_API_ADDR="127.0.0.1:21114",
                       RUSTDESK_API_GIN_RESOURCES_PATH=str(BROWSER / "api/resources"),
                       RUSTDESK_API_RUSTDESK_ID_SERVER="127.0.0.1:21116",
                       RUSTDESK_API_RUSTDESK_RELAY_SERVER="172.31.97.1:21117",
                       RUSTDESK_API_RUSTDESK_API_SERVER="http://127.0.0.1:21114",
                       RUSTDESK_API_RUSTDESK_KEY_FILE=str(pub),
                       RUSTDESK_API_JWT_KEY=secrets.token_hex(32),
                       RUSTDESK_API_APP_SHOW_SWAGGER="0")
        start("api", ["/tmp/apimain", "-c", str(BROWSER / "api/conf/config.yaml")], api_env)
        def api_started():
            if processes[-1].poll() is not None:
                raise RuntimeError(f"Go API exited with {processes[-1].returncode}; see api.log")
            return api_ready()

        until(api_started, 45, "real Go API and built browser UI")
        docker("run", "-d", "--name", TARGET, "--network", "relay-e2e",
               "--ip", "172.31.97.10", "--shm-size=256m",
               "-e", "TEST_ROLE=target", "-e", "TEST_ID=987654321",
               "-e", "TEST_HOST=172.31.97.1", "-e", "TEST_KEY=" + key,
               "-e", "TEST_PASSWORD=" + password, "stock-rustdesk-e2e")
        until(lambda: docker("exec", TARGET, "bash", "-c",
                             'source /tmp/session.env; xdotool search --onlyvisible --name "Relay E2E target" windowactivate --sync',
                             check=False).returncode == 0, 45, "native desktop")
        until(lambda: registered(directory), 60, "native peer registration")
        context = browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900})
        # Same public server key used by the stock client; no authentication bypass.
        context.add_init_script("localStorage.setItem('lang','en');localStorage.setItem('key',"
                                + json.dumps(key) + ");")
        page = context.new_page()
        page.on("websocket", lambda ws: ws_urls.append(ws.url))
        page.on("pageerror", lambda err: page_errors.append(str(err)))
        page.goto(URL, wait_until="domcontentloaded")
        page.locator(".connect__row input").fill("987654321")
        page.locator(".connect__row button").click()
        prompt = page.locator(".prompt")
        prompt.locator('input[type="password"]').fill(password, timeout=60000)
        prompt.get_by_role("button", name="Confirm", exact=True).click()
        xy = until(lambda: screen(page, (32, 192, 80)), 90, "remote desktop green pixels")
        assert any("/ws/relay" in url for url in ws_urls), ws_urls
        assert paired(), "HBBR must have both TCP and WS connections"
        page.screenshot(path=str(evidence / "desktop.png"))
        page.mouse.click(*xy)
        page.keyboard.press("a")
        until(lambda: docker("exec", TARGET, "test", "-f", "/tmp/remote-input-received",
                             check=False).returncode == 0, 20, "native keyboard event")
        assert docker("exec", TARGET, "cat", "/tmp/remote-input-received").stdout == "a"
        until(lambda: screen(page, (160, 32, 208)), 30, "updated remote pixels")
        assert paired(), "relay disconnected during input"
        assert not page_errors, page_errors
        page.screenshot(path=str(evidence / "updated.png"))
        print(json.dumps({"test": "browser_native_relay", "relay": label, "desktop": "pass",
                          "keyboard": "pass", "updated_pixels": "pass",
                          "mixed_tcp_ws": "pass", "websocket_urls": ws_urls}), flush=True)
    except Exception:
        if page is not None:
            page.screenshot(path=str(evidence / "failure.png"), timeout=5000)
        print(json.dumps({"relay": label, "websocket_urls": ws_urls,
                          "page_errors": page_errors}), flush=True)
        raise
    finally:
        if context is not None:
            context.close()
        (evidence / "target.log").write_text(docker("logs", TARGET, check=False).stdout.replace(password, "[test password]"))
        docker("rm", "-f", TARGET, check=False)
        for process in reversed(processes):
            stop(process)
        for log in logs:
            log.close()
        shutil.rmtree(directory)


if __name__ == "__main__":
    EVIDENCE.mkdir(exist_ok=True)
    docker("network", "create", "--internal", "--subnet", "172.31.97.0/24",
           "--gateway", "172.31.97.1", "relay-e2e")
    failures = []
    try:
        with sync_playwright() as p:
            browser = p.chromium.launch(channel="chrome" if shutil.which("google-chrome") else None)
            try:
                for label in ("base", "head"):
                    try:
                        run(browser, label)
                    except Exception as error:
                        import traceback
                        traceback.print_exc()
                        failures.append((label, repr(error)))
            finally:
                browser.close()
        assert not failures, failures
    finally:
        docker("rm", "-f", TARGET, check=False)
        docker("network", "rm", "relay-e2e", check=False)
