// UTF-8 BOM aids spreadsheet decoding; comma delimiter and RFC 4180
// CRLF record endings preserve the existing DeskForge import format.
export function jsonToCsv (data: unknown): Blob {
  if (!Array.isArray(data)) throw new TypeError('Expected CSV records')
  if (!data.length) return new Blob([], { type: 'text/csv;charset=utf-8' })
  const records = data as Record<string, unknown>[]
  const keys = Object.keys(records[0])
  const quote = (value: unknown): string => {
    if (value == null) return '""'
    const str = typeof value === 'object' ? JSON.stringify(value) : String(value)
    return '"' + str.replaceAll('"', '""') + '"'
  }
  const header = keys.map(key => /[",\r\n]/.test(key) ? quote(key) : key).join(',')
  const rows = records.map(row => keys.map(key => quote(row[key])).join(','))
  return new Blob(['\uFEFF', header, '\r\n', rows.join('\r\n'), '\r\n'], { type: 'text/csv;charset=utf-8' })
}

// Parse CSV text into an array of row arrays (RFC 4180 quoting): fields may be
// double-quoted, "" is an escaped quote, and commas/newlines inside quotes are
// literal. Unquoted fields are trimmed; quoted fields are preserved verbatim
// (so leading/trailing spaces inside quotes are kept). Fully-empty rows are skipped.
export function parseCsvRows (text: string): string[][] {
  // Strip only a leading file BOM, never BOMs inside cell values.
  text = text.replace(/^\uFEFF/, '')
  const rows: string[][] = []
  let row: string[] = []
  let field = ''
  let inQuotes = false
  let quoted = false // current field contained a quoted segment -> don't trim it
  const endField = () => {
    row.push(quoted ? field : field.trim())
    field = ''
    quoted = false
  }
  const endRow = () => {
    endField()
    if (row.some(v => v !== '')) rows.push(row)
    row = []
  }
  for (let i = 0; i < text.length; i++) {
    const c = text[i]
    if (inQuotes) {
      if (c === '"') {
        if (text[i + 1] === '"') { field += '"'; i++ } else { inQuotes = false }
      } else {
        field += c
      }
    } else if (c === '"') {
      inQuotes = true
      quoted = true
    } else if (c === ',') {
      endField()
    } else if (c === '\n') {
      endRow()
    } else if (c === '\r') {
      if (text[i + 1] === '\n') i++
      endRow()
    } else {
      field += c
    }
  }
  if (field !== '' || row.length > 0) endRow()
  return rows
}
