"""Browser acceptance of the actual Vue session UI and canvas renderers.

Synthetic frames and peer metadata, no live peer. Screenshots are comparable
across revisions; timing measurements are not part of this test.
"""
import contextlib
import functools
import http.server
import json
import math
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
  store.qualityStatus = {codec:'vp9', decodedFps:60, presentedFps:55, maxDecodeQueueSize:12, droppedFrames:0, videoKbps:4200, delayMs:20, targetKbps:5000,
    workerCoalescedFrames:3, mainCoalescedFrames:2, drawAvgMs:1.25, drawMaxMs:4.5,
    rafWaitAvgMs:8, rafWaitMaxMs:16, presentationPath:'webcodecs:raster', presentationSurface:'2d',
    canvasWidth:1280, canvasHeight:720,
    inputToPresentAvgMs:12.5, inputToPresentMaxMs:40, inputToPresentSamples:4,
    frameGapAvgMs:16.7, frameGapMaxMs:33, unexpectedQualityExtra:'Zq'};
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
  window.uiMouseCalls = [];
  if (window.__uiMouseSpy) return;
  const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
  const original = remoteSession.inputMouse.bind(remoteSession);
  remoteSession.inputMouse = (...args) => (window.uiMouseCalls.push(args.slice(0, 4)), original(...args));
  window.__uiMouseSpy = true;
}"""

POINTER_HELPERS = """async () => {
  const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
  const { mapPointer } = await import('/webclient/ui/src/session/pointer.ts');
  const store = videoFixture.store;
  const canvas = [...document.querySelectorAll('.remote-canvas__video')].find(c => c.getClientRects().length);
  const map = (clientX, clientY) => mapPointer(
    clientX, clientY, canvas.getBoundingClientRect(),
    { width: store.remoteWidth, height: store.remoteHeight },
    { x: store.remoteX, y: store.remoteY });
  const fire = (type, clientX, clientY, init = {}) => canvas.dispatchEvent(
    type === 'wheel'
      ? new WheelEvent(type, { bubbles: true, cancelable: true, clientX, clientY, ...init })
      : new PointerEvent(type, { bubbles: true, cancelable: true, pointerId: 7,
          pointerType: 'mouse', isPrimary: true, clientX, clientY, ...init }));
  const waitFrame = () => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  window.pointerTest = {
    store, map, fire, waitFrame,
    hover: (x, y, init = {}) => fire('pointermove', x, y, { buttons: 0, ...init }),
    close: () => remoteSession.close(),
  };
}"""

SPY_KEYS = """async () => {
  window.uiKeyCalls = [];
  if (window.__uiKeySpy) return;
  const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
  const original = remoteSession.inputKey.bind(remoteSession);
  remoteSession.inputKey = (...args) => (window.uiKeyCalls.push(args.slice(0, 2)), original(...args));
  window.__uiKeySpy = true;
}"""

DIAGNOSTICS_FIXTURE = """async () => {
  const store = videoFixture.store;
  store.remoteId = 'Zq';
  store.handleEvent({ name: 'connection_ready', payload: {
    secure: true, direct: true, route: { transport: 'direct', local: 'host', remote: 'srflx' } } });
  store.setDecodePath('webcodecs:vp9');
  store.setSetting('image-quality', 'best');
  store.setSetting('codec-preference', 'auto');
  store.peerInfo = { ...store.peerInfo, username: 'Xk', hostname: 'Wp', platform: 'Windows', version: '1.5.5',
    encoding: { h264: true, h265: false, vp8: true, av1: true,
      i444: { vp8: true, vp9: true, av1: false, h264: false, h265: false } } };
  const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
  window.profileCalls = [];
  window.liveProfile = 'best';
  window.persistedProfile = 'best';
  window.persistedPeers = { Zq: { 'image-quality': 'best' } };
  localStorage.setItem('peers', JSON.stringify(window.persistedPeers));
  window.peersBefore = localStorage.getItem('peers');
  remoteSession.getImageQuality = () => window.liveProfile;
  remoteSession.setImageQuality = (value, persist = true) => {
    window.profileCalls.push([value, persist]);
    if (persist) {
      window.persistedProfile = value;
      window.persistedPeers.Zq['image-quality'] = value;
      localStorage.setItem('peers', JSON.stringify(window.persistedPeers));
    }
    window.liveProfile = value;
    store.setSetting('image-quality', value);
  };
  window.hostileNotice = {
    id: 1, type: 'error', hasRetry: true,
    title: 'Zq Xk Wp 203.0.113.9 ::1',
    text: 'Peer notice 2001:db8::1 fe80::1 Zq Xk Wp free-form text',
  };
}"""


REAL_RTC_STATS = """async (root) => {
  const { extractTransportStats } = await import(
    `/webclient/ui/@fs${root}/api/resources/web/js/src/transport-stats.ts`);
  const left = new RTCPeerConnection({ iceServers: [] });
  const right = new RTCPeerConnection({ iceServers: [] });
  const gathered = pc => pc.iceGatheringState === 'complete' ? Promise.resolve() :
    new Promise((resolve, reject) => {
      const timeout = setTimeout(() => reject(new Error('ICE gathering timed out')), 5000);
      pc.addEventListener('icegatheringstatechange', () => {
        if (pc.iceGatheringState === 'complete') { clearTimeout(timeout); resolve(); }
      });
    });
  try {
    const channel = left.createDataChannel('diagnostics-proof');
    const opened = new Promise((resolve, reject) => {
      channel.addEventListener('open', resolve, { once: true });
      setTimeout(() => reject(new Error('data channel did not open')), 5000);
    });
    const arrived = new Promise((resolve, reject) => {
      right.addEventListener('datachannel', event => resolve(event.channel), { once: true });
      setTimeout(() => reject(new Error('data channel did not arrive')), 5000);
    });
    await left.setLocalDescription(await left.createOffer());
    await gathered(left);
    await right.setRemoteDescription(left.localDescription);
    await right.setLocalDescription(await right.createAnswer());
    await gathered(right);
    await left.setRemoteDescription(right.localDescription);
    await Promise.all([opened, arrived]);
    let stats = null;
    for (let attempt = 0; attempt < 50 && !stats; attempt++) {
      const extracted = extractTransportStats(await left.getStats());
      if (extracted && extracted.candidatePair && extracted.transport) stats = extracted;
      else await new Promise(resolve => setTimeout(resolve, 100));
    }
    if (!stats) throw new Error('real RTCPeerConnection.getStats() produced no transport snapshot');
    return stats;
  } finally {
    left.close();
    right.close();
  }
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


def initialize_session(page, lang, software, root):
    install_session(page, lang, software, root)
    expect(page.locator(".session-screen")).to_be_visible()
    page.evaluate(UI_EXTRA)
    for _ in range(80):
        page.evaluate("() => videoFixture.sink.draw(videoFixture.frame)")
        page.wait_for_timeout(50)
        if page.evaluate("() => videoFixture.store.captureReady"):
            return
    raise AssertionError("UI fixture never became capture ready")


def ui_session(browser, url, root, lang, viewport, scheme):
    context = browser.new_context(viewport=viewport, color_scheme=scheme, locale=lang)
    page, errors = context.new_page(), []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.goto(url, wait_until="networkidle")
    expect(page.locator(".app")).to_be_visible(timeout=30000)
    page.wait_for_timeout(300)
    initialize_session(page, lang, False, root)
    return context, page, errors


def fresh_session(browser, url, root, viewport, lang="en", scheme="light", **kwargs):
    context = browser.new_context(viewport=viewport, color_scheme=scheme, locale=lang, **kwargs)
    page, errors = context.new_page(), []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.goto(url, wait_until="networkidle")
    expect(page.locator(".app")).to_be_visible(timeout=30000)
    page.wait_for_timeout(300)
    initialize_session(page, lang, False, root)
    return context, page, errors


def reload_session(page, lang, root):
    page.reload(wait_until="networkidle")
    expect(page.locator(".app")).to_be_visible(timeout=30000)
    page.wait_for_timeout(300)
    initialize_session(page, lang, False, root)


def toolbar_metrics(page):
    return page.evaluate("""() => {
      const box = el => {
        if (!el) return null;
        const b = el.getBoundingClientRect();
        return {x: b.x, y: b.y, width: b.width, height: b.height,
          right: b.right, bottom: b.bottom, cx: b.x + b.width / 2, cy: b.y + b.height / 2};
      };
      const styleInfo = el => {
        if (!el) return null;
        const s = getComputedStyle(el);
        return {pointerEvents: s.pointerEvents, opacity: Number(s.opacity),
          visibility: s.visibility, transform: s.transform, flexWrap: s.flexWrap,
          borderRadius: {
            topLeft: parseFloat(s.borderTopLeftRadius),
            topRight: parseFloat(s.borderTopRightRadius),
            bottomRight: parseFloat(s.borderBottomRightRadius),
            bottomLeft: parseFloat(s.borderBottomLeftRadius)
          },
          backgroundColor: s.backgroundColor,
          backdropFilter: s.backdropFilter || s.webkitBackdropFilter || ''};
      };
      const visible = el => !!el && el.getClientRects().length > 0 &&
        getComputedStyle(el).visibility !== 'hidden';
      const toolbar = document.querySelector('#toolbar');
      const reveal = document.querySelector('.toolbar__reveal');
      const screen = document.querySelector('.session-screen');
      const canvas = document.querySelector('.remote-canvas');
      const chrome = document.querySelector('.session-chrome');
      const more = document.querySelector('.toolbar__more');
      const secondary = document.querySelector('#toolbar-secondary');
      const pin = document.querySelector('.toolbar__pin');
      const active = document.activeElement;
      const actions = toolbar ? [...toolbar.querySelectorAll('.toolbar__action')].map(el => {
        const b = el.getBoundingClientRect();
        const label = el.querySelector('.toolbar__label');
        const lb = label ? label.getBoundingClientRect() : null;
        const ls = label ? getComputedStyle(label) : null;
        return {ariaLabel: el.getAttribute('aria-label') ?? null,
          pressed: el.getAttribute('aria-pressed') ?? null,
          visible: visible(el),
          box: {x: b.x, y: b.y, width: b.width, height: b.height, right: b.right, bottom: b.bottom},
          labelText: label ? (label.textContent || '').trim() : null,
          labelDisplay: ls ? ls.display : null,
          labelVisible: visible(label),
          labelBox: lb ? {x: lb.x, y: lb.y, width: lb.width, height: lb.height,
            right: lb.right, bottom: lb.bottom} : null};
      }) : [];
      const controls = toolbar ? [...toolbar.querySelectorAll('button, .el-select__wrapper')]
        .filter(el => visible(el) && !el.closest('[inert]'))
        .map(el => {
          const b = el.getBoundingClientRect();
          return {tag: el.tagName, label: el.getAttribute('aria-label') || (el.textContent || '').trim(),
            circle: el.classList.contains('is-circle'),
            box: {x: b.x, y: b.y, width: b.width, height: b.height, right: b.right, bottom: b.bottom}};
        }) : [];
      const groups = toolbar ? [...toolbar.querySelectorAll('.toolbar__group')]
        .filter(el => visible(el) && !el.closest('[inert]'))
        .map(el => {
          const b = el.getBoundingClientRect();
          return {id: el.id || null, className: String(el.className || ''),
            box: {x: b.x, y: b.y, width: b.width, height: b.height, right: b.right, bottom: b.bottom}};
        }) : [];
      return {
        viewport: {width: innerWidth, height: innerHeight, dpr: devicePixelRatio,
          scrollWidth: document.documentElement.scrollWidth},
        toolbar: box(toolbar), reveal: box(reveal), screen: box(screen), canvas: box(canvas),
        chrome: box(chrome), bottom: box(document.querySelector('.session-shell__bottom')),
        toolbarTag: toolbar?.tagName || null,
        toolbarId: toolbar?.id || null,
        toolbarRole: toolbar?.getAttribute('role') || null,
        toolbarLabel: toolbar?.getAttribute('aria-label') || null,
        toolbarClasses: toolbar?.className || '',
        collapsed: !!toolbar?.classList.contains('toolbar--collapsed'),
        toolbarAriaHidden: toolbar?.getAttribute('aria-hidden') ?? null,
        toolbarInert: toolbar ? toolbar.inert : null,
        toolbarInertAttr: toolbar ? toolbar.hasAttribute('inert') : null,
        toolbarStyle: styleInfo(toolbar),
        chromePointerEvents: chrome ? getComputedStyle(chrome).pointerEvents : null,
        revealAriaHidden: reveal?.getAttribute('aria-hidden') ?? null,
        revealInert: reveal ? reveal.inert : null,
        revealInertAttr: reveal ? reveal.hasAttribute('inert') : null,
        revealLabel: reveal?.getAttribute('aria-label') ?? null,
        revealTitle: reveal?.getAttribute('title') ?? null,
        revealControls: reveal?.getAttribute('aria-controls') ?? null,
        revealExpanded: reveal?.getAttribute('aria-expanded') ?? null,
        revealStyle: styleInfo(reveal),
        moreVisible: visible(more),
        moreExpanded: more?.getAttribute('aria-expanded') ?? null,
        moreControls: more?.getAttribute('aria-controls') ?? null,
        secondaryVisible: visible(secondary),
        pinLabel: pin?.getAttribute('aria-label') ?? null,
        pinPressed: pin?.getAttribute('aria-pressed') ?? null,
        active: active ? {tag: active.tagName, cls: String(active.className || ''),
          id: active.id || null, label: active.getAttribute?.('aria-label') || null,
          inToolbar: !!active.closest?.('#toolbar'),
          inScreen: active.classList?.contains('session-screen'),
          isReveal: !!active.closest?.('.toolbar-reveal')} : null,
        dom: toolbar && screen ? {
          toolbarBeforeScreen: !!(toolbar.compareDocumentPosition(screen) & Node.DOCUMENT_POSITION_FOLLOWING),
          revealBeforeScreen: !!(reveal && (reveal.compareDocumentPosition(screen) & Node.DOCUMENT_POSITION_FOLLOWING)),
          toolbarBeforeReveal: !!(reveal && (toolbar.compareDocumentPosition(reveal) & Node.DOCUMENT_POSITION_FOLLOWING)),
        } : null,
        controls,
        groups,
        actions,
      };
    }""")


def is_collapsed(page):
    return "toolbar--collapsed" in (page.locator("#toolbar").get_attribute("class") or "").split()


def ensure_toolbar(page):
    reveal = page.locator(".toolbar__reveal")
    if reveal.count() == 0 or not is_collapsed(page):
        return
    reveal.click()
    wait_toolbar_state(page, False, timeout=2000)


def wait_toolbar_state(page, collapsed, timeout=1500):
    page.wait_for_function("""collapsed => {
      const t = document.querySelector('#toolbar');
      const r = document.querySelector('.toolbar__reveal');
      if (!t || !r) return false;
      const s = getComputedStyle(t), rs = getComputedStyle(r);
      if (t.classList.contains('toolbar--collapsed') !== collapsed) return false;
      if (collapsed) {
        return s.visibility === 'hidden' && Number(s.opacity) === 0 && s.pointerEvents === 'none' &&
          rs.visibility === 'visible' && Number(rs.opacity) > 0.5 && rs.pointerEvents === 'auto';
      }
      const m = new DOMMatrixReadOnly(s.transform === 'none' ? undefined : s.transform);
      return s.visibility === 'visible' && Number(s.opacity) === 1 && s.pointerEvents === 'none' &&
        Math.abs(m.a - 1) < 0.01 && Math.abs(m.d - 1) < 0.01 && Math.abs(m.f) < 0.5 &&
        rs.visibility === 'hidden' && Number(rs.opacity) === 0 && rs.pointerEvents === 'none';
    }""", arg=collapsed, timeout=timeout)


def reset_auto_hide(page):
    ensure_toolbar(page)
    wait_toolbar_state(page, False)
    viewport = page.viewport_size
    page.mouse.move(4, viewport["height"] // 2)
    page.evaluate("""() => {
      const b = document.querySelector('#toolbar')?.getBoundingClientRect();
      if (!b) return;
      document.dispatchEvent(new PointerEvent('pointermove', {
        bubbles: true, clientX: b.x + 2, clientY: b.y + b.height / 2 }));
      document.dispatchEvent(new PointerEvent('pointermove', {
        bubbles: true, clientX: 4, clientY: innerHeight / 2 }));
      document.querySelector('.session-screen')?.focus({preventScroll: true});
    }""")


def focus_screen(page):
    page.evaluate("() => document.querySelector('.session-screen')?.focus({preventScroll: true})")


def focus_element(page, selector):
    return page.evaluate("""sel => {
      const el = document.querySelector(sel);
      el?.focus({preventScroll: true});
      return document.activeElement === el;
    }""", selector)


def install_key_spy(page):
    page.evaluate(SPY_KEYS)


def active_focus(page):
    return page.evaluate("""() => { const a = document.activeElement;
      return {tag: a?.tagName || null, cls: String(a?.className || ''),
        label: a?.getAttribute?.('aria-label') || null,
        inToolbar: !!a?.closest?.('#toolbar'),
        inScreen: !!a?.classList?.contains('session-screen'),
        isReveal: !!a?.closest?.('.toolbar-reveal'),
        keys: (window.uiKeyCalls || []).slice(-6)};
    }""")


def escape_forwarded_since(page, start):
    calls = page.evaluate("() => window.uiKeyCalls || []")
    return any(name == "VK_ESCAPE" for name, _ in calls[start:])


def keys_since(page, start):
    return page.evaluate("count => (window.uiKeyCalls || []).slice(count)", start)


def css_color_alpha(value):
    assert isinstance(value, str) and "(" in value and value.endswith(")"), value
    fn, body = value.split("(", 1)
    assert fn in ("rgb", "rgba"), value
    parts = [part.strip() for part in body[:-1].split(",")]
    assert len(parts) in (3, 4), value
    return float(parts[3]) if len(parts) == 4 else 1.0


def inside_rounded_rect(box, panel, radius, tolerance=0.2):
    left, right = panel["x"] + radius, panel["right"] - radius
    top, bottom = panel["y"] + radius, panel["bottom"] - radius
    for x in (box["x"], box["right"]):
        for y in (box["y"], box["bottom"]):
            dx = max(left - x, 0.0, x - right)
            dy = max(top - y, 0.0, y - bottom)
            if math.hypot(dx, dy) > radius + tolerance:
                return False
    return True


def assert_panel_layout(m, compact):
    vp = m["viewport"]
    panel = m["toolbar"]
    assert panel and panel["x"] >= -0.5 and panel["y"] >= -0.5 \
        and panel["right"] <= vp["width"] + 0.5 and panel["bottom"] <= vp["height"] + 0.5, (panel, vp)
    assert abs(panel["cx"] - vp["width"] / 2) <= 1, (panel, vp)
    style = m["toolbarStyle"]
    radii = [style["borderRadius"][corner] for corner in
             ("topLeft", "topRight", "bottomRight", "bottomLeft")]
    assert all(abs(radius - radii[0]) <= 0.01 for radius in radii), style
    assert radii[0] > 0, style
    assert css_color_alpha(style["backgroundColor"]) > 0, style
    assert "blur" in (style["backdropFilter"] or "").lower(), style
    radius = min(radii[0], panel["width"] / 2, panel["height"] / 2)
    for control in m["controls"]:
        b = control["box"]
        assert b["x"] >= -0.5 and b["y"] >= -0.5 and b["right"] <= vp["width"] + 0.5 \
            and b["bottom"] <= vp["height"] + 0.5, (control, vp)
        assert b["x"] >= panel["x"] - 0.5 and b["y"] >= panel["y"] - 0.5 \
            and b["right"] <= panel["right"] + 0.5 and b["bottom"] <= panel["bottom"] + 0.5, (control, panel)
        if compact:
            assert b["width"] >= 39.5 and b["height"] >= 39.5, control
        elif control["tag"] == "BUTTON":
            if control["circle"]:
                assert abs(b["width"] - 24) <= 0.6 and abs(b["height"] - 24) <= 0.6, control
            else:
                assert abs(b["height"] - 24) <= 0.6, control
        else:
            assert 23.5 <= b["height"] <= 26, control
    for item in m["controls"] + m["groups"]:
        assert inside_rounded_rect(item["box"], panel, radius), (item, panel, radius)


def assert_action_labels(m, labels, visible):
    actions = m["actions"]
    assert len(actions) == 2, actions
    by_label = {action["ariaLabel"]: action for action in actions}
    assert set(by_label) == set(labels), actions
    for label in labels:
        action = by_label[label]
        assert action["labelText"] == label, action
        assert action["labelVisible"] is visible, action
        if visible:
            assert action["visible"] and action["labelDisplay"] != "none", action
            label_box, box = action["labelBox"], action["box"]
            assert label_box and label_box["width"] > 0 and label_box["height"] > 0, action
            assert label_box["x"] >= box["x"] - 0.5 and label_box["right"] <= box["right"] + 0.5 \
                and label_box["y"] >= box["y"] - 0.5 and label_box["bottom"] <= box["bottom"] + 0.5, action
        else:
            assert action["labelDisplay"] == "none", action
            label_box = action["labelBox"]
            assert not label_box or label_box["width"] == 0 or label_box["height"] == 0, action


def assert_visible_action_labels(m, labels):
    assert_action_labels(m, labels, True)
    for action in m["actions"]:
        box = action["box"]
        assert abs(box["height"] - 24) <= 0.6 and box["width"] > 24.5, action


def assert_compact_action_controls(m, labels):
    assert_action_labels(m, labels, False)
    for action in m["actions"]:
        assert action["visible"], action
        box = action["box"]
        assert abs(box["width"] - 40) <= 0.6 and abs(box["height"] - 40) <= 0.6, action


def assert_full_viewport_geometry(m):
    vp = m["viewport"]
    for key in ("screen", "canvas"):
        r = m[key]
        assert r and abs(r["x"]) <= 0.5 and abs(r["y"]) <= 0.5 \
            and abs(r["width"] - vp["width"]) <= 0.5 \
            and abs(r["height"] - vp["height"]) <= 0.5, (key, r, vp)
    assert vp["scrollWidth"] <= vp["width"] + 0.5, vp


def icon_markup(locator):
    return locator.evaluate("el => [...el.querySelectorAll('svg path')].map(p => p.getAttribute('d')).join('|')")


def top_edge_pointer(page, width, height, check):
    page.evaluate(SPY_MOUSE)
    hit = page.evaluate("""() => { const el = document.elementFromPoint(innerWidth / 2, 2);
      return { inScreen: !!el?.closest('.session-screen'), inToolbar: !!el?.closest('.toolbar'),
        inReveal: !!el?.closest('.toolbar-reveal, .toolbar__reveal'),
        tag: el?.tagName, cls: String(el?.className || '') }; }""")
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
    require(check, hit["inScreen"] and not hit["inToolbar"] and not hit["inReveal"], hit)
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
    ensure_toolbar(page)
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
        ensure_toolbar(page)
        if check:
            m = toolbar_metrics(page)
            require(check, m["toolbarTag"] == "NAV" and m["toolbarId"] == "toolbar"
                    and m["toolbarRole"] is None and m["toolbarLabel"] == "Session controls", m)
            assert_visible_action_labels(m, ["Mute audio playback", "Fullscreen"])
        require(check, page.locator('[role="toolbar"]').count() == 0)
        page.screenshot(path=str(output / "ui-1280x800-en-light-session.png"))
        ensure_toolbar(page)
        mute = page.locator('.toolbar button[aria-label="Mute audio playback"]')
        mute.hover()
        expect(page.locator(".el-popper:visible").filter(has_text="Mute audio playback").first).to_be_visible(timeout=3000)
        mute.click()
        mute_off = page.locator('.toolbar button[aria-label="Unmute audio playback"]')
        expect(mute_off).to_have_attribute("aria-pressed", "true")
        if check:
            assert_visible_action_labels(toolbar_metrics(page), ["Unmute audio playback", "Fullscreen"])
        mute_off.click()
        expect(page.locator('.toolbar button[aria-label="Mute audio playback"]')).to_have_attribute("aria-pressed", "false")
        if check:
            assert_visible_action_labels(toolbar_metrics(page), ["Mute audio playback", "Fullscreen"])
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
        if check:
            assert_visible_action_labels(toolbar_metrics(page), ["Mute audio playback", "Exit fullscreen"])
        require(check, icon_markup(exit_fullscreen) != fullscreen_icon and
                "el-button--primary" in (exit_fullscreen.get_attribute("class") or ""))
        page.screenshot(path=str(output / "ui-1280x800-en-light-toolbar-active.png"))
        exit_fullscreen.click()
        expect(page.locator('.toolbar button[aria-label="Fullscreen"]')).to_be_visible(timeout=3000)
        if check:
            assert_visible_action_labels(toolbar_metrics(page), ["Mute audio playback", "Fullscreen"])
        page.locator('.toolbar button[aria-label="Navigate locally"]').click()
        expect(page.locator('.toolbar button[aria-label="Navigate locally"]')).to_have_attribute("aria-pressed", "false")
        page.locator('.toolbar button[aria-label="Unblock remote input"]').click()
        expect(page.locator('.toolbar button[aria-label="Block remote input"]')).to_have_attribute("aria-pressed", "false")
        page.evaluate("() => videoFixture.store.setDisplayMode('fit')")
        ensure_toolbar(page)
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
        ensure_toolbar(page)
        if check:
            m = toolbar_metrics(page)
            require(check, m["toolbarLabel"] == "Управление сеансом", m)
            require(check, m["pinLabel"] == "Закрепить панель управления" and m["pinPressed"] == "false", m)
            require(check, m["revealLabel"] == "Показать панель управления"
                    and m["revealTitle"] == "Показать панель управления", m)
            assert_panel_layout(m, compact=True)
            assert_action_labels(m, ["Отключить звук", "Полный экран"], False)
        narrow = bottom_geometry(page)
        require(check, narrow["hint"] and narrow["monitor"] and narrow["inside"] and not narrow["overlap"], narrow)
        page.screenshot(path=str(output / "ui-360x740-ru-light-session.png"))
        page.evaluate("() => document.activeElement?.blur()")
        expect(page.locator(".session-shell__hint")).to_be_visible(timeout=3000)
        hint_geometry = bottom_geometry(page)
        require(check, hint_geometry["hint"] and not hint_geometry["overlap"] and hint_geometry["inside"], hint_geometry)
        page.screenshot(path=str(output / "ui-360x740-ru-light-capture-hint.png"))
        page.locator(".session-shell__hint").click()
        expect(page.locator(".session-screen")).to_be_focused()
        ensure_toolbar(page)
        page.locator(".toolbar__more").click()
        expect(page.locator("#toolbar-secondary")).to_be_visible()
        if check:
            m = toolbar_metrics(page)
            assert_panel_layout(m, compact=True)
            assert_compact_action_controls(m, ["Отключить звук", "Полный экран"])
        page.screenshot(path=str(output / "ui-360x740-ru-light-more.png"))
        page.locator('#toolbar-secondary button[aria-label="Настройки"]').click()
        drawer = page.locator(".el-drawer").filter(has_text="Настройки сеанса")
        expect(drawer).to_be_visible(timeout=3000)
        page.wait_for_timeout(350)
        state = drawer_state(page, "Под размер окна")
        require(check, state["match"] == {"label": "По размеру окна", "value": "800×600", "buttons": 1}, state)
        require(check, drawer.locator("h3", has_text="Диагностика").count() == 1)
        if check:
            expect(drawer).to_contain_text("JSON-отчёт создаётся локально")
            record_ru = drawer.get_by_role("button", name="Записать 60 с")
            expect(record_ru).to_be_visible()
            expect(drawer.get_by_role("button", name="Проверить профили качества")).to_be_visible()
            record_ru.click()
            expect(drawer.get_by_role("button", name="Остановить и скачать")).to_be_visible(timeout=3000)
            expect(drawer).to_contain_text("Запись сеанса")
            page.locator(".el-drawer__close-btn:visible").click()
            expect(drawer).to_be_hidden(timeout=3000)
            status = page.locator(".session-shell__recording")
            expect(status).to_be_visible(timeout=3000)
            status_text = status.inner_text()
            assert "Запись сеанса" in status_text and "осталось" in status_text, status_text
            require(check, status.get_attribute("aria-hidden") == "true")
            live = page.locator(".session-shell__sr")
            expect(live).to_have_attribute("role", "status")
            expect(live).to_have_attribute("aria-live", "polite")
            expect(live).to_have_text("Запись диагностики сеанса начата.")
            geometry = recording_geometry(page)
            require(check, geometry["status"] and geometry["inside"] and not geometry["overlapMonitor"]
                    and not geometry["overlapHint"] and geometry["pointerEvents"] == "none"
                    and "session-shell__recording" not in (geometry["hitClass"] or ""), geometry)
            page.screenshot(path=str(output / "ui-360x740-ru-light-diagnostics-recording.png"))
            ensure_toolbar(page)
            if not page.locator("#toolbar-secondary").is_visible():
                page.locator(".toolbar__more").click()
                expect(page.locator("#toolbar-secondary")).to_be_visible()
            page.locator('#toolbar-secondary button[aria-label="Настройки"]').click()
            drawer = page.locator(".el-drawer").filter(has_text="Настройки сеанса")
            expect(drawer).to_be_visible(timeout=3000)
            page.wait_for_timeout(350)
            with page.expect_download() as download_info:
                drawer.get_by_role("button", name="Остановить и скачать").click()
            assert download_info.value.suggested_filename.startswith("deskforge-diagnostics-session-")
            expect(page.locator(".session-shell__recording")).to_have_count(0)
            expect(live).to_have_text("Запись диагностики остановлена.")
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
        ensure_toolbar(page)
        if check:
            m = toolbar_metrics(page)
            require(check, m["toolbarLabel"] == "会话控制", m)
            require(check, m["pinLabel"] == "固定控制面板" and m["pinPressed"] == "false", m)
            require(check, m["revealLabel"] == "显示控制面板", m)
            assert_panel_layout(m, compact=False)
            assert_visible_action_labels(m, ["静音播放", "全屏"])
        page.locator('.toolbar button[aria-label="设置"]').click()
        drawer = page.locator(".el-drawer").filter(has_text="会话设置")
        expect(drawer).to_be_visible(timeout=3000)
        page.wait_for_timeout(350)
        state = drawer_state(page, "匹配窗口")
        require(check, state["match"] == {"label": "适应窗口", "value": "1280×720", "buttons": 1}, state)
        require(check, drawer.locator("h3", has_text="诊断").count() == 1)
        page.screenshot(path=str(output / "ui-1280x800-zh-dark-settings.png"))
        if check:
            expect(drawer).to_contain_text("JSON 报告在此浏览器本地生成")
            expect(drawer.get_by_role("button", name="录制 60 秒")).to_be_visible()
            expect(drawer.get_by_role("button", name="测试质量配置")).to_be_visible()
            drawer.get_by_role("button", name="录制 60 秒").click()
            expect(drawer.get_by_role("button", name="停止并下载")).to_be_visible(timeout=3000)
            expect(drawer).to_contain_text("正在录制会话")
            page.screenshot(path=str(output / "ui-1280x800-zh-dark-diagnostics-active.png"))
            page.locator(".el-drawer__close-btn:visible").click()
            expect(drawer).to_be_hidden(timeout=3000)
            status = page.locator(".session-shell__recording")
            expect(status).to_be_visible(timeout=3000)
            status_text = status.inner_text()
            assert "正在录制会话" in status_text and "剩余" in status_text, status_text
            require(check, status.get_attribute("aria-hidden") == "true")
            live = page.locator(".session-shell__sr")
            expect(live).to_have_attribute("role", "status")
            expect(live).to_have_attribute("aria-live", "polite")
            expect(live).to_have_text("会话诊断录制已开始。")
            geometry = recording_geometry(page)
            require(check, geometry["status"] and geometry["inside"] and not geometry["overlapMonitor"]
                    and not geometry["overlapHint"] and geometry["pointerEvents"] == "none"
                    and "session-shell__recording" not in (geometry["hitClass"] or ""), geometry)
            page.screenshot(path=str(output / "ui-1280x800-zh-dark-diagnostics-recording.png"))
            ensure_toolbar(page)
            page.locator('.toolbar button[aria-label="设置"]').click()
            drawer = page.locator(".el-drawer").filter(has_text="会话设置")
            expect(drawer).to_be_visible(timeout=3000)
            page.wait_for_timeout(350)
            with page.expect_download() as download_info:
                drawer.get_by_role("button", name="停止并下载").click()
            assert download_info.value.suggested_filename.startswith("deskforge-diagnostics-session-")
            expect(page.locator(".session-shell__recording")).to_have_count(0)
            expect(live).to_have_text("诊断录制已停止。")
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
        # Real browser RTCPeerConnection.getStats() output is extracted by the
        # shared transport-stats module and recorded in the report. Scope:
        # local loopback peer, not a live RustDesk transport.
        real_stats = page.evaluate(REAL_RTC_STATS, str(root.resolve()))
        assert real_stats["candidatePair"] and real_stats["transport"] is not None, real_stats
        page.evaluate("""async stats => {
          const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
          remoteSession.getTransportStats = async () => stats;
        }""", real_stats)
        drawer = open_settings(page)
        expect(drawer.locator("h3", has_text="Diagnostics")).to_be_visible()
        expect(drawer).to_contain_text("The JSON report is generated locally in this browser and contains no passwords or tokens.")
        download_last = drawer.get_by_role("button", name="Download last")
        expect(download_last).to_be_disabled()
        record = drawer.get_by_role("button", name="Record 60 s")
        record.click()
        expect(drawer.get_by_role("button", name="Stop & download")).to_be_visible(timeout=3000)
        expect(record).to_be_disabled()
        close_settings(page)
        page.evaluate("() => { videoFixture.store.msgbox = window.hostileNotice }")
        page.wait_for_timeout(1400)
        page.evaluate("() => { videoFixture.store.msgbox = null }")
        page.wait_for_timeout(450)
        status = page.locator(".session-shell__recording")
        expect(status).to_be_visible(timeout=3000)
        status_text = status.inner_text()
        assert "Recording session" in status_text and "s left" in status_text, status_text
        require(True, status.get_attribute("aria-hidden") == "true")
        live = page.locator(".session-shell__sr")
        expect(live).to_have_attribute("role", "status")
        expect(live).to_have_attribute("aria-live", "polite")
        expect(live).to_have_text("Session diagnostics recording started.")
        assert "Recording session" not in live.inner_text() and "s left" not in live.inner_text()
        geometry = recording_geometry(page)
        require(True, geometry["status"] and geometry["inside"] and not geometry["overlapMonitor"]
                and not geometry["overlapHint"] and geometry["pointerEvents"] == "none"
                and "session-shell__recording" not in (geometry["hitClass"] or ""), geometry)
        page.screenshot(path=str(output / "ui-1280x800-en-light-diagnostics-recording.png"))

        drawer = open_settings(page)
        with page.expect_download() as download_info:
            drawer.get_by_role("button", name="Stop & download").click()
        expect(page.locator(".session-shell__recording")).to_have_count(0)
        expect(page.locator(".session-shell__sr")).to_have_text("Diagnostics recording stopped.")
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
        assert sample["workerCoalescedFrames"] == 3 and sample["mainCoalescedFrames"] == 2
        assert sample["drawAvgMs"] == 1.25 and sample["drawMaxMs"] == 4.5
        assert sample["rafWaitAvgMs"] == 8 and sample["rafWaitMaxMs"] == 16
        assert sample["presentationPath"] == "webcodecs:raster"
        assert sample["presentationSurface"] == "2d"
        assert sample["canvasWidth"] == 1280 and sample["canvasHeight"] == 720
        assert sample["inputToPresentAvgMs"] == 12.5 and sample["inputToPresentMaxMs"] == 40
        assert sample["inputToPresentSamples"] == 4
        assert sample["frameGapAvgMs"] == 16.7 and sample["frameGapMaxMs"] == 33
        assert sample["imageQuality"] == "best" and sample["requestedFps"] == 30
        assert sample["codecPreference"] == "auto"
        assert sample["displayMode"] == "fit"
        assert sample["remote"] == {"x": 100, "y": 200, "width": 1280, "height": 720}
        assert sample["viewer"]["width"] > 0 and sample["viewer"]["height"] > 0
        assert sample["captureReady"] is True and sample["visibilityState"] == "visible"
        assert isinstance(sample["focused"], bool)
        assert sample["route"] == {"transport": "direct", "local": "host", "remote": "srflx"}
        assert sample["secure"] is True and sample["direct"] is True
        assert sample["decodePath"] == "webcodecs:vp9"
        assert sample["msgbox"] is None and sample["transportStats"] == real_stats
        notice_samples = [item for item in report["samples"] if item["msgbox"] is not None]
        assert notice_samples and all(item["msgbox"] == {"type": "error"} for item in notice_samples), notice_samples
        notice_events = [event for event in report["events"]
                         if event["type"] == "msgbox-change" and event["msgbox"] is not None]
        assert notice_events and all(event["msgbox"] == {"type": "error"} for event in notice_events)
        assert report["events"][0]["type"] == "start" and report["events"][-1]["type"] == "stop"
        assert report["events"][-1]["reason"] == "stopped"
        for forbidden in ["operator", "fixture", "987654321", "Zq", "Xk", "Wp",
                          "203.0.113.9", "2001:db8::1", "fe80::1", "::1",
                          "Peer notice", "free-form text", "Notice", "changed",
                          "api.internal.example.test", "rendezvous.internal.example.test",
                          "password", "access_token", "os-password", "hostname", "username"]:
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
        assert page.evaluate("() => window.profileCalls[0]") == ["low", False]
        assert page.evaluate("() => window.persistedProfile") == "best"
        assert page.evaluate("() => localStorage.getItem('peers')") == page.evaluate("() => window.peersBefore")
        close_settings(page)
        status = page.locator(".session-shell__recording")
        expect(status).to_be_visible(timeout=3000)
        status_text = status.inner_text()
        assert "Testing Economy" in status_text and "s left" in status_text, status_text
        live = page.locator(".session-shell__sr")
        expect(live).to_have_text("Quality profile test started.")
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
        assert calls[0] == ["low", False] and calls[-1] == ["best", False], calls
        assert all(persist is False for _, persist in calls), calls
        assert page.evaluate("() => window.persistedProfile") == "best"
        assert page.evaluate("() => localStorage.getItem('peers')") == page.evaluate("() => window.peersBefore")

        # No stored profile restores the effective default balanced live-only.
        page.evaluate("""() => {
          videoFixture.store.setSetting('image-quality', undefined);
          window.liveProfile = undefined;
          window.persistedProfile = undefined;
          window.profileCalls.length = 0;
          localStorage.setItem('peers', JSON.stringify({ Zq: {} }));
        }""")
        drawer.get_by_role("button", name="Test quality profiles").click()
        expect(drawer.get_by_role("button", name="Stop & download")).to_be_visible(timeout=3000)
        page.wait_for_timeout(100)
        with page.expect_download() as default_info:
            drawer.get_by_role("button", name="Stop & download").click()
        assert default_info.value.suggested_filename.startswith("deskforge-diagnostics-profile-sweep-")
        default_calls = page.evaluate("() => window.profileCalls")
        assert default_calls == [["low", False], ["balanced", False]], default_calls
        assert page.evaluate("() => window.persistedProfile") is None
        assert page.evaluate("() => localStorage.getItem('peers')") == '{"Zq":{}}'
        expect(page.locator(".session-shell__sr")).to_have_text("Diagnostics recording stopped.")
        assert not errors, errors
        print("PASS UI diagnostics profile sweep", flush=True)
    finally:
        context.close()

    # Manual reconnect transiently unmounts SessionScreen while phase is
    # connecting; an active profile sweep must survive and continue.
    context, page, errors = ui_session(browser, url, root, "en", {"width": 1280, "height": 800}, "light")
    try:
        page.evaluate(DIAGNOSTICS_FIXTURE)
        page.evaluate("""async () => {
          const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
          const store = videoFixture.store;
          const peerInfo = { ...store.peerInfo };
          window.reconnectCycleCalls = 0;
          window.reconnectRemount = null;
          remoteSession.cycle = {
            get connection() { return { getImageQuality: () => window.liveProfile }; },
            reconnect() {
              window.reconnectCycleCalls += 1;
              window.reconnectRemount = () => { store.setPeerInfo(peerInfo); };
            },
          };
        }""")
        drawer = open_settings(page)
        drawer.get_by_role("button", name="Test quality profiles").click()
        expect(drawer.get_by_role("button", name="Stop & download")).to_be_visible(timeout=3000)
        page.wait_for_timeout(100)
        assert page.evaluate("() => videoFixture.store.settings['image-quality']") == "low"
        close_settings(page)
        expect(page.locator(".session-shell__recording")).to_be_visible(timeout=3000)
        ensure_toolbar(page)
        page.locator('.toolbar button[aria-label="Reconnect"]').click()
        expect(page.locator(".session-screen")).to_have_count(0)
        assert page.evaluate("() => videoFixture.store.phase") == "connecting"
        assert page.evaluate("() => window.reconnectCycleCalls") == 1
        assert page.evaluate("() => videoFixture.store.settings['image-quality']") == "low"
        active = page.evaluate("""async () => {
          const { diagnostics } = await import('/webclient/ui/src/session/diagnostics-controller.ts');
          return { active: diagnostics.state.active, mode: diagnostics.state.mode,
            profile: diagnostics.state.profile, remaining: diagnostics.state.remainingMs };
        }""")
        assert active["active"] and active["mode"] == "profile-sweep" and active["profile"] == "low", active
        page.evaluate("() => window.reconnectRemount()")
        expect(page.locator(".session-screen")).to_be_visible(timeout=3000)
        status = page.locator(".session-shell__recording")
        expect(status).to_be_visible(timeout=3000)
        status_text = status.inner_text()
        assert "Testing Economy" in status_text and "s left" in status_text, status_text
        page.wait_for_timeout(1100)
        continued = page.evaluate("""async () => {
          const { diagnostics } = await import('/webclient/ui/src/session/diagnostics-controller.ts');
          return { active: diagnostics.state.active, profile: diagnostics.state.profile,
            remaining: diagnostics.state.remainingMs };
        }""")
        assert continued["active"] and continued["profile"] == "low", continued
        assert continued["remaining"] < active["remaining"] - 500, (active, continued)
        drawer = open_settings(page)
        with page.expect_download() as download_info:
            drawer.get_by_role("button", name="Stop & download").click()
        download = download_info.value
        assert download.suggested_filename.startswith("deskforge-diagnostics-profile-sweep-")
        reconnect_path = output / "diagnostics-profile-sweep-reconnect.json"
        download.save_as(str(reconnect_path))
        report = json.loads(reconnect_path.read_text(encoding="utf-8"))
        assert report["mode"] == "profile-sweep" and report["stopReason"] == "stopped", report
        assert report["events"][-1]["type"] == "stop" and report["events"][-1]["reason"] == "stopped"
        assert report["events"][-2]["type"] == "profile-restore" and report["events"][-2]["profile"] == "best"
        assert page.evaluate("() => videoFixture.store.settings['image-quality']") == "best"
        calls = page.evaluate("() => window.profileCalls")
        assert calls[0] == ["low", False] and calls[-1] == ["best", False], calls
        assert page.evaluate("() => localStorage.getItem('peers')") == page.evaluate("() => window.peersBefore")
        assert not errors, errors
        print("PASS UI diagnostics profile sweep across reconnect", flush=True)
    finally:
        context.close()

    # Session end auto-downloads a partial report; a throwing listener
    # must not break diagnostics or session teardown.
    context, page, errors = ui_session(browser, url, root, "en", {"width": 1280, "height": 800}, "light")
    try:
        page.evaluate(DIAGNOSTICS_FIXTURE)
        page.evaluate("""async () => {
          const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
          window.sessionEndWarnings = [];
          const warn = console.warn;
          console.warn = (...args) => { window.sessionEndWarnings.push(args.map(String).join(' ')); warn(...args); };
          remoteSession.onSessionEnd(() => { throw new Error('listener failure'); });
          remoteSession.onSessionEnd(() => { window.secondSessionEndListener = true; });
        }""")
        drawer = open_settings(page)
        drawer.get_by_role("button", name="Record 60 s").click()
        expect(drawer.get_by_role("button", name="Stop & download")).to_be_visible(timeout=3000)
        page.wait_for_timeout(100)
        with page.expect_download() as download_info:
            page.evaluate("""async () => {
              const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
              remoteSession.close();
            }""")
        download = download_info.value
        assert download.suggested_filename.startswith("deskforge-diagnostics-session-")
        end_path = output / "diagnostics-session-ended.json"
        download.save_as(str(end_path))
        report = json.loads(end_path.read_text(encoding="utf-8"))
        assert report["mode"] == "session" and report["stopReason"] == "session-ended", report
        assert report["events"][-1]["type"] == "stop" and report["events"][-1]["reason"] == "session-ended"
        assert page.evaluate("() => videoFixture.store.phase") == "idle"
        assert page.evaluate("() => window.secondSessionEndListener === true")
        assert page.evaluate("() => window.sessionEndWarnings.some(text => text.includes('listener failure'))")
        assert not errors, errors
        print("PASS UI diagnostics session-end download", flush=True)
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


def exercise_toolbar_auto_hide(browser, url, root, output):
    context, page, errors = fresh_session(browser, url, root, {"width": 1280, "height": 800})
    try:
        ensure_toolbar(page)
        m = toolbar_metrics(page)
        assert m["toolbarTag"] == "NAV" and m["toolbarId"] == "toolbar" and m["toolbarRole"] is None, m
        assert m["toolbarLabel"] == "Session controls", m
        expect(page.get_by_role("navigation", name="Session controls")).to_be_visible()
        assert page.locator('[role="toolbar"]').count() == 0
        assert m["pinPressed"] == "false" and m["pinLabel"] == "Pin controls", m
        assert not m["collapsed"] and m["toolbarInert"] is False, m
        assert m["revealInert"] is True and m["revealAriaHidden"] == "true", m
        assert m["revealLabel"] == "Show controls" and m["revealTitle"] == "Show controls", m
        assert m["revealControls"] == "toolbar" and m["revealExpanded"] == "false", m
        assert m["revealStyle"]["visibility"] == "hidden" and m["revealStyle"]["opacity"] == 0 \
            and m["revealStyle"]["pointerEvents"] == "none", m
        assert m["chromePointerEvents"] == "none" and m["toolbarStyle"]["pointerEvents"] == "none", m
        assert m["toolbarStyle"]["visibility"] == "visible" and m["toolbarStyle"]["opacity"] == 1, m
        pe = page.evaluate("""() => ({
          groups: [...document.querySelectorAll('#toolbar .toolbar__group')].map(g => getComputedStyle(g).pointerEvents),
          buttons: [...document.querySelectorAll('#toolbar button')].filter(b => b.getClientRects().length)
            .map(b => getComputedStyle(b).pointerEvents),
        })""")
        assert pe["groups"] and all(x == "auto" for x in pe["groups"]), pe
        assert pe["buttons"] and all(x == "auto" for x in pe["buttons"]), pe
        assert_panel_layout(m, compact=False)
        assert_full_viewport_geometry(m)
        assert page.evaluate("() => videoFixture.store.viewerSize") == {"width": 1280, "height": 800}
        assert m["dom"] == {"toolbarBeforeScreen": True, "revealBeforeScreen": True,
                            "toolbarBeforeReveal": True}, m["dom"]

        # Popper and drawer remain pointer-interactive over the pass-through chrome.
        page.locator(".toolbar .toolbar__select:not(.toolbar__select--display) .el-select__wrapper").click()
        expect(page.locator(".el-select__popper:visible")).to_be_visible(timeout=3000)
        assert page.evaluate("""() => { const p = [...document.querySelectorAll('.el-select__popper')]
          .find(x => x.getClientRects().length); return !!p && getComputedStyle(p).pointerEvents; }""") == "auto"
        page.keyboard.press("Escape")
        expect(page.locator(".el-select__popper:visible")).to_have_count(0, timeout=3000)
        assert not is_collapsed(page)
        ensure_toolbar(page)
        page.locator('.toolbar button[aria-label="Settings"]').click()
        drawer = page.locator(".el-drawer").filter(has_text="Session settings")
        expect(drawer).to_be_visible(timeout=3000)
        page.wait_for_timeout(350)
        assert page.evaluate("""() => {
          const d = [...document.querySelectorAll('.el-drawer')].find(x => x.getClientRects().length);
          const o = [...document.querySelectorAll('.el-overlay')].find(x => x.getClientRects().length);
          return (d && getComputedStyle(d).pointerEvents) + '|' + (o && getComputedStyle(o).pointerEvents);
        }""") == "auto|auto"
        page.locator(".el-drawer__close-btn:visible").click()
        expect(drawer).to_be_hidden(timeout=3000)
        assert not is_collapsed(page)

        # Panel padding passes pointer events through to the stage; a stage
        # pointerdown collapses an unpinned panel.
        ensure_toolbar(page)
        wait_toolbar_state(page, False)
        panel = toolbar_metrics(page)["toolbar"]
        px, py = panel["x"] + 2, panel["cy"]
        hit = page.evaluate("""([x, y]) => { const el = document.elementFromPoint(x, y);
          return {inScreen: !!el?.closest('.session-screen'), inToolbar: !!el?.closest('.toolbar'),
            tag: el?.tagName}; }""", [px, py])
        assert hit["inScreen"] and not hit["inToolbar"], hit
        page.evaluate(SPY_MOUSE)
        page.mouse.click(px, py)
        page.wait_for_timeout(80)
        masks = [call[0] for call in page.evaluate("() => window.uiMouseCalls")]
        assert 9 in masks and 10 in masks, masks
        assert is_collapsed(page)
        wait_toolbar_state(page, True)

        # Auto-hide timing and collapsed presentation.
        ensure_toolbar(page)
        reset_auto_hide(page)
        page.wait_for_timeout(1700)
        assert not is_collapsed(page)
        page.wait_for_function(
            "() => document.querySelector('#toolbar')?.classList.contains('toolbar--collapsed')", timeout=1500)
        wait_toolbar_state(page, True)
        m = toolbar_metrics(page)
        assert m["collapsed"] and m["toolbarAriaHidden"] == "true" and m["toolbarInert"] is True, m
        assert m["toolbarStyle"]["pointerEvents"] == "none", m
        assert m["toolbarStyle"]["visibility"] == "hidden" and m["toolbarStyle"]["opacity"] == 0, m
        assert m["revealStyle"]["visibility"] == "visible" and m["revealStyle"]["opacity"] > 0.5 \
            and m["revealStyle"]["pointerEvents"] == "auto", m
        assert m["revealAriaHidden"] == "false" and m["revealInert"] is False, m
        assert m["revealLabel"] == "Show controls" and m["revealTitle"] == "Show controls", m
        assert m["reveal"] and m["reveal"]["width"] >= 55 and m["reveal"]["height"] >= 23.5, m["reveal"]
        assert not page.evaluate("""() => { const b = document.querySelector('.toolbar__pin');
          b?.focus(); return document.activeElement === b || !!document.activeElement?.closest?.('#toolbar'); }""")
        page.screenshot(path=str(output / "ui-1280x800-en-light-toolbar-collapsed.png"))
        top_edge_pointer(page, 1280, 800, True)
        assert is_collapsed(page)

        # Pointer reveal restores stage focus; keyboard reveal focuses the first control.
        page.locator(".toolbar__reveal").click()
        page.wait_for_function(
            "() => !document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=2000)
        expect(page.locator(".session-screen")).to_be_focused()
        wait_toolbar_state(page, False)
        page.evaluate(SPY_KEYS)
        assert focus_element(page, ".toolbar__pin")
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=1500)
        wait_toolbar_state(page, True)
        expect(page.locator(".session-screen")).to_be_focused()
        assert not escape_forwarded_since(page, start)

        # Captured screen forwards Shift+Tab and Tab to the peer and keeps focus.
        for key in ("Shift+Tab", "Tab"):
            start = page.evaluate("() => window.uiKeyCalls.length")
            page.keyboard.press(key)
            focused = active_focus(page)
            keys = keys_since(page, start)
            names = [name for name, _ in keys]
            assert focused["inScreen"] and not focused["isReveal"] \
                and "VK_TAB" in names and (("VK_SHIFT" in names) == (key == "Shift+Tab")), (key, focused, keys)
        assert is_collapsed(page)

        # Escape from the focused screen releases capture (forwarded VK_ESCAPE);
        # programmatic focus then follows local DOM tab order.
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        expect(page.locator(".session-shell__hint")).to_be_visible(timeout=2000)
        assert page.locator(".session-screen").get_attribute("tabindex") == "-1"
        assert any(name == "VK_ESCAPE" and down for name, down in keys_since(page, start))
        assert is_collapsed(page)
        page.evaluate("() => document.querySelector('.session-screen').focus({preventScroll: true})")
        assert active_focus(page)["inScreen"]
        page.keyboard.press("Shift+Tab")
        focused = active_focus(page)
        assert focused["isReveal"], (
            "Shift+Tab from non-capturing focused .session-screen in collapsed state must focus .toolbar__reveal",
            focused)
        page.keyboard.press("Enter")
        page.wait_for_function(
            "() => !document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=2000)
        wait_toolbar_state(page, False)
        expect(page.locator(".toolbar__pin")).to_be_focused(timeout=2000)
        m = toolbar_metrics(page)
        assert m["active"]["inToolbar"] and not m["active"]["isReveal"], m["active"]
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=1500)
        wait_toolbar_state(page, True)
        expect(page.locator(".session-screen")).to_be_focused()
        assert not escape_forwarded_since(page, start)
        page.keyboard.press("Shift+Tab")
        focused = active_focus(page)
        assert focused["isReveal"], focused
        page.keyboard.press("Space")
        page.wait_for_function(
            "() => !document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=2000)
        wait_toolbar_state(page, False)
        expect(page.locator(".toolbar__pin")).to_be_focused(timeout=2000)

        # Recapture via a stage click while collapsed, then verify expanded Tab order.
        page.mouse.click(640, 400)
        page.wait_for_timeout(80)
        assert is_collapsed(page)
        assert page.locator(".session-screen").get_attribute("tabindex") == "0"
        expect(page.locator(".session-screen")).to_be_focused()
        ensure_toolbar(page)
        wait_toolbar_state(page, False)
        expect(page.locator(".session-screen")).to_be_focused()
        last_label = page.evaluate("""() => {
          const t = document.querySelector('#toolbar');
          const els = [...t.querySelectorAll(
            'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'
          )].filter(el => el.getClientRects().length && !el.closest('[inert]'));
          const last = els[els.length - 1];
          last.focus({preventScroll: true});
          return {label: last.getAttribute('aria-label'), inToolbar: !!document.activeElement.closest('#toolbar')};
        }""")
        assert last_label["inToolbar"], last_label
        page.keyboard.press("Tab")
        expect(page.locator(".session-screen")).to_be_focused()
        first_expanded = page.evaluate("""() => {
          const els = [...document.querySelectorAll(
            'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'
          )].filter(el => el.getClientRects().length && !el.closest('[inert]'));
          const first = els[0];
          return {inToolbar: !!first?.closest?.('#toolbar'),
            label: first?.getAttribute?.('aria-label'), isReveal: !!first?.closest?.('.toolbar-reveal')};
        }""")
        assert first_expanded["inToolbar"] and first_expanded["label"] == "Pin controls", first_expanded

        # Non-capturing focused screen obeys local tab order: expanded -> last
        # toolbar control, collapsed -> reveal; collapsed nav controls are inert.
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        expect(page.locator(".session-shell__hint")).to_be_visible(timeout=2000)
        assert page.locator(".session-screen").get_attribute("tabindex") == "-1"
        assert any(name == "VK_ESCAPE" and down for name, down in keys_since(page, start))
        assert not is_collapsed(page)
        page.evaluate("() => document.querySelector('.session-screen').focus({preventScroll: true})")
        assert active_focus(page)["inScreen"]
        page.keyboard.press("Shift+Tab")
        focused = active_focus(page)
        assert focused["inToolbar"] and focused["label"] == last_label["label"], (
            "Shift+Tab from non-capturing focused .session-screen must return to the last toolbar control",
            last_label, focused)
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=1500)
        wait_toolbar_state(page, True)
        expect(page.locator(".session-screen")).to_be_focused()
        assert not escape_forwarded_since(page, start)
        page.keyboard.press("Shift+Tab")
        focused = active_focus(page)
        assert focused["isReveal"], (
            "Shift+Tab from non-capturing focused .session-screen in collapsed state must focus .toolbar__reveal",
            focused)
        first_collapsed = page.evaluate("""() => {
          const els = [...document.querySelectorAll(
            'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'
          )].filter(el => el.getClientRects().length && !el.closest('[inert]'));
          const first = els[0];
          return {inToolbar: !!first?.closest?.('#toolbar'), isReveal: !!first?.closest?.('.toolbar-reveal'),
            controls: document.querySelectorAll('#toolbar button, #toolbar .el-select__wrapper').length};
        }""")
        assert first_collapsed["isReveal"] and not first_collapsed["inToolbar"], first_collapsed
        page.keyboard.press("Tab")
        focused = active_focus(page)
        assert not focused["inToolbar"] and not focused["isReveal"], (
            "Tab from reveal must not enter the inert collapsed toolbar", focused)

        # Recapture for the pin/remote-input sequence (screen tabindex 0, capture active).
        page.mouse.click(640, 400)
        page.wait_for_timeout(80)
        assert is_collapsed(page)
        assert page.locator(".session-screen").get_attribute("tabindex") == "0"
        expect(page.locator(".session-screen")).to_be_focused()

        # Pin persistence, pinned Escape, remote Escape capture release, reload, unpin.
        ensure_toolbar(page)
        wait_toolbar_state(page, False)
        pin = page.locator(".toolbar__pin")
        pin.click()
        expect(pin).to_have_attribute("aria-pressed", "true")
        expect(pin).to_have_attribute("aria-label", "Unpin controls")
        assert page.evaluate("() => localStorage.getItem('web-client-toolbar-pinned')") == "1"
        expect(pin).to_be_focused()
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("KeyB")
        expect(pin).to_be_focused()
        assert not any(name == "VK_B" for name, _ in keys_since(page, start)), keys_since(page, start)
        page.mouse.move(4, 400)
        page.wait_for_timeout(2800)
        assert not is_collapsed(page)
        m = toolbar_metrics(page)
        assert m["pinPressed"] == "true" and m["revealInert"] is True and m["revealAriaHidden"] == "true", m

        assert focus_element(page, ".toolbar__pin")
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        page.wait_for_timeout(80)
        assert not is_collapsed(page)
        expect(page.locator(".session-screen")).to_be_focused()
        assert not escape_forwarded_since(page, start)

        page.mouse.click(640, 400)
        page.wait_for_timeout(80)
        expect(page.locator(".session-screen")).to_be_focused()
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        page.wait_for_function(
            "() => (window.uiKeyCalls || []).some(([name, down]) => name === 'VK_ESCAPE' && down)", timeout=1000)
        assert not is_collapsed(page)
        assert page.locator(".session-screen").get_attribute("tabindex") == "-1"
        expect(page.locator(".session-shell__hint")).to_be_visible(timeout=2000)
        assert escape_forwarded_since(page, start)

        reload_session(page, "en", root)
        m = toolbar_metrics(page)
        assert not m["collapsed"] and m["pinPressed"] == "true" and m["pinLabel"] == "Unpin controls", m
        assert page.evaluate("() => localStorage.getItem('web-client-toolbar-pinned')") == "1"
        page.mouse.move(4, 400)
        page.wait_for_timeout(2800)
        assert not is_collapsed(page)
        pin = page.locator(".toolbar__pin")
        pin.click()
        expect(pin).to_have_attribute("aria-pressed", "false")
        expect(pin).to_have_attribute("aria-label", "Pin controls")
        assert page.evaluate("() => localStorage.getItem('web-client-toolbar-pinned')") == "0"
        expect(pin).to_be_focused()
        page.mouse.move(4, 400)
        focus_screen(page)
        page.wait_for_timeout(1700)
        assert not is_collapsed(page)
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=1500)
        wait_toolbar_state(page, True)

        # Keyboard activation: Space and Enter toggle the pin without moving
        # focus or forwarding keys to the peer.
        ensure_toolbar(page)
        wait_toolbar_state(page, False)
        page.evaluate(SPY_KEYS)
        assert focus_element(page, ".toolbar__pin")
        pin = page.locator(".toolbar__pin")
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Space")
        expect(pin).to_have_attribute("aria-pressed", "true")
        expect(pin).to_have_attribute("aria-label", "Unpin controls")
        assert page.evaluate("() => localStorage.getItem('web-client-toolbar-pinned')") == "1"
        expect(pin).to_be_focused()
        page.keyboard.press("KeyB")
        expect(pin).to_be_focused()
        assert not any(name == "VK_B" for name, _ in keys_since(page, start)), keys_since(page, start)
        page.keyboard.press("Enter")
        expect(pin).to_have_attribute("aria-pressed", "false")
        expect(pin).to_have_attribute("aria-label", "Pin controls")
        assert page.evaluate("() => localStorage.getItem('web-client-toolbar-pinned')") == "0"
        expect(pin).to_be_focused()
        assert keys_since(page, start) == [], keys_since(page, start)

        # Keyboard activation of a visible-label action updates ARIA and label.
        mute_selector = '.toolbar button[aria-label="Mute audio playback"]'
        assert focus_element(page, mute_selector)
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Enter")
        unmute = page.locator('.toolbar button[aria-label="Unmute audio playback"]')
        expect(unmute).to_have_attribute("aria-pressed", "true")
        expect(unmute).to_be_focused()
        assert_visible_action_labels(toolbar_metrics(page), ["Unmute audio playback", "Fullscreen"])
        page.keyboard.press("Space")
        expect(page.locator(mute_selector)).to_have_attribute("aria-pressed", "false")
        expect(page.locator(mute_selector)).to_be_focused()
        assert_visible_action_labels(toolbar_metrics(page), ["Mute audio playback", "Fullscreen"])
        assert keys_since(page, start) == [], keys_since(page, start)
        assert not errors, errors
        print("PASS toolbar overlay structure, auto-hide, reveal, tab order, pin", flush=True)
    finally:
        context.close()


def exercise_toolbar_blockers(browser, url, root):
    context, page, errors = fresh_session(browser, url, root, {"width": 1280, "height": 800})
    try:
        ensure_toolbar(page)
        page.evaluate(SPY_KEYS)

        # captureReady gates auto-hide: a pending timer is cleared while the
        # session is not capture-ready and readiness starts a fresh countdown.
        ensure_toolbar(page)
        wait_toolbar_state(page, False)
        reset_auto_hide(page)
        page.wait_for_timeout(900)
        page.evaluate("() => { videoFixture.store.captureConfirmed = false }")
        assert page.evaluate("() => videoFixture.store.captureReady") is False
        page.wait_for_timeout(1900)
        assert not is_collapsed(page)
        page.evaluate("() => { videoFixture.store.captureConfirmed = true }")
        assert page.evaluate("() => videoFixture.store.captureReady") is True
        page.wait_for_timeout(1700)
        assert not is_collapsed(page)
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=1500)
        wait_toolbar_state(page, True)

        # A message dialog blocks auto-hide; closing it resumes the countdown
        # from the DOM/transition without a later focus or pointer event.
        ensure_toolbar(page)
        wait_toolbar_state(page, False)
        reset_auto_hide(page)
        page.evaluate("""() => {
          videoFixture.store.msgbox = {id: 1, type: 'other', title: 'Notice', text: '', hasRetry: false};
        }""")
        dialog = page.locator(".el-dialog").filter(has_text="Notice")
        expect(dialog).to_be_visible(timeout=3000)
        page.mouse.move(4, 400)
        page.wait_for_timeout(2800)
        assert not is_collapsed(page)
        dialog.get_by_role("button", name="OK").click()
        expect(dialog).to_be_hidden(timeout=3000)
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=3500)
        wait_toolbar_state(page, True)
        ensure_toolbar(page)
        wait_toolbar_state(page, False)

        # Focus inside toolbar blocks auto-hide until focus returns to stage.
        page.mouse.move(4, 400)
        assert focus_element(page, ".toolbar__pin")
        page.wait_for_timeout(2700)
        assert not is_collapsed(page)
        focus_screen(page)
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=3500)
        wait_toolbar_state(page, True)

        # Pointer over the toolbar blocks auto-hide until it leaves.
        ensure_toolbar(page)
        page.locator(".toolbar .toolbar__select:not(.toolbar__select--display) .el-select__wrapper").hover()
        assert page.evaluate("() => document.querySelector('#toolbar').matches(':hover')")
        page.wait_for_timeout(2700)
        assert not is_collapsed(page)
        page.mouse.move(4, 400)
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=3500)
        wait_toolbar_state(page, True)

        # The pass-through padding still belongs to the visual panel for
        # auto-hide, even though the hit target is the stage underneath.
        ensure_toolbar(page)
        panel = toolbar_metrics(page)["toolbar"]
        padding_x, padding_y = panel["x"] + 2, panel["y"] + panel["height"] / 2
        hit = page.evaluate("""([x, y]) => { const el = document.elementFromPoint(x, y);
          return {inScreen: !!el?.closest('.session-screen'), inToolbar: !!el?.closest('.toolbar'),
            tag: el?.tagName || null}; }""", [padding_x, padding_y])
        assert hit["inScreen"] and not hit["inToolbar"], hit
        page.mouse.move(padding_x, padding_y)
        page.wait_for_timeout(2700)
        assert not is_collapsed(page)
        page.mouse.move(4, 400)
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=3500)
        wait_toolbar_state(page, True)

        # Open select popper blocks auto-hide; Escape closes popper without collapsing.
        ensure_toolbar(page)
        page.locator(".toolbar .toolbar__select:not(.toolbar__select--display) .el-select__wrapper").click()
        expect(page.locator(".el-select__popper:visible")).to_be_visible(timeout=3000)
        page.mouse.move(4, 400)
        page.wait_for_timeout(2700)
        expect(page.locator(".el-select__popper:visible")).to_be_visible()
        assert not is_collapsed(page)
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        expect(page.locator(".el-select__popper:visible")).to_have_count(0, timeout=3000)
        assert not is_collapsed(page)
        assert not escape_forwarded_since(page, start)
        focus_screen(page)
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=3500)
        wait_toolbar_state(page, True)

        # Settings drawer blocks auto-hide; Escape closes it while the panel stays open.
        ensure_toolbar(page)
        page.locator('.toolbar button[aria-label="Settings"]').click()
        drawer = page.locator(".el-drawer").filter(has_text="Session settings")
        expect(drawer).to_be_visible(timeout=3000)
        page.wait_for_timeout(350)
        page.mouse.move(4, 400)
        page.wait_for_timeout(2700)
        expect(drawer).to_be_visible()
        assert not is_collapsed(page)
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        expect(drawer).to_be_hidden(timeout=3000)
        assert not is_collapsed(page)
        assert not escape_forwarded_since(page, start)
        focus_screen(page)
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=3500)
        wait_toolbar_state(page, True)

        # Chat drawer smoke: usable, blocks auto-hide, closes via button.
        ensure_toolbar(page)
        page.locator('#toolbar button[aria-label="Chat"]').click()
        chat = page.locator(".el-drawer").filter(has_text="Chat")
        expect(chat).to_be_visible(timeout=3000)
        page.wait_for_timeout(350)
        chat.locator(".chat__compose input").fill("hello")
        expect(chat.get_by_role("button", name="Send")).to_be_enabled()
        page.mouse.move(4, 400)
        page.wait_for_timeout(2700)
        expect(chat).to_be_visible()
        assert not is_collapsed(page)
        chat.locator(".el-drawer__close-btn").click()
        expect(chat).to_be_hidden(timeout=3000)
        assert not is_collapsed(page)

        # Fullscreen priority: Escape does not collapse or forward; geometry stays overlay.
        ensure_toolbar(page)
        wait_toolbar_state(page, False)
        page.locator('.toolbar button[aria-label="Fullscreen"]').click()
        expect(page.locator('.toolbar button[aria-label="Exit fullscreen"]')).to_be_visible(timeout=3000)
        assert page.evaluate("() => document.fullscreenElement === document.querySelector('.session-shell')")
        m = toolbar_metrics(page)
        assert_full_viewport_geometry(m)
        assert_panel_layout(m, compact=False)
        bottom = m["bottom"]
        assert bottom and bottom["x"] >= -0.5 and bottom["y"] >= -0.5 \
            and bottom["right"] <= m["viewport"]["width"] + 0.5 \
            and bottom["bottom"] <= m["viewport"]["height"] + 0.5, bottom
        assert focus_element(page, ".toolbar__pin")
        start = page.evaluate("() => window.uiKeyCalls.length")
        page.keyboard.press("Escape")
        page.wait_for_timeout(150)
        still_fullscreen = page.evaluate("() => !!document.fullscreenElement")
        assert not is_collapsed(page)
        assert not escape_forwarded_since(page, start)
        if still_fullscreen:
            page.locator('.toolbar button[aria-label="Exit fullscreen"]').click()
        expect(page.locator('.toolbar button[aria-label="Fullscreen"]')).to_be_visible(timeout=3000)
        page.wait_for_function("() => document.fullscreenElement === null", timeout=3000)
        assert not errors, errors
        print("PASS toolbar blockers, Escape priority, fullscreen", flush=True)
    finally:
        context.close()


def exercise_toolbar_widths(browser, url, root, output):
    context, page, errors = fresh_session(browser, url, root, {"width": 1280, "height": 800})
    try:
        page.evaluate(SPY_KEYS)
        for width, height in [(360, 740), (640, 400), (720, 700), (721, 700), (768, 700),
                              (900, 700), (1101, 800), (1280, 800), (1920, 1080), (3440, 1440)]:
            page.set_viewport_size({"width": width, "height": height})
            page.wait_for_timeout(180)
            ensure_toolbar(page)
            reset_auto_hide(page)
            compact = width <= 720
            more_layout = width <= 767
            m = toolbar_metrics(page)
            assert not m["collapsed"], (width, m)
            assert m["moreVisible"] is more_layout, (width, m["moreVisible"], m["moreExpanded"])
            assert m["secondaryVisible"] is not more_layout, (width, m["secondaryVisible"])
            assert m["toolbarStyle"]["flexWrap"] == ("wrap" if width <= 1100 else "nowrap"), \
                (width, m["toolbarStyle"]["flexWrap"])
            assert_panel_layout(m, compact=compact)
            assert_full_viewport_geometry(m)
            if width >= 1101:
                assert m["toolbar"]["height"] <= 40.5, (width, m["toolbar"])
            if compact:
                assert_action_labels(m, ["Mute audio playback", "Fullscreen"], False)
            elif not more_layout:
                assert_visible_action_labels(m, ["Mute audio playback", "Fullscreen"])
            if more_layout:
                assert m["moreExpanded"] == "false" and m["moreControls"] == "toolbar-secondary", m
                page.locator(".toolbar__more").click()
                expect(page.locator("#toolbar-secondary")).to_be_visible(timeout=2000)
                m_open = toolbar_metrics(page)
                assert m_open["moreExpanded"] == "true" and m_open["secondaryVisible"], m_open
                assert_panel_layout(m_open, compact=compact)
                assert_full_viewport_geometry(m_open)
                if compact:
                    assert_compact_action_controls(m_open, ["Mute audio playback", "Fullscreen"])
                else:
                    assert_visible_action_labels(m_open, ["Mute audio playback", "Fullscreen"])
                labels = {c["label"] for c in m_open["controls"]}
                assert {"Pin controls", "More actions", "Reconnect", "Fullscreen",
                        "Settings", "Mute audio playback"} <= labels, labels
                if width == 640:
                    geo = bottom_geometry(page)
                    assert geo["hint"] and geo["monitor"] and geo["inside"] and not geo["overlap"], geo
                    page.screenshot(path=str(output / "ui-640x400-en-light-toolbar-more.png"))
                if width == 360:
                    page.screenshot(path=str(output / "ui-360x740-en-light-toolbar-more.png"))
                    select = page.locator(
                        "#toolbar-secondary .toolbar__select:not(.toolbar__select--display) .el-select__wrapper")
                    select.click()
                    expect(page.locator(".el-select__popper:visible")).to_be_visible(timeout=3000)
                    popper = page.locator(".el-select__popper:visible").bounding_box()
                    assert popper and popper["x"] >= -0.5 and popper["y"] >= -0.5 \
                        and popper["x"] + popper["width"] <= width + 0.5 \
                        and popper["y"] + popper["height"] <= height + 0.5, popper
                    assert not is_collapsed(page)
                    start = page.evaluate("() => window.uiKeyCalls.length")
                    page.keyboard.press("Escape")
                    expect(page.locator(".el-select__popper:visible")).to_have_count(0, timeout=3000)
                    assert not is_collapsed(page) and page.locator("#toolbar-secondary").is_visible()
                    assert not escape_forwarded_since(page, start)
                    page.mouse.move(4, height // 2)
                    focus_screen(page)
                    page.wait_for_timeout(2700)
                    assert not is_collapsed(page) and page.locator("#toolbar-secondary").is_visible()
                    start = page.evaluate("() => window.uiKeyCalls.length")
                    page.keyboard.press("Escape")
                    expect(page.locator("#toolbar-secondary")).to_be_hidden(timeout=2000)
                    assert page.locator(".toolbar__more").get_attribute("aria-expanded") == "false"
                    expect(page.locator(".toolbar__more")).to_be_focused()
                    assert not is_collapsed(page)
                    page.keyboard.press("Escape")
                    page.wait_for_function(
                        "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')",
                        timeout=1500)
                    wait_toolbar_state(page, True)
                    expect(page.locator(".session-screen")).to_be_focused()
                    assert not escape_forwarded_since(page, start)
                    cm = toolbar_metrics(page)
                    assert cm["collapsed"] and cm["toolbarAriaHidden"] == "true" \
                        and cm["toolbarInert"] is True, cm
                    assert cm["revealStyle"]["visibility"] == "visible" \
                        and cm["revealStyle"]["opacity"] > 0.5, cm
                    assert cm["reveal"] and cm["reveal"]["width"] >= 40 \
                        and cm["reveal"]["height"] >= 39.5, cm["reveal"]
                    page.screenshot(path=str(output / "ui-360x740-en-light-toolbar-collapsed.png"))
                    top_edge_pointer(page, 360, 740, True)
                    assert is_collapsed(page)
                    ensure_toolbar(page)
                    wait_toolbar_state(page, False)
                    page.mouse.move(4, height // 2)
                    page.screenshot(path=str(output / "ui-360x740-en-light-toolbar-expanded.png"))
                    # Keyboard operation opens the overflow, reaches Settings,
                    # and follows drawer/menu/panel Escape priority.
                    assert focus_element(page, ".toolbar__more")
                    page.keyboard.press("Enter")
                    expect(page.locator("#toolbar-secondary")).to_be_visible(timeout=2000)
                    expect(page.locator(".toolbar__more")).to_have_attribute("aria-expanded", "true")
                    page.keyboard.press("Tab")
                    focused = active_focus(page)
                    assert focused["inToolbar"] and focused["label"] == "Reconnect", focused
                    for _ in range(8):
                        focused = active_focus(page)
                        if focused["inToolbar"] and focused["label"] == "Settings":
                            break
                        page.keyboard.press("Tab")
                    else:
                        raise AssertionError(f"Settings not reachable by Tab: {active_focus(page)}")
                    start = page.evaluate("() => window.uiKeyCalls.length")
                    page.keyboard.press("Enter")
                    drawer = page.locator(".el-drawer").filter(has_text="Session settings")
                    expect(drawer).to_be_visible(timeout=3000)
                    page.wait_for_timeout(350)
                    assert not is_collapsed(page)
                    page.keyboard.press("Escape")
                    expect(drawer).to_be_hidden(timeout=3000)
                    assert not is_collapsed(page) and page.locator("#toolbar-secondary").is_visible()
                    assert page.locator(".toolbar__more").get_attribute("aria-expanded") == "true"
                    assert not escape_forwarded_since(page, start)
                    page.keyboard.press("Escape")
                    expect(page.locator("#toolbar-secondary")).to_be_hidden(timeout=2000)
                    assert page.locator(".toolbar__more").get_attribute("aria-expanded") == "false"
                    expect(page.locator(".toolbar__more")).to_be_focused()
                    assert not is_collapsed(page)
                    assert not escape_forwarded_since(page, start)
                    page.keyboard.press("Escape")
                    page.wait_for_function(
                        "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')",
                        timeout=1500)
                    wait_toolbar_state(page, True)
                    expect(page.locator(".session-screen")).to_be_focused()
                    assert not escape_forwarded_since(page, start)
                    assert keys_since(page, start) == [], keys_since(page, start)
                    assert not errors, errors
                    continue
                page.locator(".toolbar__more").click()
                expect(page.locator("#toolbar-secondary")).to_be_hidden(timeout=2000)
            else:
                labels = {c["label"] for c in m["controls"]}
                assert {"Pin controls", "Reconnect", "Fullscreen", "Settings",
                        "Mute audio playback"} <= labels, (width, labels)
                if width in (1920, 3440):
                    reset_auto_hide(page)
                    page.screenshot(path=str(output / f"ui-{width}x{height}-en-light-toolbar.png"))
                    assert not is_collapsed(page), width
                if width == 768:
                    page.screenshot(path=str(output / "ui-768x700-en-light-toolbar.png"))

        # Leaving the narrow layout closes the overflow menu and resumes auto-hide.
        page.set_viewport_size({"width": 360, "height": 740})
        page.wait_for_timeout(180)
        ensure_toolbar(page)
        wait_toolbar_state(page, False)
        reset_auto_hide(page)
        page.locator(".toolbar__more").click()
        expect(page.locator("#toolbar-secondary")).to_be_visible(timeout=2000)
        m_open = toolbar_metrics(page)
        assert m_open["moreExpanded"] == "true" and m_open["secondaryVisible"], m_open
        page.set_viewport_size({"width": 1280, "height": 800})
        page.wait_for_function(
            "() => document.querySelector('.toolbar__more')?.getAttribute('aria-expanded') === 'false'",
            timeout=1500)
        m_resized = toolbar_metrics(page)
        assert not m_resized["moreVisible"] and m_resized["secondaryVisible"], m_resized
        assert not m_resized["collapsed"], m_resized
        page.mouse.move(4, 400)
        focus_screen(page)
        page.wait_for_function(
            "() => document.querySelector('#toolbar').classList.contains('toolbar--collapsed')", timeout=3500)
        wait_toolbar_state(page, True)
        assert not errors, errors
        print("PASS toolbar width/geometry matrix", flush=True)
    finally:
        context.close()


def exercise_toolbar_coarse_pointer(browser, url, root):
    context, page, errors = fresh_session(
        browser, url, root, {"width": 900, "height": 700}, has_touch=True)
    try:
        ensure_toolbar(page)
        coarse = page.evaluate("() => matchMedia('(any-pointer: coarse)').matches")
        print(f"coarse pointer emulation: {coarse}", flush=True)
        if not coarse:
            print("NOTE coarse pointer assertions skipped: Chromium did not report (any-pointer: coarse)", flush=True)
        else:
            m = toolbar_metrics(page)
            assert not m["moreVisible"] and m["secondaryVisible"], m
            assert_panel_layout(m, compact=True)
            assert_full_viewport_geometry(m)
            labels = {c["label"] for c in m["controls"]}
            assert {"Pin controls", "Reconnect", "Fullscreen", "Settings",
                    "Mute audio playback"} <= labels, labels
            assert_compact_action_controls(m, ["Mute audio playback", "Fullscreen"])
        assert not errors, errors
        if coarse:
            print("PASS toolbar coarse pointer targets", flush=True)
    finally:
        context.close()


def exercise_pointer_coalescing(browser, url, root):
    context, page, errors = fresh_session(browser, url, root, {"width": 1280, "height": 800})
    try:
        page.evaluate(SPY_MOUSE)
        page.evaluate(POINTER_HELPERS)

        # Synchronous hover moves stay pending until an animation frame, then
        # send only the newest position with its modifiers; local cursor state
        # still tracks the latest event immediately.
        page.evaluate("""() => {
          const { store, map, hover } = window.pointerTest;
          const points = [[200, 200], [400, 300], [600, 400], [820, 520]];
          const expected = map(...points.at(-1));
          window.uiMouseCalls = [];
          hover(...points[0], { shiftKey: true }); hover(...points[1], { ctrlKey: true });
          hover(...points[2]); hover(...points[3], { altKey: true, metaKey: true });
          window.pointerTest.sync = { count: window.uiMouseCalls.length,
            cursor: [store.cursor.x, store.cursor.y], local: store.cursorPositionLocal,
            expected: [expected.x, expected.y] };
        }""")
        sync = page.evaluate("() => window.pointerTest.sync")
        assert sync["count"] == 0, sync
        assert sync["local"] is True and sync["cursor"] == sync["expected"], sync
        page.evaluate("() => window.pointerTest.waitFrame()")
        calls = page.evaluate("() => window.uiMouseCalls")
        assert len(calls) == 1 and calls[0][:3] == [0, *sync["expected"]], calls
        assert calls[0][3] == {"alt": True, "ctrl": False, "shift": False, "command": True}, calls

        # A click supersedes pending hover and stays at the exact click point.
        page.evaluate("() => { window.uiMouseCalls = []; }")
        page.evaluate("""() => {
          const { store, map, hover, fire } = window.pointerTest;
          hover(300, 260);
          hover(420, 340);
          const click = map(640, 420);
          fire('pointerdown', 640, 420, { button: 0, buttons: 1 });
          fire('pointerup', 640, 420, { button: 0, buttons: 0 });
          window.pointerTest.click = { point: [click.x, click.y], cursor: [store.cursor.x, store.cursor.y],
            calls: window.uiMouseCalls.slice() };
        }""")
        click = page.evaluate("() => window.pointerTest.click")
        assert click["cursor"] == click["point"], click
        assert [c[:3] for c in click["calls"]] == [
            [8, *click["point"]], [9, *click["point"]], [10, *click["point"]],
        ], click
        page.evaluate("() => window.pointerTest.waitFrame()")
        assert page.evaluate("() => window.uiMouseCalls.length") == 3

        # Held-button drag moves are immediate and never coalesced or dropped.
        page.evaluate("() => { window.uiMouseCalls = []; }")
        page.evaluate("""() => {
          const { store, map, fire } = window.pointerTest;
          const start = map(300, 300), mid = map(380, 350), end = map(520, 410);
          fire('pointerdown', 300, 300, { button: 0, buttons: 1 });
          fire('pointermove', 380, 350, { buttons: 1 });
          fire('pointermove', 520, 410, { buttons: 1 });
          fire('pointerup', 520, 410, { button: 0, buttons: 0 });
          window.pointerTest.drag = { start: [start.x, start.y], mid: [mid.x, mid.y],
            end: [end.x, end.y], cursor: [store.cursor.x, store.cursor.y], calls: window.uiMouseCalls.slice() };
        }""")
        drag = page.evaluate("() => window.pointerTest.drag")
        assert drag["cursor"] == drag["end"], drag
        assert [c[:3] for c in drag["calls"]] == [
            [8, *drag["start"]], [9, *drag["start"]],
            [8, *drag["mid"]], [8, *drag["end"]], [10, *drag["end"]],
        ], drag

        # Wheel input supersedes pending hover with its exact position first.
        page.evaluate("() => { window.uiMouseCalls = []; }")
        page.evaluate("""() => {
          const { store, map, hover, fire } = window.pointerTest;
          hover(200, 220);
          hover(300, 280);
          const at = map(500, 360);
          fire('wheel', 500, 360, { deltaX: 0, deltaY: 120 });
          window.pointerTest.wheel = { point: [at.x, at.y], cursor: [store.cursor.x, store.cursor.y],
            calls: window.uiMouseCalls.slice() };
        }""")
        wheel = page.evaluate("() => window.pointerTest.wheel")
        assert wheel["cursor"] == wheel["point"], wheel
        assert [c[:3] for c in wheel["calls"]] == [
            [0, *wheel["point"]], [35, 0, -1],
        ], wheel
        page.evaluate("() => window.pointerTest.waitFrame()")
        assert page.evaluate("() => window.uiMouseCalls.length") == 2

        def dropped_after(setup):
            page.evaluate("() => { window.uiMouseCalls = []; }")
            page.evaluate(setup)
            page.evaluate("() => window.pointerTest.waitFrame()")
            assert page.evaluate("() => window.uiMouseCalls.length") == 0

        dropped_after("""() => {
          const { hover, fire } = window.pointerTest;
          hover(240, 240); hover(340, 340);
          fire('pointercancel', 340, 340, { buttons: 0 });
        }""")
        dropped_after("""() => {
          const { store, hover } = window.pointerTest;
          hover(260, 260); hover(360, 360); store.setDisplayMode('actual');
        }""")
        page.evaluate("() => window.pointerTest.store.setDisplayMode('fit')")
        page.evaluate("() => window.pointerTest.waitFrame()")
        dropped_after("""() => {
          const { hover } = window.pointerTest;
          hover(280, 280); hover(380, 380); window.dispatchEvent(new Event('blur'));
        }""")
        dropped_after("""() => {
          const p = window.pointerTest;
          p.hover(300, 300); p.hover(400, 400); p.close();
        }""")
        assert not errors, errors
        print("PASS pointer hover coalescing", flush=True)
    finally:
        context.close()


def exercise_keyboard_layout(browser, url, root):
    context, page, errors = fresh_session(browser, url, root, {"width": 1280, "height": 800})
    try:
        ensure_toolbar(page)
        page.evaluate(SPY_KEYS)
        focus_screen(page)
        calls = page.evaluate("""() => {
          const start = window.uiKeyCalls.length;
          const fire = (type, init) => window.dispatchEvent(new KeyboardEvent(type, {
            bubbles: true, cancelable: true, ...init,
          }));
          fire('keydown', {code: 'KeyQ', key: 'й'});
          fire('keyup', {code: 'KeyQ', key: 'й'});
          fire('keydown', {code: 'KeyQ', key: 'Й', shiftKey: true});
          fire('keyup', {code: 'KeyQ', key: 'Й', shiftKey: true});
          fire('keydown', {code: 'Digit6', key: ':', shiftKey: true});
          fire('keyup', {code: 'Digit6', key: ':', shiftKey: true});
          fire('keydown', {code: 'KeyQ', key: 'й'});
          fire('keydown', {code: 'KeyQ', key: 'Й', shiftKey: true, repeat: true});
          fire('keyup', {code: 'KeyQ', key: 'й'});
          fire('keydown', {code: 'KeyC', key: 'с', ctrlKey: true});
          fire('keyup', {code: 'KeyC', key: 'с', ctrlKey: true});
          for (const key of ['Dead', 'Process', 'Unidentified']) {
            fire('keydown', {code: 'KeyQ', key});
          }
          return window.uiKeyCalls.slice(start);
        }""")
        expected = [
            ["й", True], ["й", False],
            ["Й", True], ["Й", False],
            [":", True], [":", False],
            ["й", True], ["й", False], ["й", False],
            ["VK_C", True], ["VK_C", False],
        ]
        assert calls == expected, calls
        assert not errors, errors
        print("PASS keyboard layout and shortcut forwarding", flush=True)
    finally:
        context.close()


def quality_monitor_value(page, label):
    row = page.locator(".quality-monitor dt").filter(has_text=label)
    expect(row).to_have_count(1)
    return row.locator("xpath=following-sibling::dd[1]")


def exercise_quality_monitor_route(browser, url, root, output):
    context, page, errors = fresh_session(browser, url, root, {"width": 1280, "height": 800})
    try:
        monitor = page.locator(".quality-monitor")
        expect(monitor).to_be_visible()
        assert page.evaluate(
            "() => getComputedStyle(document.querySelector('.quality-monitor')).pointerEvents") == "none"
        route = quality_monitor_value(page, "Route")
        expect(route).to_have_text("—")

        def emit_connection(payload):
            page.evaluate("payload => videoFixture.store.handleEvent({ name: 'connection_ready', payload })", payload)

        emit_connection({"secure": True, "direct": True,
                         "route": {"transport": "direct", "local": "host", "remote": "srflx"}})
        expect(route).to_have_text("Direct")
        monitor_text = monitor.inner_text()
        assert "host" not in monitor_text and "srflx" not in monitor_text, monitor_text
        page.screenshot(path=str(output / "ui-1280x800-en-light-quality-route.png"))

        page.evaluate("() => videoFixture.store.setLang('ru')")
        expect(quality_monitor_value(page, "Маршрут")).to_have_text("Прямой")
        page.evaluate("() => videoFixture.store.setLang('zh')")
        expect(quality_monitor_value(page, "路由")).to_have_text("直连")
        page.evaluate("() => videoFixture.store.setLang('en')")
        expect(route).to_have_text("Direct")

        emit_connection({"secure": True, "direct": False, "route": {"transport": "relay"}})
        expect(route).to_have_text("Relay")
        page.evaluate("() => videoFixture.store.setLang('ru')")
        expect(quality_monitor_value(page, "Маршрут")).to_have_text("Ретрансляция")
        page.evaluate("() => videoFixture.store.setLang('zh')")
        expect(quality_monitor_value(page, "路由")).to_have_text("中继")
        page.evaluate("() => videoFixture.store.setLang('en')")
        expect(route).to_have_text("Relay")

        emit_connection({"secure": True, "direct": True})
        expect(route).to_have_text("Direct")
        emit_connection({"secure": False, "direct": False})
        expect(route).to_have_text("Relay")
        emit_connection({"secure": True})
        expect(route).to_have_text("—")
        page.evaluate("() => { videoFixture.store.connectionReady = null }")
        expect(route).to_have_text("—")

        page.evaluate("""() => {
          const store = videoFixture.store;
          store.handleEvent({ name: 'supported_encoding', payload: { h264: false, h265: false, vp8: true, av1: true } });
          store.handleEvent({ name: 'available_codecs', payload: ['av1', 'vp9', 'h264', 'vp8'] });
          store.setSetting('codec-preference', 'h264');
        }""")
        drawer = open_settings(page)
        codec_row = drawer.locator(".settings__row").filter(has_text="Video codec preference")
        expect(codec_row).to_have_count(1)
        expect(codec_row.locator(".el-select__placeholder")).to_have_text("Auto")
        codec_row.locator(".el-select__wrapper").click()
        expect(page.locator(".el-select__popper:visible")).to_be_visible(timeout=3000)
        options = page.evaluate("""() => [...document.querySelectorAll('.el-select__popper .el-select-dropdown__item')]
          .filter(el => el.getClientRects().length)
          .map(el => ({ label: el.textContent.trim(),
            disabled: el.classList.contains('is-disabled') || el.getAttribute('aria-disabled') === 'true' }))""")
        assert options == [
            {"label": "Auto", "disabled": False},
            {"label": "AV1", "disabled": False},
            {"label": "VP9", "disabled": False},
            {"label": "H264", "disabled": True},
            {"label": "H265", "disabled": True},
            {"label": "VP8", "disabled": False},
        ], options
        page.screenshot(path=str(output / "ui-1280x800-en-light-codec-settings.png"))
        page.evaluate("""async () => {
          const { remoteSession } = await import('/webclient/ui/src/session/remote-session.ts');
          let preference;
          window.codecCalls = [];
          remoteSession.cycle = {
            connection: {
              setCodecPreference(value) { window.codecCalls.push(value); preference = value; },
              getOption(name) { return name === 'codec-preference' ? preference : undefined; },
            },
          };
        }""")
        page.locator(".el-select__popper:visible .el-select-dropdown__item").filter(has_text="VP8").click()
        assert page.evaluate("() => window.codecCalls") == ["vp8"]
        assert page.evaluate("() => videoFixture.store.settings['codec-preference']") == "vp8"
        expect(codec_row.locator(".el-select__placeholder")).to_have_text("VP8")
        close_settings(page)
        assert not errors, errors
        print("PASS quality monitor route and peer-aware codec settings", flush=True)
    finally:
        context.close()


def exercise_toolbar_overlay(browser, url, root, output):
    exercise_toolbar_auto_hide(browser, url, root, output)
    exercise_toolbar_blockers(browser, url, root)
    exercise_toolbar_widths(browser, url, root, output)
    exercise_toolbar_coarse_pointer(browser, url, root)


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
                exercise_pointer_coalescing(browser,url,root)
                exercise_toolbar_overlay(browser,url,root,output)
                exercise_keyboard_layout(browser,url,root)
                exercise_quality_monitor_route(browser,url,root,output)
        finally:
            browser.close()
