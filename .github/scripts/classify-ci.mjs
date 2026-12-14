import { execFileSync } from 'node:child_process';
import { appendFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

export function classify(paths, forceFull = false) {
  const keys = ["go", "rust", "ui", "installer", "amd64", "arm64", "validate_config"];
  const flags = Object.fromEntries(keys.map(key => [key, false]));
  const enable = (...names) => names.forEach(name => { flags[name] = true; });
  const full = () => enable("go", "rust", "ui", "installer", "amd64", "arm64");
  if (paths === null || paths.length === 0) { full(); enable("validate_config"); return flags; }
  for (const path of paths) {
    if (/^(README|CHANGELOG|CONTRIBUTING|AGENTS)\.md$/.test(path) ||
        /^(docs|github-build)\/.+\.md$/.test(path)) continue;
    if (path === "renovate.json") { enable("validate_config"); continue; }
    if (path.startsWith(".github/")) { full(); enable("validate_config"); continue; }
    // A Go test file is not part of the production Go binary or runtime resources.
    if (/^api\/.+_test\.go$/.test(path) && !path.startsWith("api/resources/")) {
      enable("go"); continue;
    }
    // Browser assets are architecture independent; retain the API and browser checks.
    if (path.startsWith("api/resources/web/")) {
      enable("go", "ui", "amd64"); continue;
    }
    // The Go API shares authentication/key contracts with the native server.
    if (path.startsWith("api/") || /^(go\.mod|go\.work|go\.work\.sum)$/.test(path)) {
      enable("go", "ui", "amd64", "arm64");
      if (/^(go\.mod|go\.work|go\.work\.sum)$/.test(path) ||
          /^api\/(config|http\/middleware|http\/router|lib\/jwt)\//.test(path) ||
          /^api\/(cmd\/apimain\.go|go\.(mod|sum)|service\/(user|oauth|mfa)\.go|model\/(user|userToken)\.go|utils\/secretcrypt\.go)$/.test(path) ||
          /(^|\/)(auth|jwt|login|key|crypto|config|mfa|token|password)[^/]*(\/|\.|$)/i.test(path)) enable("rust");
      continue;
    }
    if (path.startsWith("server/") || path.startsWith("libs/") || path === "rust-toolchain.toml") {
      enable("rust", "go", "amd64", "arm64"); continue;
    }
    if (path.startsWith("admin-ui/tests/")) { enable("ui"); continue; }
    if (path.startsWith("admin-ui/src/")) { enable("ui", "amd64"); continue; }
    if (path.startsWith("admin-ui/") || path === ".node-version") {
      // npm dependencies/config can select architecture-specific native build tools.
      enable("ui", "amd64", "arm64"); continue;
    }
    if (path === "install.sh" || path === ".env.example" ||
        /^(?:docker-compose|compose)(?:\.[^/]+)?\.ya?ml$/.test(path) ||
        path === "tests/install_test.sh") {
      enable("installer", "amd64", "arm64"); continue;
    }
    if (path.startsWith("tests/webclient") && !path.endsWith("_test.go")) {
      enable("ui", "amd64"); continue;
    }
    // Dockerfiles, base image pins, CI scripts, new files and unclassified inputs
    // are intentionally conservative. Never treat an unknown path as docs-only.
    full();
  }
  if (forceFull) full();
  return flags;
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

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const flags = classify(changedPaths(process.env.BASE_SHA), process.env.FULL_CI === 'true');
  console.log(flags);
  appendFileSync(process.env.GITHUB_OUTPUT, Object.entries(flags).map(([key, value]) => `${key}=${value}\n`).join(''));
}
