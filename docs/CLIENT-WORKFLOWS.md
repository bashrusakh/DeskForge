# Client workflow lifecycle

This is the canonical reference for refs and releases in the configured RustDesk
client fork. DeskForge dispatches workflows from that repository; it does not
build the client itself. The API and operator setup remain documented in the
[API contract](../api/README.md#workflow-approval) and
[Client Builder guide](../github-build/README.md).

## Ref and release roles

| GitHub object or DeskForge record / creator or historical role | Pinned identity and lifecycle | DeskForge use |
| --- | --- | --- |
| Default and topic branches / fork maintainers | The owned client fork's default branch is `master`; use a user fork's configured default, which may differ. Branch tips can move; branches can be deleted only where permissions and applicable rulesets allow. GitHub's configured default branch cannot be deleted until another default is selected. The default-branch dispatch prerequisite is described below. | Branches are a dispatch-readiness/development concern, never a production build selector. |
| Retired legacy refs / historical roles | `rustqs/master-workflows` was the former workflow mirror; `rustqs/workflows` was a separate former backup/catalog branch. These legacy refs are unused by DeskForge. GitHub permissions and applicable branch rulesets/protection determine who can move or delete a branch, including whether a maintainer can; this does not assert either ref was deleted. | Old branch values are rejected. There is no legacy-config migration or automatic fallback. |
| Source tag `X.Y.Z` / client-fork maintainer | Tag the intended client-source commit directly; DeskForge requires this tag ref to resolve directly to a commit. GitHub permissions and applicable tag rulesets determine who can move or delete the ref; a maintainer may still be constrained. An immutable release associated with the tag also locks it while that release exists. Project policy: never move, delete, or republish a published source tag. | Supplies the client source commit for version `X.Y.Z`; it does not select the workflow. |
| `refs/tags/offline-assets-X.Y.Z` / client-fork maintainer | In the known owned pairing, this ancillary Git tag points to the matching source commit. It labels the assets release; it is not the `X.Y.Z` source selector or the asset bytes. GitHub permissions and applicable tag rulesets determine who can move or delete the ref; an immutable release associated with it also locks the tag while that release exists. DeskForge does not check its target against the source SHA. | Not used as a source selector; DeskForge handles the release record and source tag separately. |
| `offline-assets-X.Y.Z` GitHub release and assets / client-fork maintainer | Publish the release record under the matching tag label with `windows-x64-release.zip`, `usbmmidd_v2.zip`, `rustdesk_printer_driver_v4-1.4.zip`, and `printer_driver_adapter.zip`, each with provider SHA-256 digest metadata. The release record/assets are separate from the Git tag; repository permissions govern who can edit or delete them, and tag rulesets protect refs, not release assets. GitHub release immutability can lock the associated tag and assets after publication (see GitHub provider controls below). Project policy: keep published assets unchanged and publish a new version if they must change. | DeskForge validates and pins the release ID, tag label, asset IDs/names and provider digests; it checks digest-metadata shape, not asset bytes, at catalog time. The workflow verifies downloaded bytes. |
| Signed workflow tag, conventionally `workflow-vX.Y.Z` / workflow maintainer | Create a signed annotated tag pointing directly to the reviewed workflow commit; use a new name for each revision. Project policy: never overwrite or delete a published workflow tag. Applicable active tag rulesets, including inherited rulesets, provide GitHub-side protection; inherited rulesets are administered at their organization/enterprise source, not necessarily by the fork owner. GitHub permissions and applicable rulesets can constrain maintainers too. | Selects the workflow definition. DeskForge records the tag and peeled commit SHA separately, then dispatches by the approved tag name—not a branch or raw SHA. |
| Optional dependency-cache release / fork-owned cache workflow | When used, the fork's `vcpkg-dependency-bundles.yml` publishes a separate GitHub release under the exact workflow tag, with attested platform bundles tied to that workflow commit and the pinned vcpkg commit. Its temporary run artifacts request 7-day raw and 30-day attested-candidate retention in the pinned workflow. The publisher does not replace uploaded assets in a complete release. Repository permissions govern who can edit or delete the release/assets; tag rulesets do not protect release assets, while GitHub release immutability can lock its assets and tag after publication (see GitHub provider controls below). | Optional input to the tagged workflow, not a client version or offline-assets release, and not used by DeskForge's catalog. If absent or rejected, the pinned consumer falls back to a clean dependency build. |
| DeskForge workflow-approval record / administrator | An administrator selects a provider-listed workflow tag and confirms it in **GitHub Build**. DeskForge stores the selector, approval bit, provider-signature verification bit and resolved commit SHA. It checks tag protection but does not store a separate protection-status field. Changing the configured repository clears both bits and the SHA; this record creates no GitHub ref or release. | Required before catalog/build use. DeskForge re-resolves the tag and rejects a different SHA; approval is not GitHub-side tag protection. |
| GitHub Actions run and output artifact / GitHub Actions | Each dispatch creates a run with its own ID; the build record also pins the workflow/source identities and the run's artifact ID/name. The pinned `workflow-v1.3.10` Windows/Linux output artifacts request seven days. GitHub actors with sufficient repository permissions can delete runs or artifacts; retention is not a permanent release. | DeskForge follows the returned run ID, validates and downloads that artifact, then publishes a local copy. Deleting the DeskForge build record also removes its local artifact (filesystem cleanup can remain pending). GitHub artifacts are separate from release assets and are not digital signatures. |

Before upload, calculate each downloaded offline asset's SHA-256 digest and
compare it with the digest published for that asset by the trusted source
release. A destination provider digest identifies the uploaded bytes there; it
does not establish equivalence to the trusted source.

## GitHub provider controls

GitHub permissions determine which actors can move or delete refs or edit or delete
releases and release assets; the label "maintainer" does not guarantee those
rights. GitHub's [release API](https://docs.github.com/en/rest/releases/releases)
documents release edits and deletions for users with push access; the
[release-asset API](https://docs.github.com/en/rest/releases/assets) documents
separate asset operations and their write permissions. Applicable tag rulesets can
block ref changes even for maintainers. Inherited organization or enterprise
rulesets are administered at their source, not necessarily by the fork owner; an
upstream repository's tag rulesets are not inherited by its forks. See GitHub's
[organization ruleset documentation](https://docs.github.com/en/organizations/managing-organization-settings/creating-rulesets-for-repositories-in-your-organization)
and [enterprise ruleset documentation](https://docs.github.com/en/enterprise-cloud@latest/admin/enforcing-policies/enforcing-policies-for-your-enterprise/managing-policies-for-code-governance).
Tag rulesets protect refs, not release assets. These provider controls do not
replace DeskForge's verification and fail-closed checks below, the project policies
in the table, or the cache publisher's no-replacement behavior.

When GitHub release immutability is enabled, publishing a release locks its
associated tag and attached assets against changes or deletion while the release
exists. The release title, notes, and pre-release/latest settings remain editable.
Users with push access can still delete the release; this removes only that
release's own immutability lock, not applicable tag rulesets or stricter project
policy. If those controls allow it, the tag can then be deleted, but the tag name
cannot be reused. See GitHub's
[immutable-release documentation](https://docs.github.com/en/code-security/concepts/supply-chain-security/immutable-releases).

## Protect and import refs

Before publishing or importing a workflow tag, verify effective protection for
that exact tag across all applicable active tag rulesets, including inherited
rulesets. Update and deletion protection must together cover the exact tag name;
the two rules may come from different applicable rulesets. Every applicable
ruleset must have an empty `bypass_actors` list and
`current_user_can_bypass: "never"`. Missing or malformed protection metadata
fails closed. Check that no branch has the same short name as the signed tag.
DeskForge rechecks effective protection and the tag/branch collision during
approval and build preparation; a broad or previously configured ruleset does
not necessarily cover a new tag name.

When importing an existing signed workflow tag, fetch and push its original tag
object; do not recreate or re-sign it locally. Owned-fork example only; use the
appropriate source URL and destination remote for another fork, and only when
the tag is absent locally and at the destination:

```bash
tag=workflow-vX.Y.Z
git fetch https://github.com/bashrusakh/rustdesk.git "refs/tags/$tag:refs/tags/$tag"
git push origin "refs/tags/$tag"
```

Tags and GitHub releases are separate objects. Importing a tag does not copy
release assets; verify source/assets and the destination release independently.

## Review the exact workflow commit

Before signing a workflow tag, review the enabled Windows and Linux workflow
files (`rustqs-windows.yml` and `rustqs-linux.yml`) and every reusable workflow
they invoke at the exact commit SHA the tag will target. Verify the complete
build contract, including inputs, source and asset identity, payload/secret
handling, and output identity. Do not rely only on a filename glob or the
`# deskforge-workflow-identity-guard: v1` marker.

GitHub requires a workflow configured for manual dispatch to be present on the
repository's default branch. Keep each required platform workflow enabled there
so GitHub registers it as active. This is a dispatch-readiness prerequisite,
not a selector: DeskForge dispatches only by the explicitly approved workflow
tag, never by the default branch.

Separately, DeskForge checks that the signed tag resolves to the recorded commit
and reads the mapped workflow file from that exact SHA. It requires
`workflow_dispatch` and the identity marker in that tagged file, and checks that
GitHub reports the registered workflow as active. Approval readiness checks
the Windows workflow; build preparation also checks the selected platform
workflow. Default-branch readiness does not replace review of the exact tagged
commit, and a valid tagged file does not register a workflow missing from the
default branch. These checks do not replace review of the full workflow and
reusable-workflow contract.

These are three distinct results:

- **GitHub `Verified`** means GitHub reports the signed annotated tag as verified.
- **DeskForge approved** means the administrator selected the provider-listed
  tag and the current provider policy/readiness checks passed.
- **Windows/Linux build succeeded** means that platform's Actions run completed
  and produced an artifact that DeskForge validated.

One result does not imply either of the others. Validate both enabled platforms
and test their outputs before distribution.
