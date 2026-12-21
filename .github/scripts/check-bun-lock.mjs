import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

export function parseBunLock(text) {
  let lock;
  try {
    // Bun's JSONC lockfile permits trailing commas; package metadata is otherwise JSON.
    lock = JSON.parse(text.replace(/,\s*([}\]])/g, '$1'));
  } catch (error) {
    throw new Error('invalid bun.lock: ' + error.message);
  }
  if (!lock || typeof lock !== 'object') {
    throw new Error('invalid bun.lock: root object is missing');
  }
  // configVersion selects install defaults, not the lockfile format.
  if (lock.lockfileVersion !== 2) {
    throw new Error('unsupported bun.lock format: expected lockfileVersion 2');
  }
  if (!lock.packages || typeof lock.packages !== 'object') {
    throw new Error('invalid bun.lock: packages map is missing');
  }
  return lock;
}

export function optionalDependencyNames(lock) {
  const names = new Set();
  const collect = (metadata) => {
    const optional = metadata?.optionalDependencies;
    if (optional && typeof optional === 'object') {
      for (const name of Object.keys(optional)) names.add(name);
    }
  };
  for (const workspace of Object.values(lock.workspaces ?? {})) collect(workspace);
  for (const entry of Object.values(lock.packages)) {
    if (Array.isArray(entry)) collect(entry[2]);
  }
  return [...names].sort();
}

export function missingOptionalDependencies(lockText) {
  const lock = parseBunLock(lockText);
  const packagePaths = Object.keys(lock.packages);
  return optionalDependencyNames(lock).filter((name) =>
    !packagePaths.some((path) => path === name || path.endsWith('/' + name))
  );
}

function main(argv) {
  const root = argv[2] ?? '.';
  const lockPath = join(root, 'bun.lock');
  if (!existsSync(lockPath)) throw new Error('error: ' + lockPath + ' not found');
  const lockText = readFileSync(lockPath, 'utf8');
  const lock = parseBunLock(lockText);
  const names = optionalDependencyNames(lock);
  const packagePaths = Object.keys(lock.packages);
  const missing = names.filter((name) =>
    !packagePaths.some((path) => path === name || path.endsWith('/' + name))
  );
  if (missing.length) {
    console.error('error: bun.lock is missing ' + missing.length + ' optional dependency resolutions:');
    for (const name of missing) console.error('  ' + name);
    process.exitCode = 1;
    return;
  }
  console.log('bun.lock covers all ' + names.length + ' optional dependencies across platforms');
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    main(process.argv);
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
