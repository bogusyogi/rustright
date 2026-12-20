# RustRight agent rules

Read [desktop build & release decisions](DESKTOP-RELEASE-DECISIONS.md) before changes to Gate, acceptance, storage, cache reuse or release integration. Apply these rules even when Orthic is absent. Read [RELEASING.md](RELEASING.md) for releases of Gate itself.

Use Go Gate for Rust & Go builds, locks, fetches and tests. Never run raw cargo or go test. Preserve other worktrees and frozen qualification suites. Keep credentials out of source, output & logs.
