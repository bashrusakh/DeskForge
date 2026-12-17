import * as sha256 from "fast-sha256";
import type { ShareCredential } from "./share";

function hash(parts: (string | Uint8Array)[]): Uint8Array {
  const hasher = new sha256.Hash();
  for (const part of parts) {
    hasher.update(typeof part === "string" ? new TextEncoder().encode(part) : part);
  }
  return hasher.digest();
}

// RustDesk's device salt and per-connection challenge are separate steps.
export function passwordHash(password: string, salt: string): Uint8Array {
  return hash([password, salt]);
}

export function credentialHash(credential: ShareCredential, salt: string): Uint8Array {
  return credential.kind === "hash" ? credential.value : passwordHash(credential.value, salt);
}

export function challengeResponse(password: Uint8Array, challenge: string): Uint8Array {
  return hash([password, challenge]);
}
