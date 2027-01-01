# RustRight agent rules

Owner-authorized local iteration (2 January 2027) may build the committed
Gate with tools/build-local.py and a distinct development version. Verify
the source stamp, sign on each host, verify publisher and digest, drain
Gate, then use version --install-bin and check default selection. Keep the
published installation separate. Real app builds qualify this iteration.
Hosted qualification still governs public releases. No local Gate test suite.

Read [desktop build & release decisions](DESKTOP-RELEASE-DECISIONS.md) before changes to Gate, acceptance, storage, cache reuse or release integration. Apply these rules even when Orthic is absent. Read [RELEASING.md](RELEASING.md) for releases of Gate itself.

For public release Gate is CI-only. Outside authorized iteration use compile-free preflight,
`gate remote` & evidence verification. Outside that exception never build, test, benchmark or replay
Gate locally. Linux builds all targets. GitHub-hosted Linux, macOS & Windows
test with fixtures. Signing uses the attested CI products.

Outside that exception install Gate only from its published GitHub release, on every machine; never from the workspace or a local build (Adrian, 25 December 2026).

Use Go Gate for Rust & Go builds, locks, fetches and tests. Never run raw cargo or go test. Preserve other worktrees and frozen qualification suites. Keep credentials out of source, output & logs.
