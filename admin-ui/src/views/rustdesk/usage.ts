export type UsageRow = string[]

export interface UsageColumn {
  prop: string
  label: string
  type: string
}

export function parseUsage (raw: unknown): UsageRow[] {
  if (typeof raw !== 'string') {
    return []
  }
  return raw
    .split(/\r?\n/)
    .map(line => line.trim())
    .filter(line => line.length > 0)
    .map(line => line.split(/\s+/))
}

export function usageColumns (T: (key: string) => string): UsageColumn[] {
  return [
    { prop: '0', label: T('CommandUsageIp'), type: 'text' },
    { prop: '1', label: T('CommandUsageTime'), type: 'date' },
    { prop: '2', label: T('CommandUsageTotal'), type: 'number' },
    { prop: '3', label: T('CommandUsageHighest'), type: 'number' },
    { prop: '4', label: T('CommandUsageAvg'), type: 'number' },
    { prop: '5', label: T('CommandUsageSpeed'), type: 'number' },
  ]
}
