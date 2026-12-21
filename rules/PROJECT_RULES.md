# Project Rules

These rules are mandatory for all project development and documentation. They apply equally to maintainers, contributors, agents, and reviewers. Changes to these rules require explicit maintainer approval.

[Configuration Rules](CONFIGURATION_RULES.md) are additionally mandatory for configuration and settings interfaces. [UI Rules](UI_RULES.md) are additionally mandatory for all changes affecting user interfaces.

## Development

1. **Evidence first.** Base decisions on verified requirements, current source code, primary documentation, and test results. Distinguish facts from assumptions.
2. **Correctness by design.** Address the root cause at the appropriate architectural layer. Choose solutions that remain correct beyond the immediate case.
3. **Essential simplicity.** Prefer the simplest complete, maintainable solution. Every abstraction, dependency, component, and configuration option must serve a concrete purpose.
4. **Single responsibility and ownership.** Keep each concern at its authoritative layer. Reuse existing mechanisms and remove unnecessary duplication.
5. **Preserve contracts.** Maintain intended behavior, compatibility, security, and data integrity. Make intentional contract changes explicit.
6. **Verified results.** Validate changed behavior and affected contracts. Report material limitations and distinguish completed work from verified outcomes.

## Documentation

7. **Purpose and audience.** Every document serves a defined audience and purpose. Keep product overviews, operational guides, technical contracts, and contribution procedures separate.
8. **Current and accurate.** Describe supported behavior as it exists. Verify commands, configuration, defaults, examples, and technical claims against their authoritative sources.
9. **One source of truth.** Define each fact or contract in its authoritative location. Reference it elsewhere instead of duplicating detailed explanations.
10. **Clarity and relevance.** Use concise, direct language and logical structure. Retain information that helps readers understand, decide, or act. Explain material constraints and their consequences.
11. **Separate behavior from history.** Describe current functionality in documentation. Keep implementation history, superseded decisions, commit reports, and release changes in their appropriate records.
12. **Continuous consistency.** Update affected documentation with the corresponding change. Remove obsolete and redundant material while preserving meaningful contracts and operational guidance.

### Writing and reviewing Markdown

This standard covers the root README, component READMEs and all other project Markdown. Choose the patterns that fit the page. A short answer can stand alone.

#### Start with the reader’s question

| Document | What readers should find first |
| --- | --- |
| README | What this project or component does, who needs it and the shortest working path to a first result. Link to the full guides. |
| Guide | The outcome, prerequisites and how to choose a path. Put the common case first and separate alternatives where the steps diverge. |
| Reference or contract | Scope and a way to find the relevant term, setting or rule. Keep defaults, constraints, exceptions and examples beside the item they qualify. |
| Troubleshooting | The observable symptom, a check that distinguishes likely causes, the corrective action and how to confirm recovery. |
| Design note | The problem, the decision and its consequences. Follow with the trade-offs. |
| Change record | What changed, who is affected and any action they need to take. |

#### Make the page easy to scan

- Give each section one job. Use headings that name the task or subject, short paragraphs for explanations and bullets for independent points.
- On long pages, group jump links by reader goal. Use compact tables for choices or lookups.
- Move rare cases and background below the main path, behind a link or into expandable details where supported.
- Number dependent steps. Put warnings before the risky action. Keep required decisions, safety limits and recovery prerequisites visible.
- Put copyable commands and configuration in language-tagged fences. State where to run them, mark placeholders and separate expected output from input. Give an observable success check.

For example, separate a fresh HTTPS installation from enabling HTTPS on an existing instance. “Container healthy, admin page unreachable” should lead to a check of the published ports and public URL.

#### Review the rendered change

- Scan the opening and headings. Can you find the right task or rule without reading unrelated sections?
- Follow the changed path. Check that the reader can identify its limits, exceptions and expected result.
- Verify links, tables, nested lists and code blocks. Keep published anchors working when moving or renaming sections.
