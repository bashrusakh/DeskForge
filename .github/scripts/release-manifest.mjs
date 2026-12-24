// release-manifest.mjs builds the versioned release manifest that describes
// one DeskForge release: its identity, the database schema version it
// expects, the operator environment surface, the Compose baseline and the
// release notes.
//
// The manifest is derived from the repository itself, so it cannot claim a
// version, an environment setting or a Compose baseline the tree does not
// have. It is published as a tag-pinned GitHub Release asset for stable
// releases, and the upgrade doctor reads that copy on an explicit operator
// action. Nothing here contacts the network.
//
// Usage:
//
//   bun .github/scripts/release-manifest.mjs [options]
//
//   --tag <vX.Y.Z>              release tag; validated against the stable format
//   --commit <sha>              source commit (40 hexadecimal characters)
//   --channel <name>            stable | beta | local
//   --image-repository <ref>    image repository (default: the published one)
//   --image-tag <tag>           published image tag
//   --image-digest <sha256:..>  published multi-platform image digest
//   --out <file>                write the manifest to a file instead of stdout
//   --metadata-out <file>       write the shell-readable metadata for the manifest
//   --check                     validate the generated manifest against the tree

import { createHash } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

import {
  checkSchemaDocs,
  collectRepoEnvSources,
  collectRequiredEnvSources,
  missingTemplateEnv,
  parseDatabaseVersion,
  parseEnvKeys,
} from './check-docs-env.mjs';

// RELEASE_MANIFEST_VERSION is the version of the published manifest contract.
// A reader must refuse a version it does not know.
export const RELEASE_MANIFEST_VERSION = 1;

// RELEASE_MANIFEST_FILENAME is the published asset name.
export const RELEASE_MANIFEST_FILENAME = 'release-manifest.json';

// RELEASE_METADATA_FILENAME is the published shell-readable companion asset.
// It carries the fields the install.sh upgrade flow needs without requiring a
// JSON reader on the host. It is derived from the same manifest object.
export const RELEASE_METADATA_FILENAME = 'release-manifest.meta';

// RELEASE_METADATA_FORMAT_VERSION is the companion metadata format contract.
// A reader must refuse a format it does not know.
export const RELEASE_METADATA_FORMAT = 'deskforge-release-metadata';
export const RELEASE_METADATA_FORMAT_VERSION = 1;

// RELEASE_REPOSITORY is the GitHub repository that publishes the manifest.
export const RELEASE_REPOSITORY = 'bashrusakh/DeskForge';

// DEFAULT_IMAGE_REPOSITORY is the published image repository.
export const DEFAULT_IMAGE_REPOSITORY = 'ghcr.io/bashrusakh/deskforge';

// COMPOSE_FILES are the deployment Compose files whose content the manifest
// records as the release baseline.
export const COMPOSE_FILES = Object.freeze(['compose.yaml', 'compose.standalone.yaml']);

// The stable tag format is the one the release workflow accepts.
const STABLE_TAG = /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/;
const COMMIT_SHA = /^[0-9a-f]{40}$/;
const IMAGE_DIGEST = /^sha256:[0-9a-f]{64}$/;

// CHANNELS are the release channels the manifest can describe.
export const CHANNELS = Object.freeze(['stable', 'beta', 'local']);

// The irreversible migrations known to this repository. Each version must
// stay declared as a migration version in api/cmd/apimain.go, and the
// migration's own comment must describe the data it drops: the check mode
// fails when either no longer holds, so renumbering a migration cannot
// silently leave a stale reversibility claim in the manifest.
export const IRREVERSIBLE_MIGRATIONS = Object.freeze([
  {
    version: 309,
    summary:
      'users.is_admin is dropped after users.role is populated; the legacy administrator flag cannot be restored by the migration.',
  },
]);

// SECRET_ENV_PATTERNS match operator environment names whose value is a
// credential or key material. A matching name is never published with a
// value; only its presence in the template is recorded. The patterns are
// deliberately anchored on the credential word, so a lifetime or a threshold
// that merely mentions a credential word (a token expiry, for example) stays
// publishable.
const SECRET_ENV_PATTERNS = Object.freeze([
  /PASSWORD/,
  /SECRET/,
  /CREDENTIAL/,
  /PRIVATE_KEY/,
  /(?:^|_)TOKEN$/,
  /(?:^|_)KEY$/,
]);

const ENV_ASSIGNMENT = /^#?([A-Za-z_][A-Za-z0-9_]*)=(.*)$/;
const SECTION_RULE = /^#\s*=+\s*$/;

// repoRoot is the repository root of this script.
export function repoRoot() {
  return resolve(fileURLToPath(import.meta.url), '../../..');
}

// stripComment removes the comment marker of one documentation line.
function stripComment(line) {
  return line.replace(/^#+\s?/, '').trim();
}

// isSecretEnvName reports whether an operator environment name holds a
// credential or key material.
export function isSecretEnvName(name) {
  return SECRET_ENV_PATTERNS.some((pattern) => pattern.test(name));
}

// parseEnvTemplate reads the operator environment template. Every entry
// carries the description block above it, the section it belongs to, whether
// the template ships it active and a safe example. A secret name never
// carries a value.
export function parseEnvTemplate(text) {
  const entries = [];
  let scope = '';
  let inSection = false;
  let awaitingTitle = false;
  let description = [];

  const push = (name, value, active) => {
    const secret = isSecretEnvName(name);
    const entry = {
      name,
      description: description.join('\n'),
      scope,
      sensitivity: secret ? 'secret' : 'non-secret',
      active,
    };
    if (!secret && value !== '') entry.example = value;
    entries.push(entry);
    description = [];
  };

  for (const line of text.split(/\r?\n/)) {
    if (SECTION_RULE.test(line)) {
      if (inSection) {
        inSection = false;
        awaitingTitle = false;
      } else {
        inSection = true;
        awaitingTitle = true;
      }
      description = [];
      continue;
    }
    if (awaitingTitle) {
      awaitingTitle = false;
      scope = stripComment(line);
      continue;
    }
    if (line.trim() === '') {
      description = [];
      continue;
    }
    if (line.startsWith('#')) {
      const match = ENV_ASSIGNMENT.exec(line);
      if (match) {
        push(match[1], match[2], false);
        continue;
      }
      description.push(stripComment(line));
      continue;
    }
    const match = ENV_ASSIGNMENT.exec(line);
    if (match) {
      push(match[1], match[2], true);
      continue;
    }
    description = [];
  }
  return entries;
}

// parseMigrationVersions reads the declared migration version constants of
// the migration owner. The names are stable identifiers, not positions.
export function parseMigrationVersions(apimainText) {
  const versions = new Map();
  const block = /\bconst\s*\(([\s\S]*?)\n\)/.exec(apimainText);
  if (!block) return versions;
  for (const match of block[1].matchAll(/\b([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(\d+)/g)) {
    versions.set(match[1], Number(match[2]));
  }
  return versions;
}

// parseMigrationComments reads the migration owner's own description of every
// schema version it documents.
export function parseMigrationComments(apimainText) {
  const comments = new Map();
  const paragraphs = apimainText.split(/\n\s*\/\/\s*\n/);
  for (const paragraph of paragraphs) {
    const lines = paragraph.split(/\r?\n/);
    const first = /^(\s*)\/\/\s*DatabaseVersion\s+(\d+)\b/.exec(lines[0] ?? '');
    if (!first) continue;
    const version = Number(first[2]);
    const body = lines.map((line) => line.replace(/^\s*\/\/\s?/, '')).join('\n').trim();
    comments.set(version, body);
  }
  return comments;
}

// composeBaselines records the SHA-256 of the deployment Compose files. The
// digest lets an operator detect that the Compose baseline changed between
// two releases.
export function composeBaselines(root) {
  const baselines = {};
  for (const name of COMPOSE_FILES) {
    const content = readFileSync(join(root, name));
    baselines[name] = `sha256:${createHash('sha256').update(content).digest('hex')}`;
  }
  return baselines;
}

// releaseNotesURL is the tag-pinned release page of one release.
export function releaseNotesURL(tag) {
  return `https://github.com/${RELEASE_REPOSITORY}/releases/tag/${tag}`;
}

// manifestURL is the tag-pinned location of the published manifest asset.
export function manifestURL(tag) {
  return `https://github.com/${RELEASE_REPOSITORY}/releases/download/${tag}/${RELEASE_MANIFEST_FILENAME}`;
}

// escapeMetadataValue keeps each metadata entry on one line. Lines are
// key=value data only: no shell evaluation or quoting is involved.
function escapeMetadataValue(value) {
  return String(value).replace(/\\/g, '\\\\').replace(/\r/g, '\\r').replace(/\n/g, '\\n');
}

// formatReleaseMetadata renders the shell-readable companion of one manifest.
// It describes only operator-facing release metadata; environment schema and
// example values are deliberately absent.
export function formatReleaseMetadata(manifest) {
  const lines = [
    '# DeskForge release metadata. Generated from release-manifest.json; data only.',
    `# format: ${RELEASE_METADATA_FORMAT} v${RELEASE_METADATA_FORMAT_VERSION}`,
  ];
  const scalar = (key, value) => {
    if (value !== undefined && value !== null) lines.push(`${key}=${escapeMetadataValue(value)}`);
  };
  scalar('format', RELEASE_METADATA_FORMAT);
  scalar('format_version', RELEASE_METADATA_FORMAT_VERSION);
  scalar('manifest_version', manifest.manifest_version);
  scalar('release.tag', manifest.release.tag);
  scalar('release.version', manifest.release.version);
  scalar('release.commit', manifest.release.commit);
  scalar('release.channel', manifest.release.channel);
  if (manifest.release.release_notes_url) scalar('release.release_notes_url', manifest.release.release_notes_url);
  if (manifest.release.manifest_url) scalar('release.manifest_url', manifest.release.manifest_url);
  const image = manifest.image ?? {};
  scalar('image.repository', image.repository ?? '');
  if (image.tag) scalar('image.tag', image.tag);
  if (image.digest) scalar('image.digest', image.digest);
  scalar('database.schema_version', manifest.database.schema_version);
  const migrations = manifest.database.irreversible_migrations ?? [];
  scalar('database.irreversible_migrations.count', migrations.length);
  migrations.forEach((entry, index) => {
    const prefix = `database.irreversible_migrations.${index + 1}`;
    scalar(`${prefix}.version`, entry.version);
    scalar(`${prefix}.summary`, entry.summary);
  });
  const compose = Object.entries(manifest.compose ?? {}).sort(([a], [b]) => a.localeCompare(b));
  scalar('compose.count', compose.length);
  compose.forEach(([name, digest], index) => {
    scalar(`compose.${index + 1}.name`, name);
    scalar(`compose.${index + 1}.sha256`, digest);
  });
  const advisories = manifest.advisories ?? [];
  scalar('advisories.count', advisories.length);
  advisories.forEach((entry, index) => {
    const prefix = `advisories.${index + 1}`;
    scalar(`${prefix}.id`, entry.id);
    scalar(`${prefix}.severity`, entry.severity);
    scalar(`${prefix}.summary`, entry.summary);
    if (entry.url) scalar(`${prefix}.url`, entry.url);
  });
  return `${lines.join('\n')}\n`;
}

// validateReleaseMetadata checks that the generated companion still describes
// the manifest it was derived from and keeps every entry on one line.
export function validateReleaseMetadata(manifest, text) {
  const errors = [];
  const values = new Map();
  const lines = String(text).split('\n');
  if (lines[lines.length - 1] === '') lines.pop();
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index];
    if (line.startsWith('#')) continue;
    if (line === '' || line.includes('\r') || line.includes('\n')) {
      errors.push(`metadata line ${index + 1} is not a single data line`);
      continue;
    }
    const separator = line.indexOf('=');
    if (separator <= 0) {
      errors.push(`metadata line ${index + 1} has no key=value separator`);
      continue;
    }
    const key = line.slice(0, separator);
    const value = line.slice(separator + 1);
    if (!/^[a-z][a-z0-9_.]*$/.test(key)) {
      errors.push(`metadata line ${index + 1} has invalid key ${key}`);
      continue;
    }
    if (values.has(key)) {
      errors.push(`metadata has duplicate key ${key}`);
      continue;
    }
    values.set(key, value);
  }
  const allowedKey = /^(format|format_version|manifest_version|release\.(tag|version|commit|channel|release_notes_url|manifest_url)|image\.(repository|tag|digest)|database\.schema_version|database\.irreversible_migrations\.count|database\.irreversible_migrations\.[1-9][0-9]*\.(version|summary)|compose\.count|compose\.[1-9][0-9]*\.(name|sha256)|advisories\.count|advisories\.[1-9][0-9]*\.(id|severity|summary|url))$/;
  for (const key of values.keys()) {
    if (!allowedKey.test(key)) errors.push(`metadata has unknown key ${key}`);
  }
  const indexWithin = (prefix, countKey) => {
    const count = Number(values.get(countKey));
    if (!Number.isInteger(count) || count < 0) return;
    for (const key of values.keys()) {
      const match = new RegExp(`^${prefix}\\.([0-9]+)\\.`).exec(key);
      if (match && Number(match[1]) > count) {
        errors.push(`metadata ${key} is beyond ${countKey}=${count}`);
      }
    }
  };
  indexWithin('database\\.irreversible_migrations', 'database\\.irreversible_migrations\\.count');
  indexWithin('compose', 'compose\\.count');
  indexWithin('advisories', 'advisories\\.count');
  const expect = (key, value) => {
    if (!values.has(key)) {
      errors.push(`metadata is missing ${key}`);
      return;
    }
    const expected = escapeMetadataValue(value ?? '');
    if (values.get(key) !== expected) {
      errors.push(`metadata ${key} does not match the manifest`);
    }
  };
  expect('format', RELEASE_METADATA_FORMAT);
  expect('format_version', RELEASE_METADATA_FORMAT_VERSION);
  expect('manifest_version', manifest.manifest_version);
  expect('release.tag', manifest.release.tag);
  expect('release.version', manifest.release.version);
  expect('release.commit', manifest.release.commit);
  expect('release.channel', manifest.release.channel);
  if (manifest.release.release_notes_url) expect('release.release_notes_url', manifest.release.release_notes_url);
  if (manifest.release.manifest_url) expect('release.manifest_url', manifest.release.manifest_url);
  expect('image.repository', manifest.image?.repository ?? '');
  if (manifest.image?.tag) expect('image.tag', manifest.image.tag);
  if (manifest.image?.digest) expect('image.digest', manifest.image.digest);
  expect('database.schema_version', manifest.database.schema_version);
  const migrations = manifest.database.irreversible_migrations ?? [];
  expect('database.irreversible_migrations.count', migrations.length);
  migrations.forEach((entry, index) => {
    const prefix = `database.irreversible_migrations.${index + 1}`;
    expect(`${prefix}.version`, entry.version);
    expect(`${prefix}.summary`, entry.summary);
  });
  const compose = Object.entries(manifest.compose ?? {}).sort(([a], [b]) => a.localeCompare(b));
  expect('compose.count', compose.length);
  compose.forEach(([name, digest], index) => {
    expect(`compose.${index + 1}.name`, name);
    expect(`compose.${index + 1}.sha256`, digest);
  });
  const advisories = manifest.advisories ?? [];
  expect('advisories.count', advisories.length);
  advisories.forEach((entry, index) => {
    const prefix = `advisories.${index + 1}`;
    expect(`${prefix}.id`, entry.id);
    expect(`${prefix}.severity`, entry.severity);
    expect(`${prefix}.summary`, entry.summary);
    if (entry.url) expect(`${prefix}.url`, entry.url);
  });
  return errors;
}

// buildManifest assembles the manifest of one release.
export function buildManifest(input) {
  const {
    tag = '',
    commit = '',
    channel = 'local',
    repository = DEFAULT_IMAGE_REPOSITORY,
    imageTag = '',
    imageDigest = '',
    root,
    generatedAt = new Date().toISOString(),
  } = input;

  const apimainText = readFileSync(join(root, 'api/cmd/apimain.go'), 'utf8');
  const envText = readFileSync(join(root, '.env.example'), 'utf8');
  const schemaVersion = parseDatabaseVersion(apimainText);

  const release = {
    tag,
    version: tag.startsWith('v') ? tag.slice(1) : tag,
    commit,
    channel,
  };
  if (tag) {
    release.release_notes_url = releaseNotesURL(tag);
    release.manifest_url = manifestURL(tag);
  }

  const image = { repository };
  if (imageTag) image.tag = imageTag;
  if (imageDigest) image.digest = imageDigest;

  return {
    manifest_version: RELEASE_MANIFEST_VERSION,
    generated_at: generatedAt,
    release,
    image,
    database: {
      schema_version: schemaVersion,
      irreversible_migrations: IRREVERSIBLE_MIGRATIONS.map((entry) => ({
        version: entry.version,
        summary: entry.summary,
      })),
    },
    env_schema: parseEnvTemplate(envText),
    compose: composeBaselines(root),
    advisories: [],
  };
}

// validateManifest checks that the generated manifest still agrees with the
// repository it was generated from. Every error names the drift it found.
export function validateManifest(manifest, context) {
  const errors = [];
  const { root, envText, apimainText, apiReadmeText, databaseSupportText } = context;

  const schemaVersion = parseDatabaseVersion(apimainText);
  if (manifest.database.schema_version !== schemaVersion) {
    errors.push(
      `manifest database.schema_version ${manifest.database.schema_version} does not match api/cmd/apimain.go DatabaseVersion ${schemaVersion}`,
    );
  }

  // Every irreversible migration must still be a declared migration version
  // and must still be described as dropping data by the migration owner.
  const declared = new Set(parseMigrationVersions(apimainText).values());
  const comments = parseMigrationComments(apimainText);
  for (const entry of manifest.database.irreversible_migrations) {
    if (!declared.has(entry.version)) {
      errors.push(
        `manifest irreversible migration ${entry.version} is not a declared migration version in api/cmd/apimain.go`,
      );
    }
    const comment = comments.get(entry.version) ?? '';
    if (!/\bdrop/i.test(comment)) {
      errors.push(
        `manifest irreversible migration ${entry.version} is not described as dropping data in api/cmd/apimain.go`,
      );
    }
  }

  // The environment schema must cover the whole operator surface: every
  // template key and every setting the code, config, Compose, Docker and
  // native sources require.
  const manifestNames = new Set(manifest.env_schema.map((entry) => entry.name));
  const templateNames = new Set(parseEnvKeys(envText).map((entry) => entry.key));
  for (const name of templateNames) {
    if (!manifestNames.has(name)) {
      errors.push(`manifest env_schema is missing template setting ${name}`);
    }
  }
  for (const name of manifestNames) {
    if (!templateNames.has(name)) {
      errors.push(`manifest env_schema has unknown setting ${name}`);
    }
  }
  const required = missingTemplateEnv(envText, collectRequiredEnvSources(collectRepoEnvSources(root)));
  for (const { key } of required) {
    errors.push(`manifest env_schema cannot describe required operator setting ${key}: it is missing from .env.example`);
  }

  // The classification of every entry must agree with the raw template, not
  // only with the parser that produced it: an entry is active exactly when its
  // key is uncommented there, and a secret entry never carries a value.
  const templateLines = envText.split(/\r?\n/);
  const lineByKey = new Map(parseEnvKeys(envText).map(({ key, line }) => [key, line]));
  for (const entry of manifest.env_schema) {
    const line = templateLines[(lineByKey.get(entry.name) ?? 0) - 1] ?? '';
    const active = line.trim() !== '' && !line.trimStart().startsWith('#');
    if (entry.active !== active) {
      errors.push(
        `manifest env_schema entry ${entry.name} is marked active=${entry.active}, but its template line is ${active ? 'active' : 'commented'}`,
      );
    }
    if (entry.sensitivity === 'secret' && entry.example !== undefined) {
      errors.push(`manifest env_schema entry ${entry.name} publishes a value for a secret setting`);
    }
  }

  // The Compose baseline must describe the files the tree actually ships.
  for (const name of COMPOSE_FILES) {
    if (!manifest.compose[name]) {
      errors.push(`manifest compose baseline is missing ${name}`);
    }
  }
  for (const [name, digest] of Object.entries(manifest.compose)) {
    if (!COMPOSE_FILES.includes(name)) {
      errors.push(`manifest compose baseline has unknown file ${name}`);
      continue;
    }
    const expected = composeBaselines(root)[name];
    if (digest !== expected) {
      errors.push(`manifest compose baseline for ${name} does not match the file content`);
    }
  }

  // The schema version must still be documented where the schema contract
  // lives, so the manifest cannot advertise an undocumented version.
  const schema = checkSchemaDocs({ apimainText, apiReadmeText, databaseSupportText });
  for (const issue of schema.issues) errors.push(issue.reason);

  return errors;
}

function parseArgs(argv) {
  const options = {};
  for (let index = 0; index < argv.length; index++) {
    const arg = argv[index];
    const value = () => {
      index += 1;
      if (index >= argv.length) throw new Error(`${arg} requires a value`);
      return argv[index];
    };
    switch (arg) {
      case '--tag':
        options.tag = value();
        break;
      case '--commit':
        options.commit = value();
        break;
      case '--channel':
        options.channel = value();
        break;
      case '--image-repository':
        options.repository = value();
        break;
      case '--image-tag':
        options.imageTag = value();
        break;
      case '--image-digest':
        options.imageDigest = value();
        break;
      case '--out':
        options.out = value();
        break;
      case '--metadata-out':
        options.metadataOut = value();
        break;
      case '--check':
        options.check = true;
        break;
      default:
        throw new Error(`unknown argument ${arg}`);
    }
  }
  return options;
}

function validateOptions(options) {
  const errors = [];
  if (options.tag && !STABLE_TAG.test(options.tag)) {
    errors.push(`--tag must be a stable vMAJOR.MINOR.PATCH tag, got ${options.tag}`);
  }
  if (options.commit && !COMMIT_SHA.test(options.commit)) {
    errors.push(`--commit must be a 40 character commit SHA, got ${options.commit}`);
  }
  if (options.channel && !CHANNELS.includes(options.channel)) {
    errors.push(`--channel must be one of ${CHANNELS.join(', ')}, got ${options.channel}`);
  }
  if (options.imageDigest && !IMAGE_DIGEST.test(options.imageDigest)) {
    errors.push(`--image-digest must be sha256:<64 hex characters>, got ${options.imageDigest}`);
  }
  return errors;
}

function main(argv) {
  const options = parseArgs(argv.slice(2));
  const optionErrors = validateOptions(options);
  if (optionErrors.length) {
    for (const error of optionErrors) console.error(`error: ${error}`);
    process.exitCode = 1;
    return;
  }
  const root = repoRoot();
  const manifest = buildManifest({ ...options, root });

  if (options.check) {
    const errors = validateManifest(manifest, {
      root,
      envText: readFileSync(join(root, '.env.example'), 'utf8'),
      apimainText: readFileSync(join(root, 'api/cmd/apimain.go'), 'utf8'),
      apiReadmeText: readFileSync(join(root, 'api/README.md'), 'utf8'),
      databaseSupportText: readFileSync(join(root, 'docs/DATABASE-SUPPORT.md'), 'utf8'),
    });
    errors.push(
      ...validateReleaseMetadata(manifest, formatReleaseMetadata(manifest)).map(
        (error) => `shell metadata: ${error}`,
      ),
    );
    if (errors.length) {
      console.error(`error: release manifest validation failed (${errors.length} issue${errors.length === 1 ? '' : 's'}):`);
      for (const error of errors) console.error('  ' + error);
      process.exitCode = 1;
      return;
    }
    console.log(
      `Release manifest is aligned with the repository: schema ${manifest.database.schema_version}, ${manifest.env_schema.length} environment settings, ${Object.keys(manifest.compose).length} Compose baselines, shell metadata format ${RELEASE_METADATA_FORMAT_VERSION}.`,
    );
    return;
  }

  const rendered = `${JSON.stringify(manifest, null, 2)}\n`;
  if (options.out) {
    writeFileSync(options.out, rendered);
  } else {
    process.stdout.write(rendered);
  }
  if (options.metadataOut) {
    writeFileSync(options.metadataOut, formatReleaseMetadata(manifest));
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    await main(process.argv);
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
