// Opus decoding + PCM playback for the web client.
//
// The Opus worker is created lazily on first use instead of at import time,
// so pages that never enable audio never start a worker.
import PCMPlayer from "pcm-player";
import { webAssetUrl } from "./web-root";

let opusWorker: Worker | undefined;
let pcmPlayer: PCMPlayer | undefined;

function ensureOpusWorker(): Worker {
  if (!opusWorker) {
    // libopus.js resolves its own wasm next to the worker script.
    opusWorker = new Worker(webAssetUrl("libopus.js"));
    opusWorker.onmessage = (e) => {
      pcmPlayer?.feed(e.data);
    };
  }
  return opusWorker;
}

export function initAudio(channels: number, sampleRate: number): void {
  pcmPlayer = newAudioPlayer(channels, sampleRate);
  ensureOpusWorker().postMessage({ channels, sampleRate });
}

export function playAudio(packet: Uint8Array): void {
  ensureOpusWorker().postMessage(packet, [packet.buffer as ArrayBuffer]);
}

function newAudioPlayer(channels: number, sampleRate: number): PCMPlayer {
  // pcm-player 0.0.18 schedules its buffer flush from option.flushTime
  // (default 1000 ms); 2000 ms is the intended 2 s buffer. Its typings
  // mark every option required even though the runtime has defaults,
  // hence the cast.
  return new PCMPlayer({ channels, sampleRate, flushTime: 2000 } as any);
}
