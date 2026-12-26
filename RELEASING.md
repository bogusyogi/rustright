# Releasing the gate

A release is a GitHub Release on `bogusyogi/rustright`: five native archives, an installer for each OS, and a signed manifest. `right-release.config.mjs` (`VERSION`) names the version. The tag is `v<VERSION>`.

## Local release (the default)

Signing credentials live on the Mac and the Dell, so the release runs from the Mac:

1. Bump `VERSION` in `right-release.config.mjs` and `version` in `qualification-gate/src/cli.go`. Merge to `main`.
2. In the main folder, `/Volumes/D/claude/rustright`, on `main` at `origin/main` with a clean tree, build the commit through Gate, packages included: `gate build . --commit <sha> --workspace qualification-gate-src --to package`. Build the same commit on the Dell too (`gate build` there, `--to build`). The release refuses to run without both stored answers. Never build in a worktree or a copy under `/Volumes/D/scratch` (OD-21).
3. Run `node tools/release-local.mjs` from that folder. It refuses any other checkout and names every difference: a branch other than `main`, a HEAD other than `origin/main`, a dirty tree (with its first paths), a linked worktree, or a folder under `/Volumes/D/scratch`. Add `--no-upload` for a dry run that does everything but create the release.

The driver does, in order:

| Step | Where | What |
| --- | --- | --- |
| Take | Mac | the five natives from Gate's store: `gate stored --to package --json` (Gate's `package` step of `qualification-gate-src` in `.gate.toml`: `GOOS`/`GOARCH` per target, `-X main.commit=$GATE_COMMIT`, `CGO_ENABLED=0`). Each file is checked against its sum; the driver compiles nothing |
| Check Windows | Mac and Dell | the packaged `gate.exe` digest equals the digest of the `gate.exe` the Dell's Gate built for this commit (`gate stored --to build --json` on the Dell) |

**When the two `gate.exe` files differ.** Go writes its build settings into the program (`go version -m`: `CGO_ENABLED`, `-trimpath`, `-buildvcs`, `-ldflags`, `GOAMD64`, the toolchain). The release then stops and names the lines that differ. Fix it in `.gate.toml`: the Dell's `build` command for `windows` and the Mac's `package` command for `windows-x86_64` must set the same `CGO_ENABLED`, `GOFLAGS` and flags. `.github/scripts/gate_build_settings_test.py` fails when they do not match. Then run `gate build` for the commit on both machines again: nothing is signed or published from the old pair.
| Check RightKit | Mac | `packages/release/package.json` of the RightKit checkout is the version `right-release.config.mjs` pins (`rightkitRelease`) |
| Sign and notarize | Mac | `sign-macos.mjs` (Developer ID `6KLGD3LLKF`, hardened runtime), then `notarize-macos.mjs --no-staple` with the `apple-dev-notary` keychain profile |
| Sign and finalize | Dell, over `ssh win` | `tools/release-dell.ps1`: `sign-windows.mjs` on `gate.exe` (Microsoft Artifact Signing), then `direct-release finalize`. Fresh temp folder, removed after |
| Manifest signature | Mac | `release-manifest.sig`, ECDSA P-256, with `signReleaseManifestPosix`, verified against the key pinned in the config |
| Check | Mac | every asset against `checksums.json`; every archive present |
| Upload | Mac | `gh release create v<VERSION> --target <sha> --draft` with everything except the two bootstrap publication plans; then, once GitHub's digests equal this run's files, `gh release edit --draft=false` publishes it and creates the tag |

All signing goes through `@rightkit/release`; the scripts call no signing tool directly. Nothing persists: the Mac and Dell temp folders are removed even on failure.

**A second try of the same commit.** A signature carries a time, so a rebuilt file always differs from the first try's. The release is a draft until its last step, and a draft is not public:

- A stop before the upload leaves no release: the next run starts over.
- A stop during the upload or before the publish leaves a draft (`isDraft`) of this commit: the next run deletes its files, uploads this run's, and publishes it.
- A stop after the publish leaves a public release. The next run refuses when its files differ (`resumeProblems`, tools/release-resume.mjs) and changes nothing public. The release is complete; if it must be remade, Adrian deletes it on GitHub and the run goes again.
- A draft of another commit is refused, and so is a tag on origin that names another commit.

### What it needs

- **Mac:** `@rightkit/release` at `/Volumes/D/claude/rightkit/packages/release` (override with `RIGHTKIT_RELEASE_DIR`), the Developer ID identity and the `apple-dev-notary` profile in the login keychain, and `gh` logged in.
- **Dell:** ssh as `win` (override with `RUSTRIGHT_DELL_HOST`), `D:\Claude\rustright` and `D:\Claude\rightkit` checked out, Microsoft Artifact Signing configured for `sign-windows.mjs`. The driver brings `D:\Claude\rightkit` to the Mac's RightKit commit before signing. Signing never needs `az login`; see below. The driver brings `D:\Claude\rightkit` to the Mac's RightKit commit before signing. Signing never needs `az login`: a `SIGN_WINDOWS_TOKEN_UNAVAILABLE` over SSH means an old signer ran (see `docs/rules/release-signing.md` in the workspace, "Never ask Adrian to az login").
- **Manifest key:** the Keychain item `rustright-posix-manifest-p256`, account `rustright-posix-ecdsa-v1`, holding the PEM as one line of base64; fallback `~/Library/RustRight/keys/rustright-posix-manifest-p256.pem` (mode 600 in a mode 700 folder). Its public half must equal `POSIX_MANIFEST_SIGNER_PUB` in the config. Never keep a copy under `scratch`.

## Windows signing never needs `az login`

Adrian's Azure sign-in on the Dell has been genuinely missing once (2026-12-12, `C:\Users\adrds\.azure` recreated empty, cause unknown). He was asked to sign in on four other days (2026-10-30, 11-09, 12-18, 12-19); each time the sign-in was fine and the signer ran where it cannot read it. The signer's fallback message and az's own hint both print `az login`: that text is not a diagnosis. Find the cause and fix it; never ask Adrian.

| What you see | Cause | Fix (no login) |
| --- | --- | --- |
| Over `ssh win`: code `-2147023888` / `0x80070520`, "a token that does not exist", or "no desktop logon session" | An SSH logon has no desktop session; az's token is readable only in Adrian's desktop logon (as #55 is for pnpm) | Sign with `@rightkit/release` 0.6.109 or later, which runs az and signtool in the desktop session over SSH. An old `D:\Claude\rightkit` on the Dell was the 2026-12-19 failure; `tools/release-dell.ps1` now brings it to the Mac's RightKit commit first |
| `AccountNotFound`, "Can't find token from MSAL cache", in an agent session on the Dell | A Claude profile redirects `USERPROFILE`/`APPDATA`/`LOCALAPPDATA` under `ClaudeProfiles\…` | Run the signer with the real profile folders (`USERPROFILE=C:\Users\adrds`, `APPDATA`, `LOCALAPPDATA`, `AZURE_CONFIG_DIR=C:\Users\adrds\.azure`) |
| Token has under 10 minutes left | az refreshes only in its last ~5 minutes | Fixed in 0.6.84: the signer waits for the refresh |
| `az` is not recognized | az is not on that shell's `PATH` | `%LOCALAPPDATA%\AzureCLI\bin\az.cmd`; the signer adds it |
| All of the above ruled out **and** `C:\Users\adrds\.azure` has no token (check file times, never contents) | The sign-in is really gone | Only then ask Adrian, once, with that evidence |

## Cloud release

`.github/workflows/release.yml` ("RustRight Direct Release", `workflow_dispatch`) runs the same steps in CI as a rehearsal: it builds, signs, finalizes and checks the candidate (`.github/scripts/check_release_files.py`). It does not publish. It keeps the unsigned natives and the signed macOS binaries only as workflow artifacts for one day (`retention-days: 1`, release.yml:61-66 and :124-129). The `finalize` job (release.yml:131) uploads nothing and writes no release. It needs the Apple and Azure signing secrets in the repository settings, which are not set; until they are, it fails at the macOS signing step. Publish only with `tools/release-local.mjs`.

## After release: install and record the home

- **Install only from a published release** (Adrian, 25 December 2026: "installing gate needs publishing", "strictly no installs from workspace"). Never copy or link a binary built in the workspace, a scratch folder or `artifacts` into an install folder. A candidate may be run by its own path to test it, with its own `GATE_HOME`; that is a candidate run, not installed proof. To test the installed Gate: qualify the commit on both machines, publish, install, test, and publish the next version for any fix.
- **First, let the builds end.** Install while no build runs or waits on that machine (the `asked` folder of the gate home holds no `.json`). A build that began under the old version can call `gate` in a setup step, and the new one does not know its preflight: HeardRight lost a build of 7 minutes to that on 23 December 2026.
- **Mac:** `curl -fsSL --connect-timeout 5 https://github.com/bogusyogi/rustright/releases/latest/download/install.sh | sh`. For each profile, `~/Library/RustRight/bin/gate version --install-bin --to /Users/adrdsouza/ClaudeProfiles/<name>/Library/RustRight/bin/gate`.
- **Dell** (interactive session): `irm https://github.com/bogusyogi/rustright/releases/latest/download/install.ps1 | iex`.
- Verify each: `codesign --verify --strict` on the Mac, `Get-AuthenticodeSignature` on the Dell, then `gate version`.
- Record the gate home: `gate doctor --set-home /Volumes/D/RustRight/home` (Mac, once for the account), `gate doctor --set-home D:\RustRightGate\home` (Dell). The build folder is fixed in the gate and is not recorded. `gate doctor` prints both.
