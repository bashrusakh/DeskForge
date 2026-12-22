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


def exercise(browser, url, root, output, revision, lang, viewport, software):
    context = browser.new_context(viewport=viewport, color_scheme="dark", locale=lang)
    page = context.new_page()
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    try:
        page.goto(url, wait_until="networkidle")
        expect(page.locator(".app")).to_be_visible(timeout=30000)
        # Vite's non-root development base can rewrite static script URLs.
        # Load the exact shipped YUVCanvas asset explicitly in the fixture.
        if not page.evaluate("() => !!window.YUVCanvas"):
            page.add_script_tag(path=str(root / "api/resources/web/yuv-canvas-1.2.6.js"))
        page.evaluate(SETUP, {"lang": lang, "software": software})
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
        finally:
            browser.close()
