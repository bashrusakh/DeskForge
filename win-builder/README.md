# win-builder — frozen historical material

This standalone SMB-queue builder is **not in use**, a supported fallback, or part
of the API build path. The active client-build path is owned-fork GitHub Actions;
see [PLAN.md §2](../PLAN.md#2-architecture) and
[`docs/FORKS-AND-PINS.md`](../docs/FORKS-AND-PINS.md). Its scripts are retained
as historical material and are not verified on a Windows host.

The historical scripts remain:

- `setup.ps1` installs the Windows build toolchain.
- `agent.ps1` polls the SMB queue, applies client configuration, and runs the build.

The old flow used an API-written job, an SMB share, and a separate Windows host.
Known gaps include missing `RustDeskTempTopMostWindow` build support, shortened
branding edits, and unverified Rust install paths and vcpkg overlay ports. Do not
use these notes as setup instructions or a security endorsement. For archive
recovery only, the [full historical README at the immutable baseline](https://github.com/bashrusakh/DeskForge/blob/8b7e4cdc91e5478dd1a513c5cb876b85cbf5b51e/win-builder/README.md)
retains the old setup and security notes; it is not current guidance.
