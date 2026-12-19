# Releasing the gate

A release is a GitHub Release on `bogusyogi/rustright`: five native archives, an installer for each OS, and a signed manifest. `right-release.config.mjs` (`VERSION`) names the version. The tag is `v<VERSION>`.

## Local release (the default)

Signing credentials live on the Mac and the Dell, so the release runs from the Mac:

1. Bump `VERSION` in `right-release.config.mjs` and `version` in `qualification-gate/src/cli.go`. Merge to `main`.
2. On `main`, at `origin/main`, with a clean tree, build the commit: `gate build . --commit <sha> --workspace qualification-gate-src`. The release refuses to run without that stored pass.
3. Run `node tools/release-local.mjs`. Add `--no-upload` for a dry run that does everything but create the release.

The driver does, in order:

| Step | Where | What |
| --- | --- | --- |
| Build | Mac | `go build` of the five natives (`-trimpath -buildvcs=false -X main.commit=<sha>`, `CGO_ENABLED=0`) from a clean worktree of the commit |
| Sign and notarize | Mac | `sign-macos.mjs` (Developer ID `6KLGD3LLKF`, hardened runtime), then `notarize-macos.mjs --no-staple` with the `apple-dev-notary` keychain profile |
| Sign and finalize | Dell, over `ssh win` | `tools/release-dell.ps1`: `sign-windows.mjs` on `gate.exe` (Microsoft Artifact Signing), then `direct-release finalize`. Fresh temp folder, removed after |
| Manifest signature | Mac | `release-manifest.sig`, ECDSA P-256, with `signReleaseManifestPosix`, verified against the key pinned in the config |
| Check | Mac | every asset against `checksums.json`; every archive present |
| Upload | Mac | `gh release create v<VERSION> --target <sha>` with everything except the two bootstrap publication plans |

All signing goes through `@rightkit/release`; the scripts call no signing tool directly. Nothing persists: the Mac and Dell temp folders are removed even on failure.

### What it needs

- **Mac:** `@rightkit/release` at `/Volumes/D/claude/rightkit/packages/release` (override with `RIGHTKIT_RELEASE_DIR`), the Developer ID identity and the `apple-dev-notary` profile in the login keychain, and `gh` logged in.
- **Dell:** ssh as `win` (override with `RUSTRIGHT_DELL_HOST`), `D:\Claude\rustright` and `D:\Claude\rightkit` checked out, Microsoft Artifact Signing configured for `sign-windows.mjs`.
- **Manifest key:** the Keychain item `rustright-posix-manifest-p256`, account `rustright-posix-ecdsa-v1`, holding the PEM as one line of base64; fallback `~/Library/RustRight/keys/rustright-posix-manifest-p256.pem` (mode 600 in a mode 700 folder). Its public half must equal `POSIX_MANIFEST_SIGNER_PUB` in the config. Never keep a copy under `scratch`.

## Cloud release

`.github/workflows/release.yml` ("RustRight Direct Release", `workflow_dispatch`, input `release_tag`) runs the same steps in CI. It needs the Apple and Azure signing secrets in the repository settings, which are not set; until they are, it fails at the macOS signing step. Use the local release.

## After release: install and record the home

- **Mac:** `curl -fsSL https://github.com/bogusyogi/rustright/releases/latest/download/install.sh | sh`. For each profile, `~/Library/RustRight/bin/gate version --install-bin --to /Users/adrdsouza/ClaudeProfiles/<name>/Library/RustRight/bin/gate`.
- **Dell** (interactive session): `irm https://github.com/bogusyogi/rustright/releases/latest/download/install.ps1 | iex`.
- Verify each: `codesign --verify --strict` on the Mac, `Get-AuthenticodeSignature` on the Dell, then `gate version`.
- Record the gate home: `gate doctor --set-home /Volumes/D/RustRight/home` (Mac and each profile), `gate doctor --set-home D:\RustRightGate\home` (Dell). `gate doctor` prints where the home came from.
