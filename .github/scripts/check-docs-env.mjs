import { execFileSync } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { join, posix, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

// Variables deliberately owned by tests, direct binaries or the bundled s6
// launchers rather than by the operator .env template. Operator-facing settings
// belong in .env.example; do not add them here.
export const INTERNAL_ENV_EXCEPTIONS = Object.freeze({
  PORT: 'Native direct-binary port override; the bundled s6 launcher passes HBBS_PORT through -p.',
  KEY: 'Native direct-binary server key argument; bundled launchers pass -k _ and do not use raw KEY.',
  TEST_HBBS: 'Test-only HBBS address override read in server/src/rendezvous_server.rs.',
  DESKFORGE_NATIVE_STATE_FILE: 'Internal snapshot path passed by the bundled hbbs/hbbr s6 launchers.',
  DESKFORGE_NATIVE_STARTUP: 'Internal API launcher marker set by docker/scripts/api-run.sh.',
  DESKFORGE_MANAGED_API: 'Internal API launcher marker set by docker/scripts/api-run.sh.',
});

// Every .env.example key is currently referenced by a source, Dockerfile ENV or
// installer reference; no template-only exception is needed.
export const TEMPLATE_ONLY_ENV_ALLOWLIST = Object.freeze({});

const ENV_ASSIGNMENT = /^#?([A-Za-z_][A-Za-z0-9_]*)=/;

export function parseEnvKeys(text) {
  const keys = [];
  text.split(/\r?\n/).forEach((line, index) => {
    const match = ENV_ASSIGNMENT.exec(line);
    if (match) keys.push({ key: match[1], line: index + 1 });
  });
  return keys;
}

export function duplicateEnvKeys(text) {
  const linesByKey = new Map();
  for (const { key, line } of parseEnvKeys(text)) {
    if (!linesByKey.has(key)) linesByKey.set(key, []);
    linesByKey.get(key).push(line);
  }
  return [...linesByKey.entries()]
    .filter(([, lines]) => lines.length > 1)
    .map(([key, lines]) => ({ key, lines }))
    .sort((a, b) => a.key.localeCompare(b.key));
}

export function normalizeEnvName(name) {
  return name.toUpperCase().replace(/[^A-Z0-9]/g, '_');
}

export function mapConfigKeyToEnv(key) {
  return 'RUSTDESK_API_' + normalizeEnvName(key);
}

function stripYamlComment(value) {
  let quote = '';
  for (let i = 0; i < value.length; i++) {
    const ch = value[i];
    if (quote) {
      if (ch === quote && value[i - 1] !== '\\') quote = '';
    } else if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === '#' && (i === 0 || /\s/.test(value[i - 1]))) {
      return value.slice(0, i).trimEnd();
    }
  }
  return value;
}

export function parseConfigYamlKeys(text) {
  const leaves = [];
  const stack = [];
  const lines = text.split(/\r?\n/);
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index];
    if (!line.trim() || /^\s*#/.test(line)) continue;
    const match = /^(\s*)([A-Za-z0-9_.-]+):(?:\s*(.*))?$/.exec(line);
    if (!match) continue;
    const indent = match[1].length;
    const key = match[2];
    const value = stripYamlComment((match[3] ?? '').trim()).trim();
    while (stack.length && stack[stack.length - 1].indent >= indent) stack.pop();
    const fullKey = [...stack.map((item) => item.key), key].join('.');
    if (value === '') {
      stack.push({ indent, key });
      continue;
    }
    if (value.startsWith('{') || value.startsWith('[')) continue;
    leaves.push({ key: fullKey, env: mapConfigKeyToEnv(fullKey), line: index + 1 });
  }
  return leaves;
}

export function extractBindEnvKeys(source) {
  const keys = new Set();
  for (const match of source.matchAll(/\bv\.BindEnv\s*\(\s*"([A-Za-z0-9_.-]+)"\s*(?:,[^)]*)?\)/g)) {
    keys.add(match[1]);
  }
  for (const match of source.matchAll(/for\s+_,\s*([A-Za-z_][A-Za-z0-9_]*)\s*:=\s*range\s+\[\]string\s*\{([\s\S]*?)\}\s*\{([\s\S]*?)\}/g)) {
    const variable = match[1];
    if (!new RegExp(`\\b(?:v\\.)?BindEnv\\s*\\(\\s*${variable}\\s*(?:,[^)]*)?\\)`).test(match[3])) continue;
    const block = match[2].replace(/\/\/[^\n]*/g, '');
    for (const literal of block.matchAll(/"([A-Za-z0-9_.-]+)"/g)) keys.add(literal[1]);
  }
  return [...keys];
}

export function extractFreeQuotaNames(source) {
  const match = /\bvar\s+freeQuotaNames\s*=\s*\[\]string\s*\{([\s\S]*?)\}/.exec(source);
  if (!match) return [];
  const block = match[1].replace(/\/\/[^\n]*/g, '');
  return [...block.matchAll(/"([^"]+)"/g)].map((literal) => literal[1]);
}

export function extractGoEnvNames(source) {
  const names = new Set();
  for (const match of source.matchAll(/\b(?:os\.(?:Getenv|LookupEnv)|getenv)\s*\(\s*"([A-Za-z_][A-Za-z0-9_]*)"/g)) {
    names.add(match[1]);
  }
  for (const match of source.matchAll(/\b([A-Za-z_][A-Za-z0-9_]*Env)\b\s*=\s*"([A-Za-z_][A-Za-z0-9_]*)"/g)) {
    names.add(match[2]);
  }
  return [...names];
}

function stripRustTestModules(source) {
  const marker = /#\[cfg\(test\)\]\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+[A-Za-z_][A-Za-z0-9_]*\s*\{/g;
  let result = '';
  let copied = 0;
  let match;
  while ((match = marker.exec(source)) !== null) {
    result += source.slice(copied, match.index);
    let i = match.index + match[0].lastIndexOf('{');
    let depth = 0;
    while (i < source.length) {
      const ch = source[i];
      if (ch === '/' && source[i + 1] === '/') {
        i = source.indexOf('\n', i + 2);
        if (i === -1) { i = source.length; break; }
        continue;
      }
      if (ch === '/' && source[i + 1] === '*') {
        let blocks = 1;
        i += 2;
        while (i < source.length && blocks > 0) {
          if (source[i] === '/' && source[i + 1] === '*') { blocks++; i += 2; }
          else if (source[i] === '*' && source[i + 1] === '/') { blocks--; i += 2; }
          else i++;
        }
        continue;
      }
      if (ch === '"') {
        i++;
        while (i < source.length) {
          if (source[i] === '\\') { i += 2; continue; }
          if (source[i] === '"') { i++; break; }
          i++;
        }
        continue;
      }
      if (ch === 'r' && (source[i + 1] === '"' || source[i + 1] === '#')) {
        let j = i + 1;
        let hashes = 0;
        while (source[j] === '#') { hashes++; j++; }
        if (source[j] === '"') {
          const close = '"' + '#'.repeat(hashes);
          const end = source.indexOf(close, j + 1);
          i = end === -1 ? source.length : end + close.length;
          continue;
        }
      }
      if (ch === "'") {
        if (source[i + 1] === '\\') {
          const end = source.indexOf("'", i + 2);
          if (end !== -1 && end - i <= 6) { i = end + 1; continue; }
        } else if (source[i + 2] === "'") {
          i += 3;
          continue;
        }
      }
      if (ch === '{') depth++;
      else if (ch === '}') {
        depth--;
        if (depth === 0) { i++; break; }
      }
      i++;
    }
    copied = i;
    marker.lastIndex = i;
  }
  result += source.slice(copied);
  return result;
}

export function extractRustEnvNames(source) {
  const code = stripRustTestModules(source);
  const names = new Set();
  const add = (value) => names.add(normalizeEnvName(value));
  for (const match of code.matchAll(/\benv::(?:var|var_os)\s*\(\s*"([^"]+)"/g)) add(match[1]);
  for (const match of code.matchAll(/\b(?:get_arg_or|get_arg|resolve_arg|env_with_dash_alias)\s*\(\s*"([^"]+)"/g)) add(match[1]);
  for (const match of code.matchAll(/\b(?:parse_admission_limit|parse_relay_admission_limit|admission_limit|relay_admission_limit)\s*\(\s*"([A-Za-z0-9_-]+)"/g)) add(match[1]);
  for (const match of code.matchAll(/\bconst\s+([A-Z][A-Z0-9_]*ENV)\b[^=\n]*=\s*"([^"]+)"/g)) add(match[2]);
  return [...names];
}

export function extractComposeEnvNames(text) {
  const names = new Set();
  for (const match of text.matchAll(/\$\{([A-Za-z_][A-Za-z0-9_]*)[^}]*\}/g)) names.add(match[1]);
  return [...names];
}

export function extractDockerScriptEnvNames(text) {
  const names = new Set();
  const lines = text.split(/\r?\n/);
  for (const line of lines) {
    if (/^\s*#/.test(line)) continue;
    for (const match of line.matchAll(/container_environment\/([A-Za-z_][A-Za-z0-9_]*)/g)) names.add(match[1]);
  }
  for (const match of text.matchAll(/\benv((?:\s+[A-Za-z_][A-Za-z0-9_]*=(?:"[^"]*"|'[^']*'|\S+))+)/g)) {
    for (const assignment of match[1].matchAll(/\s+([A-Za-z_][A-Za-z0-9_]*)=/g)) names.add(assignment[1]);
  }
  const code = lines.map((line) => (/^\s*#/.test(line) ? '' : line)).join('\n');
  const assigned = new Set();
  for (const match of code.matchAll(/^[ \t]*(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)=/gm)) assigned.add(match[1]);
  for (const match of code.matchAll(/^[ \t]*(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)=([^\n]*)$/gm)) {
    if (new RegExp(`\\$\\{${match[1]}(?:[:#%/?+-]|\\})`).test(match[2])) assigned.delete(match[1]);
  }
  const references = new Set();
  for (const match of code.matchAll(/\$\{([A-Za-z_][A-Za-z0-9_]*)/g)) references.add(match[1]);
  for (const match of code.matchAll(/\$([A-Za-z_][A-Za-z0-9_]*)/g)) references.add(match[1]);
  for (const name of references) {
    if (/^[A-Z][A-Z0-9_]*$/.test(name) && !assigned.has(name)) names.add(name);
  }
  return [...names];
}

export function extractDockerfileEnvNames(text) {
  const names = new Set();
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trimStart();
    if (!/^ENV(?:\s|$)/i.test(line)) continue;
    const rest = line.replace(/^ENV\s+/i, '').trim();
    let matched = false;
    for (const match of rest.matchAll(/([A-Za-z_][A-Za-z0-9_]*)=(?:"[^"]*"|'[^']*'|\S+)/g)) {
      names.add(match[1]);
      matched = true;
    }
    if (!matched) {
      const legacy = /^([A-Za-z_][A-Za-z0-9_]*)\s+/.exec(rest);
      if (legacy) names.add(legacy[1]);
    }
  }
  return [...names];
}

export function extractInstallerEnvNames(text) {
  const names = new Set();
  for (const match of text.matchAll(/\$\{?([A-Z][A-Z0-9_]*)/g)) names.add(match[1]);
  for (const match of text.matchAll(/\bdotenv_has\s+([A-Z][A-Z0-9_]*)\b/g)) names.add(match[1]);
  return [...names];
}

export function collectRequiredEnvSources({
  configYamlText = '',
  configGoText = '',
  goSources = [],
  rustSources = [],
  composeSources = [],
  dockerScriptSources = [],
}) {
  const sources = new Map();
  const add = (name, source) => {
    const key = normalizeEnvName(name);
    if (!key) return;
    if (!sources.has(key)) sources.set(key, new Set());
    sources.get(key).add(source);
  };
  for (const leaf of parseConfigYamlKeys(configYamlText)) {
    add(leaf.env, `api/conf/config.yaml:${leaf.line} (${leaf.key})`);
  }
  for (const key of extractBindEnvKeys(configGoText)) {
    add(mapConfigKeyToEnv(key), `api/config/config.go: BindEnv(${key})`);
  }
  for (const name of extractFreeQuotaNames(configGoText)) {
    add(mapConfigKeyToEnv(`license.free-quotas.${name}`), 'api/config/config.go: freeQuotaNames');
  }
  for (const { path, text } of goSources) {
    for (const name of extractGoEnvNames(text)) add(name, path);
  }
  for (const { path, text } of rustSources) {
    for (const name of extractRustEnvNames(text)) add(name, path);
  }
  for (const { path, text } of composeSources) {
    for (const name of extractComposeEnvNames(text)) add(name, path);
  }
  for (const { path, text } of dockerScriptSources) {
    for (const name of extractDockerScriptEnvNames(text)) add(name, path);
  }
  return sources;
}

export function collectKnownEnvSources(input) {
  const sources = collectRequiredEnvSources(input);
  const add = (name, source) => {
    const key = normalizeEnvName(name);
    if (!key) return;
    if (!sources.has(key)) sources.set(key, new Set());
    sources.get(key).add(source);
  };
  for (const name of extractDockerfileEnvNames(input.dockerfileText ?? '')) add(name, 'docker/Dockerfile ENV');
  for (const name of extractInstallerEnvNames(input.installText ?? '')) add(name, 'install.sh');
  return sources;
}

export function missingTemplateEnv(envText, requiredSources, exceptions = INTERNAL_ENV_EXCEPTIONS) {
  const templateKeys = new Set(parseEnvKeys(envText).map((entry) => entry.key));
  const missing = [];
  for (const [key, sourceSet] of requiredSources) {
    if (Object.prototype.hasOwnProperty.call(exceptions, key)) continue;
    if (!templateKeys.has(key)) missing.push({ key, sources: [...sourceSet].sort() });
  }
  return missing.sort((a, b) => a.key.localeCompare(b.key));
}

export function unreferencedTemplateKeys(
  envText,
  knownSources,
  allowlist = TEMPLATE_ONLY_ENV_ALLOWLIST,
) {
  const known = knownSources instanceof Map ? new Set(knownSources.keys()) : new Set(knownSources);
  const linesByKey = new Map();
  for (const { key, line } of parseEnvKeys(envText)) {
    if (!linesByKey.has(key)) linesByKey.set(key, []);
    linesByKey.get(key).push(line);
  }
  return [...linesByKey.entries()]
    .filter(([key]) => !known.has(key) && !Object.prototype.hasOwnProperty.call(allowlist, key))
    .map(([key, lines]) => ({ key, lines }))
    .sort((a, b) => a.key.localeCompare(b.key));
}

export function markdownHeadingSlug(rawText) {
  return rawText
    .trim()
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/<[^>]*>/g, '')
    .toLowerCase()
    .replace(/[^\p{L}\p{M}\p{N}_\-\s]/gu, '')
    .replace(/\s/g, '-');
}

export function markdownHeadingSlugs(text) {
  const used = new Set();
  const counts = new Map();
  const lines = text.split(/\r?\n/);
  let fence = null;
  for (const line of lines) {
    const fenceMatch = /^\s*(`{3,}|~{3,})/.exec(line);
    if (fenceMatch) {
      const sequence = fenceMatch[1];
      if (!fence) fence = { char: sequence[0], length: sequence.length };
      else if (sequence[0] === fence.char && sequence.length >= fence.length) fence = null;
      continue;
    }
    if (fence) continue;
    const heading = /^(#{1,6})[ \t]+(.*?)[ \t]*$/.exec(line);
    if (!heading) continue;
    const headingText = heading[2].replace(/[ \t]+#+[ \t]*$/, '').trim();
    if (!headingText) continue;
    const base = markdownHeadingSlug(headingText);
    if (!base) continue;
    let slug = base;
    if (used.has(slug)) {
      let suffix = counts.get(base) ?? 1;
      while (used.has(`${base}-${suffix}`)) suffix++;
      slug = `${base}-${suffix}`;
      counts.set(base, suffix + 1);
    } else {
      counts.set(base, 1);
    }
    used.add(slug);
  }
  return used;
}

function stripInlineCode(line) {
  let out = '';
  let i = 0;
  while (i < line.length) {
    if (line[i] !== '`') {
      out += line[i++];
      continue;
    }
    let run = 0;
    while (line[i + run] === '`') run++;
    const marker = '`'.repeat(run);
    const end = line.indexOf(marker, i + run);
    if (end === -1) {
      out += marker;
      i += run;
      continue;
    }
    out += ' '.repeat(end + run - i);
    i = end + run;
  }
  return out;
}

function decodePath(value) {
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}

export function findMarkdownIssues(markdownFiles, fileExists) {
  const files = markdownFiles instanceof Map ? markdownFiles : new Map(Object.entries(markdownFiles));
  const issues = [];
  const slugCache = new Map();
  for (const file of [...files.keys()].sort()) {
    const lines = files.get(file).split(/\r?\n/);
    let fence = null;
    for (let index = 0; index < lines.length; index++) {
      const line = lines[index];
      const fenceMatch = /^\s*(`{3,}|~{3,})/.exec(line);
      if (fenceMatch) {
        const sequence = fenceMatch[1];
        if (!fence) fence = { char: sequence[0], length: sequence.length };
        else if (sequence[0] === fence.char && sequence.length >= fence.length) fence = null;
        continue;
      }
      if (fence) continue;
      const visible = stripInlineCode(line);
      const targets = [];
      for (const match of visible.matchAll(/!?\[[^\]]*\]\(\s*(<[^>]*>|[^)\s]+)(?:\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?\s*\)/g)) {
        targets.push(match[1]);
      }
      const reference = /^\s*\[[^\]]+\]:\s*(<[^>]*>|\S+)/.exec(visible);
      if (reference) targets.push(reference[1]);
      for (let target of targets) {
        target = target.trim();
        if (target.startsWith('<') && target.endsWith('>')) target = target.slice(1, -1);
        if (!target || /^(?:[a-z][a-z0-9+.-]*:|\/\/)/i.test(target)) continue;
        const hash = target.indexOf('#');
        const pathPart = hash === -1 ? target : target.slice(0, hash);
        const fragment = hash === -1 ? '' : decodePath(target.slice(hash + 1));
        let resolved;
        if (!pathPart) {
          resolved = file;
        } else {
          const decoded = decodePath(pathPart);
          resolved = decoded.startsWith('/')
            ? posix.normalize(decoded.slice(1))
            : posix.normalize(posix.join(posix.dirname(file), decoded));
        }
        if (resolved === '..' || resolved.startsWith('../')) {
          issues.push({ file, line: index + 1, target, reason: 'target escapes repository' });
          continue;
        }
        if (!fileExists(resolved)) {
          issues.push({ file, line: index + 1, target, reason: `target file does not exist: ${resolved}` });
          continue;
        }
        if (fragment && resolved.toLowerCase().endsWith('.md')) {
          let slugs = slugCache.get(resolved);
          if (!slugs) {
            const content = files.get(resolved);
            slugs = content === undefined ? new Set() : markdownHeadingSlugs(content);
            slugCache.set(resolved, slugs);
          }
          if (!slugs.has(fragment)) {
            issues.push({
              file,
              line: index + 1,
              target,
              reason: `heading anchor "#${fragment}" not found in ${resolved}`,
            });
          }
        }
      }
    }
  }
  return issues;
}

export function parseDatabaseVersion(apimainText) {
  const match = /\bDatabaseVersion\s*=\s*(\d+)/.exec(apimainText);
  if (!match) throw new Error('could not find DatabaseVersion in api/cmd/apimain.go');
  return Number(match[1]);
}

function markdownSection(text, heading) {
  const lines = text.split(/\r?\n/);
  let start = -1;
  let level = 0;
  for (let i = 0; i < lines.length; i++) {
    const match = /^(#{1,6})[ \t]+(.*?)[ \t]*$/.exec(lines[i]);
    if (match && match[2].trim() === heading) {
      start = i + 1;
      level = match[1].length;
      break;
    }
  }
  if (start === -1) return null;
  let end = lines.length;
  for (let i = start; i < lines.length; i++) {
    const match = /^(#{1,6})[ \t]+/.exec(lines[i]);
    if (match && match[1].length <= level) {
      end = i;
      break;
    }
  }
  return lines.slice(start, end).join('\n');
}

export function checkSchemaDocs({ apimainText, apiReadmeText, databaseSupportText }) {
  const version = parseDatabaseVersion(apimainText);
  const issues = [];
  if (!new RegExp(`\\bSchema\\s+${version}\\b`).test(apiReadmeText)) {
    issues.push({ file: 'api/README.md', reason: `does not document Schema ${version}` });
  }
  const coverage = markdownSection(databaseSupportText, 'Current CI coverage');
  if (coverage === null) {
    issues.push({
      file: 'docs/DATABASE-SUPPORT.md',
      reason: 'is missing the "Current CI coverage" section',
    });
  } else if (!new RegExp(`\\bschema version\\s+${version}\\b`, 'i').test(coverage)) {
    issues.push({
      file: 'docs/DATABASE-SUPPORT.md',
      reason: `"Current CI coverage" does not state schema version ${version}`,
    });
  }
  return { version, issues };
}

function listTracked(root, pathspec, run = execFileSync) {
  const args = ['ls-files', '-z'];
  if (pathspec) args.push(pathspec);
  const output = run('git', args, { cwd: root }).toString('utf8');
  return output.split('\0').filter(Boolean);
}

function readRepoFile(root, relative) {
  return readFileSync(join(root, relative), 'utf8');
}

// collectRepoEnvSources reads every tracked source that declares an operator
// environment setting. It is the single owner of that source set: the drift
// check and the release manifest both read the same files this way.
export function collectRepoEnvSources(root) {
  const tracked = listTracked(root);
  return {
    configYamlText: readRepoFile(root, 'api/conf/config.yaml'),
    configGoText: readRepoFile(root, 'api/config/config.go'),
    goSources: tracked
      .filter((path) => /^api\/.*\.go$/.test(path) && !path.endsWith('_test.go'))
      .map((path) => ({ path, text: readRepoFile(root, path) })),
    rustSources: tracked
      .filter((path) => /^server\/src\/.*\.rs$/.test(path))
      .map((path) => ({ path, text: readRepoFile(root, path) })),
    composeSources: ['compose.yaml', 'compose.standalone.yaml'].map((path) => ({
      path,
      text: readRepoFile(root, path),
    })),
    dockerScriptSources: tracked
      .filter((path) => /^docker\/scripts\/[^/]+\.sh$/.test(path))
      .map((path) => ({ path, text: readRepoFile(root, path) })),
    dockerfileText: readRepoFile(root, 'docker/Dockerfile'),
    installText: readRepoFile(root, 'install.sh'),
  };
}

function main(argv) {
  const root = resolve(argv[2] ?? process.cwd());
  const tracked = listTracked(root);
  const trackedMarkdown = listTracked(root, '*.md');
  const input = collectRepoEnvSources(root);
  const envText = readRepoFile(root, '.env.example');
  const errors = [];
  for (const { key, lines } of duplicateEnvKeys(envText)) {
    errors.push(`.env.example has duplicate key ${key} (lines ${lines.join(', ')})`);
  }
  const required = collectRequiredEnvSources(input);
  const known = collectKnownEnvSources(input);
  for (const { key, sources } of missingTemplateEnv(envText, required)) {
    errors.push(`.env.example is missing required operator setting ${key} (source: ${sources.join('; ')})`);
  }
  for (const { key, lines } of unreferencedTemplateKeys(envText, known)) {
    errors.push(`.env.example key ${key} (line ${lines.join(', ')}) is not referenced by a known source`);
  }
  const markdownFiles = new Map(
    trackedMarkdown.map((path) => [path, readRepoFile(root, path)]),
  );
  for (const { file, line, target, reason } of findMarkdownIssues(
    markdownFiles,
    (path) => existsSync(join(root, path)),
  )) {
    errors.push(`${file}:${line}: ${reason} (target: ${target})`);
  }
  const schema = checkSchemaDocs({
    apimainText: readRepoFile(root, 'api/cmd/apimain.go'),
    apiReadmeText: readRepoFile(root, 'api/README.md'),
    databaseSupportText: readRepoFile(root, 'docs/DATABASE-SUPPORT.md'),
  });
  for (const issue of schema.issues) errors.push(`${issue.file}: ${issue.reason}`);
  if (errors.length) {
    console.error(`error: documentation and environment drift check failed (${errors.length} issue${errors.length === 1 ? '' : 's'}):`);
    for (const error of errors) console.error('  ' + error);
    process.exitCode = 1;
    return;
  }
  console.log(
    `Documentation and environment drift checks passed: ${parseEnvKeys(envText).length} .env.example keys, ${trackedMarkdown.length} Markdown files, schema version ${schema.version}`,
  );
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    main(process.argv);
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
