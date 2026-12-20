# UI Component Rules

These rules supplement [UI Rules](UI_RULES.md) and define the mandatory component standard for DeskForge Admin UI. They apply to maintainers, contributors, agents and reviewers. The remote-control web client retains its own surface-specific design system. Changes to these rules require explicit maintainer approval.

## Foundations

1. **UIC-01 — Component ownership.** Use Vue and Element Plus controls directly where sufficient; reuse the shared primitives in `admin-ui/src/components/ui/` for recurring composite interactions. Keep theme and geometry tokens in `admin-ui/src/styles/style.scss`. Do not introduce a second component library, per-page versions of shared controls or wrappers without a concrete reusable behavior.
2. **UIC-02 — Geometry.** Use the following nominal CSS-pixel sizes. Align adjacent buttons and fields in the same context. Controls may grow for localized text, zoom and accessibility; do not clip content to enforce nominal sizes.

| Token / role | Value | Usage |
| --- | ---: | --- |
| Compact control | 24 px | Dense table actions, compact secondary controls |
| Default control | 32 px | Forms, settings, toolbars and dialogs |
| Large control | 40 px | Authentication or deliberately prominent/touch-friendly controls |
| Standard icon | 16 px | Action and contextual help icons |
| Table row | 44 px | Default operational table density; grow for wrapped content |
| Control radius | 10 px | Buttons, field shells and equivalent controls |
| Spacing scale | 4 / 8 / 12 / 16 / 24 px | Intra-control, action groups, form and section spacing |

Use Element Plus small/default/large size variants and shared tokens instead of ad hoc dimensions. Intrinsic indicator geometry (switch track, checkbox, radio, spinner) follows its component; its interactive target must still satisfy accessibility. Use at least 24 × 24 CSS px for ordinary independent targets or meet a documented WCAG 2.5.8 exception. Use larger targets where touch or context warrants them. **Page width.** Admin UI views fill the `el-main` workspace; the shared layout owns the page width. Do not add per-view `max-width` caps. When a bounded width is genuinely needed, define it as a token in `admin-ui/src/styles/style.scss` and apply it in the layout so every view shares it.

## Component patterns

3. **UIC-03 — Buttons and action groups.** Use a primary button for the main committing action, neutral default buttons for Refresh/Check/Cancel and secondary actions, text/link actions for dense contextual actions, and danger variants for destructive operations according to UI-13. Use short localized labels; icon-only controls need accessible names and contextual tooltips. Align groups with consistent gaps rather than accumulated per-button margins. Use the same control size within a group except deliberate inline actions.
4. **UIC-04 — Fields and choices.** Align inputs, selects, numeric and date controls and adjacent actions to the context size. Keep visible labels, units, validation and required instructions; bound widths by content and task. Use multiline fields for multiline content. Use switches for binary settings, checkboxes for independent selections, radio groups for mutually exclusive choices and selects for longer option lists. Keep an existing explicit save/apply workflow; never turn staged configuration into immediate writes to simplify presentation. Show enabled/disabled or unknown state without relying solely on color.
5. **UIC-05 — Contextual help.** For short secondary help and routine provenance, use a shared information-icon control (16 px icon, accessible target) beside the label or heading. Open a non-interactive tooltip on hover and keyboard focus; make it accessible on touch, dismissible with Escape, hoverable and persistent while needed. Use a popover or disclosure for long or interactive content. Do not combine a redundant native title with a managed tooltip or hide decision-critical warnings, restrictions, active/desired differences, pending state or required instructions.
6. **UIC-06 — Stable asynchronous controls.** Refresh, Check, Save and similar operations keep the same label, bounds and alignment while busy; reserve space for an indicator or replace an existing icon in place. Prevent duplicate execution at the handler and UI boundaries. Keep previously loaded data and controls mounted during refresh where valid; disable unsafe edits and distinguish stale, unknown and failed data. Provide scoped status or a single appropriate notification, never both redundantly. Avoid transient overlays, validation bubbles and focus jumps. Preserve keyboard focus and visible focus indication without stealing focus from another task. Use the existing shared mechanisms before introducing new ones.
7. **UIC-07 — Lists and feedback.** Use DataTable, FilterBar, ActionsToolbar and RowActions for the applicable tasks; align their controls to the density above, preserve selection and column preferences, and keep overflow accessible. Use semantic status tags for state, alerts for actionable issues, and established empty/loading components for initial load. Do not use disabled-looking controls as status indicators.
8. **UIC-08 — Dialogs and navigation.** Use AppDialog/AppDrawer for the applicable workflows and the existing shared page/section primitives. Keep consistent action placement, primary/cancel semantics, keyboard focus containment and restoration; preserve existing authorization and confirmation contracts. Use native buttons for actions and links for navigation. Maintain light, dark and automatic theme support using semantic tokens.
10. **UIC-10 — Measures and settings primitives.** For new and changed surfaces, define and use shared measure tokens in `admin-ui/src/styles/style.scss` (for example `--measure-form-control`, `--measure-form`, `--measure-toolbar-content`) instead of adding per-view caps. Reuse the primitives in `admin-ui/src/components/ui/`; when a settings list needs a row pattern, extend that set rather than starting a parallel one, and migrate an existing view to it only when that view is already being changed for another reason (UI-15). Existing per-view caps remain valid until their surface is changed or a maintainer deliberately replaces them (UI-15).
11. **UIC-11 — Control sizing catalog.** Size a control by its content and task, not by its container: switches and checkboxes keep their intrinsic size; short enumerations, dates and numbers stay as narrow as their longest real value; text, URL and path fields use the bounded field measure (the existing 520 px cap remains the reference until a maintainer changes it, UIC-10); multiline editors fill the form measure. Controls may still grow for localized text, zoom and accessibility (UIC-02). This rule governs new and changed surfaces; UI-15 governs whether an existing surface must be reworked.

## Verification

9. **UIC-09 — Acceptance.** Apply UI-14 and verify the actual rendered component in context, including pointer, keyboard, touch where relevant, pending/disabled/error and long localized text. Compare base/head screenshots and use recordings or frame/geometry assertions for transient artifacts and asynchronous layout. Check normal and compact target sizes, contrast, focus, tooltip dismissal and hover persistence. Review shared-component consumers rather than declaring compliance from a build or static check alone. Document material exceptions under UI-15.

## References

The local component contract is normative for DeskForge; upstream design systems provide implementation and interaction guidance, not a requirement to copy their visual identity or dimensions.

- [Element Plus — Button](https://element-plus.org/en-US/component/button.html) and [Tooltip](https://element-plus.org/en-US/component/tooltip.html)
- [GitHub Primer — Components](https://primer.style/product/components/)
- [GitLab Pajamas — Components](https://design.gitlab.com/components/)
- [WCAG 2.2](https://www.w3.org/TR/WCAG22/), especially 1.4.3, 1.4.11, 1.4.13, 2.1.1, 2.4.7, 2.4.11, 2.5.8 and 4.1.3.
