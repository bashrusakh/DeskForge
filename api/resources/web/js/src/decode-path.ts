// Presentation-facing decode path. The connection logs a free-form path
// ("ogv-vp9", "webcodecs(av1+vp9)+ogv-vp9", ...); sinks only need to know
// which codecs WebCodecs actually decodes, or that only the OGV VP9
// fallback is active. Keeping the codec list (instead of collapsing every
// WebCodecs path to VP9) lets the UI show e.g. AV1 vs VP9 sessions.

export type DecodePath = "ogv-vp9" | `webcodecs:${string}`;

export function toDecodePath(path: string): DecodePath {
  const match = /^webcodecs\(([^)]*)\)/.exec(path);
  if (!match) return "ogv-vp9";
  const codecs = match[1].split("+").filter(Boolean);
  return codecs.length ? `webcodecs:${codecs.join("+")}` : "ogv-vp9";
}
