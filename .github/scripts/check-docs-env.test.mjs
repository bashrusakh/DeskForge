import test from 'node:test';
import assert from 'node:assert/strict';
import {
  INTERNAL_ENV_EXCEPTIONS,
  checkSchemaDocs,
  collectKnownEnvSources,
  collectRequiredEnvSources,
  duplicateEnvKeys,
  extractBindEnvKeys,
  extractComposeEnvNames,
  extractDockerScriptEnvNames,
  extractDockerfileEnvNames,
  extractFreeQuotaNames,
  extractGoEnvNames,
  extractInstallerEnvNames,
  extractRustEnvNames,
  findMarkdownIssues,
  markdownHeadingSlug,
  markdownHeadingSlugs,
  missingTemplateEnv,
  parseConfigYamlKeys,
  parseDatabaseVersion,
  parseEnvKeys,
  unreferencedTemplateKeys,
} from './check-docs-env.mjs';

test('parses only strict KEY= and #KEY= .env assignments', () => {
  const text = [
    'A=1',
    '#B=2',
    '# PROSE=3',
    '# PROSE_WITH_SPACE=4 prose',
    'C = 5',
    'export D=6',
    '  #E=7',
    '#F = 8',
    'G=',
  ].join('\n');
  assert.deepEqual(parseEnvKeys(text), [
    { key: 'A', line: 1 },
    { key: 'B', line: 2 },
    { key: 'G', line: 9 },
  ]);
});

test('reports duplicate .env keys with line numbers', () => {
  assert.deepEqual(duplicateEnvKeys('A=1\n#B=2\nA=3\nB=4\nA=5\n'), [
    { key: 'A', lines: [1, 3, 5] },
    { key: 'B', lines: [2, 4] },
  ]);
});

test('maps active scalar config.yaml leaves and skips map containers', () => {
  const yaml = [
    'lang: "en"',
    'app:',
    '  web-client: 1 # comment',
    '  #commented: true',
    'license:',
    '  free-quotas: {}',
    '  relay:',
    '    free-channels: 1',
    'admin:',
    '  hello-file: "./conf/admin/hello.html" #file',
  ].join('\n');
  assert.deepEqual(
    parseConfigYamlKeys(yaml).map(({ key, env }) => ({ key, env })),
    [
      { key: 'lang', env: 'RUSTDESK_API_LANG' },
      { key: 'app.web-client', env: 'RUSTDESK_API_APP_WEB_CLIENT' },
      { key: 'license.relay.free-channels', env: 'RUSTDESK_API_LICENSE_RELAY_FREE_CHANNELS' },
      { key: 'admin.hello-file', env: 'RUSTDESK_API_ADMIN_HELLO_FILE' },
    ],
  );
});

test('extracts Go direct env reads, constants, BindEnv keys and free quota names', () => {
  const source = `
const InternalPortEnv = "RUSTDESK_API_ADMIN_INTERNAL_PORT"
const ( ReportRateEnv = "RUSTDESK_API_APP_REPORT_RATE_PER_MINUTE" )
func f() {
  _ = os.Getenv("DESKFORGE_DOMAIN")
  _ = os.LookupEnv(InternalPortEnv)
  _ = getenv("RELAY")
  _ = v.BindEnv("backup.enabled")
  for _, key := range []string{
    "app.rate-limit.disable", // comment
    "audit.retention-days",
  } {
    _ = v.BindEnv(key)
  }
  for _, name := range freeQuotaNames { _ = v.BindEnv("license.free-quotas." + name) }
}
var freeQuotaNames = []string{"users", "managed_devices"}
`;
  assert.deepEqual(
    extractGoEnvNames(source).sort(),
    [
      'DESKFORGE_DOMAIN',
      'RELAY',
      'RUSTDESK_API_ADMIN_INTERNAL_PORT',
      'RUSTDESK_API_APP_REPORT_RATE_PER_MINUTE',
    ],
  );
  assert.deepEqual(extractBindEnvKeys(source).sort(), [
    'app.rate-limit.disable',
    'audit.retention-days',
    'backup.enabled',
  ]);
  assert.deepEqual(extractFreeQuotaNames(source), ['users', 'managed_devices']);
});

test('extracts native Rust env names, strips tests and normalizes aliases', () => {
  const source = `
const INTERNAL_PORT_ENV: &str = "RUSTDESK_API_ADMIN_INTERNAL_PORT";
fn f() {
  let _ = std::env::var(INTERNAL_PORT_ENV);
  let _ = std::env::var("HBBS-MAX-TRACKED-IPS");
  let _ = std::env::var_os("DESKFORGE_NATIVE_STATE_FILE");
  let _ = get_arg_or("relay-servers", String::new());
  let _ = env_with_dash_alias("RELAY_ANON_FREE_CHANNELS");
  let _ = parse_admission_limit("HBBS_MAX_CONNECTIONS", 1);
  let _ = parse_relay_admission_limit("RELAY_MAX_PENDING_PAIRS", 1);
  let _ = get_arg("local-ip");
}
#[cfg(test)]
mod tests {
  use super::*;
  fn test() { let _ = parse_admission_limit("TEST_ONLY", 1); let _ = get_arg("TEST_GET_ARG"); }
}
`;
  assert.deepEqual(extractRustEnvNames(source).sort(), [
    'DESKFORGE_NATIVE_STATE_FILE',
    'HBBS_MAX_CONNECTIONS',
    'HBBS_MAX_TRACKED_IPS',
    'LOCAL_IP',
    'RELAY_ANON_FREE_CHANNELS',
    'RELAY_MAX_PENDING_PAIRS',
    'RELAY_SERVERS',
    'RUSTDESK_API_ADMIN_INTERNAL_PORT',
  ]);
});

test('extracts Compose interpolation, Docker script and image env references', () => {
  assert.deepEqual(extractComposeEnvNames('${A} ${B:-x} ${C:?msg} $D'), ['A', 'B', 'C']);
  const script = [
    '#!/bin/sh',
    '# /run/s6/container_environment/IGNORED_COMMENT',
    'HBBR_PORT="21117"',
    'if [ -s /run/s6/container_environment/HBBR_PORT ]; then HBBR_PORT="$(cat /run/s6/container_environment/HBBR_PORT)"; fi',
    'HBBS_PORT="${HBBS_PORT:-21116}"',
    'LOCAL_ONLY=""',
    'echo "$LOCAL_ONLY" "${DESKFORGE_DOMAIN:-}" "$OPERATOR_VALUE"',
    'exec env DESKFORGE_NATIVE_STARTUP=1 DESKFORGE_MANAGED_API=1 ./apimain',
  ].join('\n');
  assert.deepEqual(extractDockerScriptEnvNames(script).sort(), [
    'DESKFORGE_DOMAIN',
    'DESKFORGE_MANAGED_API',
    'DESKFORGE_NATIVE_STARTUP',
    'HBBR_PORT',
    'HBBS_PORT',
    'OPERATOR_VALUE',
  ]);
  assert.deepEqual(
    extractDockerfileEnvNames('ENV A=1 B="x y"\n# ENV C=3\nENV LEGACY value\n').sort(),
    ['A', 'B', 'LEGACY'],
  );
  assert.deepEqual(
    extractInstallerEnvNames('${COMPOSE_FILE:-}\ndotenv_has DESKFORGE_DOMAIN\n').sort(),
    ['COMPOSE_FILE', 'DESKFORGE_DOMAIN'],
  );
});

test('collects required env sources and honors only internal exceptions', () => {
  const input = {
    configYamlText: 'admin:\n  title: x\nlicense:\n  free-quotas: {}\n',
    configGoText: 'var freeQuotaNames = []string{"users"}\nfunc f(v *viper.Viper) { _ = v.BindEnv("backup.enabled") }',
    goSources: [{ path: 'api/config/rustdesk.go', text: 'os.Getenv("DESKFORGE_DOMAIN")' }],
    rustSources: [{
      path: 'server/src/main.rs',
      text: 'get_arg_or("port", String::new()); get_arg("relay-servers"); std::env::var("TEST_HBBS");',
    }],
    composeSources: [{ path: 'compose.yaml', text: 'x: "${RUSTDESK_API_LOGGER_PATH:-x}"' }],
    dockerScriptSources: [{ path: 'docker/scripts/hbbs-run.sh', text: 'cat /run/s6/container_environment/RELAY' }],
  };
  const required = collectRequiredEnvSources(input);
  const template = [
    '#RUSTDESK_API_ADMIN_TITLE=x',
    '#RUSTDESK_API_BACKUP_ENABLED=false',
    '#RUSTDESK_API_LICENSE_FREE_QUOTAS_USERS=',
    'DESKFORGE_DOMAIN=x',
    '#RELAY_SERVERS=',
    '#RUSTDESK_API_LOGGER_PATH=x',
    '#RELAY=x',
  ].join('\n');
  assert.deepEqual(missingTemplateEnv(template, required), []);
  assert.ok(required.has('PORT'));
  assert.ok(required.has('TEST_HBBS'));
  assert.ok(INTERNAL_ENV_EXCEPTIONS.PORT);
  assert.ok(INTERNAL_ENV_EXCEPTIONS.KEY);
  assert.match(INTERNAL_ENV_EXCEPTIONS.DESKFORGE_MANAGED_API, /Internal/);
});

test('reports missing required env with sources and rejects phantom template keys', () => {
  const required = new Map([
    ['OPERATOR_SETTING', new Set(['api/conf/config.yaml:1 (operator.setting)'])],
    ['DESKFORGE_NATIVE_STARTUP', new Set(['docker/scripts/api-run.sh'])],
  ]);
  assert.deepEqual(missingTemplateEnv('#OPERATOR_SETTING=x\n', required), []);
  assert.deepEqual(missingTemplateEnv('', required), [{
    key: 'OPERATOR_SETTING',
    sources: ['api/conf/config.yaml:1 (operator.setting)'],
  }]);

  const envText = '#KNOWN=1\n#PHANTOM_KEY=2\n';
  const known = new Map([['KNOWN', new Set(['api/x.go'])]]);
  assert.deepEqual(unreferencedTemplateKeys(envText, known), [
    { key: 'PHANTOM_KEY', lines: [2] },
  ]);
  const withDockerAndInstaller = collectKnownEnvSources({
    dockerfileText: 'ENV TZ=UTC\nENV RELAY=x\n',
    installText: '${COMPOSE_FILE:-}\n',
  });
  assert.ok(withDockerAndInstaller.has('TZ'));
  assert.ok(withDockerAndInstaller.has('RELAY'));
  assert.ok(withDockerAndInstaller.has('COMPOSE_FILE'));
});

test('generates GitHub-style heading slugs with emoji, punctuation and duplicates', () => {
  const text = [
    '# DeskForge',
    '## 📦 Quick start',
    '### Enable TLS/ACME in an existing compose.yaml',
    '## `api` [Link](target) & more',
    '# 🔒 Standalone HTTPS',
    '## Repeat',
    '## Repeat',
    '```md',
    '# Ignored heading',
    '```',
  ].join('\n');
  assert.equal(markdownHeadingSlug('Enable TLS/ACME in an existing compose.yaml'), 'enable-tlsacme-in-an-existing-composeyaml');
  const slugs = markdownHeadingSlugs(text);
  for (const slug of [
    'deskforge',
    '-quick-start',
    'enable-tlsacme-in-an-existing-composeyaml',
    'api-link--more',
    '-standalone-https',
    'repeat',
    'repeat-1',
  ]) {
    assert.ok(slugs.has(slug), `missing slug ${slug}`);
  }
  assert.ok(!slugs.has('ignored-heading'));
});

test('reports broken Markdown links and anchors while ignoring external and code spans', () => {
  const files = new Map([
    ['docs/a.md', [
      'See [ok](../README.md#hello-world), [local](#local-heading), [web](https://example.com), [mail](mailto:a@b.c).',
      'Broken [missing](missing.md) and [anchor](b.md#not-there).',
      '`[inline](nope.md)` ignored.',
      '```md',
      '[fenced](also-nope.md)',
      '# ignored heading',
      '```',
      '## Local heading',
    ].join('\n')],
    ['README.md', '# Hello world\n'],
    ['docs/b.md', '# Other heading\n'],
  ]);
  const issues = findMarkdownIssues(files, (path) => files.has(path));
  assert.deepEqual(
    issues.map(({ file, line, target }) => ({ file, line, target })),
    [
      { file: 'docs/a.md', line: 2, target: 'missing.md' },
      { file: 'docs/a.md', line: 2, target: 'b.md#not-there' },
    ],
  );
  assert.match(issues[0].reason, /does not exist/);
  assert.match(issues[1].reason, /heading anchor "#not-there" not found/);
});

test('checks schema version documentation consistency', () => {
  const apimain = 'const (\n  DatabaseVersion = 310\n)\n';
  const apiReadme = 'Schema 310 adds a table.\n';
  const dbSupport = [
    '# Database support',
    '## Matrix',
    'schema version 287',
    '## Current CI coverage',
    'As of schema version 310, tests run.',
    '## Migration',
    'schema version 300',
  ].join('\n');
  const passed = checkSchemaDocs({ apimainText: apimain, apiReadmeText: apiReadme, databaseSupportText: dbSupport });
  assert.equal(passed.version, 310);
  assert.deepEqual(passed.issues, []);

  const mismatch = checkSchemaDocs({
    apimainText: apimain.replace('310', '311'),
    apiReadmeText: apiReadme,
    databaseSupportText: dbSupport,
  });
  assert.deepEqual(mismatch.issues.map((issue) => issue.file), ['api/README.md', 'docs/DATABASE-SUPPORT.md']);
  assert.match(mismatch.issues[0].reason, /Schema 311/);
  assert.match(mismatch.issues[1].reason, /schema version 311/);

  const missingSection = checkSchemaDocs({
    apimainText: apimain,
    apiReadmeText: apiReadme,
    databaseSupportText: '# Database support\n## Other\nschema version 310\n',
  });
  assert.match(missingSection.issues[0].reason, /Current CI coverage/);
  assert.throws(() => parseDatabaseVersion('DatabaseVersion = nope'), /DatabaseVersion/);
});
