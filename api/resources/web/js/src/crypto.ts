// Sodium-backed crypto helpers for the connection handshake and the
// websocket transport. Split out of the retired Dart bridge (dart-bridge.ts):
// the Vue client imports them directly instead of going through the
// window-level bridge.
import _sodium from "libsodium-wrappers";

let sodium: any;

async function getSodium(): Promise<any> {
  if (!sodium) {
    await _sodium.ready;
    sodium = _sodium;
  }
  return sodium;
}

export async function verify(signed: Uint8Array, pk: Uint8Array | string): Promise<any> {
  const lib = await getSodium();
  if (typeof pk == "string") {
    pk = decodeBase64(pk);
  }
  return lib.crypto_sign_open(signed, pk);
}

export function decodeBase64(pk: string): Uint8Array {
  return sodium.from_base64(pk, sodium.base64_variants.ORIGINAL);
}

export function genBoxKeyPair(): [Uint8Array, Uint8Array] {
  const pair = sodium.crypto_box_keypair();
  const sk = pair.privateKey;
  const pk = pair.publicKey;
  return [sk, pk];
}

export function genSecretKey(): Uint8Array {
  return sodium.crypto_secretbox_keygen();
}

export function seal(unsigned: Uint8Array, theirPk: Uint8Array, ourSk: Uint8Array): Uint8Array {
  const nonce = Uint8Array.from(Array(24).fill(0));
  return sodium.crypto_box_easy(unsigned, nonce, theirPk, ourSk);
}

function makeOnce(value: number): Uint8Array {
  const byteArray = Array(24).fill(0);

  for (let index = 0; index < byteArray.length && value > 0; index++) {
    const byte = value & 0xff;
    byteArray[index] = byte;
    value = (value - byte) / 256;
  }

  return Uint8Array.from(byteArray);
}

export function encrypt(unsigned: Uint8Array, nonce: number, key: Uint8Array): Uint8Array {
  return sodium.crypto_secretbox_easy(unsigned, makeOnce(nonce), key);
}

export function decrypt(signed: Uint8Array, nonce: number, key: Uint8Array): Uint8Array {
  return sodium.crypto_secretbox_open_easy(signed, makeOnce(nonce), key);
}
