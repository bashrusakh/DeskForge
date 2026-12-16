#!/usr/bin/env node
// npm ci rewrites api/resources/web/js/yarn.lock with only the current
// platform's optional dependencies. The admin-ui job restores the committed
// lock around that install, so a lock committed already pruned would go
// unnoticed. Assert instead that the lock resolves every optional dependency
// declared by the installed tree (buf, rolldown, lightningcss native binaries).
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

// yarn v1 lockfile: each block starts with one or more comma-separated
// patterns, optionally quoted, followed by a colon.
export function yarnLockPatterns(lockText) {
  const patterns = new Set();
  for (const block of lockText.split(/\n\n+/)) {
    const [header] = block.split('\n', 1);
    if (!header || header.startsWith('#') || !header.endsWith(':')) continue;
    for (const pattern of header.slice(0, -1).split(/,\s*/)) {
      patterns.add(pattern.trim().replace(/^"|"$/g, ''));
    }
  }
  return patterns;
}

export function missingOptionalDeps(lockText, optionalDeps) {
  const patterns = yarnLockPatterns(lockText);
  return [...new Set(optionalDeps)].filter((dep) => !patterns.has(dep)).sort();
}

// Optional dependencies are read from the parent manifests, so platform
// binaries that npm skipped installing on this host are still expected.
export function collectOptionalDeps(modulesDir) {
  const deps = [];
  const walk = (dir) => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (!entry.isDirectory() || entry.name === '.bin') continue;
      const path = join(dir, entry.name);
      if (entry.name.startsWith('@')) {
        walk(path);
        continue;
      }
      const manifest = join(path, 'package.json');
      if (existsSync(manifest)) {
        const pkg = JSON.parse(readFileSync(manifest, 'utf8'));
        for (const [name, range] of Object.entries(pkg.optionalDependencies ?? {})) {
          deps.push(`${name}@${range}`);
        }
      }
      const nested = join(path, 'node_modules');
      if (existsSync(nested)) walk(nested);
    }
  };
  walk(modulesDir);
  return deps;
}

function main(argv) {
  const root = argv[2] ?? '.';
  const lockPath = join(root, 'yarn.lock');
  const modulesDir = join(root, 'node_modules');
  if (!existsSync(lockPath)) throw new Error(`error: ${lockPath} not found`);
  if (!existsSync(modulesDir)) throw new Error(`error: ${modulesDir} not found; run npm ci first`);
  const optionalDeps = collectOptionalDeps(modulesDir);
  const missing = missingOptionalDeps(readFileSync(lockPath, 'utf8'), optionalDeps);
  if (missing.length) {
    console.error(`error: yarn.lock lost ${missing.length} optional dependency resolutions (platform entries pruned?):`);
    for (const dep of missing) console.error(`  ${dep}`);
    process.exitCode = 1;
    return;
  }
  console.log(`yarn.lock covers all ${new Set(optionalDeps).size} optional dependencies of the installed tree`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    main(process.argv);
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
