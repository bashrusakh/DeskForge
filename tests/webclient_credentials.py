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
        # The Flutter engine handles DOM focus as a semantic focus action
        # (A.xt.PF / A.apw). A pointer click can also move Flutter's focus
        # during the next frame. Try semantic focus, then pointer activation
        # if the engine does not keep it. Use only the original time budget.
        while time.monotonic() < deadline:
            attempts += 1
            try:
                state = settled_state()
                if state["accepted"]:
                    return
                if not state["focused"]:
                    if attempts % 2:
                        field.focus(timeout=min(remaining(), 500))
                    else:
                        field.click(timeout=min(remaining(), 500))
                    state = settled_state()
                if not state["focused"]:
                    continue
                # fill replaces partial input, and is restricted to this
                # editor. The actual login POST still checks the exact value.
                field.fill(value, timeout=min(remaining(), 500))
                settle_deadline = min(deadline, time.monotonic() + 0.4)
                while time.monotonic() < settle_deadline:
                    state = settled_state()
                    if state["accepted"]:
                        # Require the value to survive another frame pair.
                        state = settled_state()
                        if state["accepted"]:
                            return
                    if not state["focused"]:
                        break
                    page.wait_for_timeout(50)
            except PlaywrightTimeout:
                # Resolve a detached/replaced editor on the next attempt.
                continue
    except PlaywrightError:
        # Playwright action diagnostics can contain the supplied value.
        raise AssertionError(f"{label}: semantic editor interaction failed (values withheld)") from None
    raise AssertionError(
        f"{label}: labeled editor did not reflect the complete input "
        f"(attempts={attempts}, focused={state['focused']}, empty={state['empty']})"
    )
