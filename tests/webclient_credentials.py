"""Interact with Flutter's labeled semantic editors, not global keyboard focus."""
import time

from playwright.sync_api import Error as PlaywrightError, TimeoutError as PlaywrightTimeout


def credential_field(page, label):
    # The shipped engine creates actual input/textarea elements with this
    # marker and copies the semantic label to aria-label (A.aCy / A.xt).
    return page.locator(
        f'[data-semantics-role="text-field"][aria-label^="{label}"]'
    )


def enter_credential(page, label, value):
    field = credential_field(page, label)
    expected = {"value": value, "password": label == "Password"}
    state = {"accepted": False, "focused": False, "empty": True}
    attempts = 0

    def remaining():
        return max(1, int((deadline - time.monotonic()) * 1000))

    def settled_state():
        # Flutter may replace/blur the semantic editor during a frame. Resolve
        # the locator again after the frame, rather than holding a DOM handle.
        field.evaluate("""() => new Promise(resolve =>
            requestAnimationFrame(() => requestAnimationFrame(resolve)))""",
            timeout=remaining())
        return field.evaluate("""(el, args) => ({
            accepted: el.value === args.value ||
                (args.password && el.value === '\u2022'.repeat(args.value.length)),
            focused: el.matches(':focus'), empty: el.value === ''
        })""", expected, timeout=remaining())

    try:
        field.wait_for(state="visible")
        deadline = time.monotonic() + 5
        # Retry only editor interaction, never the authentication request.
        # fill replaces the value, so a partially entered credential cannot
        # be appended to. The original five-second input budget is retained.
        for attempts in range(1, 4):
            if time.monotonic() >= deadline:
                break
            try:
                state = settled_state()
                if state["accepted"]:
                    return
                if not state["focused"]:
                    field.click(timeout=remaining())
                    state = settled_state()
                if not state["focused"]:
                    continue
                field.fill(value, timeout=remaining())
                # Wait for the editing state to survive Flutter's next frames.
                while time.monotonic() < deadline:
                    state = settled_state()
                    if state["accepted"]:
                        return
                    if not state["focused"]:
                        break
                    page.wait_for_timeout(50)
            except PlaywrightTimeout:
                # A detached/replaced editor can consume the action budget.
                # Never repeat a login or extend the deadline.
                continue
    except PlaywrightError:
        # Playwright action diagnostics can contain the supplied value.
        raise AssertionError(f"{label}: semantic editor interaction failed (values withheld)") from None
    raise AssertionError(
        f"{label}: labeled editor did not reflect the complete input "
        f"(attempts={attempts}, focused={state['focused']}, empty={state['empty']})"
    )
