// Clipboard write with the legacy bridge's fallback chain (the retired
// globals.js copyToClipboard): navigator.clipboard (secure contexts) ->
// IE clipboardData -> textarea + document.execCommand('copy').
//
// The browser surface is injected so node tests can exercise the path
// selection without a DOM. The legacy bridge itself is not imported: it was a
// side-effect module installing the window API for the Dart page, retired
// together with the Dart entry.

export interface ClipboardTextarea {
  style: Record<string, string>
  textContent: string
  select(): void
}

export interface ClipboardDocument {
  queryCommandSupported?: (command: string) => boolean
  createElement(tag: string): ClipboardTextarea
  execCommand?: (command: string) => boolean
  body: {
    appendChild(el: ClipboardTextarea): void
    removeChild(el: ClipboardTextarea): void
  }
}

export interface ClipboardEnv {
  isSecureContext?: boolean
  clipboard?: { writeText(text: string): Promise<void> }
  clipboardData?: { setData(format: string, text: string): boolean }
  document?: ClipboardDocument
  warn?: (...args: unknown[]) => void
}

// Reads the live browser objects lazily: importing this module in node (the
// test runner) must not touch window/document.
export function browserClipboardEnv(): ClipboardEnv {
  if (typeof window === 'undefined' || typeof document === 'undefined') return {}
  const legacy = (window as unknown as {
    clipboardData?: { setData(format: string, text: string): boolean }
  }).clipboardData
  const nav = typeof navigator !== 'undefined' ? navigator : undefined
  return {
    isSecureContext: window.isSecureContext,
    clipboard: nav?.clipboard,
    clipboardData: legacy?.setData
      ? { setData: (format, text) => legacy.setData(format, text) }
      : undefined,
    document: document as unknown as ClipboardDocument,
    warn: (...args) => console.warn(...args),
  }
}

export async function copyTextToClipboard(
  text: string,
  env: ClipboardEnv = browserClipboardEnv(),
  isCurrent: () => boolean = () => true
): Promise<boolean> {
  if (!isCurrent()) return false
  if (env.isSecureContext && env.clipboard?.writeText) {
    try {
      await env.clipboard.writeText(text)
      return true
    } catch (error) {
      // The browser write cannot be aborted, but a stale attempt must not retry.
      if (!isCurrent()) return false
      env.warn?.('Copy to clipboard via navigator.clipboard failed; falling back.', error)
    }
  }
  if (env.clipboardData?.setData) {
    try {
      return !!env.clipboardData.setData('Text', text)
    } catch {
      return false
    }
  }
  const doc = env.document
  if (doc?.queryCommandSupported?.('copy') && doc.execCommand) {
    const textarea = doc.createElement('textarea')
    textarea.textContent = text
    // Prevent scrolling to the bottom of the page in Microsoft Edge.
    textarea.style.position = 'fixed'
    doc.body.appendChild(textarea)
    textarea.select()
    try {
      return !!doc.execCommand('copy')
    } catch (error) {
      env.warn?.('Copy to clipboard failed.', error)
      return false
    } finally {
      doc.body.removeChild(textarea)
    }
  }
  return false
}
