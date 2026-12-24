import type { DiagnosticsMode } from './diagnostics.ts'

export interface DiagnosticsAnnouncementState {
  active: boolean
  mode: DiagnosticsMode | null
  profile: string | null
  remainingMs?: number
}

export type DiagnosticsAnnouncementEvent =
  | 'session-started'
  | 'profiles-started'
  | 'profile-changed'
  | 'stopped'
  | null

export function diagnosticsAnnouncement(
  previous: DiagnosticsAnnouncementState,
  next: DiagnosticsAnnouncementState,
): DiagnosticsAnnouncementEvent {
  if (next.active && !previous.active) {
    return next.mode === 'profile-sweep' ? 'profiles-started' : 'session-started'
  }
  if (!next.active && previous.active) return 'stopped'
  if (next.active && next.mode === 'profile-sweep' && next.profile && next.profile !== previous.profile) {
    return 'profile-changed'
  }
  return null
}
