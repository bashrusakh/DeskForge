import { execFileSync } from 'node:child_process';
import { basename } from 'node:path';
import { pathToFileURL } from 'node:url';

// Bun is the only package manager used in this repository. A lockfile of
// another manager next to a package.json makes Renovate update that lockfile
// instead of bun.lock, so bun.lock stops being refreshed and the frozen
// lockfile install in CI fails.
export const FOREIGN_LOCKFILES = [
  'package-lock.json',
  'npm-shrinkwrap.json',
  'yarn.lock',
  'pnpm-lock.yaml',
];

export function foreignLockfiles(paths) {
  return paths.filter(path => FOREIGN_LOCKFILES.includes(basename(path))).sort();
}

export function trackedPaths(run = execFileSync) {
  const output = run('git', ['ls-files', '-z']);
  return output.toString('utf8').split('\0').filter(Boolean);
}

function main(argv) {
  const root = argv[2] ?? '.';
  const paths = trackedPaths((command, args) => execFileSync(command, args, { cwd: root }));
  const offending = foreignLockfiles(paths);
  if (offending.length) {
    console.error('error: found ' + offending.length + ' tracked lockfile(s) of unused package managers:');
    for (const path of offending) console.error('  ' + path);
    console.error('A foreign lockfile next to package.json makes Renovate update that lockfile instead of bun.lock, so bun.lock stops being updated.');
    console.error('Bun is the only package manager in this repository; delete these files.');
    process.exitCode = 1;
    return;
  }
  console.log('bun.lock is the only tracked lockfile across all JavaScript packages');
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    main(process.argv);
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
