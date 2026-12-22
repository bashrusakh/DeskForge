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
        finally:
            browser.close()
