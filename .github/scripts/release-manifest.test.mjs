import test from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { parseDatabaseVersion, parseEnvKeys } from './check-docs-env.mjs';
import {
  CHANNELS,
  COMPOSE_FILES,
  IRREVERSIBLE_MIGRATIONS,
  RELEASE_MANIFEST_VERSION,
  RELEASE_METADATA_FILENAME,
  RELEASE_METADATA_FORMAT,
  RELEASE_METADATA_FORMAT_VERSION,
  buildManifest,
  composeBaselines,
  formatReleaseMetadata,
  isSecretEnvName,
  parseEnvTemplate,
  parseMigrationComments,
  parseMigrationVersions,
  repoRoot,
  validateManifest,
  validateReleaseMetadata,
} from './release-manifest.mjs';

const root = repoRoot();
const envText = readFileSync(join(root, '.env.example'), 'utf8');
const apimainText = readFileSync(join(root, 'api/cmd/apimain.go'), 'utf8');
const schemaVersion = parseDatabaseVersion(apimainText);

test('parses the operator environment template with its sections and descriptions', () => {
  const entries = parseEnvTemplate(envText);
  const byName = new Map(entries.map((entry) => [entry.name, entry]));

  const domain = byName.get('DESKFORGE_DOMAIN');
  assert.ok(domain, 'DESKFORGE_DOMAIN is missing');
  assert.equal(domain.scope, 'Deployment: public HTTPS, time zone and process listeners');
  assert.match(domain.description, /Built-in HTTPS\/ACME/);
  assert.equal(domain.example, 'desk.example.org');
  assert.equal(domain.active, false);

  const timezone = byName.get('TZ');
  assert.equal(timezone.scope, 'HBBS (Rendezvous / Signal Server)');
  assert.equal(timezone.description, 'Timezone');
  assert.equal(timezone.example, 'UTC');
  assert.equal(timezone.active, true);
});

test('never publishes a secret value', () => {
  const entries = parseEnvTemplate(envText);
  const secrets = entries.filter((entry) => entry.sensitivity === 'secret');
  assert.ok(secrets.length > 0, 'no secret setting was classified');
  for (const entry of secrets) {
    assert.equal(entry.example, undefined, `${entry.name} published a value`);
  }
  assert.ok(secrets.some((entry) => entry.name === 'SECRET_ENCRYPTION_KEY'));
  assert.ok(secrets.some((entry) => entry.name === 'RUSTDESK_API_JWT_KEY'));
  // A lifetime that merely mentions a credential word stays publishable.
  const lifetime = entries.find((entry) => entry.name === 'RUSTDESK_API_APP_TOKEN_EXPIRE');
  assert.equal(lifetime.sensitivity, 'non-secret');
  assert.equal(lifetime.example, '168h');
  // The public key file path is not a credential.
  const keyFile = entries.find((entry) => entry.name === 'RUSTDESK_API_RUSTDESK_KEY_FILE');
  assert.equal(keyFile.sensitivity, 'non-secret');
});

test('classifies credential names conservatively', () => {
  for (const name of ['RUSTDESK_API_JWT_KEY', 'SECRET_ENCRYPTION_KEY', 'DB_PASSWORD', 'ACCESS_TOKEN', 'MY_CREDENTIAL']) {
    assert.equal(isSecretEnvName(name), true, `${name} was not classified as a secret`);
  }
  for (const name of ['TZ', 'HBBR_PORT', 'RUSTDESK_API_APP_TOKEN_EXPIRE', 'RUSTDESK_API_LICENSE_PUBLIC_KEYS']) {
    assert.equal(isSecretEnvName(name), false, `${name} was classified as a secret`);
  }
});

test('agrees with the drift guard on the template keys', () => {
  const parsed = parseEnvTemplate(envText).map((entry) => entry.name).sort();
  const guarded = parseEnvKeys(envText).map((entry) => entry.key).sort();
  assert.deepEqual(parsed, guarded);
});

test('reads the schema version from the migration owner', () => {
  assert.equal(parseDatabaseVersion('const DatabaseVersion = 310'), 310);
  assert.ok(Number.isInteger(schemaVersion) && schemaVersion > 0);
  assert.throws(() => parseDatabaseVersion('const DatabaseVersion ='), /could not find DatabaseVersion/);
});

test('reads the declared migration versions and their descriptions', () => {
  const versions = parseMigrationVersions(apimainText);
  assert.equal(versions.get('DatabaseVersion'), schemaVersion);
  assert.equal(versions.get('roleMigrationVersion'), 309);

  const comments = parseMigrationComments(apimainText);
  assert.match(comments.get(309), /drops?/);
  assert.match(comments.get(309), /is_admin/);
});

test('records the Compose baselines of the deployment files', () => {
  const baselines = composeBaselines(root);
  assert.deepEqual(Object.keys(baselines).sort(), [...COMPOSE_FILES].sort());
  for (const [name, digest] of Object.entries(baselines)) {
    assert.match(digest, /^sha256:[0-9a-f]{64}$/);
    assert.equal(digest, composeBaselines(root)[name], `${name} is not deterministic`);
  }
});

test('builds the manifest of one release', () => {
  const manifest = buildManifest({
    root,
    tag: 'v1.2.3',
    commit: '0123456789abcdef0123456789abcdef01234567',
    channel: 'stable',
    imageTag: '1.2.3',
    imageDigest: `sha256:${'a'.repeat(64)}`,
    generatedAt: '2026-12-22T10:00:00Z',
  });

  assert.equal(manifest.manifest_version, RELEASE_MANIFEST_VERSION);
  assert.equal(manifest.generated_at, '2026-12-22T10:00:00Z');
  assert.equal(manifest.release.tag, 'v1.2.3');
  assert.equal(manifest.release.version, '1.2.3');
  assert.equal(manifest.release.channel, 'stable');
  assert.equal(
    manifest.release.release_notes_url,
    'https://github.com/bashrusakh/DeskForge/releases/tag/v1.2.3',
  );
  assert.equal(
    manifest.release.manifest_url,
    'https://github.com/bashrusakh/DeskForge/releases/download/v1.2.3/release-manifest.json',
  );
  assert.equal(manifest.image.tag, '1.2.3');
  assert.equal(manifest.image.digest, `sha256:${'a'.repeat(64)}`);
  assert.equal(manifest.database.schema_version, schemaVersion);
  assert.deepEqual(
    manifest.database.irreversible_migrations.map((entry) => entry.version),
    IRREVERSIBLE_MIGRATIONS.map((entry) => entry.version),
  );
  assert.ok(manifest.env_schema.length > 0);
  assert.deepEqual(Object.keys(manifest.compose).sort(), [...COMPOSE_FILES].sort());
  assert.deepEqual(manifest.advisories, []);
});

test('a local build carries no release identity', () => {
  const manifest = buildManifest({ root, channel: 'local' });
  assert.equal(manifest.release.tag, '');
  assert.equal(manifest.release.release_notes_url, undefined);
  assert.equal(manifest.image.tag, undefined);
  assert.ok(CHANNELS.includes('local'));
});

test('the manifest of the repository is aligned with the repository', () => {
  const manifest = buildManifest({ root });
  const errors = validateManifest(manifest, {
    root,
    envText,
    apimainText,
    apiReadmeText: readFileSync(join(root, 'api/README.md'), 'utf8'),
    databaseSupportText: readFileSync(join(root, 'docs/DATABASE-SUPPORT.md'), 'utf8'),
  });
  assert.deepEqual(errors, []);
});

test('the manifest validation detects drift', () => {
  const context = {
    root,
    envText,
    apimainText,
    apiReadmeText: readFileSync(join(root, 'api/README.md'), 'utf8'),
    databaseSupportText: readFileSync(join(root, 'docs/DATABASE-SUPPORT.md'), 'utf8'),
  };
  const manifest = buildManifest({ root });

  const staleSchema = structuredClone(manifest);
  staleSchema.database.schema_version = 1;
  assert.ok(
    validateManifest(staleSchema, context).some((error) => error.includes('DatabaseVersion')),
    'a stale schema version was accepted',
  );

  const staleMigration = structuredClone(manifest);
  staleMigration.database.irreversible_migrations = [{ version: 42, summary: 'invented' }];
  assert.ok(
    validateManifest(staleMigration, context).some((error) => error.includes('not a declared migration version')),
    'an undeclared irreversible migration was accepted',
  );

  const staleCompose = structuredClone(manifest);
  staleCompose.compose['compose.yaml'] = `sha256:${'0'.repeat(64)}`;
  assert.ok(
    validateManifest(staleCompose, context).some((error) => error.includes('compose baseline')),
    'a stale compose baseline was accepted',
  );

  const missingSetting = structuredClone(manifest);
  missingSetting.env_schema = missingSetting.env_schema.filter((entry) => entry.name !== 'TZ');
  assert.ok(
    validateManifest(missingSetting, context).some((error) => error.includes('missing template setting TZ')),
    'a missing environment setting was accepted',
  );

  const misclassified = structuredClone(manifest);
  misclassified.env_schema[0].active = !misclassified.env_schema[0].active;
  assert.ok(
    validateManifest(misclassified, context).some((error) => error.includes('template line')),
    'a misclassified active flag was accepted',
  );

  const leakedSecret = structuredClone(manifest);
  const secret = leakedSecret.env_schema.find((entry) => entry.sensitivity === 'secret');
  secret.example = 'not-a-real-value';
  assert.ok(
    validateManifest(leakedSecret, context).some((error) => error.includes('publishes a value for a secret')),
    'a secret example was accepted',
  );
});

test('formats the shell-readable metadata companion from the same manifest object', () => {
  const manifest = buildManifest({
    root,
    tag: 'v1.2.3',
    commit: '0123456789abcdef0123456789abcdef01234567',
    channel: 'stable',
    imageTag: '1.2.3',
    imageDigest: `sha256:${'a'.repeat(64)}`,
  });
  manifest.advisories = [
    { id: 'adv-1', severity: 'warning', summary: 'check "this" value', url: 'https://example.invalid/a' },
  ];
  const text = formatReleaseMetadata(manifest);
  assert.match(text, new RegExp(`^# DeskForge release metadata`, 'm'));
  assert.match(text, /^format=deskforge-release-metadata$/m);
  assert.match(text, new RegExp(`^format_version=${RELEASE_METADATA_FORMAT_VERSION}$`, 'm'));
  assert.match(text, /^release\.tag=v1\.2\.3$/m);
  assert.match(text, /^image\.digest=sha256:a{64}$/m);
  assert.match(text, /^database\.schema_version=\d+$/m);
  assert.match(text, /^database\.irreversible_migrations\.1\.version=309$/m);
  assert.match(text, /^compose\.\d+\.name=compose\.yaml$/m);
  assert.match(text, /^advisories\.1\.summary=check "this" value$/m);
  // Environment schema and secrets are not duplicated into the companion.
  assert.ok(!text.includes('env_schema'));
  assert.ok(!text.includes('SECRET_ENCRYPTION_KEY'));
  assert.equal(text.includes('\r'), false);
  assert.equal(validateReleaseMetadata(manifest, text).length, 0);
  assert.equal(RELEASE_METADATA_FILENAME, 'release-manifest.meta');
  assert.equal(RELEASE_METADATA_FORMAT, 'deskforge-release-metadata');
});

test('validates metadata drift and one-line escaping', () => {
  const manifest = buildManifest({
    root,
    tag: 'v1.2.3',
    commit: '0123456789abcdef0123456789abcdef01234567',
    channel: 'stable',
    imageTag: '1.2.3',
    imageDigest: `sha256:${'a'.repeat(64)}`,
  });
  manifest.advisories = [{ id: 'adv-1', severity: 'warning', summary: 'line1\nline2' }];
  const text = formatReleaseMetadata(manifest);
  assert.match(text, /line1\\nline2/);
  assert.equal(validateReleaseMetadata(manifest, text).length, 0);
  const wrongFormat = text.replace('format_version=1', 'format_version=2');
  assert.ok(validateReleaseMetadata(manifest, wrongFormat).some((error) => error.includes('format_version')));
  const missingCompose = text.replace(/^compose\.1\.sha256=.*\n/m, '');
  assert.ok(validateReleaseMetadata(manifest, missingCompose).some((error) => error.includes('compose.1.sha256')));
  const multiLine = text.replace('release.channel=stable', 'release.channel=stable\ninjected=1');
  assert.ok(validateReleaseMetadata(manifest, multiLine).some((error) => error.includes('unknown key')));
});

test('the generated metadata passes the installer shell validator and decoder', () => {
  const manifest = buildManifest({
    root,
    tag: 'v1.2.3',
    commit: '0123456789abcdef0123456789abcdef01234567',
    channel: 'stable',
    imageTag: '1.2.3',
    imageDigest: `sha256:${'a'.repeat(64)}`,
  });
  const summary = 'line1\nline2\\tail\r';
  manifest.advisories = [{ id: 'adv-1', severity: 'warning', summary, url: 'https://example.invalid/a' }];
  manifest.database.irreversible_migrations[0].summary = `migration\nsummary\\path`;
  const metadata = formatReleaseMetadata(manifest);
  const install = readFileSync(join(root, 'install.sh'), 'utf8');
  const validator = /upgrade_validate_metadata\(\) \{[\s\S]*?\n\}\n/.exec(install);
  assert.ok(validator, 'install.sh has no upgrade_validate_metadata shell function');
  const getter = /upgrade_meta_get\(\) \{[\s\S]*?\n\}\n/.exec(install);
  assert.ok(getter, 'install.sh has no upgrade_meta_get shell function');
  const decoder = /upgrade_meta_get_decoded\(\) \{[\s\S]*?\n\}\n/.exec(install);
  assert.ok(decoder, 'install.sh has no upgrade_meta_get_decoded shell function');
  const dir = mkdtempSync(join(tmpdir(), 'deskforge-metadata-'));
  try {
    const metadataPath = join(dir, 'release-manifest.meta');
    writeFileSync(metadataPath, metadata);
    const validateScript = join(dir, 'validate.sh');
    writeFileSync(validateScript, `${validator[0]}\nupgrade_validate_metadata "$1"\n`);
    execFileSync('sh', [validateScript, metadataPath], { stdio: 'pipe' });
    const wrongFormat = join(dir, 'wrong-format.meta');
    writeFileSync(wrongFormat, metadata.replace('format_version=1', 'format_version=2'));
    assert.throws(
      () => execFileSync('sh', [validateScript, wrongFormat], { stdio: 'pipe' }),
      'the shell validator accepted an unknown metadata format version',
    );
    const unknownKey = join(dir, 'unknown-key.meta');
    writeFileSync(unknownKey, `${metadata}injected=1\n`);
    assert.throws(
      () => execFileSync('sh', [validateScript, unknownKey], { stdio: 'pipe' }),
      'the shell validator accepted an unknown metadata key',
    );
    const decodeScript = join(dir, 'decode.sh');
    writeFileSync(
      decodeScript,
      `${getter[0]}\n${decoder[0]}\nupgrade_meta_get_decoded "$1" "$2"\n`,
    );
    const decodedAdvisory = execFileSync('sh', [decodeScript, metadataPath, 'advisories.1.summary'], {
      encoding: 'utf8',
    });
    assert.equal(decodedAdvisory, summary);
    const decodedMigration = execFileSync(
      'sh',
      [decodeScript, metadataPath, 'database.irreversible_migrations.1.summary'],
      { encoding: 'utf8' },
    );
    assert.equal(decodedMigration, manifest.database.irreversible_migrations[0].summary);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('the publish job ships both manifest assets from the same generated manifest', () => {
  const workflow = readFileSync(join(root, '.github/workflows/build.yml'), 'utf8');
  const publish = workflow.split('\n  publish-release-manifest:\n')[1]?.split('\n  publish-verdict:')[0];
  assert.ok(publish);
  assert.ok(publish.includes('--out release-manifest.json'));
  assert.ok(publish.includes('--metadata-out release-manifest.meta'));
  assert.ok(publish.includes('gh release upload "$GITHUB_REF_NAME" release-manifest.json release-manifest.meta'));
});

// The Go reader must cover every published field. The paths are resolved in
// the generated manifest and their leaves must be JSON fields of the Go
// contract in api/service/releasemanifest.go.
const GO_MANIFEST_PATHS = [
  'manifest_version',
  'generated_at',
  'release.tag',
  'release.version',
  'release.commit',
  'release.channel',
  'release.release_notes_url',
  'release.manifest_url',
  'image.repository',
  'image.tag',
  'image.digest',
  'database.schema_version',
  'database.irreversible_migrations[].version',
  'database.irreversible_migrations[].summary',
  'env_schema[].name',
  'env_schema[].description',
  'env_schema[].scope',
  'env_schema[].sensitivity',
  'env_schema[].example',
  'env_schema[].active',
  'compose',
  'advisories[].id',
  'advisories[].severity',
  'advisories[].summary',
  'advisories[].url',
];

function resolveManifestPath(manifest, path) {
  let current = manifest;
  for (const part of path.split('.')) {
    if (current === null || typeof current !== 'object') return undefined;
    const isArray = part.endsWith('[]');
    const key = isArray ? part.slice(0, -2) : part;
    current = current[key];
    if (current === undefined) return undefined;
    if (isArray) {
      if (!Array.isArray(current) || current.length === 0) return undefined;
      current = current[0];
    }
  }
  return current;
}

test('the Go reader covers every published manifest field', () => {
  const goSource = readFileSync(join(root, 'api/service/releasemanifest.go'), 'utf8');
  const goTags = new Set([...goSource.matchAll(/json:"([^",]+)/g)].map((match) => match[1]));
  const manifest = buildManifest({
    root,
    tag: 'v1.2.3',
    commit: '0123456789abcdef0123456789abcdef01234567',
    channel: 'stable',
    imageTag: '1.2.3',
    imageDigest: `sha256:${'a'.repeat(64)}`,
  });
  manifest.advisories = [{ id: 'a', severity: 'warning', summary: 'a', url: 'https://example.invalid' }];

  for (const path of GO_MANIFEST_PATHS) {
    const leaf = path.split('.').pop().replace('[]', '');
    assert.ok(goTags.has(leaf), `the Go contract has no JSON field ${leaf} (${path})`);
    assert.notEqual(resolveManifestPath(manifest, path), undefined, `the manifest has no ${path}`);
  }
});
