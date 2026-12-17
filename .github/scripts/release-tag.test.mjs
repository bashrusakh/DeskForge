import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { stableVersion, isLatestStable, releaseTag } from './release-tag.mjs';

test('only canonical stable versions are accepted', () => {
  assert.deepEqual(stableVersion('v1.2.3'), [1n, 2n, 3n]);
  assert.deepEqual(stableVersion('v0.0.0'), [0n, 0n, 0n]);
  for (const tag of ['1.2.3', 'v1.2', 'v01.2.3', 'v1.2.3-beta.1', 'v1.2.3+build', 'v1.2.3\n', 'latest', 'v' + '1'.repeat(129) + '.2.3']) {
    assert.equal(stableVersion(tag), null, tag);
  }
});

test('stable aliases follow numeric version order, not build completion order', () => {
  assert.equal(isLatestStable('v1.9.9', ['v1.9.9', 'v1.10.0']), false);
  assert.equal(isLatestStable('v1.10.0', ['v1.9.9', 'v1.10.0', 'v2.0.0-rc.1']), true);
  assert.equal(isLatestStable('v2.0.0', ['v2.0.0', 'v1.99.99']), true);
  assert.throws(() => isLatestStable('v2.0.0-rc.1', []), /Invalid/);
});

test('release tag must still point at the build commit reachable from main', () => {
  const sha = 'a'.repeat(40), main = 'b'.repeat(40);
  const git = ({ target = sha, tags = ['v1.2.3'], fail } = {}) => (cmd, args) => {
    assert.equal(cmd, 'git');
    if (args[0] === fail) throw new Error('git failed');
    switch (args[0]) {
      case 'fetch':
        assert.deepEqual(args, ['fetch', '--prune', 'origin', 'main', '+refs/tags/*:refs/tags/*']);
        return Buffer.alloc(0);
      case 'rev-parse':
        return Buffer.from((args[1] === 'FETCH_HEAD' ? main : target) + '\n');
      case 'merge-base':
        assert.deepEqual(args, ['merge-base', '--is-ancestor', sha, main]);
        return Buffer.alloc(0);
      case 'tag':
        assert.deepEqual(args, ['tag', '--merged', main]);
        return Buffer.from(tags.join('\n'));
      default: throw new Error('unexpected command');
    }
  };
  assert.equal(releaseTag('v1.2.3', sha, git()), true);
  assert.equal(releaseTag('v1.2.3', sha, git({ tags: ['v1.2.3', 'v1.2.4'] })), false);
  assert.throws(() => releaseTag('v1.2.3', sha, git({ target: main })), /no longer points/);
  assert.throws(() => releaseTag('v1.2.3', sha, git({ tags: [] })), /missing/);
  assert.throws(() => releaseTag('v1.2.3-rc', sha, git()), /Invalid/);
  for (const fail of ['fetch', 'rev-parse', 'merge-base', 'tag']) {
    assert.throws(() => releaseTag('v1.2.3', sha, git({ fail })), /git failed/);
  }
});

test('release validation refreshes remote tag deletions and moves after checkout', t => {
  const dir = mkdtempSync(join(tmpdir(), 'release-tag-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const remote = join(dir, 'remote.git');
  const seed = join(dir, 'seed');
  const checkout = join(dir, 'checkout');
  const git = (cwd, ...args) => execFileSync('git', args, {
    cwd,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
  git(dir, 'init', '--bare', '-q', remote);
  git(dir, 'init', '-q', '-b', 'main', seed);
  for (const [key, value] of [
    ['user.email', 'test@example.com'],
    ['user.name', 'Test'],
    ['commit.gpgsign', 'false'],
    ['tag.gpgSign', 'false'],
  ]) git(seed, 'config', key, value);
  writeFileSync(join(seed, 'file'), 'one\n');
  git(seed, 'add', 'file');
  git(seed, 'commit', '-qm', 'one');
  const first = git(seed, 'rev-parse', 'HEAD');
  git(seed, 'tag', 'v1.2.3');
  writeFileSync(join(seed, 'file'), 'two\n');
  git(seed, 'commit', '-qam', 'two');
  const second = git(seed, 'rev-parse', 'HEAD');
  git(seed, 'tag', '-a', 'v1.2.4', '-m', 'release');
  git(seed, 'remote', 'add', 'origin', remote);
  git(seed, 'push', '-q', 'origin', 'main', '--tags');
  git(dir, 'clone', '-q', '-b', 'main', remote, checkout);
  // A fetch-depth 0 tag checkout creates local refs for every remote tag.
  git(checkout, 'fetch', '-q', '--tags', 'origin');
  assert.deepEqual(git(checkout, 'tag', '--list').split('\n').sort(), ['v1.2.3', 'v1.2.4']);
  const run = (cmd, args, options = {}) => execFileSync(cmd, args, {
    stdio: ['ignore', 'pipe', 'pipe'],
    ...options,
    cwd: checkout,
  });

  // Deleting the latest release tag remotely must fail closed despite the stale local tag.
  git(remote, 'update-ref', '-d', 'refs/tags/v1.2.4');
  assert.equal(git(checkout, 'rev-parse', 'refs/tags/v1.2.4^{commit}'), second);
  assert.throws(() => releaseTag('v1.2.4', second, run));

  // Deleting a newer tag remotely must remove it from the ordering set.
  git(remote, 'update-ref', 'refs/tags/v1.2.4', second);
  git(checkout, 'fetch', '-q', '--tags', 'origin');
  git(remote, 'update-ref', '-d', 'refs/tags/v1.2.4');
  assert.equal(releaseTag('v1.2.3', first, run), true);

  // A tag moved remotely must be refreshed and rejected against the build commit.
  git(remote, 'update-ref', 'refs/tags/v1.2.3', second);
  assert.throws(() => releaseTag('v1.2.3', first, run), /no longer points/);
});
