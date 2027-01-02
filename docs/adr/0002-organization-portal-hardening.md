# ADR 0002: Organization portal hardening decisions

- **Status:** Accepted
- **Branch:** `feat/123-org-portal-stage6`
- **Date recorded:** 2027-01-02

## Context

Issue #123 added organization administration and the organization portal in
stages 1–5 on schema 314. Stage 6 hardens the portal without adding schema or
changing flag-off behavior: delegated organization roles, mandatory MFA for
organization administrators, a guarded hard delete and global management UI
for organization lifecycle, an explicit registration policy, license-expiry
verification, concurrency/restore verification and operational documentation.

The stage-6 product choices (Q1–Q14) were approved as the recommended options
below. This record preserves the decisions and their consequences; the
authoritative behavior contracts remain in
[api/README.md](../../api/README.md#organization-portal),
[DEPLOYMENT.md](../DEPLOYMENT.md#organization-portal) and the
[organization portal runbook](../runbooks/organization-portal.md).

## Decisions

| Decision | Approved choice | Consequence |
| --- | --- | --- |
| Q1 roles | O1 + AU1: add `org_operator` (device-focused: read license/users, read/update/assign/delete devices, read/manage groups) and `org_auditor` (read-only overview/license/users/devices/groups/audit); `org_admin` keeps all 15 permissions and `org_member` has none | One canonical map in `api/model/organization_permissions.go`; roles are portal permission roles on ordinary self-service accounts, not restricted personal accounts |
| Q2 seats | A: every enabled self-service account with any valid organization role occupies a seat | `OrgSeatRoles`/`OrgRoleOccupiesSeat` separate seat policy from member-list filters (`OrgRoles`); disable/delete frees a seat |
| Q3 role assignment / target privilege | A: `org.roles.assign` belongs only to `org_admin` (global administrator implicit); assignable roles are a subset of the actor's permissions; update/status/delete/password-reset require the actor's permission set to cover the target role's permissions | Self and last-active-`org_admin` protections remain; denials are `403 NoAccess` with no mutation or audit |
| Q4 legacy routes | A: `RequireRolesOrOrgAdmin` stays `org_admin`/global-staff only; new roles are portal-only | No legacy peer/device-group/device-token/log widening; the org share-picker directory stays `org_admin`-only |
| Q5 org-admin MFA control | A: new independent product setting `app.require-org-admin-mfa` (`RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA`), default `false`, exposed and mutable only while organizations are enabled, requires `SECRET_ENCRYPTION_KEY` | Global-admin `app.require-admin-mfa` stays independent; fresh installs and the installer do not enable it |
| Q6 MFA subjects/enforcement | A: mirror the admin policy for persisted self-service `org_admin` only while the flag is on; all login paths, pre-policy sessions blocked, disable refused; `org_member`/`org_operator`/`org_auditor` voluntary | Recovery/regenerate and local `reset-2fa`/`unlock-2fa` remain the recovery path; existing admin policy unchanged |
| Q7 delete scope | B: global-admin-only `POST /api/admin/organization/delete` for disabled, unused, non-default organizations (unused = zero user rows of any role or status referencing the organization); no cascade | UI Delete only on disabled rows; non-empty/precondition errors are bounded `101`; any user account of any role or status referencing the organization blocks deletion and global staff carry no membership; used organizations use Disable |
| Q8 delete protection/history | A: lowest-id default organization cannot be deleted; historical login/audit rows retain the deleted organization id and stay visible to global staff per legacy permissions, never via an org portal; delete audit at organization 0 | Default-org disable remains allowed for remediation but blocks new OAuth/LDAP provisioning until re-enabled; history is retained without purge |
| Q9 registration | A: public registration stays closed while organizations are enabled; `login-options.register=false` flag-on even if `app.register=true`; accounts come from org admin or OAuth/LDAP into the lowest-id default organization as `org_member` | `RegistrationAvailable` is the single helper; `app.register` affects flag-off only |
| Q10 license expiry | A: retain current enforcement scope and prove/document it | Reads/login/sessions/grace/renewal/profile-off remain available; expired rejects specified mutations with `402 license_expired`; feature-gated routes return `402 feature_not_included` under the expired Free tier; peer status/delete and global org management remain available for remediation; no session revocation on expiry |
| Q11 second-org rollout | A: no new deployment flag; the existing `app.organizations-enabled` plus runbook preflight/backup/checklist gate production rollout | Once enabled, global admins can create organizations; portal isolation is administrative/visibility isolation, not L3 network segmentation |
| Q12 MFA default | A: API default `false`, `.env.example` documents commented opt-in, installer unchanged | Enroll-first rollout; setting reset restores inheritance without deleting enrolled factors |
| Q13 disabled-org login | A: web password login (`POST /api/admin/login`) after valid credentials for an enabled account in a disabled organization returns bounded `code:101` message `organization is disabled`; the Admin UI login shows a localized inline alert | OIDC completion and native `/api/login` keep the generic login failure, and 2FA flows are unchanged; wrong password, disabled user, CAPTCHA and flag-off behavior unchanged; no organization/user detail leaked |
| Q14 global management UI | A: flag-on global-admin screen `/admin/organizations` (`AdminOrganizations`/`OrganizationList`, menu Organizations) with list/create/edit/disable/re-enable/delete | Non-global and flag-off have no menu/route/API; flag-off renders unchanged UI |

## Consequences

- **No schema change:** schema 314 is unchanged; all state uses existing
  columns/tables (users, organizations, groups, audit/login, MFA/tokens).
- **Flag-off identity:** with `app.organizations-enabled=false`, routes, JSON
  payloads, menus and authentication behavior remain as before; new fields are
  omitted and new settings are not exposed.
- **Compatibility and rollback:** an older binary accepts only
  `org_admin`/`org_member` and would fail closed or exclude `org_operator`/
  `org_auditor` rows on organization paths. Reassign those roles (revoking
  tokens) or restore a backup before a code rollback. A flag-off rollback after
  organization use can create organization-0 self-service rows that block later
  flag-on startup; prefer keeping the flag on and disabling/repairing, or
  restore a matching backup. Never downgrade while the flag is on.
- **Operational gates:** destructive actions require a fresh product backup;
  deleting a used organization is unsupported; disabling the default
  organization blocks OAuth/LDAP provisioning; MFA rollout requires the
  encryption key and enroll-first ordering; restored sessions/MFA state is
  as-of-backup.
- **Verification record:** benchmark, cross-engine, concurrency/expiry,
  restore-drill and UI evidence are in
  [stage 6 evidence](../evidence/org-portal-stage6/README.md).

## References

- [Organization portal API contract](../../api/README.md#organization-portal)
- [Deployment guide](../DEPLOYMENT.md#organization-portal) and
  [two-factor authentication](../DEPLOYMENT.md#two-factor-authentication)
- [Organization portal runbook](../runbooks/organization-portal.md)
- [Database support](../DATABASE-SUPPORT.md)
- [Stage 6 evidence](../evidence/org-portal-stage6/README.md)
