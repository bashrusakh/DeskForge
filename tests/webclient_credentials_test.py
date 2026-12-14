"""Deterministic Chromium regression for editor replacement before login."""
import os
import unittest

from playwright.sync_api import sync_playwright

from webclient_credentials import enter_credential


class CredentialEditorTest(unittest.TestCase):
    def test_refocus_after_editor_replacement(self):
        with sync_playwright() as playwright:
            executable = os.environ.get("CHROMIUM_EXECUTABLE_PATH")
            channel = None if executable else os.environ.get("DESKFORGE_TEST_BROWSER_CHANNEL")
            with playwright.chromium.launch(executable_path=executable, channel=channel) as browser:
                page = browser.new_page()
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


if __name__ == "__main__":
    unittest.main()
