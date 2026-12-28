# Releasing Gate

Gate releases are GitHub releases on `bogusyogi/rustright`. The version in
`qualification-gate/src/cli.go` determines the release tag `v<VERSION>`.

## Local release

1. Qualify the exact clean commit on Mac and Dell with Gate. Build and test
   RightKit's `r2-upload-go` on both machines at the same clean RightKit commit.
   Use the verified Gate executable and the Gate home for each repository on
   each machine. A qualified pilot can run in place without installation.
2. Run the driver on the Mac with the explicit paths and file hashes below.
   The default mode checks Mac receipts without signing or publishing.
   ```sh
   python3 tools/release-local.py \
     --sha <GATE_SHA> --rightkit <RIGHTKIT_SHA> --version <VERSION> \
     --mac-gate <MAC_GATE_PATH> --mac-gate-sha256 <MAC_GATE_SHA256> \
     --mac-rustright-home <MAC_GATE_HOME> --mac-rightkit-home <MAC_RIGHTKIT_HOME> \
     --dell-gate <DELL_GATE_PATH> --dell-gate-sha256 <DELL_GATE_SHA256> \
     --dell-rustright-home <DELL_GATE_HOME> --dell-rightkit-home <DELL_RIGHTKIT_HOME>
   ```
3. With release authorization, add `--prepare` to build, sign, notarize and
   prepare the assets in a unique scratch folder. Add `--publish` instead to
   create the GitHub release after verification.
4. Install only from the published GitHub release after builds have drained.
   Verify the installed signature and `gate version`.

The named `gate-release-natives` workspace builds one target at a time.
Ordinary runs build the host native only. The driver sets a validated
`GATE_RELEASE_TARGET` for each requested cross-build, verifies the linked
Gate receipts & copies each sealed product before the next build. Each target
keeps its own Gate home in scratch. The driver rechecks all five products
& the full qualification receipt before signing the release manifest.

RightKit's Go `right-package` and `right-direct` own signing, notarization,
archives, SBOMs, provenance, catalog, installers and manifest signing. The
Windows signing operation runs in the signed-in desktop session. The Mac
Keychain supplies the manifest key through a pipe. No workspace binary is
installed. See `docs/rules/release-signing.md` and
`docs/rules/ssh-server-access.md` in the workspace for session troubleshooting.

The GitHub qualification workflow verifies Gate on Linux, Windows & macOS.
The local driver publishes the signed release.
