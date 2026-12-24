// Pointer -> RustDesk MouseEvent conversion. Masks replicate the legacy
// bridge's "send_mouse" handler (retired globals.js, the Dart page's window
// API): type bits down=1, up=2, wheel=3 and button bits left=1<<3, right=2<<3,
// wheel/middle=4<<3.
import { animationFrameScheduler, FrameCoalescer, type FrameScheduler } from '@core/frame-coalescer'

export interface Rect {
  left: number
  top: number
  width: number
  height: number
}

export interface Size {
  width: number
  height: number
}

export interface MouseModifiers {
  alt: boolean
  ctrl: boolean
  shift: boolean
  command: boolean
}

export type PointerKind = 'down' | 'up' | 'move' | 'wheel'

export function buttonToButtons(button: number): number {
  switch (button) {
    case 0:
      return 1
    case 1:
      return 4
    case 2:
      return 2
    default:
      return 0
  }
}

export function pointerMask(kind: PointerKind, buttons: number): number {
  const typeBits = kind === 'down' ? 1 : kind === 'up' ? 2 : kind === 'wheel' ? 3 : 0
  let buttonBits = 0
  if (kind === 'wheel') {
    buttonBits = 4 << 3
  } else {
    if (buttons & 1) buttonBits |= 1 << 3
    if (buttons & 2) buttonBits |= 2 << 3
    if (buttons & 4) buttonBits |= 4 << 3
  }
  return typeBits | buttonBits
}

export function modifiersFrom(e: {
  altKey?: boolean
  ctrlKey?: boolean
  shiftKey?: boolean
  metaKey?: boolean
}): MouseModifiers {
  return {
    alt: !!e.altKey,
    ctrl: !!e.ctrlKey,
    shift: !!e.shiftKey,
    command: !!e.metaKey,
  }
}

export type DisplayMode = 'fit' | 'actual'

export function actualDisplaySize(remote: Size, dpr: number): Size {
  const scale = Number.isFinite(dpr) && dpr > 0 ? dpr : 1
  return { width: remote.width / scale, height: remote.height / scale }
}

export function displayRect(container: Rect, remote: Size, mode: DisplayMode, dpr: number): Rect {
  if (mode === 'fit') return fitDisplayRect(container, remote)
  const size = actualDisplaySize(remote, dpr)
  return { left: container.left + (container.width - size.width) / 2,
    top: container.top + (container.height - size.height) / 2, ...size }
}

// Aspect-fit content box inside the letterboxed canvas container.
export function fitDisplayRect(container: Rect, remote: Size): Rect {
  if (!remote.width || !remote.height) return { ...container }
  const scale = Math.min(container.width / remote.width, container.height / remote.height)
  const width = remote.width * scale
  const height = remote.height * scale
  return {
    left: container.left + (container.width - width) / 2,
    top: container.top + (container.height - height) / 2,
    width,
    height,
  }
}

// round(offset / rect * remoteDims), clamped to the remote display bounds.
export function mapPointer(
  clientX: number, clientY: number, rect: Rect, remote: Size,
  origin = { x: 0, y: 0 }
): { x: number; y: number } {
  const x = rect.width ? Math.round(((clientX - rect.left) / rect.width) * remote.width) : 0
  const y = rect.height ? Math.round(((clientY - rect.top) / rect.height) * remote.height) : 0
  return { x: origin.x + clamp(x, remote.width), y: origin.y + clamp(y, remote.height) }
}

function clamp(value: number, max: number): number {
  return Math.max(0, Math.min(Math.max(0, max - 1), value))
}

// The legacy wheel handler sends only the (inverted) sign of the scroll
// delta, never the magnitude.
export function wheelDelta(deltaX: number, deltaY: number): { x: number; y: number } {
  return {
    x: deltaX === 0 ? 0 : -Math.sign(deltaX),
    y: deltaY === 0 ? 0 : -Math.sign(deltaY),
  }
}

// Pair only button-downs actually sent to the peer with their releases.
// Cancellation does not require the current display rectangle: the host
// applies the release at its last absolute move.
type Point = { x: number; y: number }
type SendMouse = (mask: number, x: number, y: number, mods: MouseModifiers) => void
const noModifiers = { alt: false, ctrl: false, shift: false, command: false }

interface HoverMove {
  position: Point
  mods: MouseModifiers
}

export class ForwardedPointer {
  private held = new Map<number, { buttons: number; position: Point }>()
  private readonly hover: FrameCoalescer<HoverMove>

  private readonly send: SendMouse

  constructor(send: SendMouse, scheduler: FrameScheduler = animationFrameScheduler) {
    this.send = send
    this.hover = new FrameCoalescer(
      scheduler,
      move => this.send(pointerMask('move', 0), move.position.x, move.position.y, move.mods),
      () => {},
    )
  }

  down(id: number, button: number, position: Point, mods: MouseModifiers): void {
    // The down and its held-button move carry the exact new position.
    this.hover.cancel()
    const bit = buttonToButtons(button)
    const previous = this.held.get(id)?.buttons ?? 0
    if (!bit || (previous & bit)) return
    const buttons = previous | bit
    this.send(pointerMask('move', buttons), position.x, position.y, mods)
    this.send(pointerMask('down', bit), position.x, position.y, mods)
    this.held.set(id, { buttons, position })
  }

  move(id: number, buttons: number, position: Point, mods: MouseModifiers): boolean {
    const held = this.held.get(id)
    // Never resume a cancelled drag merely because a physical button is
    // still held when the new target becomes ready.
    if (buttons && !held) {
      this.hover.cancel()
      return false
    }
    if (!held && buttons === 0 && this.held.size === 0) {
      this.hover.push({ position: { x: position.x, y: position.y }, mods: { ...mods } })
      return true
    }
    this.hover.cancel()
    if (held) held.position = position
    this.send(pointerMask('move', buttons & (held?.buttons ?? 0)), position.x, position.y, mods)
    if (held) this.releaseBits(id, held.buttons & ~buttons, mods)
    return true
  }

  up(id: number, button: number, buttons: number, mods: MouseModifiers): void {
    const held = this.held.get(id)
    if (!held) {
      this.hover.flush()
      return
    }
    this.hover.cancel()
    this.releaseBits(id, buttonToButtons(button) | (held.buttons & ~buttons), mods)
  }

  wheel(position: Point, delta: Point, mods: MouseModifiers): void {
    // The prepended move positions the host exactly before the wheel event.
    this.hover.cancel()
    this.send(pointerMask('move', 0), position.x, position.y, mods)
    this.send(pointerMask('wheel', 0), delta.x, delta.y, mods)
  }

  flushHover(): void {
    this.hover.flush()
  }

  cancelHover(): void {
    this.hover.cancel()
  }

  cancel(id?: number): void {
    this.hover.cancel()
    for (const [pointer, held] of this.held) {
      if (id === undefined || pointer === id) this.releaseBits(pointer, held.buttons, noModifiers)
    }
  }

  private releaseBits(id: number, bits: number, mods: MouseModifiers): void {
    const held = this.held.get(id)
    if (!held) return
    const releasing = held.buttons & bits
    // Clear first so cancel/lostpointercapture cannot duplicate releases.
    held.buttons &= ~releasing
    if (!held.buttons) this.held.delete(id)
    for (const bit of [1, 2, 4]) {
      if (!(releasing & bit)) continue
      try {
        this.send(pointerMask('up', bit), held.position.x, held.position.y, mods)
      } catch {
        // The connection may already have closed. Do not retain local state
        // or interfere with the remaining releases / session transition.
      }
    }
  }
}
