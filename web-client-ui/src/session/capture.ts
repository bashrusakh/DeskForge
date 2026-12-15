// Keyboard-capture policy for the remote canvas. While the session owns
// focus, Tab is forwarded to the peer, so keyboard-only users need a
// discoverable way out: Escape is still sent to the remote, then local
// capture is released and the canvas leaves the tab order until it is
// clicked again. Overlays, dialogs, editable fields and fullscreen keep
// their existing Escape precedence.

export interface CaptureKeyState {
  phase: string
  focused: boolean
  released: boolean
  composing: boolean
  hasMsgbox: boolean
  inOverlay: boolean
  editable: boolean
}

export function canCaptureKey(state: CaptureKeyState): boolean {
  return (
    state.phase === 'session' &&
    state.focused &&
    !state.released &&
    !state.composing &&
    !state.hasMsgbox &&
    !state.inOverlay &&
    !state.editable
  )
}

// Fullscreen: the browser consumes Escape to exit, so it must not also be
// forwarded or trigger a capture release.
export function releasesCapture(code: string, fullscreen: boolean): boolean {
  return code === 'Escape' && !fullscreen
}

// Minimal IME path: a finished composition becomes text input, an empty one
// (e.g. a cancelled composition) is ignored, and nothing is sent when
// capture is inactive.
export function compositionInput(data: string | null | undefined, capturing: boolean): string | null {
  if (!capturing) return null
  const text = String(data ?? '')
  return text ? text : null
}
