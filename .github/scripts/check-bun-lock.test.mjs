import test from 'node:test';
import assert from 'node:assert/strict';
import { missingOptionalDependencies, optionalDependencyNames, parseBunLock } from './check-bun-lock.mjs';

const lock = [
  '{',
  '  "lockfileVersion": 2,',
  '  "configVersion": 0,',
  '  "workspaces": {',
  '    "": { "optionalDependencies": { "@scope/root-native": "1.0.0", }, },',
  '  },',
  '  "packages": {',
  '    "parent": ["parent@1.0.0", "", { "optionalDependencies": { "@scope/native": "1.0.0", "nested-native": "^2.0.0", }, }, "sha512-test"],',
  '    "parent/@scope/native": ["@scope/native@1.0.0", "", {}],',
  '    "parent/nested-native": ["nested-native@2.1.0", "", {}],',
  '    "@scope/root-native": ["@scope/root-native@1.0.0", "", {}],',
  '  },',
  '}',
].join('\n');

test('parses Bun JSONC lockfiles and includes workspace and nested optional dependencies', () => {
  const parsed = parseBunLock(lock);
  assert.deepEqual(optionalDependencyNames(parsed), ['@scope/native', '@scope/root-native', 'nested-native']);
  assert.deepEqual(missingOptionalDependencies(lock), []);
});

test('reports missing optional dependency resolutions once', () => {
  const incomplete = lock.replace('    "parent/nested-native": ["nested-native@2.1.0", "", {}],\n', '');
  assert.deepEqual(missingOptionalDependencies(incomplete), ['nested-native']);
});

test('accepts regenerated lockfiles with configVersion 1 and still checks optional dependencies', () => {
  const regenerated = lock.replace('"configVersion": 0', '"configVersion": 1');
  assert.deepEqual(missingOptionalDependencies(regenerated), []);
  const incomplete = regenerated.replace('    "parent/nested-native": ["nested-native@2.1.0", "", {}],\n', '');
  assert.deepEqual(missingOptionalDependencies(incomplete), ['nested-native']);
});

test('rejects unsupported lockfile formats', () => {
  assert.throws(() => parseBunLock(lock.replace('"lockfileVersion": 2', '"lockfileVersion": 3')), /expected lockfileVersion 2/);
});

test('rejects malformed or incomplete lockfiles', () => {
  assert.throws(() => parseBunLock('{'), /invalid bun.lock/);
  assert.throws(() => parseBunLock('{"lockfileVersion":2,"configVersion":0}'), /packages map is missing/);
});
