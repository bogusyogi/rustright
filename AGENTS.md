# RustRight agent rules

Read [desktop build & release decisions](DESKTOP-RELEASE-DECISIONS.md) before changes to Gate, acceptance, storage, cache reuse or release integration. Apply these rules even when Orthic is absent. Read [RELEASING.md](RELEASING.md) for releases of Gate itself.

Gate itself is CI-only (31 December 2026). Locally use compile-free preflight,
`gate remote` & evidence verification. Never build, test, benchmark or replay
Gate locally. Linux builds all targets. GitHub-hosted Linux, macOS & Windows
test with fixtures. Signing uses the attested CI products.

Install Gate only from its published GitHub release, on every machine; never from the workspace or a local build (Adrian, 25 December 2026).

Use Go Gate for Rust & Go builds, locks, fetches and tests. Never run raw cargo or go test. Preserve other worktrees and frozen qualification suites. Keep credentials out of source, output & logs.
