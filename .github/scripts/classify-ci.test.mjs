import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { classify, changedPaths, prChangedPaths, hasReleaseInputs, releaseCurrent, dockerLane, NON_RELEASE_PATHS } from './classify-ci.mjs';

const componentDocs = ['rules/PROJECT_RULES.md', 'rules/CONFIGURATION_RULES.md', 'rules/nested/example.md', 'api/README.md', 'admin-ui/README.md', 'web-client-ui/README.md'];

const cases = [
  ...componentDocs.map(path => ({ paths: [path], want: [] })),
  { paths: componentDocs, want: [] },
  { paths: [...componentDocs, 'api/service/user.go'], want: ['go', 'ui', 'amd64', 'arm64'] },
  { paths: componentDocs, full: true, want: ['go', 'rust', 'ui', 'installer', 'amd64', 'arm64'] },
  {"paths":["README.md","docs/DEPLOYMENT.md"],"want":[]},
  {"paths":["renovate.json"],"want":["validate_config"]},
  {"paths":["api/http/controller/api/login.go"],"want":["go","ui","amd64","arm64"]},
  {"paths":["api/http/router/mfa_test.go"],"want":["go"]},
  {"paths":["api/resources/web/js/bun.lock","api/resources/web/js/package.json"],"want":["go","ui","amd64","arm64"]},
  {"paths":["api/resources/web/js/.npmrc"],"want":["go","ui","amd64","arm64"]},
  {"paths":["api/resources/web/js/src/example.ts"],"want":["go","ui","amd64"]},
  {"paths":["go.mod"],"want":["go","rust","ui","installer","amd64","arm64"]},
  {"paths":["go.work"],"want":["go","rust","ui","installer","amd64","arm64"]},
  {"paths":[".bun-version"],"want":["go","rust","ui","installer","amd64","arm64"]},
  {"paths":["rust-toolchain.toml"],"want":["go","rust","ui","installer","amd64","arm64"]},
  {"paths":["admin-ui/src/views/login/login.vue"],"want":["ui","amd64"]},
  {"paths":["admin-ui/bun.lock"],"want":["ui","amd64","arm64"]},
  {"paths":["web-client-ui/src/App.vue"],"want":["ui","amd64"]},
  {"paths":["web-client-ui/bun.lock"],"want":["ui","amd64","arm64"]},
  {"paths":["web-client-ui/tests/session-store.test.mjs"],"want":["ui"]},
  {"paths":["server/Cargo.lock","libs/hbb_common/src/tcp.rs"],"want":["rust","amd64","arm64"]},
  {"paths":["tests/install_test.sh","compose.standalone.yaml"],"want":["installer","amd64","arm64"]},
  {"paths":["tests/webclient-core.test.mjs"],"want":["ui","amd64"]},
  {"paths":["tests/webcodecs.test.mjs"],"want":["ui"]},
  {"paths":["tests/admin_ui_browser.py"],"want":["ui"]},
  {"paths":["tests/admin_ui_browser.sh"],"want":["ui"]},
  {"paths":["docker/Dockerfile"],"want":["go","rust","ui","installer","amd64","arm64"]},
  {"paths":["new-component/file"],"want":["go","rust","ui","installer","amd64","arm64"]},
  {"paths":[".github/workflows/build.yml"],"want":["go","rust","ui","installer","amd64","arm64","validate_config"]},
  {"paths":["admin-ui/src/App.vue","server/src/main.rs"],"want":["rust","ui","amd64","arm64"]},
  {"paths":["api/foo_test.go","README.md"],"full":true,"want":["go","rust","ui","installer","amd64","arm64"]},
  {"paths":null,"want":["go","rust","ui","installer","amd64","arm64","validate_config"]},
  {"paths":[],"want":["go","rust","ui","installer","amd64","arm64","validate_config"]}
];
cases.push(
  { paths: ['api/service/user.go'], want: ['go', 'ui', 'amd64', 'arm64'] },
  { paths: ['api/go.sum'], want: ['go', 'ui', 'amd64', 'arm64'] },
  { paths: ['api/http/middleware/rustauth.go'], want: ['go', 'ui', 'amd64', 'arm64'] }
);
for (const { paths, full, want } of cases) {
  test(JSON.stringify({ paths, full }), () => {
    const flags = classify(paths, full);
    assert.deepEqual(Object.keys(flags).filter(key => flags[key]).sort(), [...want].sort());
  });
}

test('invalid SHA or unavailable history must fail closed', () => {
  assert.equal(changedPaths('invalid', () => { throw new Error('must not run'); }), null);
  assert.equal(changedPaths('a'.repeat(40), () => { throw new Error('missing history'); }), null);
});

test('NUL-separated git paths preserve whitespace and both rename sides', () => {
  const calls = [];
  const paths = changedPaths('a'.repeat(40), (command, args) => {
    calls.push([command, args]);
    return Buffer.from('api/a_test.go\0server/src/file with space.rs\0');
  });
  assert.deepEqual(paths, ['api/a_test.go', 'server/src/file with space.rs']);
  assert.ok(calls[1][1].includes('--no-renames'));
  assert.ok(calls[1][1].includes('-z'));
});

test('metadata policy agrees with GitHub trigger', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const block = workflow.match(/    paths:\n((?:      - "[^"]+"\n)+)/);
  assert.ok(block);
  assert.deepEqual([...block[1].matchAll(/- "([^"]+)"/g)].map(match => match[1]), ['**', ...NON_RELEASE_PATHS.map(path => '!' + path)]);
});

test('metadata changes are not release inputs; unknown paths fail closed', () => {
  const metadata = ['LICENSE', 'NOTICE', '.gitignore', '.github/ISSUE_TEMPLATE/bug_report.yml',
    '.github/PULL_REQUEST_TEMPLATE.md', '.github/workflows/triage-pr.yml', 'docs/a.md', 'docs/nested/a.md'];
  assert.equal(hasReleaseInputs(metadata), false);
  for (const path of componentDocs) {
    assert.equal(hasReleaseInputs([path]), false, path);
  }
  assert.equal(hasReleaseInputs(componentDocs), false);
  assert.equal(hasReleaseInputs([...componentDocs, 'api/service/user.go']), true);
  assert.equal(hasReleaseInputs([...componentDocs, 'web-client-ui/tests/session-store.test.mjs']), true);
  assert.deepEqual(Object.values(classify(metadata)), Object.values(classify(['README.md'])));
  assert.equal(hasReleaseInputs([]), false);
  assert.equal(hasReleaseInputs(null), true);
  assert.equal(hasReleaseInputs(['docs/a.md', 'server/src/main.rs']), true);
  assert.equal(hasReleaseInputs(['.github/workflows/build.yml']), true);
  assert.equal(hasReleaseInputs(['.github/workflows/triage-new.yml']), true);
  assert.equal(hasReleaseInputs(['docs/script.sh']), true);
  assert.equal(hasReleaseInputs(['rules/script.sh']), true);
  assert.deepEqual(classify(['rules/script.sh']), classify(['new-component/file']));
  assert.equal(hasReleaseInputs(['.github/workflows/merge-readiness.yml']), false);
  for (const path of ['api/foo_test.go', 'api/http/a_test.go', 'admin-ui/tests/example.test.mjs',
    'tests/install_test.sh', 'tests/admin_ui_browser.py', 'tests/admin_ui_browser.sh']) {
    assert.equal(hasReleaseInputs([path]), true, path);
  }
  assert.equal(hasReleaseInputs(['api/resources/web/example_test.go']), true);
  assert.equal(classify(['api/foo_test.go']).go, true);
  assert.equal(classify(['admin-ui/tests/example.test.mjs']).ui, true);
  assert.equal(classify(['tests/install_test.sh']).installer, true);
});

test('use actual merge parent and validate PR head', () => {
  const merge = 'a'.repeat(40), base = 'b'.repeat(40), head = 'c'.repeat(40);
  const calls = [];
  const run = (command, args) => {
    calls.push(args);
    if (args[0] === 'rev-list') return Buffer.from(merge + ' ' + base + ' ' + head);
    if (args[0] === 'merge-base') return Buffer.alloc(0);
    return Buffer.from('admin-ui/src/App.vue\0');
  };
  assert.deepEqual(prChangedPaths(head, run), ['admin-ui/src/App.vue']);
  assert.ok(calls[2].includes(base));
  assert.equal(prChangedPaths('d'.repeat(40), run), null);
  assert.equal(prChangedPaths(head, () => Buffer.from(merge)), null);
});

test('publication jobs explicitly handle skipped ancestors and verdict checks both', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  for (const [job, dependency] of [['publish-image-platform', 'ci-gate'], ['publish-image', 'publish-image-platform']]) {
    const block = workflow.split('\n  ' + job + ':\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
    assert.ok(block);
    assert.ok(block.includes("!cancelled() && needs." + dependency + ".result == 'success'"));
  }
  assert.ok(workflow.includes('needs: [ci-gate, publish-image-platform, publish-image, publish-release-manifest]'));
  assert.ok(workflow.includes('test "$PUBLISH" = success'));
  assert.ok(workflow.includes('if [ "$REF_TYPE" = tag ]; then test "$MANIFEST" = success; fi'));
});


test('PR Docker waits for all applicable source checks and rejects failed or unexpected skips', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const docker = workflow.split('\n  docker:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  assert.ok(docker);
  assert.ok(docker.includes('needs: [changes, go, installer, admin-ui, web-client-ui, rust]'));
  assert.ok(docker.includes("!cancelled() && !(((github.event_name == 'push' && github.ref == 'refs/heads/main') || (github.event_name == 'push' && github.ref_type == 'tag') || (github.event_name == 'workflow_dispatch' && inputs.beta && github.ref_type == 'branch')))"));
  for (const job of ['changes', 'go']) {
    assert.ok(docker.includes("needs." + job + ".result == 'success'"));
  }
  for (const [flag, job] of [['installer', 'installer'], ['ui', 'admin-ui'], ['rust', 'rust']]) {
    assert.ok(docker.includes("needs.changes.outputs." + flag + " == 'true' && needs." + job + ".result == 'success'"));
    assert.ok(docker.includes("needs.changes.outputs." + flag + " == 'false' && needs." + job + ".result == 'skipped'"));
  }
  assert.ok(docker.includes('fail-fast: false'));
  assert.ok(docker.includes('platform: amd64') && docker.includes('platform: arm64'));
});


test('release freshness rejects newer release inputs, permits metadata and fails closed', () => {
  const sha = 'a'.repeat(40), main = 'b'.repeat(40);
  function git(paths, fail) {
    return (command, args) => {
      assert.equal(command, 'git');
      if (args[0] === fail) throw new Error('git failed');
      switch (args[0]) {
        case 'fetch': assert.deepEqual(args, ['fetch', '--no-tags', 'origin', 'main']); break;
        case 'rev-parse': return Buffer.from(main + '\n');
        case 'merge-base': assert.deepEqual(args, ['merge-base', '--is-ancestor', sha, main]); break;
        case 'diff':
          assert.deepEqual(args, ['diff', '--no-renames', '--name-only', '-z', sha, main]);
          return Buffer.from(paths.join('\0'));
        default: throw new Error('unexpected command');
      }
      return Buffer.alloc(0);
    };
  }
  assert.equal(releaseCurrent(sha, git([])), true);
  assert.equal(releaseCurrent(sha, git(['README.md', 'docs/nested/a.md', '.github/workflows/merge-readiness.yml'])), true);
  for (const path of componentDocs) {
    assert.equal(releaseCurrent(sha, git([path])), true, path);
  }
  assert.equal(releaseCurrent(sha, git(componentDocs)), true);
  assert.equal(releaseCurrent(sha, git([...componentDocs, 'api/service/user.go'])), false);
  // A test-only fix must start a replacement release, even if the image is unchanged.
  for (const path of ['api/foo_test.go', 'admin-ui/tests/example.test.mjs', 'tests/admin_ui_browser.py']) {
    assert.equal(releaseCurrent(sha, git([path])), false, path);
  }
  assert.equal(releaseCurrent(sha, git(['README.md', 'server/src/main.rs'])), false);
  assert.equal(releaseCurrent(sha, git(['unknown/new-file'])), false);
  for (const fail of ['fetch', 'rev-parse', 'merge-base', 'diff']) {
    assert.throws(() => releaseCurrent(sha, git([], fail)), /git failed/);
  }
  assert.throws(() => releaseCurrent('invalid', git([])), /Invalid release SHA/);
});

test('superseded release skips both native builds and publish, never accepts failed checks', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  assert.ok(workflow.includes("needs.ci-gate.outputs.release-current == 'true'"));
  assert.equal((workflow.match(/--release-current "\$GITHUB_SHA"/g) || []).length, 2);
  assert.ok(workflow.includes('test "$CI" = success'));
  assert.ok(workflow.includes('test "$BUILD" = skipped'));
  assert.ok(workflow.includes('test "$PUBLISH" = skipped'));
  assert.ok(workflow.includes('server -> target\n            libs/hbb_common -> target'));
  assert.ok(!workflow.includes('run: cargo check --locked'));
});


test('only automatic beta shares latest-wins concurrency; stable tags are independent', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const auto = "github.event_name == 'push' && github.ref == 'refs/heads/main'";
  const publication = "((github.event_name == 'push' && github.ref == 'refs/heads/main') || (github.event_name == 'push' && github.ref_type == 'tag') || (github.event_name == 'workflow_dispatch' && inputs.beta && github.ref_type == 'branch'))";
  assert.ok(workflow.includes("cancel-in-progress: ${{ github.event_name == 'pull_request' || (" + auto + ") }}"));
  assert.ok(workflow.includes("(" + auto + ") && 'publish-main' || github.run_id"));
  assert.ok(workflow.includes("tags: ['v[0-9]+.[0-9]+.[0-9]+']"));
  assert.ok(!workflow.includes('inputs.publish'));
  assert.ok(!workflow.includes('schedule:'));
  assert.ok(workflow.includes('beta:\n        description: Build and publish a beta image from this branch'));
  for (const job of ['publish-image-platform', 'publish-image', 'publish-verdict']) {
    const block = workflow.split('\n  ' + job + ':\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
    assert.ok(block?.includes(publication));
  }
  assert.ok(workflow.includes('RELEASE: ${{ ' + publication + ' }}'));
});

test('stable aliases are written only by a stable tag push and verified by digest', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const promotion = workflow.split('      - name: Promote stable release manifest\n')[1]?.split('\n  publish-verdict:')[0];
  assert.ok(promotion?.includes("if: ${{ github.event_name == 'push' && github.ref_type == 'tag' }}"));
  assert.ok(promotion.includes('bun .github/scripts/release-tag.mjs current'));
  assert.ok(promotion.includes('verify_tag "$version"'));
  assert.ok(promotion.includes('verify_tag stable') && promotion.includes('verify_tag latest'));
  assert.equal((workflow.match(/\$image:latest/g) || []).length, 1);
  assert.equal((workflow.match(/\$image:stable/g) || []).length, 1);
  assert.ok(workflow.includes('name: Validate stable release tag'));
  assert.ok(workflow.includes('bun .github/scripts/release-tag.mjs validate'));
  assert.ok(workflow.includes("github.event_name == 'workflow_dispatch' && inputs.beta && github.ref_type != 'branch'"));
});


test('tag promotion is serialized across branches without serializing native builds', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const publish = workflow.split('\n  publish-image:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  const platform = workflow.split('\n  publish-image-platform:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  assert.ok(publish);
  assert.ok(platform);
  // Beta and main promotions write shared tags, so promotion and its digest verification must not interleave.
  assert.ok(publish.includes('group: publish-ghcr-promotion'));
  // queue: max keeps pending promotions instead of dropping them.
  assert.ok(publish.includes('queue: max'));
  assert.ok(!/^[ \t]+cancel-in-progress:/m.test(publish));
  // Native platform builds stay parallel: no shared promotion concurrency on the build job.
  assert.ok(!platform.includes('publish-ghcr-promotion'));
  assert.ok(!/^[ \t]+concurrency:/m.test(platform));
});


test('PR Docker queues heavy builds per architecture without dropping distinct PRs', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const docker = workflow.split('\n  docker:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  assert.ok(docker?.includes("group: pr-docker-${{ matrix.platform }}-${{ github.event_name == 'pull_request' && needs.changes.outputs[matrix.platform] == 'true' && needs.changes.outputs.docker-lane || github.run_id }}"));
  assert.ok(docker.includes('cancel-in-progress: false\n      queue: max'));
  assert.ok(docker.includes('platform: amd64') && docker.includes('platform: arm64'));
});


test('PR Docker lanes are stable, bounded, and preserve the original even-number lane', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  assert.ok(workflow.includes(`contains(fromJSON('["build","build-1"]'), needs.changes.outputs.docker-lane)`));
  assert.ok(workflow.includes('PR_NUMBER: ${{ github.event.pull_request.number }}'));
  assert.ok(workflow.includes('docker-lane: ${{ steps.diff.outputs.docker-lane }}'));
  assert.equal(dockerLane('280', true), 'build');
  assert.equal(dockerLane('281', true), 'build-1');
  assert.equal(dockerLane('282', true), 'build');
  assert.equal(dockerLane('283', true), 'build-1');
  assert.equal(dockerLane(undefined, false), 'build');
  for (const invalid of ['', '0', '-1', '1.5', '01', 'abc', undefined]) {
    assert.throws(() => dockerLane(invalid, true), /Invalid PR number/);
  }
  assert.deepEqual(new Set(Array.from({ length: 100 }, (_, i) => dockerLane(String(i + 1), true))), new Set(['build', 'build-1']));
});


test('only automatic main releases wait before source checks', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const wait = workflow.split('\n  release-wait:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  const changes = workflow.split('\n  changes:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  assert.ok(wait?.includes("github.event_name == 'push' && github.ref == 'refs/heads/main'"));
  assert.ok(wait.includes('name: release-debounce\n      deployment: false'));
  assert.ok(!wait.includes('sleep'));
  assert.ok(changes?.includes('needs: release-wait'));
  assert.ok(changes.includes("(github.event_name == 'push' && github.ref == 'refs/heads/main') && needs.release-wait.result == 'success'"));
  assert.ok(changes.includes("!(github.event_name == 'push' && github.ref == 'refs/heads/main') && needs.release-wait.result == 'skipped'"));
  assert.ok(changes.includes('!cancelled()'));
});

test('Go CI cache is isolated from UI and saved only after full checks', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const go = workflow.split('\n  go:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  const ui = workflow.split('\n  admin-ui:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  assert.ok(go?.includes('cache: false') && ui?.includes('cache: false'));
  assert.ok(!go.includes('cache: true') && !ui.includes('cache: true\n          cache-dependency-path: |\n            api/go.sum'));
  assert.ok(go.includes('actions/cache/restore@') && go.includes('actions/cache/save@'));
  assert.ok(go.includes('steps.go-ci-cache.outputs.toolchain-prefix'));
  assert.ok(go.includes("steps.go-ci-final.outputs.save == 'true'"));
  assert.ok(go.indexOf('go test -count=1 ./...') < go.indexOf('go vet ./...'));
  assert.ok(go.indexOf('go vet ./...') < go.indexOf('go build -o'));
  assert.ok(go.indexOf('go build -o') < go.indexOf('Validate populated Go CI cache'));
  assert.ok(go.indexOf('Validate populated Go CI cache') < go.indexOf('Save populated Go CI cache'));
  assert.ok(!ui.includes('go-ci-cache.sh'));
});

test('native PR and release builds share the same action and smoke contract', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const action = readFileSync(new URL('../actions/native-image/action.yml', import.meta.url), 'utf8');
  const docker = workflow.split('\n  docker:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  const publish = workflow.split('\n  publish-image-platform:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  assert.ok(docker?.includes('uses: ./.github/actions/native-image'));
  assert.ok(docker.includes("publish: 'false'"));
  assert.ok(publish?.includes('uses: ./.github/actions/native-image'));
  assert.ok(publish.includes("publish: 'true'"));
  assert.ok(action.includes("load: ${{ inputs.publish == 'false' }}"));
  assert.ok(action.includes('push-by-digest=true,name-canonical=true,push=true'));
  assert.ok(action.includes('docker/scripts/ci-smoke-test.sh'));
  assert.ok(!action.includes('type=gha'));
  assert.ok(action.indexOf('Test exact native image') < action.indexOf('Save populated Go Docker caches'));
});

test('published Docker images derive channel, version and commit from git', () => {
  const action = readFileSync(new URL('../actions/native-image/action.yml', import.meta.url), 'utf8');
  const docker = readFileSync(new URL('../../docker/Dockerfile', import.meta.url), 'utf8');
  const smoke = readFileSync(new URL('../../docker/scripts/ci-smoke-test.sh', import.meta.url), 'utf8');
  // A tag push keeps the exact tag; every other build uses the nearest
  // reachable tag, or dev when the repository has no tags, plus the short commit.
  assert.ok(action.includes('id: version'));
  assert.ok(action.includes('version="$REF_NAME"'));
  assert.ok(action.includes('git describe --tags --abbrev=0'));
  assert.ok(action.includes('|| version=dev'));
  for (const unsupported of ['--match', '--long', '--always']) {
    assert.ok(!action.includes(unsupported), unsupported);
  }
  assert.ok(action.includes('commit="$(git rev-parse --short HEAD)"'));
  // Beta is an explicit channel marker for main and manual beta builds only.
  assert.ok(action.includes("github.event_name == 'push' && github.ref == 'refs/heads/main'"));
  assert.ok(action.includes("github.event.inputs.beta == 'true'"));
  assert.ok(action.includes('VERSION=${{ steps.version.outputs.version }}'));
  assert.ok(action.includes('COMMIT=${{ steps.version.outputs.commit }}'));
  assert.ok(action.includes('BETA=${{ steps.version.outputs.beta }}'));
  assert.ok(action.includes('EXPECTED_VERSION: ${{ steps.version.outputs.version }}'));
  assert.ok(action.includes('EXPECTED_COMMIT: ${{ steps.version.outputs.commit }}'));
  assert.ok(action.includes('EXPECTED_BETA: ${{ steps.version.outputs.beta }}'));
  assert.ok(action.includes('ci-smoke-test.sh "$PLATFORM" "$IMAGE" "$EXPECTED_VERSION" "$EXPECTED_COMMIT" "$EXPECTED_BETA"'));
  assert.ok(docker.includes('ARG VERSION\n'));
  assert.ok(docker.includes('ARG COMMIT\n'));
  assert.ok(docker.includes('ARG BETA\n'));
  assert.ok(docker.includes('if [ -n "${VERSION:-}" ]'));
  assert.ok(docker.includes('if [ -n "${COMMIT:-}" ]'));
  assert.ok(docker.includes("printf '%s' \"$VERSION\" > /app/resources/version"));
  assert.ok(docker.includes("printf '%s' \"$COMMIT\" > /app/resources/commit"));
  assert.ok(docker.includes("printf '1' > /app/resources/beta"));
  assert.ok(docker.indexOf('ARG VERSION\n') > docker.indexOf('COPY api/resources /app/resources'));
  assert.ok(smoke.includes('expected_version=${3:-$(cat api/resources/version)}'));
  assert.ok(smoke.includes('expected_commit=${4:-$(git rev-parse --short HEAD)}'));
  assert.ok(smoke.includes('expected_beta=${5:-false}'));
  assert.ok(smoke.includes('/app/resources/commit'));
  assert.ok(smoke.includes('/api/version'));
  assert.ok(smoke.includes('/api/admin/config/admin'));
  assert.ok(smoke.includes('.code == 0 and .data == $version'));
  assert.ok(smoke.includes('.data.version == $version and .data.commit == $commit and .data.beta == $beta'));
});

test('native action uses an explicit sccache input, not workflow-only vars', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const action = readFileSync(new URL('../actions/native-image/action.yml', import.meta.url), 'utf8');
  assert.ok(!action.includes('vars.'));
  assert.ok(action.includes("if: ${{ inputs.sccache == 'true' }}"));
  assert.equal((workflow.match(/sccache: /g) || []).length, 2);
  assert.ok(workflow.includes("vars.DESKFORGE_SCCACHE != '0' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)"));
});

test('SQLx uses runtime queries without offline metadata or a dummy database', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const docker = readFileSync(new URL('../../docker/Dockerfile', import.meta.url), 'utf8');
  // database.rs includes the canonical schema, so it must reach the Docker build.
  assert.ok(docker.includes('COPY server/schema.sql ./'));
  assert.ok(!docker.includes('sqlx-data.json'));
  assert.ok(!docker.includes('SQLX_OFFLINE'));
  assert.ok(!docker.includes('DATABASE_URL'));
  assert.ok(!workflow.includes('SQLX_OFFLINE'));
  assert.ok(!workflow.includes('cargo sqlx prepare'));
  assert.ok(!workflow.includes('SQLX_DATA_BEGIN'));
});

test('selected Go checks require real test execution, vet and build before CI gate succeeds', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const go = workflow.split('\n  go:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  const gate = workflow.split('\n  ci-gate:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  assert.ok(go?.includes('go test -count=1 ./...'));
  assert.ok(go.includes('GOTOOLCHAIN: local'));
  for (const [step, output] of [['go-tests', 'tests'], ['go-vet', 'vet'], ['go-build', 'build']]) {
    assert.ok(go.includes('id: ' + step));
    assert.ok(go.includes(output + ': $' + '{{ steps.' + step + '.outcome }}'));
    assert.ok(gate?.includes('needs.go.outputs.' + output));
  }
  assert.ok(gate.includes('if [ "$RUN_GO" = true ]; then\n            test "$GO_TESTS" = success\n            test "$GO_VET" = success\n            test "$GO_BUILD" = success'));
});

test('Windows Swagger build uses the pinned Bun toolchain and is required by the CI gate', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const windows = workflow.split('\n  windows-swagger-ui:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  assert.ok(windows, 'Windows Swagger job must exist');
  assert.ok(windows.includes('runs-on: windows-2025'));
  assert.ok(windows.includes('bun-version-file: .bun-version'));
  assert.ok(windows.includes('bun install --frozen-lockfile --ignore-scripts'));
  assert.ok(windows.includes('bun run build'));
  assert.ok(workflow.includes('windows-swagger-ui, rust, docker'));
  assert.ok(workflow.includes('check_result "$RUN_UI" "$WINDOWS_SWAGGER"'));
});

test('toolchain consistency covers every language and the shared Bun image stage', () => {
  const workflow = readFileSync(new URL('../workflows/build.yml', import.meta.url), 'utf8');
  const go = workflow.split('\n  go:\n')[1]?.split(/\n  [a-z][a-z-]+:/)[0];
  assert.ok(go?.includes('Check Go toolchain version consistency'));
  assert.ok(go.includes('Check Bun toolchain version consistency'));
  assert.ok(go.includes('AS js-toolchain$/'));
  assert.ok(go.includes('FROM oven'));
  assert.ok(go.includes('FROM js-toolchain AS admin-ui-builder'));
  assert.ok(go.includes('FROM js-toolchain AS swagger-ui-builder'));
  assert.ok(go.includes('FROM js-toolchain AS web-client-ui-builder'));
  const docker = readFileSync(new URL('../../docker/Dockerfile', import.meta.url), 'utf8');
  assert.ok(docker.includes('COPY .bun-version /tmp/.bun-version'));
  assert.ok(go.includes('Check Rust toolchain version consistency'));
  assert.ok(go.includes('AS rust-chef$/'));
});
