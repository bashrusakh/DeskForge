export type UsageRow = string[]

export interface UsageColumn {
  prop: string
  slot: string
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
    { prop: '0', slot: 'usageIp', label: T('CommandUsageIp'), type: 'text' },
    { prop: '1', slot: 'usageTime', label: T('CommandUsageTime'), type: 'text' },
    { prop: '2', slot: 'usageTotal', label: T('CommandUsageTotal'), type: 'number' },
    { prop: '3', slot: 'usageHighest', label: T('CommandUsageHighest'), type: 'number' },
    { prop: '4', slot: 'usageAverage', label: T('CommandUsageAvg'), type: 'number' },
    { prop: '5', slot: 'usageSpeed', label: T('CommandUsageSpeed'), type: 'number' },
  ]
}
