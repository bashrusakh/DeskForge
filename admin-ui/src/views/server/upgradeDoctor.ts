// Pure presentation helpers for the upgrade discovery page. Every generated
// Admin field is optional, so the page normalizes one payload here instead of
// reading raw API shapes in its template.

export type DoctorSeverity = 'error' | 'warning' | 'info'
export type SeverityTagType = 'danger' | 'warning' | 'info'

export interface DoctorCheckInput {
  id?: string
  severity?: string
  title?: string
  detail?: string
  hint?: string
  source?: string
}

export interface DoctorEnvironmentInput {
  name?: string
  purpose?: string
  set?: boolean
}

export interface DoctorSchemaInput {
  expected?: number
  current?: number
  current_known?: boolean
}

export interface DoctorBuildInput {
  version?: string
  commit?: string
  beta?: boolean
  uptime?: string
}

export interface DoctorSummaryInput {
  errors?: number
  warnings?: number
  infos?: number
}

export interface DoctorReportInput {
  generated_at?: string
  build?: DoctorBuildInput
  schema?: DoctorSchemaInput
  environment?: DoctorEnvironmentInput[]
  features?: DoctorCheckInput[]
  deployment?: DoctorCheckInput[]
  summary?: DoctorSummaryInput
}

export interface UpdateIdentityInput {
  version?: string
  commit?: string
  channel?: string
  tag?: string
  beta?: boolean
}

export interface UpdateAdvisoryInput {
  id?: string
  severity?: string
  summary?: string
  url?: string
}

export interface UpdateMigrationInput {
  version?: number
  summary?: string
}

export interface UpdateCheckInput {
  status?: string
  available?: boolean
  current?: UpdateIdentityInput
  latest?: UpdateIdentityInput
  release_notes_url?: string
  manifest_url?: string
  advisories?: UpdateAdvisoryInput[]
  schema_version?: number
  irreversible_migrations?: UpdateMigrationInput[]
  message?: string
}

export interface DoctorFinding {
  id: string
  severity: DoctorSeverity
  title: string
  detail: string
  hint: string
  source: string
}

export interface DoctorEnvironmentEntry {
  name: string
  purpose: string
  set: boolean
}

export interface DoctorSchemaState {
  expected: number | null
  current: number | null
  known: boolean
}

export interface DoctorSummary {
  errors: number
  warnings: number
  infos: number
}

export interface DoctorBuildView {
  version: string
  commit: string
  beta: boolean
  uptime: string
}

export interface DoctorReportView {
  generatedAt: string
  build: DoctorBuildView
  schema: DoctorSchemaState
  environment: DoctorEnvironmentEntry[]
  features: DoctorFinding[]
  deployment: DoctorFinding[]
  summary: DoctorSummary
}

export type UpdateCheckStatus = 'up_to_date' | 'update_available' | 'unavailable' | 'unknown'

export interface UpdateAdvisoryView {
  id: string
  severity: string
  summary: string
  url: string
}

export interface UpdateMigrationView {
  version: number | null
  summary: string
}

export interface UpdateCheckView {
  status: UpdateCheckStatus
  currentVersion: string
  latestVersion: string
  latestTag: string
  latestChannel: string
  latestBeta: boolean
  releaseNotesUrl: string
  manifestUrl: string
  advisories: UpdateAdvisoryView[]
  schemaVersion: number | null
  migrations: UpdateMigrationView[]
  message: string
}

const text = (value: unknown): string => (typeof value === 'string' ? value.trim() : '')

const record = <T extends object> (value: unknown): T => (
  value && typeof value === 'object' && !Array.isArray(value) ? value as T : {} as T
)

const entries = <T extends object> (value: unknown): T[] => (
  Array.isArray(value) ? value.filter(entry => entry && typeof entry === 'object') as T[] : []
)

// Counts are non-negative integers; anything else is unknown, never zero.
const count = (value: unknown): number | null => (
  typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 ? value : null
)

// The API defines error, warning and info. An unknown severity is shown as
// informational instead of being hidden.
export function doctorSeverity (value: unknown): DoctorSeverity {
  return value === 'error' || value === 'warning' ? value : 'info'
}

export function severityTagType (severity: DoctorSeverity): SeverityTagType {
  return severity === 'error' ? 'danger' : severity === 'warning' ? 'warning' : 'info'
}

// Only an absolute http(s) URL may become an anchor: manifest-provided text
// must never inject a javascript: or data: link into the page.
export function safeExternalUrl (value: unknown): string {
  const raw = text(value)
  if (!raw) return ''
  try {
    const url = new URL(raw)
    return url.protocol === 'https:' || url.protocol === 'http:' ? url.toString() : ''
  } catch {
    return ''
  }
}

export function summarizeChecks (...groups: (DoctorCheckInput[] | undefined)[]): DoctorSummary {
  const summary: DoctorSummary = { errors: 0, warnings: 0, infos: 0 }
  for (const group of groups) {
    for (const check of Array.isArray(group) ? group : []) {
      if (!check || typeof check !== 'object') continue
      const severity = doctorSeverity(check.severity)
      if (severity === 'error') summary.errors++
      else if (severity === 'warning') summary.warnings++
      else summary.infos++
    }
  }
  return summary
}

const findings = (checks: unknown): DoctorFinding[] =>
  entries<DoctorCheckInput>(checks).map(check => ({
    id: text(check.id),
    severity: doctorSeverity(check.severity),
    title: text(check.title),
    detail: text(check.detail),
    hint: text(check.hint),
    source: text(check.source),
  }))

export function normalizeDoctorReport (raw: DoctorReportInput | null | undefined): DoctorReportView {
  const report = record<DoctorReportInput>(raw)
  const build = record<DoctorBuildInput>(report.build)
  const schema = record<DoctorSchemaInput>(report.schema)
  const summary = record<DoctorSummaryInput>(report.summary)
  const features = findings(report.features)
  const deployment = findings(report.deployment)
  const derived = summarizeChecks(features, deployment)
  const current = count(schema.current)
  return {
    generatedAt: text(report.generated_at),
    build: {
      version: text(build.version),
      commit: text(build.commit),
      beta: build.beta === true,
      uptime: text(build.uptime),
    },
    schema: {
      expected: count(schema.expected),
      current,
      known: schema.current_known === true && current !== null,
    },
    environment: entries<DoctorEnvironmentInput>(report.environment).map(entry => ({
      name: text(entry.name),
      purpose: text(entry.purpose),
      // Strict boolean: only a real true means the setting is present.
      set: entry.set === true,
    })),
    features,
    deployment,
    // The server summary is authoritative; a missing or malformed count falls
    // back to the findings actually returned.
    summary: {
      errors: count(summary.errors) ?? derived.errors,
      warnings: count(summary.warnings) ?? derived.warnings,
      infos: count(summary.infos) ?? derived.infos,
    },
  }
}

// The documented status wins. An older or newer server without one is
// classified from the fields it did return, and an empty answer stays
// unknown rather than pretending the release is current.
export function updateCheckStatus (raw: UpdateCheckInput): UpdateCheckStatus {
  switch (raw.status) {
    case 'up_to_date':
    case 'update_available':
    case 'unavailable':
      return raw.status
  }
  if (raw.available === true) return 'update_available'
  return raw.latest ? 'up_to_date' : 'unknown'
}

export function normalizeUpdateCheck (raw: UpdateCheckInput | null | undefined): UpdateCheckView | null {
  if (!raw || typeof raw !== 'object') return null
  const current = record<UpdateIdentityInput>(raw.current)
  const latest = record<UpdateIdentityInput>(raw.latest)
  return {
    status: updateCheckStatus(raw),
    currentVersion: text(current.version),
    latestVersion: text(latest.version),
    latestTag: text(latest.tag),
    latestChannel: text(latest.channel),
    latestBeta: latest.beta === true,
    releaseNotesUrl: safeExternalUrl(raw.release_notes_url),
    manifestUrl: safeExternalUrl(raw.manifest_url),
    advisories: entries<UpdateAdvisoryInput>(raw.advisories).map(advisory => ({
      id: text(advisory.id),
      severity: text(advisory.severity),
      summary: text(advisory.summary),
      url: safeExternalUrl(advisory.url),
    })),
    schemaVersion: count(raw.schema_version),
    migrations: entries<UpdateMigrationInput>(raw.irreversible_migrations).map(migration => ({
      version: count(migration.version),
      summary: text(migration.summary),
    })),
    message: text(raw.message),
  }
}
