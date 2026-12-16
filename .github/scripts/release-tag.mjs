import { execFileSync } from 'node:child_process';
import { pathToFileURL } from 'node:url';

// Only canonical, Docker-compatible stable SemVer tags are release inputs.
const stablePattern = /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/;
export function stableVersion(tag) {
  if (typeof tag !== 'string' || tag.length > 129) return null;
  const match = stablePattern.exec(tag);
  return match && match[0] === tag ? match.slice(1).map(BigInt) : null;
}

export function isLatestStable(tag, tags) {
  const version = stableVersion(tag);
  if (!version) throw new Error('Invalid stable release tag');
  return !tags.some(other => {
    const candidate = stableVersion(other);
    if (!candidate) return false;
    const different = candidate.findIndex((part, i) => part !== version[i]);
    return different !== -1 && candidate[different] > version[different];
  });
}

export function releaseTag(tag, sha, run = execFileSync) {
  if (!stableVersion(tag) || !/^[0-9a-f]{40}$/.test(sha || '')) {
    throw new Error('Invalid stable release tag or SHA');
  }
  // Refresh both main and tags, fail closed on moved/deleted tags or fetch errors.
  run('git', ['fetch', '--prune', 'origin', 'main', '+refs/tags/*:refs/tags/*'], { stdio: ['ignore', 'ignore', 'inherit'] });
  const main = run('git', ['rev-parse', 'FETCH_HEAD']).toString().trim();
  const target = run('git', ['rev-parse', '--verify', 'refs/tags/' + tag + '^{commit}']).toString().trim();
  if (!/^[0-9a-f]{40}$/.test(main) || target !== sha) throw new Error('Release tag no longer points at the build commit');
  run('git', ['merge-base', '--is-ancestor', sha, main], { stdio: 'ignore' });
  const tags = run('git', ['tag', '--merged', main]).toString().split('\n').filter(Boolean);
  if (!tags.includes(tag)) throw new Error('Release tag missing from main history');
  return isLatestStable(tag, tags);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const mode = process.argv[2];
  if (!['validate', 'current'].includes(mode)) throw new Error('Expected validate or current');
  if (process.env.GITHUB_EVENT_NAME !== 'push' || process.env.GITHUB_REF_TYPE !== 'tag') {
    throw new Error('Stable publication requires a tag push');
  }
  const current = releaseTag(process.env.GITHUB_REF_NAME, process.env.GITHUB_SHA);
  if (mode === 'current') console.log(current);
}
