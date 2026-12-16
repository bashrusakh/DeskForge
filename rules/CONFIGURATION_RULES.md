# Configuration Rules

These rules supplement [PROJECT_RULES.md](PROJECT_RULES.md) and are mandatory for the design, evolution, operation, and presentation of project configuration and settings interfaces. They apply equally to maintainers, contributors, agents, and reviewers. Changes to these rules require explicit maintainer approval. [UI Rules](UI_RULES.md) additionally govern visual presentation and interaction for settings interfaces.

## Architecture

1. **Purpose and necessity.** Introduce settings for concrete product or operational needs. Prefer sensible defaults to unnecessary configuration.
2. **Scope and ownership.** Assign every setting a defined scope and one authoritative owner. Distinguish deployment configuration, product settings, runtime policies, integration configuration, user preferences, and derived state. Reuse existing mechanisms; avoid parallel owners and editable representations of the same concern.
3. **Stable identity and semantics.** Give each setting a stable canonical identifier, defined meaning, type, allowed values, and units where applicable. Follow the owning mechanism's naming conventions. Environment, file, API, database, and UI representations of the same setting must agree. Presentation changes must not change stored identity.
4. **Deterministic precedence.** Define the resolution order for each configuration scope. Within deployment constraints, product settings resolve explicit persisted overrides, environment, configuration files, and application defaults, in descending priority. Enforced constraints take precedence over editable values; ordinary deployment fallbacks do not constitute locks. Other owners may define their own documented precedence. Distinguish absence from explicit false, zero, and valid empty values. Reset restores inheritance rather than persisting the current fallback.
5. **Consistent defaults.** Keep defaults and fallback semantics consistent across supported deployments. Document deliberate differences between deployment profiles. Treat default changes as product behavior changes and assess their compatibility and security impact.

## Lifecycle and security

6. **Validation and integrity.** Validate settings and affected configuration dependencies at the authoritative boundary. Reject invalid changes before persistence and preserve the previous valid state on failure. Provide a usable path for changing dependent settings. Handle invalid explicit values without silently substituting defaults.
7. **Application and durability.** Define when changes become effective and which components are affected. Distinguish saved, desired, and active state where they differ. Apply changes through the owning mechanism, preserve durable settings across restarts, and minimize disruption. Confirm effective state before reporting successful application.
8. **Compatible evolution.** Preserve administrator intent when adding, changing, renaming, or removing settings. Handle persisted values, legacy names, migrations, supported upgrade and rollback paths, and changed defaults deliberately. Retire obsolete representations without silently losing configuration. Installer and upgrade defaults must not overwrite existing explicit choices.
9. **Security and recovery.** Enforce authorization and deployment restrictions at the authoritative boundary. Audit privileged changes without exposing secrets. Protect confidential values throughout storage, transport, diagnostics, and presentation. Preserve a recovery path independent of settings that can prevent startup or administrative access.

## Configuration interface

10. **Consistent interaction.** Reuse established controls, terminology, and save, apply, and reset semantics appropriate to the owning mechanism. Provide one primary editing location per setting. Other views should display its state or link to its authoritative editor.
11. **Hierarchy and discoverability.** Organize settings by administrator tasks rather than internal implementation. Prioritize common actions and reveal advanced or dependent options where relevant. Preserve accessibility and localization.
12. **State transparency.** Present effective values, sources, inheritance, restrictions, pending changes, and application consequences where relevant, without exposing confidential values. Explain unavailable controls and failures. The interface must reflect authoritative state rather than independently resolve configuration.

## Contract and verification

13. **Contract consistency.** Keep affected consumers, configuration definitions, APIs, UI, translations, deployment templates, and documentation aligned. Maintain one authoritative definition of each contract.
14. **Verification and exceptions.** Verify affected defaults, precedence, validation, persistence, reset, application, security, and compatibility. Prefer invariant-based checks over fixed setting counts. Document and justify material exceptions to these rules; verify their behavior and obtain maintainer approval before introducing them.
