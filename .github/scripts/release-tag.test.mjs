import { test } from 'node:test';
import assert from 'node:assert/strict';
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
        assert.deepEqual(args, ['fetch', '--prune', '--prune-tags', '--tags', 'origin', 'main']);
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
