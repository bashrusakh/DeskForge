import test from 'node:test';
import assert from 'node:assert/strict';
import { FOREIGN_LOCKFILES, foreignLockfiles, trackedPaths } from './check-js-lockfiles.mjs';

test('detects a nested npm lockfile and ignores the Bun lockfile', () => {
  const paths = [
    'admin-ui/package.json',
    'admin-ui/package-lock.json',
    'admin-ui/bun.lock',
    'api/swagger-ui/bun.lock',
  ];
  assert.deepEqual(foreignLockfiles(paths), ['admin-ui/package-lock.json']);
});

test('ignores the Bun lockfile and files that are not foreign lockfiles', () => {
  const paths = [
    'admin-ui/bun.lock',
    'web-client-ui/bun.lock',
    'api/resources/web/js/bun.lock',
    'admin-ui/package.json',
    'admin-ui/package-lock.json.bak',
    'api/go.mod',
  ];
  assert.deepEqual(foreignLockfiles(paths), []);
});

test('detects yarn, pnpm and npm shrinkwrap lockfiles', () => {
  const paths = [
    'yarn.lock',
    'web-client-ui/pnpm-lock.yaml',
    'api/swagger-ui/npm-shrinkwrap.json',
    'api/swagger-ui/package.json',
  ];
  assert.deepEqual(foreignLockfiles(paths), [
    'api/swagger-ui/npm-shrinkwrap.json',
    'web-client-ui/pnpm-lock.yaml',
    'yarn.lock',
  ]);
});

test('reports every foreign lockfile name it guards against', () => {
  assert.deepEqual(FOREIGN_LOCKFILES, [
    'package-lock.json',
    'npm-shrinkwrap.json',
    'yarn.lock',
    'pnpm-lock.yaml',
  ]);
});

test('lists tracked files from the repository root regardless of the current directory', () => {
  const calls = [];
  const run = (command, args, options) => {
    calls.push({ command, args, options });
    if (args[0] === 'rev-parse') return Buffer.from('/repo/root\n');
    return Buffer.from('admin-ui/bun.lock\0admin-ui/package.json\0\0web-client-ui/bun.lock\0');
  };
  assert.deepEqual(trackedPaths(run), [
    'admin-ui/bun.lock',
    'admin-ui/package.json',
    'web-client-ui/bun.lock',
  ]);
  assert.deepEqual(calls[0].args, ['rev-parse', '--show-toplevel']);
  const lsFiles = calls.find(call => call.args[0] === 'ls-files');
  assert.deepEqual(lsFiles.args, ['ls-files', '-z']);
  assert.equal(lsFiles.options.cwd, '/repo/root');
});
