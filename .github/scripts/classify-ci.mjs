import { execFileSync } from 'node:child_process';
import { appendFileSync, readFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

// Keep GitHub push filters and release freshness aligned (tested).
// Test changes can repair a failed release, so they are release inputs even
// when they do not change the production image.
export const METADATA_PATHS = [
  "README.md",
  "CHANGELOG.md",
  "CONTRIBUTING.md",
  "AGENTS.md",
  "rules/**/*.md",
  "api/README.md",
  "admin-ui/README.md",
  "web-client-ui/README.md",
  "docs/**/*.md",
  "github-build/**/*.md",
  "LICENSE",
  "NOTICE",
  ".gitignore",
  ".github/ISSUE_TEMPLATE/**",
  ".github/PULL_REQUEST_TEMPLATE.md",
  ".github/workflows/triage-backlog.yml",
  ".github/workflows/triage-issue.yml",
  ".github/workflows/triage-pr.yml",
  "renovate.json"
];

// Supported glob subset: literal characters, **/ (zero or more directories),
// ** (any suffix). The policy contains no other wildcard syntax.
export const NON_RELEASE_PATHS = [...METADATA_PATHS, ".github/workflows/merge-readiness.yml"];

const pathMatchers = patterns => patterns.map(pattern => {
  const regex = pattern.split(/(\*\*\/|\*\*|\*)/).map(part => {
    if (part === '**/') return '(?:.*/)?';
    if (part === '**') return '.*';
    if (part === '*') return '[^/]*';
    return part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  }).join('');
  return new RegExp('^' + regex + '$', 's');
});

const metadataPaths = pathMatchers(METADATA_PATHS);
const releaseExcludedPaths = pathMatchers(NON_RELEASE_PATHS);
const matches = (patterns, path) => patterns.some(regex => regex.test(path));
const isMetadata = path => matches(metadataPaths, path);

export function hasReleaseInputs(paths) {
  return paths === null || paths.some(path => !matches(releaseExcludedPaths, path));
}

// Fetch current main; a newer release-relevant change supersedes this release.
// Metadata-only commits do not start a replacement and must not suppress it.
export function releaseCurrent(sha, run = execFileSync) {
  if (!/^[0-9a-f]{40}$/.test(sha || '')) throw new Error('Invalid release SHA');
  run('git', ['fetch', '--no-tags', 'origin', 'main'], { stdio: ['ignore', 'ignore', 'inherit'] });
  const main = run('git', ['rev-parse', 'FETCH_HEAD']).toString().trim();
  if (!/^[0-9a-f]{40}$/.test(main)) throw new Error('Invalid main SHA');
  run('git', ['merge-base', '--is-ancestor', sha, main], { stdio: 'ignore' });
  const paths = run('git', ['diff', '--no-renames', '--name-only', '-z', sha, main],
    { maxBuffer: 16 * 1024 * 1024 }).toString('utf8').split('\0').filter(Boolean);
  return !hasReleaseInputs(paths);
}

export function classify(paths, forceFull = false) {
  const keys = ["go", "rust", "ui", "installer", "amd64", "arm64", "validate_config"];
  const flags = Object.fromEntries(keys.map(key => [key, false]));
  const enable = (...names) => names.forEach(name => { flags[name] = true; });
  const full = () => enable("go", "rust", "ui", "installer", "amd64", "arm64");
  if (paths === null || paths.length === 0) { full(); enable("validate_config"); return flags; }
  for (const path of paths) {
    if (path === "renovate.json") { enable("validate_config"); continue; }
    if (isMetadata(path)) continue;
    if (path.startsWith(".github/")) { full(); enable("validate_config"); continue; }
    // Bun only affects JavaScript dependency installation and native image builders.
    if (path === ".bun-version") { enable("ui", "amd64", "arm64"); continue; }
    // Go, Node.js and Rust toolchain updates exercise all source suites and native images.
    if (["go.mod", "go.work", ".node-version", "rust-toolchain.toml"].includes(path)) {
      full(); continue;
    }
    // Shared browser-core dependencies can select architecture-specific native build tools.
    if (/^api\/resources\/web\/js\/(?:package\.json|bun\.lock|\.npmrc|bunfig\.toml)$/.test(path)) {
      enable("go", "ui", "amd64", "arm64"); continue;
    }
    // A Go test file is not part of the production Go binary or runtime resources.
    if (/^api\/.+_test\.go$/.test(path) && !path.startsWith("api/resources/")) {
      enable("go"); continue;
    }
    // Browser assets are architecture independent; retain the API and browser checks.
    if (path.startsWith("api/resources/web/")) {
      enable("go", "ui", "amd64"); continue;
    }
    // The language suites do not consume each other's source. Cross-component
    // runtime compatibility is exercised by the native Docker/browser checks.
    if (path.startsWith("api/")) {
      enable("go", "ui", "amd64", "arm64"); continue;
    }
    if (path.startsWith("server/") || path.startsWith("libs/")) {
      enable("rust", "amd64", "arm64"); continue;
    }
    if (path.startsWith("admin-ui/tests/")) { enable("ui"); continue; }
    if (path.startsWith("admin-ui/src/")) { enable("ui", "amd64"); continue; }
    if (path.startsWith("admin-ui/")) {
      // JavaScript dependency locks/config can select architecture-specific native build tools.
      enable("ui", "amd64", "arm64"); continue;
    }
    if (path.startsWith("web-client-ui/tests/")) { enable("ui"); continue; }
    if (path.startsWith("web-client-ui/src/")) { enable("ui", "amd64"); continue; }
    if (path.startsWith("web-client-ui/")) {
      // npm dependencies/config can select architecture-specific native build tools.
      enable("ui", "amd64", "arm64"); continue;
    }
    if (path === "install.sh" || path === ".env.example" ||
        /^(?:docker-compose|compose)(?:\.[^/]+)?\.ya?ml$/.test(path) ||
        path === "tests/install_test.sh") {
      enable("installer", "amd64", "arm64"); continue;
    }
    // The static admin smoke test runs in the stage-build admin-ui job;
    // it needs neither the Go API nor a Docker image.
    if (path.startsWith("tests/admin_ui") && !path.endsWith("_test.go")) {
      enable("ui"); continue;
    }
    if (path.startsWith("tests/webclient") && !path.endsWith("_test.go")) {
      enable("ui", "amd64"); continue;
    }
    // Node-only unit test for the shared web client sources, run by the web-client-ui job.
    if (path === "tests/webcodecs.test.mjs") { enable("ui"); continue; }
    // Dockerfiles, base image pins, CI scripts, new files and unclassified inputs
    // are intentionally conservative. Never treat an unknown path as docs-only.
    full();
  }
  if (forceFull) full();
  return flags;
}

// Stable sharding across retries and new commits of the same PR.
export function dockerLane(prNumber, isPR) {
  if (!isPR) return 'build';
  if (!/^[1-9][0-9]*$/.test(prNumber || '')) throw new Error('Invalid PR number');
  return Number(prNumber.slice(-1)) % 2 === 0 ? 'build' : 'build-1';
}

export function changedPaths(base, run = execFileSync) {
  if (!/^[0-9a-f]{40}$/.test(base || '')) return null;
  try {
    run('git', ['merge-base', '--is-ancestor', base, 'HEAD'], { stdio: 'ignore' });
    const output = run('git', ['diff', '--no-renames', '--name-only', '-z', base, 'HEAD'], { maxBuffer: 16 * 1024 * 1024 });
    // Preserve unusual filenames, including embedded whitespace; deletions and
    // both sides of renames are classified. Any diff error means full CI.
    return output.toString('utf8').split('\0').filter(Boolean);
  } catch {
    return null;
  }
}

// pull_request checks out GitHub's synthetic merge commit. Its first parent is
// the actual base used for that checkout, even if the event's base SHA is stale.
export function prChangedPaths(head, run = execFileSync) {
  if (!/^[0-9a-f]{40}$/.test(head || '')) return null;
  try {
    const parents = run('git', ['rev-list', '--parents', '-n', '1', 'HEAD']).toString().trim().split(/\s+/);
    if (parents.length !== 3 || parents[2] !== head) return null;
    return changedPaths(parents[1], run);
  } catch {
    return null;
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  if (process.argv[2] === '--release-current') {
    console.log(releaseCurrent(process.argv[3]));
  } else if (process.argv[2] === '--image-inputs') {
    const paths = readFileSync(process.argv[3], 'utf8').split('\0').filter(Boolean);
    console.log(hasReleaseInputs(paths));
  } else {
    const flags = classify(prChangedPaths(process.env.PR_HEAD_SHA), process.env.FULL_CI === 'true');
    const lane = dockerLane(process.env.PR_NUMBER, process.env.FULL_CI !== 'true');
    console.log(flags);
    appendFileSync(process.env.GITHUB_OUTPUT, Object.entries({ ...flags, 'docker-lane': lane }).map(([key, value]) => `${key}=${value}\n`).join(''));
  }
}
