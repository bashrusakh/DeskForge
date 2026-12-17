// Command layer between the session chrome and the RemoteSession facade.
// Keeping every facade call in this pure module lets node tests assert each
// control's exact payload with a stub, without a browser or a Connection.
import type { Size } from './pointer.ts'

export interface ChromeFacade {
  close(): void
  reconnect(): void
  refresh(): void
  lockScreen(): void
  ctrlAltDel(): void
  switchDisplay(display: number): void
  changeDisplayResolution(size: Size): void
  setImageQuality(value: string): void
  setCodecPreference(value: string): void
  toggleOption(name: string): void
  setOption(name: string, value: any): void
  sendChat(text: string): void
}

export interface ChromeState {
  inputBlocked: boolean
  toggleInputBlocked(): void
  toggleAudioMute(): void
}

export function createChromeActions(facade: ChromeFacade, state: ChromeState) {
  return {
    disconnect: () => facade.close(),
    reconnect: () => facade.reconnect(),
    refresh: () => facade.refresh(),
    lockScreen: () => facade.lockScreen(),
    ctrlAltDel: () => facade.ctrlAltDel(),
    // No store write: the display select follows the peer's switch_display
    // event, never the click.
    selectDisplay: (display: number) => facade.switchDisplay(display),
    selectResolution: (size: Size) => facade.changeDisplayResolution(size),
    selectQuality: (quality: string) => facade.setImageQuality(quality),
    selectCodec: (codec: string) => facade.setCodecPreference(codec),
    togglePeerOption: (name: string) => facade.toggleOption(name),
    setPeerOption: (name: string, value: any) => facade.setOption(name, value),
    toggleBlockInput: () => {
      facade.toggleOption(state.inputBlocked ? 'unblock-input' : 'block-input')
      state.toggleInputBlocked()
    },
    toggleMute: () => state.toggleAudioMute(),
    sendChat: (text: string) => {
      const trimmed = text.trim()
      if (trimmed) facade.sendChat(trimmed)
    },
  }
}

export type ChromeActions = ReturnType<typeof createChromeActions>
