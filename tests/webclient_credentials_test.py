"""Deterministic Chromium regressions for semantic editors before login."""
import os
import unittest
from contextlib import contextmanager

from playwright.sync_api import sync_playwright

from webclient_credentials import enter_credential


@contextmanager
def browser_page():
    with sync_playwright() as playwright:
        executable = os.environ.get("CHROMIUM_EXECUTABLE_PATH")
        channel = None if executable else os.environ.get("DESKFORGE_TEST_BROWSER_CHANNEL")
        with playwright.chromium.launch(executable_path=executable, channel=channel) as browser:
            yield browser.new_page()


class CredentialEditorTest(unittest.TestCase):
    def test_refocus_after_editor_replacement(self):
        with browser_page() as page:
            page.set_content('''
                <input data-semantics-role="text-field" aria-label="Password">
                <input id="decoy">
                <script>
                  window.edits = 0;
                  document.addEventListener('input', event => {
                    if (event.target.id === 'decoy') return;
                    if (++window.edits !== 1) return;
                    const old = event.target;
                    requestAnimationFrame(() => {
                      const replacement = old.cloneNode(false);
                      replacement.value = '';
                      old.replaceWith(replacement);
                      document.querySelector('#decoy').focus();
                    });
                  });
                </script>''')
            enter_credential(page, "Password", "fixture-only-password")
            self.assertEqual(page.locator('[aria-label="Password"]').input_value(),
                             "fixture-only-password")
            self.assertEqual(page.locator('#decoy').input_value(), "")
            self.assertEqual(page.evaluate('window.edits'), 2)

    def test_value_reset_without_focus_loss(self):
        with browser_page() as page:
            page.set_content('''
                <input data-semantics-role="text-field" aria-label="Password">
                <script>
                  const field = document.querySelector('[aria-label="Password"]');
                  window.edits = 0;
                  field.addEventListener('input', () => {
                    if (++window.edits === 1) requestAnimationFrame(() => field.value = '');
                  });
                </script>''')
            enter_credential(page, "Password", "fixture-only-password")
            self.assertEqual(page.locator('[aria-label="Password"]').input_value(),
                             "fixture-only-password")
            self.assertEqual(page.evaluate('window.edits'), 2)

    def test_pointer_activation_loses_focus(self):
        with browser_page() as page:
            page.set_content('''
                <input data-semantics-role="text-field" aria-label="Password">
                <input id="decoy">
                <script>
                  const field = document.querySelector('[aria-label="Password"]');
                  const decoy = document.querySelector('#decoy');
                  window.focuses = 0;
                  field.addEventListener('focus', () => {
                    if (++window.focuses === 1) requestAnimationFrame(() => decoy.focus());
                  });
                  field.addEventListener('click', () => requestAnimationFrame(() => decoy.focus()));
                </script>''')
            enter_credential(page, "Password", "fixture-only-password")
            self.assertEqual(page.locator('[aria-label="Password"]').input_value(),
                             "fixture-only-password")
            self.assertEqual(page.locator('#decoy').input_value(), "")
            self.assertGreaterEqual(page.evaluate('window.focuses'), 3)

    def test_pointer_activation_when_focus_alone_is_not_enough(self):
        with browser_page() as page:
            page.set_content('''
                <input data-semantics-role="text-field" aria-label="Password">
                <input id="decoy">
                <script>
                  const field = document.querySelector('[aria-label="Password"]');
                  const decoy = document.querySelector('#decoy');
                  window.clicked = false;
                  field.addEventListener('focus', () => requestAnimationFrame(() => {
                    if (!window.clicked) decoy.focus();
                  }));
                  field.addEventListener('click', () => window.clicked = true);
                </script>''')
            enter_credential(page, "Password", "fixture-only-password")
            self.assertEqual(page.locator('[aria-label="Password"]').input_value(),
                             "fixture-only-password")
            self.assertEqual(page.locator('#decoy').input_value(), "")
            self.assertTrue(page.evaluate('window.clicked'))


if __name__ == "__main__":
    unittest.main()
