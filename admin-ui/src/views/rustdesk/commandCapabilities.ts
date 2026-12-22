export const COMMAND_AVAILABLE = 'CommandAvailable'
export const COMMAND_HELP_MISSING = 'CommandHelpMissing'
export const COMMAND_PROBE_FAILED = 'CommandProbeFailed'

export type CommandHelpStatus = typeof COMMAND_AVAILABLE | typeof COMMAND_HELP_MISSING | typeof COMMAND_PROBE_FAILED

export interface CommandHelpResponse {
  code?: number
  data?: unknown
}

export interface CommandHelpClassification {
  status: CommandHelpStatus
  mustLoginSupported: boolean
}

export function commandHelpStatus (response: CommandHelpResponse | null | undefined): CommandHelpStatus {
  const available = response?.code === 0 && typeof response.data === 'string' && response.data.trim().length > 0
  if (available) return COMMAND_AVAILABLE
  return response?.code === 0 ? COMMAND_HELP_MISSING : COMMAND_PROBE_FAILED
}

export function mustLoginSupported (response: CommandHelpResponse | null | undefined): boolean {
  const data = response?.data
  return commandHelpStatus(response) === COMMAND_AVAILABLE &&
    typeof data === 'string' && data.split('\n').some(line => line.includes('must-login'))
}

export function classifyCommandHelp (response: CommandHelpResponse | null | undefined, target: string, idTarget: string): CommandHelpClassification {
  const status = commandHelpStatus(response)
  return {
    status,
    mustLoginSupported: target === idTarget && status === COMMAND_AVAILABLE && mustLoginSupported(response),
  }
}
