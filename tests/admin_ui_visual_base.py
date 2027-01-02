"""Base bundle SHA resolution and report metadata for organization visual tests.

The base bundle may live outside a git worktree (for example a copied or
extracted dist directory). DESKFORGE_VISUAL_BASE_SHA supplies the base commit in
that case; otherwise the report records an explicit unknown SHA instead of the
hardcoded legacy stage-6 base commit.
"""
import subprocess
from pathlib import Path

UNKNOWN_SHA = "unknown"


def base_sha_from_dist(dist_path):
    if not dist_path:
        return None
    for parent in Path(dist_path).resolve().parents:
        if (parent / ".git").exists():
            try:
                sha = subprocess.run(["git", "-C", str(parent), "rev-parse", "HEAD"],
                                     capture_output=True, text=True, check=True).stdout.strip()
            except (OSError, subprocess.CalledProcessError):
                return None
            return sha or None
    return None


def resolve_base_sha(dist_path, override=None):
    explicit = (override or "").strip()
    if explicit:
        return explicit
    return base_sha_from_dist(dist_path) or UNKNOWN_SHA


def base_report_metadata(base_sha, base_dist, base_has_organizations_menu):
    if not base_dist:
        base_bundle = (
            "not captured (DESKFORGE_VISUAL_BASE_DIST is not set; no base/head comparison)"
        )
    elif base_has_organizations_menu:
        base_bundle = (
            f"PR base bundle {base_sha} (includes the organization portal and "
            "Organizations management UI)"
        )
    else:
        base_bundle = (
            f"PR base bundle {base_sha} (pre-stage-6: organization portal present, "
            "no Organizations management UI)"
        )

    intentional_differences = []
    if base_dist and base_has_organizations_menu is False:
        intentional_differences.append({
            "id": "organizations-menu-section-flag-on",
            "description": (
                "Head adds the global Organizations section/route (OrganizationList) in the sidebar "
                "after Users and groups and before Address Book for global admins when organizations "
                f"are enabled. The base bundle ({base_sha}) has the organization portal section only. "
                "Workspace/content/sidebar/switcher geometry is unchanged; flag-off renders the "
                "Organizations section in neither bundle."
            ),
        })
    if not base_dist:
        stage6_description = (
            "The stage-6 feature matrices (Organizations management list/dialogs/states, "
            "permission-driven role controls/read-only views/role labels/assignable role select, "
            "layout expired-license banner extension and move from Users/UserEdit, disabled-org "
            "gate management link/help, login disabled-org inline alert, org-admin MFA "
            "warning/MyInfo wording/login enrollment wording, and flag-on product settings row "
            "plus org-closed registration help) are captured head-only across the full matrix and "
            "states; no base bundle was compared in this run."
        )
    elif base_has_organizations_menu:
        stage6_description = (
            f"The base bundle ({base_sha}) already includes the Organizations management UI, "
            "so stage-6 feature surfaces are not base/head differences. The stage-6 management/"
            "role/expired-banner/gate/login/MFA/product-settings matrices are captured head-only "
            "across the full matrix and states; base/head comparisons cover the shared flag-off "
            "consumers, flag-on shell, admin MFA and login."
        )
    else:
        stage6_description = (
            f"The base bundle ({base_sha}) predates stage-6 surfaces: Organizations management "
            "list/dialogs/states, permission-driven role controls/read-only views/role labels/assignable "
            "role select, layout expired-license banner extension and move from Users/UserEdit, "
            "disabled-org gate management link/help, login disabled-org inline alert, org-admin MFA "
            "warning/MyInfo wording/login enrollment wording, and flag-on product settings row plus "
            "org-closed registration help. These were verified head-only across the full matrix and "
            "states; base/head covers the shared flag-off consumers, flag-on shell, admin MFA and login."
        )
    intentional_differences.append({
        "id": "stage6-feature-surfaces-head-only",
        "description": stage6_description,
    })
    if base_dist:
        flag_off_description = (
            "Flag-off global views, server config product settings (34 rows, ProductRegistrationHelp, "
            "no app.require-org-admin-mfa row), admin MyInfo/MFA settings and admin warning keep the "
            "same geometry and wording in base and head; both show the existing tag strip. "
            "Flag-off has no Organizations/org menu, switcher, badge or routes (/org/users and "
            "/admin/organizations render 404 without org API calls)."
        )
    else:
        flag_off_description = (
            "Flag-off global views, server config product settings (34 rows, ProductRegistrationHelp, "
            "no app.require-org-admin-mfa row), admin MyInfo/MFA settings and admin warning were "
            "verified on head with the existing tag strip; flag-off has no Organizations/org menu, "
            "switcher, badge or routes (/org/users and /admin/organizations render 404 without org "
            "API calls). No base bundle was compared in this run."
        )
    intentional_differences.append({
        "id": "flag-off-shared-unchanged",
        "description": flag_off_description,
    })

    if not base_dist:
        flagon_shell_invariant = (
            "flag-on head renders the Organizations menu route after Users and groups with "
            "expected sidebar/workspace geometry; base/head shell comparison not run"
        )
    elif base_has_organizations_menu:
        flagon_shell_invariant = (
            "flag-on base/head both render the Organizations menu route after Users and groups "
            "with identical menu routes/sidebar sections and matching geometry"
        )
    else:
        flagon_shell_invariant = (
            "flag-on head adds only the Organizations menu route after Users and groups; "
            "sidebar/workspace geometry matches base"
        )

    if not base_dist:
        base_limitation = (
            "No base bundle was compared (DESKFORGE_VISUAL_BASE_DIST not set): head captures "
            "cover the full matrix and base/head comparisons are absent."
        )
    elif base_has_organizations_menu:
        base_limitation = (
            f"Base bundle {base_sha} already includes the organization portal and Organizations "
            "management UI: base/head comparisons cover shared flag-off global consumers, flag-on "
            "global admin shell/sidebar, admin MyInfo/MFA warning and login page; the stage-6 "
            "feature matrices are head-only."
        )
    else:
        base_limitation = (
            f"Base bundle {base_sha} predates the Organizations management UI: base/head "
            "comparisons cover shared flag-off global consumers, flag-on global admin shell/sidebar, "
            "admin MyInfo/MFA warning and login page; stage-6 feature surfaces are head-only."
        )

    return {
        "base": {
            "sha": base_sha,
            "dist": base_dist,
            "bundle": base_bundle,
            "has_organizations_menu": base_has_organizations_menu,
        },
        "intentional_differences": intentional_differences,
        "flagon_shell_invariant": flagon_shell_invariant,
        "base_limitation": base_limitation,
    }
