"""Browser acceptance of the actual Vue session UI and canvas renderers.

Synthetic frames and peer metadata, no live peer. Screenshots are comparable
across revisions; timing measurements are not part of this test.
"""
import contextlib
import functools
import http.server
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import threading
import time
import urllib.request

from playwright.sync_api import expect, sync_playwright


class Assets(http.server.SimpleHTTPRequestHandler):
    def do_GET(self):
        if self.path.startswith("/webclient-config/"):
            self.send_response(200)
            self.send_header("Content-Type", "application/javascript")
            self.end_headers()
            return
        if self.path.startswith("/webclient/"):
            self.path = self.path[len("/webclient"):]
        super().do_GET()

    def log_message(self, *_):
        pass


@contextlib.contextmanager
def serve(root):
    handler = functools.partial(Assets, directory=str(root / "api/resources/web"))
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler) as assets:
        threading.Thread(target=assets.serve_forever, daemon=True).start()
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        url = f"http://127.0.0.1:{port}/webclient/ui/"
        env = dict(os.environ, VITE_DEV_API_TARGET=f"http://127.0.0.1:{assets.server_port}")
        process = subprocess.Popen(
            [shutil.which("bun") or "bun", "--bun", "vite", "--host", "127.0.0.1", "--port", str(port), "--strictPort"],
            cwd=root / "web-client-ui", env=env, start_new_session=True,
        )
        try:
            for _ in range(120):
                if process.poll() is not None:
                    raise RuntimeError("Vite terminated")
                try:
                    with urllib.request.urlopen(url, timeout=1):
                        break
                except OSError:
                    time.sleep(.25)
            else:
                raise RuntimeError("Vite did not become ready")
            yield url
        finally:
            import signal
            os.killpg(process.pid, signal.SIGTERM)
            process.wait(timeout=10)
            assets.shutdown()


SETUP = """async ({lang, software}) => {
  const {useSessionStore} = await import('/webclient/ui/src/store/session.ts');
  const {sessionFrameSink: sink} = await import('/webclient/ui/src/session/frame-bus.ts');
  const {putCursor} = await import('/webclient/ui/src/session/cursor-cache.ts');
  const gl = window.YUVCanvas.WebGLFrameSink;
  if (software) gl.isAvailable = () => false;
  else {
    // The headless CI renderer is SwiftShader. Opt in only in this test
    // to exercise the real YUVCanvas shader rather than silently testing WASM twice.
    gl.contextForCanvas = canvas => canvas.getContext('webgl', {preserveDrawingBuffer:true});
    if (!gl.isAvailable()) throw Error('WebGL renderer unavailable in browser fixture');
  }
  const store = useSessionStore();
  store.lang = lang;
  store.setPeerInfo({
    displays: [{x: 100, y: 200, width: 1280, height: 720, name: 'Display 1', cursor_embedded: false}],
    current_display: 0, username: 'operator', hostname: 'fixture', platform: 'Linux'
  });
  store.showQualityMonitor = true;
  store.qualityStatus = {codec:'vp9', decodedFps:60, presentedFps:55, maxDecodeQueueSize:12, droppedFrames:0, videoKbps:4200, delayMs:20, targetKbps:5000};
  putCursor({id:'18446744073709551615', hotx:0, hoty:0, width:8, height:8, colors:new Uint8Array(8*8*4).fill(255)});
  store.settings['show-remote-cursor'] = true;
  store.cursor = {id:'18446744073709551615', x:420, y:380, version:1};
  store.cursorPositionKnown = true;
  store.cursorPositionLocal = false;
  const width = 1280, height = 720;
  const luma = new Uint8Array(width*height);
  for (let y=0; y<height; y++) {
    luma.fill(48, y*width, y*width+width/2);
    luma.fill(192, y*width+width/2, (y+1)*width);
  }
  const plane = (bytes, stride) => ({bytes,stride});
  const chroma = new Uint8Array(width*height/4).fill(128);
  const frame = {
    y:plane(luma,width), u:plane(chroma,width/2), v:plane(chroma.slice(),width/2),
    format:{width,height,chromaWidth:width/2,chromaHeight:height/2,
      cropLeft:0,cropTop:0,cropWidth:width,cropHeight:height,displayWidth:width,displayHeight:height}
  };
  const visible = () => [...document.querySelectorAll('.remote-canvas__video')].filter(c => c.getClientRects().length);
  async function pixels() {
    const canvases = visible();
    if (canvases.length !== 1) return null;
    const c = canvases[0], image = new Image();
    image.src = c.toDataURL();
    await image.decode();
    const sample = document.createElement('canvas');
    sample.width = c.width; sample.height = c.height;
    const ctx = sample.getContext('2d');
    ctx.drawImage(image,0,0);
    const at = x => [...ctx.getImageData(x,Math.floor(c.height/2),1,1).data];
    return {width:c.width,height:c.height,left:at(Math.floor(c.width/4)),right:at(Math.floor(c.width*3/4))};
  }
  window.videoFixture = {sink, store, frame, visible, pixels};
}"""


UI_EXTRA = """() => {
  const store = videoFixture.store;
  store.setPeerInfo({ ...store.peerInfo, version: '1.2.5', resolutions: { resolutions: [
    { width: 1920, height: 1080 }, { width: 1280, height: 720 }, { width: 800, height: 600 } ] } });
  localStorage.setItem('api-server', 'api.internal.example.test:21114/very-long-descriptor/for-layout-check');
  localStorage.setItem('rendezvous-server', 'rendezvous.internal.example.test:21116/very-long-descriptor/for-layout-check');
}"""

SPY_MOUSE = """async () => {
  const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
  window.uiMouseCalls = [];
  const original = remoteSession.inputMouse.bind(remoteSession);
  remoteSession.inputMouse = (...args) => (window.uiMouseCalls.push(args.slice(0, 3)), original(...args));
}"""

DIAGNOSTICS_FIXTURE = """async () => {
  const store = videoFixture.store;
  store.remoteId = '987654321';
  store.handleEvent({ name: 'connection_ready', payload: {
    secure: true, direct: true, route: { transport: 'direct', local: 'host', remote: 'srflx' } } });
  store.setDecodePath('webcodecs:vp9');
  store.setSetting('image-quality', 'best');
  store.setSetting('codec-preference', 'auto');
  store.peerInfo = { ...store.peerInfo, platform: 'Windows', version: '1.5.5',
    encoding: { h264: true, h265: false, vp8: true, av1: true,
      i444: { vp8: true, vp9: true, av1: false, h264: false, h265: false } } };
  const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
  window.profileCalls = [];
  remoteSession.getImageQuality = () => store.settings['image-quality'] || 'balanced';
  remoteSession.setImageQuality = (value) => {
    window.profileCalls.push(value);
    store.setSetting('image-quality', value);
  };
}"""


def require(check, condition, detail=None):
    if check:
        assert condition, detail


def install_session(page, lang, software, root):
    for attempt in range(2):
        try:
            if not page.evaluate("() => !!window.YUVCanvas"):
                page.add_script_tag(path=str(root / "api/resources/web/yuv-canvas-1.2.6.js"))
            page.evaluate(SETUP, {"lang": lang, "software": software})
            return
        except Exception as error:
            if attempt or "Execution context was destroyed" not in str(error):
                raise
            page.wait_for_timeout(1000)


def ui_session(browser, url, root, lang, viewport, scheme):
    context = browser.new_context(viewport=viewport, color_scheme=scheme, locale=lang)
    page, errors = context.new_page(), []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.goto(url, wait_until="networkidle")
    expect(page.locator(".app")).to_be_visible(timeout=30000)
    page.wait_for_timeout(300)
    install_session(page, lang, False, root)
    expect(page.locator(".session-screen")).to_be_visible()
    page.evaluate(UI_EXTRA)
    for _ in range(80):
        page.evaluate("() => videoFixture.sink.draw(videoFixture.frame)")
        page.wait_for_timeout(50)
        if page.evaluate("() => videoFixture.store.captureReady"): break
    else:
        raise AssertionError("UI fixture never became capture ready")
    return context, page, errors


def icon_markup(locator):
    return locator.evaluate("el => [...el.querySelectorAll('svg path')].map(p => p.getAttribute('d')).join('|')")


def top_edge_pointer(page, width, height, check):
    page.evaluate(SPY_MOUSE)
    hit = page.evaluate("""() => { const el = document.elementFromPoint(innerWidth / 2, 2);
      return { inToolbar: !!el?.closest('.toolbar'), tag: el?.tagName, cls: el?.className }; }""")
    page.mouse.move(width // 2, height // 2)
    page.mouse.move(width // 2, 1)
    page.wait_for_timeout(50)
    moved = page.evaluate("""() => { const store = videoFixture.store, calls = window.uiMouseCalls;
      return { remoteY: store.remoteY, cursorY: store.cursor.y, last: calls[calls.length - 1] }; }""")
    before = page.evaluate("() => window.uiMouseCalls.length")
    page.mouse.click(width // 2, 2)
    page.wait_for_timeout(50)
    clicked = page.evaluate("count => window.uiMouseCalls.slice(count)", before)
    masks = [call[0] for call in clicked]
    require(check, not hit["inToolbar"], hit)
    require(check, moved["cursorY"] == moved["remoteY"], moved)
    require(check, moved["last"] and moved["last"][0] == 0 and moved["last"][2] == moved["remoteY"], moved)
    require(check, 9 in masks and 10 in masks and all(call[2] == moved["remoteY"] for call in clicked), clicked)
    return hit, moved, clicked


def bottom_geometry(page):
    return page.evaluate("""() => {
      const box = sel => { const el = document.querySelector(sel); if (!el) return null;
        const b = el.getBoundingClientRect();
        return { x: b.x, y: b.y, width: b.width, height: b.height, right: b.right, bottom: b.bottom }; };
      const hint = box('.session-shell__escape-hint') || box('.session-shell__hint'), monitor = box('.quality-monitor');
      const overlap = !!(hint && monitor) && !(hint.right <= monitor.x || monitor.right <= hint.x ||
        hint.bottom <= monitor.y || monitor.bottom <= hint.y);
      const inside = b => !!b && b.x >= 0 && b.y >= 0 && b.right <= innerWidth + 0.5 && b.bottom <= innerHeight + 0.5;
      return { hint, monitor, overlap, inside: inside(hint) && inside(monitor) };
    }""")


def open_settings(page):
    page.locator('.toolbar button[aria-label="Settings"]').click()
    drawer = page.locator(".el-drawer").filter(has_text="Session settings")
    expect(drawer).to_be_visible(timeout=3000)
    page.wait_for_timeout(350)
    return drawer


def close_settings(page):
    page.locator(".el-drawer__close-btn:visible").click()
    expect(page.locator(".el-drawer").filter(has_text="Session settings")).to_be_hidden(timeout=3000)


def recording_geometry(page):
    return page.evaluate("""() => {
      const box = el => { if (!el) return null; const b = el.getBoundingClientRect();
        return { x: b.x, y: b.y, width: b.width, height: b.height, right: b.right, bottom: b.bottom }; };
      const statusEl = document.querySelector('.session-shell__recording');
      const monitorEl = document.querySelector('.quality-monitor');
      const hintEl = document.querySelector('.session-shell__escape-hint') || document.querySelector('.session-shell__hint');
      const overlap = (a, b) => !!(a && b) && !(a.right <= b.x || b.right <= a.x || a.bottom <= b.y || b.bottom <= a.y);
      const status = box(statusEl), monitor = box(monitorEl), hint = box(hintEl);
      const inside = b => !!b && b.x >= 0 && b.y >= 0 && b.right <= innerWidth + 0.5 && b.bottom <= innerHeight + 0.5;
      const center = status ? [status.x + status.width / 2, status.y + status.height / 2] : null;
      const hit = center ? document.elementFromPoint(center[0], center[1]) : null;
      return { status, monitor, hint,
        overlapMonitor: overlap(status, monitor), overlapHint: overlap(status, hint),
        inside: inside(status), pointerEvents: statusEl ? getComputedStyle(statusEl).pointerEvents : null,
        hitClass: hit ? String(hit.className || hit.tagName) : null };
    }""")


def drawer_state(page, button_label):
    return page.evaluate("""buttonLabel => {
      const drawer = [...document.querySelectorAll('.el-drawer')].find(d => d.getClientRects().length);
      if (!drawer) return null;
      const rows = [...drawer.querySelectorAll('.settings__row')];
      const row = rows.find(r => r.querySelector('button')?.textContent.trim() === buttonLabel);
      const info = label => {
        const r = rows.find(item => item.querySelector('.settings__label')?.textContent.trim() === label);
        if (!r) return null;
        const value = r.querySelector('.settings__value'), vb = value.getBoundingClientRect(), rb = r.getBoundingClientRect();
        return { text: value.textContent.trim(), whiteSpace: getComputedStyle(value).whiteSpace,
          fits: value.scrollWidth <= value.clientWidth + 1 && vb.right <= rb.right + 0.5 };
      };
      const value = row?.querySelector('.settings__value');
      return { match: row ? { label: row.querySelector('.settings__label')?.textContent.trim() ?? null,
        value: value?.textContent.trim() ?? null, buttons: row.querySelectorAll('button').length } : null,
        info: ['API server', 'Rendezvous server'].map(info) };
    }""", button_label)


def exercise_ui(browser, url, root, output, revision):
    check = revision == "head"
    # Desktop English light: pointer edge, toolbar controls, state icons, settings, theme listener.
    context, page, errors = ui_session(browser, url, root, "en", {"width": 1280, "height": 800}, "light")
    try:
        require(check, not page.evaluate("() => document.documentElement.classList.contains('dark')"))
        require(check, page.locator(".toolbar").get_attribute("role") == "group")
        require(check, page.locator('[role="toolbar"]').count() == 0)
        page.screenshot(path=str(output / "ui-1280x800-en-light-session.png"))
        top_edge_pointer(page, 1280, 800, check)
        mute = page.locator('.toolbar button[aria-label="Mute audio playback"]')
        mute.hover()
        expect(page.locator(".el-popper:visible").filter(has_text="Mute audio playback").first).to_be_visible(timeout=3000)
        mute.click()
        mute_off = page.locator('.toolbar button[aria-label="Unmute audio playback"]')
        expect(mute_off).to_have_attribute("aria-pressed", "true")
        mute_off.click()
        expect(page.locator('.toolbar button[aria-label="Mute audio playback"]')).to_have_attribute("aria-pressed", "false")
        page.locator('.toolbar .toolbar__select:not(.toolbar__select--display)').click()
        expect(page.locator(".el-select__popper:visible")).to_be_visible(timeout=3000)
        page.keyboard.press("Escape")
        expect(page.locator(".el-select__popper:visible")).to_have_count(0)
        block = page.locator('.toolbar button[aria-label="Block remote input"]')
        block_icon = icon_markup(block)
        block.click()
        blocked = page.locator('.toolbar button[aria-label="Unblock remote input"]')
        expect(blocked).to_have_attribute("aria-pressed", "true")
        require(check, icon_markup(blocked) != block_icon and "el-button--danger" in (blocked.get_attribute("class") or ""))
        page.evaluate("() => videoFixture.store.setDisplayMode('actual')")
        pan = page.locator('.toolbar button[aria-label="Navigate locally"]')
        expect(pan).to_be_visible()
        pan_icon = icon_markup(pan)
        pan.click()
        expect(pan).to_have_attribute("aria-pressed", "true")
        require(check, icon_markup(pan) != pan_icon and "el-button--primary" in (pan.get_attribute("class") or ""))
        fullscreen = page.locator('.toolbar button[aria-label="Fullscreen"]')
        fullscreen_icon = icon_markup(fullscreen)
        fullscreen.click()
        exit_fullscreen = page.locator('.toolbar button[aria-label="Exit fullscreen"]')
        expect(exit_fullscreen).to_be_visible(timeout=3000)
        expect(exit_fullscreen).to_have_attribute("aria-pressed", "true")
        require(check, icon_markup(exit_fullscreen) != fullscreen_icon and
                "el-button--primary" in (exit_fullscreen.get_attribute("class") or ""))
        page.screenshot(path=str(output / "ui-1280x800-en-light-toolbar-active.png"))
        exit_fullscreen.click()
        expect(page.locator('.toolbar button[aria-label="Fullscreen"]')).to_be_visible(timeout=3000)
        page.locator('.toolbar button[aria-label="Navigate locally"]').click()
        expect(page.locator('.toolbar button[aria-label="Navigate locally"]')).to_have_attribute("aria-pressed", "false")
        page.locator('.toolbar button[aria-label="Unblock remote input"]').click()
        expect(page.locator('.toolbar button[aria-label="Block remote input"]')).to_have_attribute("aria-pressed", "false")
        page.evaluate("() => videoFixture.store.setDisplayMode('fit')")
        page.locator('.toolbar button[aria-label="Settings"]').click()
        drawer = page.locator(".el-drawer").filter(has_text="Session settings")
        expect(drawer).to_be_visible(timeout=3000)
        page.wait_for_timeout(350)
        state = drawer_state(page, "Match viewer")
        require(check, state["match"] == {"label": "Fit to window", "value": "1280×720", "buttons": 1}, state)
        expected = ["api.internal.example.test:21114/very-long-descriptor/for-layout-check",
                    "rendezvous.internal.example.test:21116/very-long-descriptor/for-layout-check"]
        require(check, all(row and row["text"] == want and row["fits"] and row["whiteSpace"] != "nowrap"
                           for row, want in zip(state["info"], expected)), state["info"])
        page.screenshot(path=str(output / "ui-1280x800-en-light-settings.png"))
        page.evaluate("""() => { const d = [...document.querySelectorAll('.el-drawer')].find(x => x.getClientRects().length);
          const body = d?.querySelector('.el-drawer__body'); if (body) body.scrollTop = body.scrollHeight; }""")
        page.wait_for_timeout(150)
        page.screenshot(path=str(output / "ui-1280x800-en-light-session-info.png"))
        page.locator(".el-drawer__close-btn:visible").click()
        expect(drawer).to_be_hidden(timeout=3000)
        page.emulate_media(color_scheme="dark")
        page.wait_for_timeout(150)
        require(check, page.evaluate("() => document.documentElement.classList.contains('dark')"))
        page.emulate_media(color_scheme="light")
        page.wait_for_timeout(150)
        require(check, page.evaluate("() => !document.documentElement.classList.contains('dark')"))
        assert not errors, errors
        print(f"PASS UI {revision} en 1280x800 light", flush=True)
    finally:
        context.close()

    # Narrow Russian light: hint/monitor stack, top edge, mobile overflow, localized settings.
    context, page, errors = ui_session(browser, url, root, "ru", {"width": 360, "height": 740}, "light")
    try:
        narrow = bottom_geometry(page)
        require(check, narrow["hint"] and narrow["monitor"] and narrow["inside"] and not narrow["overlap"], narrow)
        page.screenshot(path=str(output / "ui-360x740-ru-light-session.png"))
        top_edge_pointer(page, 360, 740, check)
        page.evaluate("() => document.activeElement?.blur()")
        expect(page.locator(".session-shell__hint")).to_be_visible(timeout=3000)
        hint_geometry = bottom_geometry(page)
        require(check, hint_geometry["hint"] and not hint_geometry["overlap"] and hint_geometry["inside"], hint_geometry)
        page.screenshot(path=str(output / "ui-360x740-ru-light-capture-hint.png"))
        page.locator(".session-shell__hint").click()
        expect(page.locator(".session-screen")).to_be_focused()
        page.locator(".toolbar__more").click()
        expect(page.locator("#toolbar-secondary")).to_be_visible()
        page.screenshot(path=str(output / "ui-360x740-ru-light-more.png"))
        page.locator('#toolbar-secondary button[aria-label="Настройки"]').click()
        drawer = page.locator(".el-drawer").filter(has_text="Настройки сеанса")
        expect(drawer).to_be_visible(timeout=3000)
        page.wait_for_timeout(350)
        state = drawer_state(page, "Под размер окна")
        require(check, state["match"] == {"label": "По размеру окна", "value": "800×600", "buttons": 1}, state)
        require(check, drawer.locator("h3", has_text="Диагностика").count() == 1)
        page.locator(".el-drawer__close-btn:visible").click()
        expect(drawer).to_be_hidden(timeout=3000)
        assert not errors, errors
        print(f"PASS UI {revision} ru 360x740 light: {json.dumps(narrow)}", flush=True)
    finally:
        context.close()

    # Chinese dark: initial theme and live listener, localized Match viewer label.
    context, page, errors = ui_session(browser, url, root, "zh", {"width": 1280, "height": 800}, "dark")
    try:
        require(check, page.evaluate("() => document.documentElement.classList.contains('dark')"))
        page.locator('.toolbar button[aria-label="设置"]').click()
        drawer = page.locator(".el-drawer").filter(has_text="会话设置")
        expect(drawer).to_be_visible(timeout=3000)
        page.wait_for_timeout(350)
        state = drawer_state(page, "匹配窗口")
        require(check, state["match"] == {"label": "适应窗口", "value": "1280×720", "buttons": 1}, state)
        require(check, drawer.locator("h3", has_text="诊断").count() == 1)
        page.screenshot(path=str(output / "ui-1280x800-zh-dark-settings.png"))
        page.emulate_media(color_scheme="light")
        page.wait_for_timeout(150)
        require(check, page.evaluate("() => !document.documentElement.classList.contains('dark')"))
        page.emulate_media(color_scheme="dark")
        page.wait_for_timeout(150)
        require(check, page.evaluate("() => document.documentElement.classList.contains('dark')"))
        page.locator(".el-drawer__close-btn:visible").click()
        expect(drawer).to_be_hidden(timeout=3000)
        assert not errors, errors
        print(f"PASS UI {revision} zh 1280x800 dark", flush=True)
    finally:
        context.close()


def exercise_diagnostics(browser, url, root, output):
    # Session report: start from Settings, view the countdown outside the drawer,
    # stop early and check the downloaded JSON plus Download last.
    context, page, errors = ui_session(browser, url, root, "en", {"width": 1280, "height": 800}, "light")
    try:
        page.evaluate(DIAGNOSTICS_FIXTURE)
        drawer = open_settings(page)
        expect(drawer.locator("h3", has_text="Diagnostics")).to_be_visible()
        expect(drawer).to_contain_text("The JSON report is generated locally in this browser and contains no passwords or tokens.")
        download_last = drawer.get_by_role("button", name="Download last")
        expect(download_last).to_be_disabled()
        record = drawer.get_by_role("button", name="Record 60 s")
        record.click()
        expect(drawer.get_by_role("button", name="Stop & download")).to_be_visible(timeout=3000)
        expect(record).to_be_disabled()
        page.wait_for_timeout(1200)
        close_settings(page)
        status = page.locator(".session-shell__recording")
        expect(status).to_be_visible(timeout=3000)
        status_text = status.inner_text()
        assert "Recording session" in status_text and "s left" in status_text, status_text
        geometry = recording_geometry(page)
        require(True, geometry["status"] and geometry["inside"] and not geometry["overlapMonitor"]
                and not geometry["overlapHint"] and geometry["pointerEvents"] == "none"
                and "session-shell__recording" not in (geometry["hitClass"] or ""), geometry)
        page.screenshot(path=str(output / "ui-1280x800-en-light-diagnostics-recording.png"))

        drawer = open_settings(page)
        with page.expect_download() as download_info:
            drawer.get_by_role("button", name="Stop & download").click()
        download = download_info.value
        assert download.suggested_filename.startswith("deskforge-diagnostics-session-")
        assert download.suggested_filename.endswith(".json")
        session_path = output / "diagnostics-session.json"
        download.save_as(str(session_path))
        raw = session_path.read_text(encoding="utf-8")
        report = json.loads(raw)
        assert report["schema"] == "deskforge.webclient.diagnostics" and report["version"] == 1, report
        assert report["mode"] == "session" and report["stopReason"] == "stopped", report
        assert report["durationMs"] >= 1000, report
        assert report["startedAt"].endswith("Z") and report["endedAt"].endswith("Z")
        env = report["environment"]
        assert isinstance(env["userAgent"], str) and env["userAgent"]
        assert env["platform"] and env["language"] and env["timezone"]
        assert env["viewport"]["width"] > 0 and env["viewport"]["height"] > 0
        assert env["screen"]["width"] > 0 and env["screen"]["height"] > 0
        assert env["devicePixelRatio"] > 0 and isinstance(env["secureContext"], bool)
        assert isinstance(env["webCodecsAvailable"], bool)
        session = report["session"]
        assert session["peer"]["version"] == "1.5.5" and session["peer"]["platform"] == "Windows"
        assert session["peer"]["encoding"]["h264"] is True and session["peer"]["encoding"]["h265"] is False
        assert session["peer"]["encoding"]["vp8"] is True and session["peer"]["encoding"]["av1"] is True
        assert session["connection"]["secure"] is True and session["connection"]["direct"] is True
        assert session["connection"]["route"] == {"transport": "direct", "local": "host", "remote": "srflx"}
        assert session["decodePath"] == "webcodecs:vp9"
        assert session["imageQuality"] == "best" and session["codecPreference"] == "auto"
        assert session["displayMode"] == "fit"
        assert session["remote"]["width"] == 1280 and session["remote"]["height"] == 720
        assert session["viewer"]["width"] > 0 and session["viewer"]["height"] > 0
        assert session["availableCodecs"]
        assert report["samples"]
        sample = report["samples"][0]
        assert sample["tMs"] >= 0 and sample["at"].endswith("Z")
        assert sample["codec"] == "vp9" and sample["decodedFps"] == 60 and sample["presentedFps"] == 55
        assert sample["videoKbps"] == 4200 and sample["delayMs"] == 20 and sample["targetKbps"] == 5000
        assert sample["maxDecodeQueueSize"] == 12 and sample["droppedFrames"] == 0
        assert sample["imageQuality"] == "best" and sample["codecPreference"] == "auto"
        assert sample["displayMode"] == "fit"
        assert sample["remote"] == {"x": 100, "y": 200, "width": 1280, "height": 720}
        assert sample["viewer"]["width"] > 0 and sample["viewer"]["height"] > 0
        assert sample["captureReady"] is True and sample["visibilityState"] == "visible"
        assert isinstance(sample["focused"], bool)
        assert sample["route"] == {"transport": "direct", "local": "host", "remote": "srflx"}
        assert sample["secure"] is True and sample["direct"] is True
        assert sample["decodePath"] == "webcodecs:vp9"
        assert sample["msgbox"] is None and sample["transportStats"] is None
        assert report["events"][0]["type"] == "start" and report["events"][-1]["type"] == "stop"
        assert report["events"][-1]["reason"] == "stopped"
        for forbidden in ["operator", "fixture", "987654321", "api.internal.example.test",
                          "rendezvous.internal.example.test", "password", "access_token",
                          "os-password", "hostname", "username"]:
            assert forbidden not in raw, forbidden

        expect(drawer.get_by_role("button", name="Download last")).to_be_enabled()
        with page.expect_download() as last_info:
            drawer.get_by_role("button", name="Download last").click()
        last_path = output / "diagnostics-session-last.json"
        last_info.value.save_as(str(last_path))
        assert json.loads(last_path.read_text(encoding="utf-8")) == report
        assert not errors, errors
        print("PASS UI diagnostics session report", flush=True)
    finally:
        context.close()

    # Profile sweep: starts on low, shows outside status, stops early and restores
    # the original profile before downloading.
    context, page, errors = ui_session(browser, url, root, "en", {"width": 1280, "height": 800}, "light")
    try:
        page.evaluate(DIAGNOSTICS_FIXTURE)
        assert page.evaluate("() => videoFixture.store.settings['image-quality']") == "best"
        drawer = open_settings(page)
        drawer.get_by_role("button", name="Test quality profiles").click()
        expect(drawer.get_by_role("button", name="Stop & download")).to_be_visible(timeout=3000)
        page.wait_for_timeout(100)
        assert page.evaluate("() => videoFixture.store.settings['image-quality']") == "low"
        assert page.evaluate("() => window.profileCalls[0]") == "low"
        close_settings(page)
        status = page.locator(".session-shell__recording")
        expect(status).to_be_visible(timeout=3000)
        status_text = status.inner_text()
        assert "Testing Economy" in status_text and "s left" in status_text, status_text
        geometry = recording_geometry(page)
        require(True, geometry["status"] and geometry["inside"] and not geometry["overlapMonitor"]
                and not geometry["overlapHint"] and geometry["pointerEvents"] == "none", geometry)
        drawer = open_settings(page)
        with page.expect_download() as download_info:
            drawer.get_by_role("button", name="Stop & download").click()
        download = download_info.value
        assert download.suggested_filename.startswith("deskforge-diagnostics-profile-sweep-")
        sweep_path = output / "diagnostics-profile-sweep.json"
        download.save_as(str(sweep_path))
        report = json.loads(sweep_path.read_text(encoding="utf-8"))
        assert report["mode"] == "profile-sweep" and report["stopReason"] == "stopped", report
        assert report["session"]["imageQuality"] == "best"
        assert report["samples"][0]["imageQuality"] == "low"
        profile_events = [event for event in report["events"]
                          if event["type"] in ("profile-change", "profile-restore")]
        assert profile_events[0]["type"] == "profile-change" and profile_events[0]["profile"] == "low"
        assert profile_events[-1]["type"] == "profile-restore" and profile_events[-1]["profile"] == "best"
        assert report["events"][-1]["type"] == "stop"
        assert page.evaluate("() => videoFixture.store.settings['image-quality']") == "best"
        calls = page.evaluate("() => window.profileCalls")
        assert calls[0] == "low" and calls[-1] == "best", calls
        assert not errors, errors
        print("PASS UI diagnostics profile sweep", flush=True)
    finally:
        context.close()


def exercise(browser, url, root, output, revision, lang, viewport, software):
    context = browser.new_context(viewport=viewport, color_scheme="dark", locale=lang)
    page = context.new_page()
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    try:
        page.goto(url, wait_until="networkidle")
        expect(page.locator(".app")).to_be_visible(timeout=30000)
        page.wait_for_timeout(300)
        # Vite's non-root development base can rewrite static script URLs.
        # Load the exact shipped YUVCanvas asset explicitly in the fixture.
        install_session(page, lang, software, root)
        expect(page.locator(".session-screen")).to_be_visible()
        canvas = page.locator(".remote-canvas__video:visible")
        expect(canvas).to_have_count(1)
        # Software fallback may drop early frames while WASM loads.
        for _ in range(80):
            page.evaluate("() => videoFixture.sink.draw(videoFixture.frame)")
            page.wait_for_timeout(50)
            pixel = page.evaluate("() => videoFixture.pixels()")
            if pixel and pixel["width"] == 1280 and pixel["right"][0] > 140:
                break
        else:
            raise AssertionError(f"YUV frame never appeared: {pixel}, errors={errors}")
        assert pixel["height"] == 720 and pixel["right"][0] - pixel["left"][0] > 100, pixel
        expect(page.locator(".remote-canvas__cursor")).to_be_visible()
        expect(page.locator(".quality-monitor")).to_be_visible()
        box, host = canvas.bounding_box(), page.locator(".remote-canvas").bounding_box()
        assert abs(box["width"] / box["height"] - 16/9) < 0.01
        assert abs(box["x"] + box["width"]/2 - host["x"] - host["width"]/2) < 1
        assert abs(box["y"] + box["height"]/2 - host["y"] - host["height"]/2) < 1
        assert page.evaluate("() => videoFixture.store.canSendDesktopInput")
        assert canvas.evaluate("c => !!c.getContext('webgl')") == (not software)
        label = f"{lang}-{viewport['width']}x{viewport['height']}-{'wasm' if software else 'webgl'}"
        page.screenshot(path=str(output / (label + ".png")))
        if revision == "head":
            # Use real VideoFrame/ImageBitmap canvas drawing, including a
            # coded crop, display rescaling, actual PNG capture, and switching
            # back to the existing YUV renderer.
            result = page.evaluate("""async () => {
              const {sink, pixels} = videoFixture;
              const c = document.createElement('canvas');
              c.width = 3840; c.height = 2160;
              const ctx = c.getContext('2d');
              ctx.fillStyle = '#ff00ff'; ctx.fillRect(0,0,c.width,c.height);
              ctx.fillStyle = '#303030'; ctx.fillRect(640,360,1280,1440);
              ctx.fillStyle = '#c0c0c0'; ctx.fillRect(1920,360,1280,1440);
              const f = new VideoFrame(c, {timestamp:0, visibleRect:{x:640,y:360,width:2560,height:1440},
                displayWidth:1280, displayHeight:720});
              const settle = () => new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));
              try {
                if (!sink.drawNativeFrame(f)) throw Error('native draw failed');
                await settle();
                const native = await pixels();
                const bitmap = await createImageBitmap(f, {resizeWidth:1280,resizeHeight:720});
                try { if (!sink.drawNativeFrame(bitmap)) throw Error('bitmap draw failed'); }
                finally { bitmap.close(); }
                await settle();
                return [native, await pixels()];
              } finally { f.close(); }
            }""")
            for sample in result:
                assert sample["width"] == 1280 and sample["height"] == 720, sample
                assert all(abs(v - 48) < 5 for v in sample["left"][:3]), sample
                assert all(abs(v - 192) < 5 for v in sample["right"][:3]), sample
            expect(page.locator(".remote-canvas__video:visible")).to_have_count(1)
            expect(page.locator(".remote-canvas__cursor")).to_be_visible()
            page.screenshot(path=str(output / (label + "-native.png")))
            page.evaluate("() => {videoFixture.sink.reset(); videoFixture.sink.draw(videoFixture.frame)}")
            for _ in range(80):
                page.wait_for_timeout(50)
                page.evaluate("() => videoFixture.sink.draw(videoFixture.frame)")
                after = page.evaluate("() => videoFixture.pixels()")
                if after and abs(after["left"][0] - pixel["left"][0]) < 3 and abs(after["right"][0] - pixel["right"][0]) < 3:
                    break
            else:
                raise AssertionError(f"YUV rendering did not recover: {after}")
            assert canvas.evaluate("c => !!c.getContext('webgl')") == (not software)
        assert not errors, errors
        print(f"PASS {revision} {label}: {json.dumps(pixel)}", flush=True)
    finally:
        context.close()


if __name__ == "__main__":
    root, output, revision = Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3]
    output.mkdir(parents=True, exist_ok=True)
    with serve(root) as url, sync_playwright() as p:
        browser = p.chromium.launch(channel=os.getenv("DESKFORGE_TEST_BROWSER_CHANNEL") or None,
            args=["--use-gl=angle", "--use-angle=swiftshader", "--enable-unsafe-swiftshader"])
        try:
            exercise(browser,url,root,output,revision,"en",{"width":1280,"height":800},False)
            exercise(browser,url,root,output,revision,"ru",{"width":1920,"height":1080},True)
            exercise_ui(browser,url,root,output,revision)
            if revision == "head":
                exercise_diagnostics(browser,url,root,output)
        finally:
            browser.close()
