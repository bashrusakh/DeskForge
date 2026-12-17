export const COMMAND_AVAILABLE = 'CommandAvailable'
export const COMMAND_HELP_MISSING = 'CommandHelpMissing'
export const COMMAND_PROBE_FAILED = 'CommandProbeFailed'

export function commandHelpStatus (response) {
  const available = response?.code === 0 && typeof response.data === 'string' && response.data.trim().length > 0
  if (available) return COMMAND_AVAILABLE
  return response?.code === 0 ? COMMAND_HELP_MISSING : COMMAND_PROBE_FAILED
}

export function mustLoginSupported (response) {
  return commandHelpStatus(response) === COMMAND_AVAILABLE &&
    response.data.split('\n').some(line => line.includes('must-login'))
}

export function classifyCommandHelp (response, target, idTarget) {
  const status = commandHelpStatus(response)
  return {
    status,
    mustLoginSupported: target === idTarget && status === COMMAND_AVAILABLE && mustLoginSupported(response),
  }
}
