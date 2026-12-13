# Bundled Web Client MFA adapter

The checked-in Flutter 1.1.10-1 bundle is not currently reproducible from available Dart sources. DeskForge owns a narrow explicit integration: the password-login async state machine `aEj` waits for `window.deskforgeCompleteLogin` (Dart's existing Promise bridge `A.h8`) before calling its existing `aRo` session parser. The adapter returns an error or the final access-token response, never the challenge or intermediate user object. It uses the same API base and native `email_code`/ `tfaCode`/ `secret` protocol as the server. No fetch/XHR monkeypatch or server exemption. No challenge or factor storage.

`auth.js` is an unbundled, directly served classic script loaded by index.html before Flutter. Keep its explicit hook and versioned cache references in sync if replacing the bundle. The existing bundle has a password login endpoint; no OIDC request or login UI was identified in this bundle, so this patch does not add OIDC to the legacy client. Admin UI and native OIDC are separate existing paths.

The JS bridge's credential-bearing debug logs are removed in both JS source and checked-in Vite artifact. The corresponding bundle edit is intentionally restricted to those three log calls; the rest of the generated bundle is unchanged. Future Vite builds inherit the source changes.

Regression: `node --test tests/webclient-mfa.test.mjs`. Real browser validation (normal login, TOTP/recovery, cancellation/retry, reload, guest sharing, WSS) and final CI are required before merge. See #149 for modernization and reproducible-build investigation.
