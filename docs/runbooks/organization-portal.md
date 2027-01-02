# Organization portal operations

Operational procedures for organization administration while
`app.organizations-enabled` (`RUSTDESK_API_APP_ORGANIZATIONS_ENABLED=true`) is
on: disable/re-enable/delete, backup and restore drill, second-organization
rollout, organization-administrator MFA, registration policy, license expiry
and troubleshooting. The API contract is in
[api/README.md](../../api/README.md#organization-portal); configuration and
deployment behavior is in
[DEPLOYMENT.md](../DEPLOYMENT.md#organization-portal).

**Before any lifecycle, delete or restore action, take a fresh product backup
and keep its password separately.** The archive contains the server private
key and every secret. See [Server backup and restore](../DEPLOYMENT.md#server-backup-and-restore).

## Set up API access

Examples use an administrator session token (`api-token` header). Run them
from the deployment directory; replace placeholders such as `<org-id>` and
`<token>`.

```sh
API=http://127.0.0.1:21114        # or https://<your-host>
TOKEN='<administrator-session-token>'
```

A successful admin API response has HTTP 200 and JSON `"code": 0`; check the
envelope, not only the HTTP status. Errors use code `101` (validation/missing),
`403 NoAccess`, `402` entitlement or `409` quota. The Admin UI uses
[`/admin/organizations`](../DEPLOYMENT.md#organization-portal) for the same
lifecycle operations.

## Disable, re-enable or delete

### Disable

> [!WARNING]
> Take a fresh product backup before disabling. Disabling revokes all
> non-global member sessions, tokens and pending MFA challenges, revokes active
> device API tokens and deletes unconsumed device deployments (consumed
> deployments remain). Re-enabling does **not** restore revoked credentials or
> deployments. Disabling the lowest-id (default) organization blocks new
> OAuth/LDAP provisioning until it is re-enabled; public registration is closed
> while organizations are enabled.

1. Back up and record the archive checksum in private storage.
2. Identify the target (`id`, `name`, `status`, `seat_limit`) in the UI list or
   with the API:

   ```sh
   curl -fsS -H "api-token: $TOKEN" \
     "$API/api/admin/organization/list?page=1&page_size=100"
   ```

3. Confirm the name and id. Disable in the UI (**Organizations → Disable**)
   or with the API. The UI confirmation always shows a conditional warning:
   if the target is the lowest-ID (default) organization, disabling it also
   blocks new OAuth/LDAP provisioning and public registration (if enabled)
   until it is re-enabled; the UI does not detect whether the target is the
   default organization.

   API example:

   ```sh
   curl -fsS -X POST "$API/api/admin/organization/disable" \
     -H "api-token: $TOKEN" -H 'Content-Type: application/json' \
     -d '{"id": <org-id>}'
   ```

   Success check: HTTP 200 with `"code": 0`, the returned `status` is `0`,
   and a server audit entry `organization_disable` is recorded.

4. Verify: the organization remains in the list as Disabled; the global
   switcher stops offering it; organization routes return `403 NoAccess`; web
   password login (`POST /api/admin/login`) with valid credentials for an
   enabled account gets login envelope `code: 101` message `organization is
   disabled`; device API tokens of that organization fail authentication.
   OIDC completion, native `/api/login` and 2FA flows keep their generic
   behavior. Global staff accounts are not revoked.

### Re-enable

1. Re-enable in the UI (**Organizations → Enable**) or update status:

   ```sh
   curl -fsS -X POST "$API/api/admin/organization/update" \
     -H "api-token: $TOKEN" -H 'Content-Type: application/json' \
     -d '{"id": <org-id>, "status": 1}'
   ```

2. Verify: the returned `status` is `1`; the switcher offers the organization
   again; users can sign in with fresh credentials; organization data is
   intact. Old sessions/tokens remain revoked, and device tokens/deployments
   must be recreated or redeployed. The update is audited as
   `organization_update`.

### Delete

> [!WARNING]
> Deletion is permanent. It only accepts a **disabled, unused, non-default**
> organization. It does not delete historical login/audit rows, and there is
> no undelete; restore a pre-change backup if the deletion was accidental.

1. Back up first; keep the archive and password separately.
2. Disable the organization and confirm it is unused:
   - no user accounts of any role or status referencing the organization
     (disabled accounts still count; global staff are never organization
     members and keep `organization_id = 0`, but any row pointing at this
     organization still blocks deletion);
   - no peers (matched, gone or otherwise), device groups, device API tokens
     (even revoked) or device deployments (consumed or not);
   - exactly the two provisioned user groups (one default, one share); extra,
     missing or retyped groups reject.
3. Delete in the UI (**Organizations → Delete**, disabled rows only, type the
   name to confirm) or:

   ```sh
   curl -fsS -X POST "$API/api/admin/organization/delete" \
     -H "api-token: $TOKEN" -H 'Content-Type: application/json' \
     -d '{"id": <org-id>}'
   ```

   Success check: `"code": 0`; the organization and its two groups no longer
   appear in the list or switcher; the detail endpoint returns `101` Item not
   found; the organization's group-rule and group-grant references are gone;
   no `users.group_id` still points at the deleted groups (matching rows were
   cleared to `0` and counted as `cleared_users`); global server audit contains
   `organization_delete` at organization `0` with context
   `cleared_users=<n> deleted_groups=2 removed_rules=<n> removed_grants=<n>`.

   Expected bounded `101` messages: `organization id is required`,
   `default organization cannot be deleted`, `organization must be disabled
   before deletion`, `organization is not empty`. Non-global callers get `403
   NoAccess`; flag-off returns 404.

4. History: retained `login_logs`/`audit_conns`/`audit_files`/`server_audits`
   rows keep the deleted organization id and are visible to global staff under
   the existing legacy permissions (global administrator; global operator for
   login logs; global auditor for login/audit/server audit). They are not
   reachable through any organization portal. No cascade delete exists for a
   used organization: use **Disable** instead.

### Repair legacy dangling user group references

Organization delete clears every `users.group_id` referencing the deleted
groups. Releases before that fix could leave a `group_id` pointing at a group
row that no longer exists; this is a non-security stale reference (ACL rules
and grants for the deleted groups were already removed) that appears as a raw
`#<id>` in legacy user lists and affects group-scoped client views. Startup
does not rewrite these rows. After upgrading from an older release, take a
fresh backup and check for dangling references with the database client for
your engine (`sqlite3 data/api/rustdeskapi.db`, or `mysql`/`psql` against the
configured database). The SQL uses double-quoted identifiers; on MySQL 8
`groups` is reserved, so run
`SET SESSION sql_mode = CONCAT(@@sql_mode, ',ANSI_QUOTES');` in the same session
or replace `"groups"` with `` `groups` ``:

```sql
SELECT id, username, organization_id, group_id
FROM users
WHERE group_id <> 0
  AND NOT EXISTS (SELECT 1 FROM "groups" WHERE "groups".id = users.group_id);
```

Clear any rows returned:

```sql
UPDATE users
SET group_id = 0
WHERE group_id <> 0
  AND NOT EXISTS (SELECT 1 FROM "groups" WHERE "groups".id = users.group_id);
```

Success check: the check query returns no rows and the affected users no longer
show a missing group. New organization deletes need no manual step.

## Backup and restore drill

The automated product-archive drill is recorded in
[stage 6 evidence](../evidence/org-portal-stage6/README.md). Perform an
operator drill on a clean staging host before relying on a production restore.

1. **Record identity and prerequisites.** Note the running image
   version/commit and confirm schema 314. Keep `SECRET_ENCRYPTION_KEY` and the
   server keys in your secrets store; the archive decrypts restored MFA and
   encrypted settings only with the matching `SECRET_ENCRYPTION_KEY`.
2. **Export a fresh archive.** Use the Admin UI **Server > Backup** with a
   password (recommended), or on the host/container:

   ```sh
   umask 077
   STAMP=$(date -u +%Y%m%dT%H%M%SZ)
   read -rsp 'Backup password: ' BACKUP_PASSWORD; echo
   printf '%s' "$BACKUP_PASSWORD" > .backup-password.txt
   unset BACKUP_PASSWORD
   docker compose exec -T -w /app rustdesk /app/apimain backup \
     --out "/app/data/backup-drill-$STAMP.zip.age" \
     --password-file /deployment/.backup-password.txt
   rm -f .backup-password.txt
   sha256sum "data/api/backup-drill-$STAMP.zip.age"
   ```

   The container path `/app/data` is the host `data/api` directory. Keep the
   archive and its password in private storage; record the checksum, never the
   password. Success check: command exits 0 and the archive is non-empty.
3. **Restore on a clean staging host.** Use a separate Compose project, clean
   volumes/directories and the same image version/commit and database engine;
   do not restore into production for a drill and do not reuse production
   secrets in evidence. Follow the
   [restore procedure](../DEPLOYMENT.md#restore), for example:

   ```sh
   cd /opt/stacks/deskforge-staging
   cp <archive> . && cp <password-file> .
   docker compose down
   docker compose run --rm --no-deps --entrypoint /app/apimain rustdesk \
     restore /deployment/<archive> --password-file /deployment/<password-file> --dry-run
   docker compose run --rm --no-deps --entrypoint /app/apimain rustdesk \
     restore /deployment/<archive> --password-file /deployment/<password-file>
   # install staged deployment files/config as printed by the restore, then:
   docker compose up -d
   ```

   Success check: the restore prints `Restore complete: <n> archive entries
   applied.` and exits 0; `data/api/restore/safety-<stamp>/restore.log`
   records each step; the container becomes healthy.
4. **Verify the restored state.**
   - `GET /api/admin/config/doctor` (or **Server > Upgrade**) reports schema
     314; on SQLite, if `sqlite3` is installed, confirm the markers:

     ```sh
     sqlite3 data/api/rustdeskapi.db \
       "SELECT version FROM versions ORDER BY id DESC LIMIT 1;
        SELECT name FROM data_migrations
        WHERE name IN ('organization_backfill_v313','organization_data_backfill_v314')
        ORDER BY name;"
     ```

   - Organizations, statuses (including a disabled organization), seat limits
     and default organization match the backup.
   - Members and organization roles, user groups, device groups, peers, device
     tokens/deployments, login/audit/server-audit rows and license projection
     are present with the expected organization attribution.
   - MFA enrollment works with the matching `SECRET_ENCRYPTION_KEY`: sign in
     with TOTP/recovery code; a restored disabled organization still rejects
     web password login by an enabled account (`organization is disabled`) and
     its tokens; OIDC completion and native `/api/login` keep the generic login
     failure; a token revoked after the backup exists again (state is
     as-of-backup).
   - Restart the API once: startup is idempotent, schema stays 314 and no
     re-attribution occurs.
5. **Limits and secrets.** Restored sessions/tokens and MFA state are as of the
   backup; `SECRET_ENCRYPTION_KEY` must match the archived secrets; database
   engine must match and version/commit must match unless `--force` is used
   after compatibility review; restore overlays without deleting files absent
   from the archive, so use clean destinations; S3 buckets and client update
   payloads are excluded and backed up separately; the pre-restore safety
   directory and archive are sensitive. Never commit archives, passwords or
   production secrets.
6. **Record the drill.** Add revision, environment, archive checksum, result,
   scope and limitations to
   [stage 6 evidence](../evidence/org-portal-stage6/README.md) without
   secrets. To roll back a drill, discard the staging deployment.

## Roll out a second organization

The deployment flag remains `app.organizations-enabled` /
`RUSTDESK_API_APP_ORGANIZATIONS_ENABLED`; no separate multi-organization flag
is required. Portal isolation is administration and visibility isolation, not
L3 network segmentation between organizations.

**Preflight**

- [ ] Release contains stage 1–6 code; schema is 314 with no pending migration.
- [ ] Services are healthy and a fresh product backup has been restored on a
      staging drill (or an earlier drill is recorded).
- [ ] `SECRET_ENCRYPTION_KEY` and the JWT key are stored and backed up.
- [ ] Approved policy decisions are configured: new roles, MFA setting,
      registration policy, delete policy.
- [ ] Default (lowest-id) organization exists and is enabled with its default
      and share groups; no self-service account remains at organization 0.
- [ ] Flag-off regression checks pass and no unexpected shadow divergences are
      logged.

**Enable the feature flag**

1. Set `RUSTDESK_API_APP_ORGANIZATIONS_ENABLED=true` in `.env` (or
   `organizations-enabled: true` in the config file) and recreate the API
   container. This is deployment-only; there is no product-setting row.
2. Verify health and config doctor (`GET /api/admin/config/doctor` or
   **Server > Upgrade**) report schema 314 and no error findings; review the
   startup log for the organization MFA policy line.
3. Verify the login/current payload:
   - global administrator: `organizations_enabled: true`,
     `route_names: ["*"]`, `org_assignable_roles` contains all four roles, and
     no `org_permissions` field;
   - an `org_admin`: `organization_id`, `org_role`, all 15 `org_permissions`,
     `org_assignable_roles` and the 8 `Org*` route names;
   - an `org_member`: valid `organization_id`/`org_role` but no
     `org_permissions` and no org route names (personal surface);
   - `/api/admin/org/current?org_id=<default-id>` succeeds for the global
     administrator, and `/api/admin/organization/list` shows the default
     organization.
4. Verify default-organization behavior: organization portal reads work for the
   default org; legacy peer/device-group/device-token routes still work for
   `org_admin`/global staff and deny `org_operator`/`org_auditor`; OAuth/LDAP
   provisioning targets the enabled default organization; `login-options` and
   `config/all` report `register: false`; `org_admin` MFA policy behaves as
   configured.
5. Take a post-enable backup before creating tenant data.

**Create the second organization**

1. In **Organizations** (**Create**) or via API create with name and optional
   seat limit:

   ```sh
   curl -fsS -X POST "$API/api/admin/organization/create" \
     -H "api-token: $TOKEN" -H 'Content-Type: application/json' \
     -d '{"name": "<org-name>", "seat_limit": <seats-or-0>}'
   ```

   Success check: `"code": 0`, the organization is returned enabled, its two
   groups exist, and `organization_create` is audited.

2. Create the organization's `org_admin` through the UI or (global
   administrator validated `org_id`):

   ```sh
   curl -fsS -X POST "$API/api/admin/org/users/create?org_id=<new-org-id>" \
     -H "api-token: $TOKEN" -H 'Content-Type: application/json' \
     -d '{"username":"<org-admin-user>","org_role":"org_admin","password":"<temporary-password>"}'
   ```

   Only `org_admin` (or a global admin) may assign a non-default role. The new
   administrator signs in, enrolls in MFA when policy requires it, and sees
   only its own organization.

3. **Isolation smoke checks** (use two organizations A and B; verify no data
   crossing):
   - Org A admin fetching an org B user/device/device-group id gets bounded
     `101` not-found, not data; org B is not listed in A's context.
   - Org A admin requests with injected `org_id`/`organization_id` query,
     header or body values still act on org A only.
   - Global admin missing/invalid/disabled `org_id` on an org route gets
     `403 NoAccess`; the switcher changes the selected organization and clears
     cached tags/data.
   - Legacy dual-role routes return `403` for `org_operator`/`org_auditor`;
     `org_member` gets `403 NoAccess` on `/api/admin/org/*`.
   - Audit lists expose only `organization_id > 0` rows of the selected org;
     license projection shows only that org's usage; org A data is unchanged.
4. **Post-rollout:** take a fresh backup, confirm `organization_create` and
   role-change audits, monitor login/audit logs, and confirm users sign in.

**Rollback**

- Prefer keeping the flag on: fix or disable the new organization; use the
  [disable/re-enable](#disable-re-enable-or-delete) procedure. Disabling only
  blocks new OAuth/LDAP provisioning when the default organization itself is
  disabled.
- If the feature flag must be turned off: stop writes, take a fresh backup,
  set `RUSTDESK_API_APP_ORGANIZATIONS_ENABLED=false`, recreate the API and
  re-verify legacy behavior. **Be aware:** while the flag is off, legacy
  operations write self-service accounts at organization 0, and flag-on
  startup fails closed on such accounts until they are repaired or a backup is
  restored. Never downgrade the image while the flag is on (older binaries
  rewrite keys/peers incompatibly).
- Code rollback to a pre-stage-6 binary: reassign `org_operator`/`org_auditor`
  users to `org_admin` or `org_member` first (role changes revoke their tokens)
  or restore a pre-change backup; the older binary only validates
  `org_admin`/`org_member`, and rows with the new roles fail closed or are
  excluded from old member queries. For a clean rollback, restore the
  pre-change backup on a matching version/commit.

## Enable organization administrator MFA

> [!WARNING]
> Enabling `app.require-org-admin-mfa` invalidates existing sessions/tokens of
> `org_admin` accounts that have no enrolled factor and requires them to enroll
> in the web admin panel. Without `SECRET_ENCRYPTION_KEY`, required enrollment
> fails closed. Enroll first, then enable. The global administrator policy
> (`app.require-admin-mfa`) is independent and unchanged.

1. Confirm `SECRET_ENCRYPTION_KEY` is configured (not empty), backed up and
   kept private; confirm the server uses HTTPS.
2. Enroll each `org_admin` voluntarily while the policy is off: sign in,
   open **Profile → Two-factor authentication**, scan the QR, confirm the
   six-digit code and save the ten recovery codes; sign in again. `org_member`,
   `org_operator` and `org_auditor` remain voluntary.
3. Enable the policy in **Server settings → Security** (`app.require-org-admin-mfa`,
   present only while organizations are enabled), save and apply/restart, or
   set in `.env` and recreate:

   ```dotenv
   RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA=true
   ```

   Precedence: saved product override, environment, config file, default
   `false`. Reset removes the override and restores inheritance. Fresh installs
   default to `false`; the installer does not enable it.
4. Verify:
   - `GET /api/admin/config/doctor` / **Server > Upgrade** has no
     `org_mfa.disabled` or `org_mfa.encryption_key_missing` warning and shows
     the effective source; startup logs report the organization policy state.
   - For an `org_admin`, `GET /api/admin/user/2fa` returns `required: true`;
     password/OIDC login returns the enrollment challenge when unenrolled, and
     native login fails with the enrollment-required message until web
     enrollment; enroll in the web panel (recovery codes only), sign in again,
     and confirm disabling is rejected (`ErrMFARequiredByPolicy`) while
     recovery-code regeneration works with a recent login.
   - An enrolled `org_admin` signs in with TOTP/recovery code; pre-policy
     sessions/tokens are unusable; non-subject roles are not forced.
5. Break-glass recovery: use
   `docker compose exec -w /app rustdesk /app/apimain unlock-2fa <username>`
   for lockout only, or `reset-2fa <username>` to remove the factor and revoke
   sessions (password and role stay unchanged); the account must re-enroll on
   next login while the policy stays on. See
   [Account 2FA](../../api/README.md#account-2fa).
6. Rollback: disable `app.require-org-admin-mfa` (false or reset the override)
   and apply/restart. Enrolled factors remain stored; enforcement stops and
   existing sessions blocked only by policy may become usable until expiry.

## Verify the registration policy

- **Flag off:** `GET /api/admin/login-options` and `GET /api/admin/config/all`
  report `register` from `app.register`; `POST /api/admin/user/register`
  creates a legacy organization-0 account when enabled and returns `101`
  `RegisterClosed` ("Register closed.") when disabled.
- **Flag on:** public registration is closed regardless of `app.register`:
  `/api/admin/login-options` and `/api/admin/config/all` report
  `register: false` (even with `app.register: true`),
  `POST /api/admin/user/register` returns bounded `101` `RegisterClosed` and
  creates no account. `app.register` has no effect until the flag is off. The
  login UI hides the register entry.
- Accounts are created by an organization administrator through
  `/api/admin/org/users/create` or provisioned by OAuth/LDAP into the lowest-id
  default organization as `org_member`; verify the default organization exists
  and is enabled, or provisioning fails closed without falling back.

## Verify and remediate license expiry

Read the effective state and enforcement in **Server > License**, or with a
global administrator session (an organization principal omits `org_id`):

```sh
curl -fsS -H "api-token: $TOKEN" \
  "$API/api/admin/org/license?org_id=<org-id>"
```

The projection reports `state` (`valid`, `grace`, `expired`) and `enforced`.
Under an enforced expired license, reads, login and existing sessions stay
available; `grace` allows mutations; profile `off` ignores a stored expired
license. Verify the documented
[expiry matrix](../../api/README.md#license-expiry-matrix):

1. Confirm reads (`/org/current`, `/org/users`, `/org/peer/list`, `/org/license`,
   audit reads where their feature applies) and login still work.
2. Confirm a representative mutation (`POST /org/users/create` or
   `/org/device_group/create` or `/org/peer/assign`; a global administrator
   token needs `?org_id=<org-id>`, an organization principal does not) returns
   bounded `402` `{"code":402,"message":"license expired"}` without creating a
   row or audit; feature-gated routes (`group/list`,
   `device_group/list|detail|update|delete`, `audit_conn|file`) return `402`
   `feature not included in the current license`. A rejected device CLI
   assignment reports `device: license expired` without changing the device and
   records one `device_cli` rejection audit with `cause=license_expired`. Peer
   status/delete and global organization create/update/disable/delete remain
   available for remediation. No session is revoked by expiry.
3. Remediate by importing or replacing a valid license in **Server > License**
   (or `POST /api/admin/license/import`), or disable/clean up unused
   organizations globally. Renewal restores mutations without requiring users
   to sign in again; confirm a previously rejected mutation succeeds and the
   license projection shows the new state.
4. If mutations are still blocked after renewal, confirm the activation
   profile matches the license scope and the license state is `valid`; a
   disabled organization still returns `403 NoAccess` before expiry checks.

## Troubleshooting

| Symptom | Check and action |
| --- | --- |
| Web password login (`POST /api/admin/login`) fails with `code: 101` message `organization is disabled` | Credentials were valid for an enabled account in a disabled organization. Re-enable the organization as global administrator (`status: 1`), then have the user sign in again. OIDC completion and native `/api/login` return the generic login failure instead; wrong passwords, disabled users, CAPTCHA and flag-off do not show this message. |
| A member is signed out or an API/device token is rejected after disable, role change, status change or password reset | Those actions revoke sessions/tokens (disable also revokes device API tokens and deletes unconsumed deployments). Re-enable does not restore them; sign in again and reissue/redeploy credentials. |
| `/api/admin/org/*` returns `403 NoAccess` | Check the account's persisted `org_role` and `org_permissions` in `/api/admin/user/current`; `org_member`/unknown roles never enter the portal. A role change revokes tokens, so sign in again. Global administrators must select an enabled organization with `org_id`; injected requests cannot change scope. |
| Delete returns `101` precondition error | Read the message: enabled → disable first; `default organization cannot be deleted` → the lowest-id organization is protected (disable only); `organization is not empty` → remove all user accounts (any role or status, including a global-staff row whose `organization_id` still references it), peers, device groups, device tokens and deployments and keep only the two provisioned groups, or use Disable; `organization id is required`/Item not found → check id. |
| Default organization disabled and OAuth/LDAP login provisioning fails | New provisioning targets the lowest-id/default organization and fails closed when it is disabled or its default group is missing. Re-enable that organization and verify its default/share groups. Public registration is closed flag-on. |
| Startup fails with organization errors (self-service account at organization 0, missing identity keys/guard row) | A prior flag-off legacy write or partial state created invalid data. Use the pre-change backup/restore or repair according to [Database support](../DATABASE-SUPPORT.md); flag-on startup validates before serving. |
| MFA enrollment unavailable or org admin locked out | Confirm `SECRET_ENCRYPTION_KEY` is set and matches the deployment; use `apimain unlock-2fa <username>` for lockout or `reset-2fa <username>` to remove the factor (the account re-enrolls on next login while policy is on). |
| Restore fails or restored data is incomplete | Check archive/password integrity, matching DB engine, matching app version/commit (or reviewed `--force`), clean destination/overlay semantics, artifact root, and that the current `SECRET_ENCRYPTION_KEY` matches the archive; inspect `data/api/restore/safety-<stamp>/restore.log`. See [Server backup and restore](../DEPLOYMENT.md#server-backup-and-restore). |

Related records:
[organization deletion contract](../../api/README.md#organization-deletion),
[stage 6 evidence](../evidence/org-portal-stage6/README.md) and
[ADR 0002](../adr/0002-organization-portal-hardening.md).
