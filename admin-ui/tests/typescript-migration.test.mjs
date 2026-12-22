// Guards the TypeScript migration from regressing: allowJs is off, so a plain
// JS module or an untyped SFC would silently leave the typechecked program.
import test from 'node:test'
import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const SRC = fileURLToPath(new URL('../src', import.meta.url))

const walk = directory => readdirSync(directory, { withFileTypes: true })
  .flatMap(entry => entry.isDirectory() ? walk(join(directory, entry.name)) : [join(directory, entry.name)])

const files = walk(SRC)
const relative = file => file.slice(SRC.length + 1)

test('src contains no JavaScript sources', () => {
  const scripts = files.filter(file => /\.(js|mjs|cjs|jsx)$/.test(file)).map(relative)
  assert.deepEqual(scripts, [])
})

test('every SFC script is TypeScript', () => {
  const offenders = files
    .filter(file => file.endsWith('.vue'))
    .map(file => ({
      file,
      scripts: [...readFileSync(file, 'utf8').matchAll(/<script\b[^>]*>/g)].map(match => match[0]),
    }))
    .filter(({ scripts }) => scripts.length === 0 || scripts.some(tag => !/\blang="ts"/.test(tag)))
    .map(({ file }) => relative(file))
  assert.deepEqual(offenders, [])
})
