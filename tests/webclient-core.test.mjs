import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { resolveWebRoot, webAssetUrl } from '../api/resources/web/js/src/web-root.ts';
import { toDecodePath } from '../api/resources/web/js/src/decode-path.ts';
import { peerOptionFlag, SHOW_REMOTE_CURSOR_DEFAULT } from '../api/resources/web/js/src/peer-options.ts';
import { qualityProfile } from '../api/resources/web/js/src/quality-profile.ts';
import { acceptsDisplayFrame } from '../api/resources/web/js/src/display-protocol.ts';
import { savePeers } from '../api/resources/web/js/src/peers-store.ts';

// The class method body, brace-matched from its declaration: source-level
// checks stay local instead of matching across unrelated methods.
function methodBody(source, signature) {
  const escaped = signature.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const start = source.search(new RegExp('^\\s{2}' + escaped, 'm'));
  assert.ok(start >= 0, `${signature} missing from connection.ts`);
  let depth = 0;
  for (let i = source.indexOf('{', start); i < source.length; i++) {
    if (source[i] === '{') depth++;
    else if (source[i] === '}' && --depth === 0) return source.slice(start, i + 1);
  }
  assert.fail(`unbalanced ${signature}`);
}

test('decode path label is re-reported after reconnect and codec death', () => {
  const connection = readFileSync(
    new URL('../api/resources/web/js/src/connection.ts', import.meta.url),
    'utf8'
  );
  // The label must not stay on the first logged path: reconnect / display
  // switch probes again, and a codec death changes the effective path.
  assert.match(methodBody(connection, 'loadVideoDecoder()'), /_decodePathLogged = false/);
  assert.match(methodBody(connection, 'close()'), /_decodePathLogged = false/);
  const dead = methodBody(connection, '_onCodecDead(');
  assert.match(dead, /_decodePathLogged = false/);
  assert.match(dead, /_logDecodePath\(/);
});

test('connection renders each frame through the session sink', () => {
  const connection = readFileSync(
    new URL('../api/resources/web/js/src/connection.ts', import.meta.url),
    'utf8'
  );
  assert.match(connection, /draw\(frame: YuvFrame\)[\s\S]{0,120}this\.context\.sink\.drawFrame\(frame\)/);
  // The Dart page's draw override channel is gone with the Dart entry.
  assert.doesNotMatch(connection, /dispatchDraw|setDraw\(|_draw\b/);
});

test('web root prefers the configured root and keeps the document base otherwise', () => {
  const vueBase = 'https://desk.example/webclient/ui/';
  assert.equal(resolveWebRoot(vueBase, '/webclient/'), 'https://desk.example/webclient/');
  assert.equal(resolveWebRoot(vueBase, 'https://cdn.example/client/'), 'https://cdn.example/client/');
  // Dart page: no configured global, <base href="/webclient/"> stays authoritative.
  assert.equal(resolveWebRoot('https://desk.example/webclient/', undefined), 'https://desk.example/webclient/');
  assert.equal(resolveWebRoot(vueBase, ''), vueBase);
  assert.equal(resolveWebRoot(vueBase, 42), vueBase);
});

test('worker assets resolve against the configured web root', () => {
  globalThis.document = { baseURI: 'https://desk.example/webclient/ui/' };
  globalThis.window = { __DESKFORGE_WEB_ROOT__: '/webclient/' };
  try {
    assert.equal(webAssetUrl('yuv.js').href, 'https://desk.example/webclient/yuv.js');
    assert.equal(webAssetUrl('libopus.js').href, 'https://desk.example/webclient/libopus.js');
    // Dart page (no configured global): document base wins unchanged.
    delete globalThis.window.__DESKFORGE_WEB_ROOT__;
    assert.equal(webAssetUrl('yuv.js').href, 'https://desk.example/webclient/ui/yuv.js');
    globalThis.document = { baseURI: 'https://desk.example/webclient/' };
    assert.equal(webAssetUrl('yuv.js').href, 'https://desk.example/webclient/yuv.js');
  } finally {
    delete globalThis.document;
    delete globalThis.window;
  }
});

test('decode path carries the actual WebCodecs codec list', () => {
  assert.equal(toDecodePath('webcodecs(av1+vp9)+ogv-vp9'), 'webcodecs:av1+vp9');
  assert.equal(toDecodePath('webcodecs(h264)+ogv-vp9'), 'webcodecs:h264');
  assert.equal(toDecodePath('webcodecs(vp9)'), 'webcodecs:vp9');
  // No WebCodecs pipeline: only the OGV VP9 fallback is active.
  assert.equal(toDecodePath('ogv-vp9'), 'ogv-vp9');
  assert.equal(toDecodePath('webcodecs()'), 'ogv-vp9');
});

test('savePeers ignores storage write failures', () => {
  const had = Object.prototype.hasOwnProperty.call(globalThis, 'localStorage');
  const original = globalThis.localStorage;
  const writes = [];
  globalThis.localStorage = {
    getItem: () => null,
    setItem: (key, value) => {
      writes.push([key, value]);
      throw new Error('QuotaExceededError'); // private mode / quota
    },
  };
  try {
    const peers = { abc: { info: { id: 'abc' } } };
    // The write is attempted with the same key and JSON shape, and the
    // failure is swallowed: callers see the unchanged void success value.
    assert.doesNotThrow(() => savePeers(peers));
    assert.equal(savePeers(peers), undefined);
    assert.deepEqual(writes, [['peers', JSON.stringify(peers)], ['peers', JSON.stringify(peers)]]);
  } finally {
    if (had) globalThis.localStorage = original;
    else delete globalThis.localStorage;
  }
});

test('login and toggle share the effective remote-cursor default', () => {
  const connection = readFileSync(new URL('../api/resources/web/js/src/connection.ts', import.meta.url), 'utf8');
  assert.equal(peerOptionFlag({}, 'show-remote-cursor', SHOW_REMOTE_CURSOR_DEFAULT), true);
  assert.equal(peerOptionFlag({ 'show-remote-cursor': false }, 'show-remote-cursor', SHOW_REMOTE_CURSOR_DEFAULT), false);
  assert.match(methodBody(connection, 'getOptionMessage()'), /peerOptionFlag\(this\.context\.options, "show-remote-cursor", SHOW_REMOTE_CURSOR_DEFAULT\)/);
  assert.match(methodBody(connection, 'toggleOption('), /peerOptionFlag\(this\.context\.options, name, name === "show-remote-cursor" && SHOW_REMOTE_CURSOR_DEFAULT\)/);
});


test('cursor_id zero is a valid present oneof value', () => {
  const connection = readFileSync(new URL('../api/resources/web/js/src/connection.ts', import.meta.url), 'utf8');
  assert.match(methodBody(connection, 'async msgLoop('), /msg\?\.cursor_id !== undefined/);
});

test('OGV loading drops and acknowledges early frames instead of using a closed decoder', () => {
  const connection = readFileSync(new URL('../api/resources/web/js/src/connection.ts', import.meta.url), 'utf8');
  const load = methodBody(connection, 'loadVideoDecoder()');
  assert.match(load, /this\._videoDecoder = undefined/);
  assert.match(load, /if \(generation !== this\._decoderGeneration\) \{\s*decoder\.close\(\)/);
  const video = methodBody(connection, 'handleVideoFrame(');
  assert.match(video, /if \(!this\._videoDecoder\) \{\s*this\._ogvAwaitingKey = true;\s*this\.sendVideoReceived\(\);\s*this\._requestRefresh\(\);\s*return;/);
});

// Guest sharing must not remove the account token used by HBBS require-login.
test('guest shares retain the rendezvous account authorization contract', () => {
  const connection = readFileSync(new URL('../api/resources/web/js/src/connection.ts', import.meta.url), 'utf8');
  const request = methodBody(connection, 'async _start(');
  assert.match(request, /token: localStorage\.getItem\("access_token"\) \|\| undefined/);
});

test('native quality profiles use the same validated mapping for login and live changes', () => {
  assert.deepEqual(qualityProfile('low'), { quality: 'low', fps: 15 });
  assert.deepEqual(qualityProfile('balanced'), { quality: 'balanced', fps: 30 });
  assert.deepEqual(qualityProfile('smooth'), { quality: 'low', fps: 30 });
  assert.deepEqual(qualityProfile('best'), { quality: 'best', fps: 30 });
  assert.equal(qualityProfile('constructor'), undefined);
  assert.equal(qualityProfile(undefined), undefined);
  const connection = readFileSync(new URL('../api/resources/web/js/src/connection.ts', import.meta.url), 'utf8');
  assert.match(methodBody(connection, 'getOptionMessage()'), /msg\.custom_fps = profile\.fps/);
  const live = methodBody(connection, 'setImageQuality(');
  assert.match(live, /if \(!profile\) return;[\s\S]*this\.setOption\("image-quality", value\)/);
  assert.match(live, /custom_fps: profile\.fps/);
});

test('topology updates use a separate event rather than repeating login', () => {
  const connection = readFileSync(new URL('../api/resources/web/js/src/connection.ts', import.meta.url), 'utf8');
  assert.match(methodBody(connection, 'async msgLoop('), /msg\?\.peer_info[\s\S]*name: "displays_changed", payload: msg\.peer_info\.displays/);
});

test('modern peer frames from a previous monitor are acknowledged and dropped before decoding', () => {
  assert.equal(acceptsDisplayFrame('1.2.4', 1, 0), false);
  assert.equal(acceptsDisplayFrame('1.5.5', 0, 1), false);
  assert.equal(acceptsDisplayFrame('1.5.5', 1, 1), true);
  // A legacy peer has no trustworthy display field; preserve its stream.
  assert.equal(acceptsDisplayFrame('1.2.3', 1, 0), true);
  assert.equal(acceptsDisplayFrame(undefined, 1, 0), true);
  const connection = readFileSync(new URL('../api/resources/web/js/src/connection.ts', import.meta.url), 'utf8');
  assert.match(methodBody(connection, 'handleVideoFrame('),
    /if \(!acceptsDisplayFrame\([^)]*\)\) \{\s*this\.sendVideoReceived\(\);\s*return;/);
  assert.match(methodBody(connection, 'handleMisc('),
    /this\._setDecoderDisplay\(display, width, height\);[\s\S]*this\.loadVideoDecoder\(\)/);
});
