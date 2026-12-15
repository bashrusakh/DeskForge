// Base URL for the web client's static assets (decode/audio workers and the
// wasm they load next to their own script).
//
// The legacy Dart page is served with <base href="/webclient/">, so
// document.baseURI already points at the web root. The Vue shell is served
// from /webclient/ui/ without a <base> element; its index.html sets
// window.__DESKFORGE_WEB_ROOT__ to the web root before the bundle loads.

declare global {
  interface Window {
    __DESKFORGE_WEB_ROOT__?: string;
  }
}

// Pure resolution, unit-tested without a DOM: an explicitly configured root
// wins (resolved against the document base so relative values like
// "/webclient/" work), otherwise the document base is used unchanged.
export function resolveWebRoot(baseUri: string, configured?: unknown): string {
  if (typeof configured === "string" && configured) {
    try {
      return new URL(configured, baseUri).href;
    } catch {
      // Not resolvable against the document base; keep the page default.
    }
  }
  return baseUri;
}

export function webRoot(): string {
  return resolveWebRoot(document.baseURI, window.__DESKFORGE_WEB_ROOT__);
}

// Absolute URL for a file that ships at the web root (yuv.js, libopus.js, ...).
export function webAssetUrl(file: string): URL {
  return new URL(file, webRoot());
}
