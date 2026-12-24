// KeyboardEvent -> virtual-key names understood by the core KEY_MAP
// (api/resources/web/js/src/gen_js_from_hbb.ts). Printable keys use the
// layout-dependent KeyboardEvent.key; physical codes map shortcuts,
// modifiers and named keys. KEY_MAP values are VK_* names, modifier names
// (RShift, RAlt, Meta, ...) or literal characters; common.ts mapKey() falls
// back to the name itself, so a single-character name reaches KeyEvent.chr/unicode.

export interface KeyChord {
  code: string
  key?: string
  altKey?: boolean
  ctrlKey?: boolean
  shiftKey?: boolean
  metaKey?: boolean
  repeat?: boolean
  isComposing?: boolean
}

export interface MappedKey {
  name: string
  alt: boolean
  ctrl: boolean
  shift: boolean
  command: boolean
}

function table(count: number, entry: (i: number) => [string, string]): Record<string, string> {
  const out: Record<string, string> = {}
  for (let i = 0; i < count; i++) {
    const [code, name] = entry(i)
    out[code] = name
  }
  return out
}

const CODE_MAP: Record<string, string> = {
  ...table(26, (i) => {
    const letter = String.fromCharCode(65 + i)
    return [`Key${letter}`, `VK_${letter}`]
  }),
  ...table(10, (i) => [`Digit${i}`, `VK_${i}`]),
  ...table(10, (i) => [`Numpad${i}`, `VK_NUMPAD${i}`]),
  ...table(12, (i) => [`F${i + 1}`, `VK_F${i + 1}`]),
  Comma: 'VK_COMMA',
  Period: '.',
  Slash: 'VK_SLASH',
  Semicolon: 'VK_SEMICOLON',
  Quote: 'VK_QUOTE',
  BracketLeft: 'VK_LBRACKET',
  BracketRight: 'VK_RBRACKET',
  Backslash: 'VK_BACKSLASH',
  Minus: 'VK_MINUS',
  Equal: 'VK_PLUS',
  Enter: 'VK_RETURN',
  NumpadEnter: 'VK_RETURN',
  Escape: 'VK_ESCAPE',
  Backspace: 'VK_BACK',
  Tab: 'VK_TAB',
  Space: 'VK_SPACE',
  Delete: 'VK_DELETE',
  Insert: 'VK_INSERT',
  Home: 'VK_HOME',
  End: 'VK_END',
  PageUp: 'VK_PRIOR',
  PageDown: 'VK_NEXT',
  ArrowLeft: 'VK_LEFT',
  ArrowUp: 'VK_UP',
  ArrowRight: 'VK_RIGHT',
  ArrowDown: 'VK_DOWN',
  ShiftLeft: 'VK_SHIFT',
  ShiftRight: 'RShift',
  ControlLeft: 'VK_CONTROL',
  ControlRight: 'RControl',
  AltLeft: 'VK_MENU',
  AltRight: 'RAlt',
  MetaLeft: 'Meta',
  MetaRight: 'RWin',
  CapsLock: 'VK_CAPITAL',
  ContextMenu: 'Apps',
  Pause: 'VK_PAUSE',
  PrintScreen: 'VK_SNAPSHOT',
  NumpadAdd: 'VK_ADD',
  NumpadSubtract: 'VK_SUBTRACT',
  NumpadMultiply: 'VK_MULTIPLY',
  NumpadDivide: 'VK_DIVIDE',
  NumpadDecimal: 'VK_DECIMAL',
}

export function keyNameForCode(code: string): string | undefined {
  return CODE_MAP[code]
}

const MODIFIER_CODES = new Set([
  'ShiftLeft',
  'ShiftRight',
  'ControlLeft',
  'ControlRight',
  'AltLeft',
  'AltRight',
  'MetaLeft',
  'MetaRight',
])

// Always-reserved function keys and primary-modifier combos the browser or
// OS owns (reload, fullscreen, devtools, tab/window management, find, print,
// save, zoom). These are neither forwarded nor preventDefault'ed.
const RESERVED_CODES = new Set(['F5', 'F11', 'F12'])
const DEVTOOLS_CODES = new Set(['KeyI', 'KeyJ', 'KeyC'])
const PRIMARY_RESERVED = new Set([
  'KeyW',
  'KeyT',
  'KeyN',
  'KeyR',
  'KeyL',
  'KeyO',
  'KeyS',
  'KeyP',
  'KeyF',
  'KeyJ',
  'KeyH',
  'KeyD',
  'KeyU',
  'Tab',
  'PageUp',
  'PageDown',
  'Equal',
  'Minus',
  'Digit0',
])
const ALT_RESERVED = new Set(['ArrowLeft', 'ArrowRight', 'Home'])

export function isBrowserReserved(e: KeyChord): boolean {
  if (RESERVED_CODES.has(e.code)) return true
  if (e.ctrlKey && e.shiftKey && DEVTOOLS_CODES.has(e.code)) return true
  if ((e.ctrlKey || e.metaKey) && PRIMARY_RESERVED.has(e.code)) return true
  if (e.metaKey && !MODIFIER_CODES.has(e.code)) return true
  if (e.altKey && ALT_RESERVED.has(e.code)) return true
  return false
}

const IGNORED_KEY_VALUES = new Set(['Dead', 'Process', 'Unidentified'])
const CONTROL_CHARACTER = /[\u0000-\u001f\u007f-\u009f]/

function isIgnoredKeyValue(key: string | undefined): boolean {
  if (key === undefined) return false
  return IGNORED_KEY_VALUES.has(key) || (key.length === 1 && CONTROL_CHARACTER.test(key))
}

// Shortcuts keep physical code mapping; Space and numpad keys keep their
// named control mapping. Only plain/Shift printable text follows the layout.
function layoutKeyName(e: KeyChord): string | undefined {
  if (e.ctrlKey || e.altKey || e.metaKey || e.code === 'Space' || e.code.startsWith('Numpad')) {
    return undefined
  }
  const key = e.key
  if (typeof key !== 'string' || key.length !== 1 || key === ' ' || CONTROL_CHARACTER.test(key)) {
    return undefined
  }
  return key
}

function mappedKey(name: string, e: KeyChord): MappedKey {
  return {
    name,
    alt: !!e.altKey,
    ctrl: !!e.ctrlKey,
    shift: !!e.shiftKey,
    command: !!e.metaKey,
  }
}

function resolveKeyEvent(e: KeyChord, storedName?: string): MappedKey | null {
  if (e.isComposing || isBrowserReserved(e)) return null
  if (storedName !== undefined) return mappedKey(storedName, e)
  if (isIgnoredKeyValue(e.key)) return null
  const name = layoutKeyName(e) ?? keyNameForCode(e.code)
  return name ? mappedKey(name, e) : null
}

export function mapKeyEvent(e: KeyChord): MappedKey | null {
  return resolveKeyEvent(e)
}

// Tracks the exact mapped name sent on key-down per physical code so repeat,
// key-up and capture release agree even if the layout changes while held.
export class ForwardedKeys {
  private readonly names = new Map<string, string>()

  press(e: KeyChord): MappedKey | null {
    if (e.repeat) {
      const name = this.names.get(e.code)
      return name === undefined ? null : resolveKeyEvent(e, name)
    }
    const key = mapKeyEvent(e)
    if (key) this.names.set(e.code, key.name)
    return key
  }

  release(e: KeyChord): MappedKey | null {
    const name = this.names.get(e.code)
    if (name === undefined) return null
    this.names.delete(e.code)
    return mappedKey(name, e)
  }

  releaseAll(): string[] {
    const names = [...this.names.values()]
    this.names.clear()
    return names
  }
}

// Key-down flags for the core KeyEvent contract: `down` is the key state,
// `press` is a click (down and up). The first key-down is a state change;
// an auto-repeat is a click; the key-up is a plain release (handled by the
// caller). Mirrors the desktop client's legacy keyboard mode.
export function keyDownFlags(e: { repeat?: boolean }): { down: boolean; press: boolean } {
  return e.repeat ? { down: false, press: true } : { down: true, press: false }
}
