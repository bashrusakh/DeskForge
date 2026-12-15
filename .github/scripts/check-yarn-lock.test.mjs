import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { collectOptionalDeps, missingOptionalDeps, yarnLockPatterns } from './check-yarn-lock.mjs';

test('parses yarn v1 pattern headers, including quoted and combined entries', () => {
  const lock = `# yarn lockfile v1

"@bufbuild/buf@^1.76.0":
  version "1.76.0"

"@oxc-project/types@0.161.0", "@oxc-project/types@=0.161.0":
  version "0.161.0"

fsevents@~2.3.3:
  version "2.3.3"
`;
  assert.deepEqual([...yarnLockPatterns(lock)].sort(), [
    '@bufbuild/buf@^1.76.0',
    '@oxc-project/types@0.161.0',
    '@oxc-project/types@=0.161.0',
    'fsevents@~2.3.3',
  ]);
});

test('reports each optional dependency missing from the lock once', () => {
  const lock = `"@bufbuild/buf-linux-x64@1.76.0":
  version "1.76.0"
`;
  assert.deepEqual(
    missingOptionalDeps(lock, [
      '@bufbuild/buf-linux-x64@1.76.0',
      '@bufbuild/buf-darwin-arm64@1.76.0',
      '@bufbuild/buf-darwin-arm64@1.76.0',
    ]),
    ['@bufbuild/buf-darwin-arm64@1.76.0'],
  );
});

test('collects optional dependencies from scoped and nested packages', (t) => {
  const root = mkdtempSync(join(tmpdir(), 'check-yarn-lock-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const write = (dir, pkg) => {
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, 'package.json'), JSON.stringify(pkg));
  };
  write(join(root, '@scope', 'parent'), { optionalDependencies: { '@scope/native-darwin': '1.0.0' } });
  write(join(root, 'plain'), { optionalDependencies: { 'plain-native': '^2.0.0' } });
  write(join(root, 'plain', 'node_modules', 'nested'), { optionalDependencies: { 'nested-native': '~3.0.0' } });
  mkdirSync(join(root, '.bin'), { recursive: true });
  assert.deepEqual(collectOptionalDeps(root).sort(), [
    '@scope/native-darwin@1.0.0',
    'nested-native@~3.0.0',
    'plain-native@^2.0.0',
  ]);
});
