# Releasing Gate

Owner-authorized local iteration (2 January 2027) may build the committed
Gate with tools/build-local.py and a distinct development version. Verify
the source stamp, sign on each host, verify publisher and digest, drain
Gate, then use version --install-bin and check default selection. Keep the
published installation separate. Real app builds qualify this iteration.
Hosted qualification still governs public releases. No local Gate test suite.

Gate releases are GitHub releases on `bogusyogi/rustright`. The version in
`qualification-gate/src/cli.go` determines the release tag `v<VERSION>`.

## Hosted qualification & release handoff

1. Dispatch `gate remote . --commit <GATE_SHA>` on the pushed release commit
   on main. Only GitHub-hosted Linux builds Gate. Each target first reproduces
   the retained unsigned 0.6.45 binary at its original commit & checks SHA-256
   against [the recorded hashes](tools/qualification/retained-0.6.45.json).
   The same job then builds the requested commit, tests & helpers. Linux,
   macOS & Windows run native unit tests & every applicable journey using
   fixtures. Each build or test job has ten minutes. Only a successful
   workflow can attest the five release bundles. Each contains Gate & a
   manifest binding it to the tested bundle. Test executables stay on CI.
   If release inputs or test receipts expire after 14 days
   or a job fails, dispatch a fresh run. A retry of an existing run is refused.
2. Keep the existing RightKit `r2-upload-go` receipts at the same clean
   RightKit commit on Mac & Dell. Run the driver on the Mac using installed
   GitHub releases of Gate. Default mode verifies the hosted products &
   Mac RightKit receipt without signing or publishing.
   ```sh
   python3 tools/release-local.py \
     --sha <GATE_SHA> --rightkit <RIGHTKIT_SHA> --version <VERSION> \
     --mac-gate <MAC_GATE_PATH> --mac-gate-sha256 <MAC_GATE_SHA256> \
     --mac-rightkit-home <MAC_RIGHTKIT_HOME> \
     --dell-gate <DELL_GATE_PATH> --dell-gate-sha256 <DELL_GATE_SHA256> \
     --dell-rightkit-home <DELL_RIGHTKIT_HOME>
   ```
3. With release authorization, add `--prepare` to sign, notarize &
   prepare the assets in a unique scratch folder. Add `--publish` instead to
   create the GitHub release after verification.
4. Install only from the published GitHub release after builds have drained.
   Verify the installed signature and `gate version`.

The driver checks the latest workflow, first attempt, revision, tree,
version, ten test receipts, bundle hashes, GitHub attestations & executable
architectures. It retains the unsigned binaries & evidence in scratch,
signs copies & rechecks the run and original hashes before publication.
No local Gate build, qualification or replay is part of release.

RightKit's Go `right-package` and `right-direct` own signing, notarization,
archives, SBOMs, provenance, catalog, installers and manifest signing. The
Windows signing operation runs in the signed-in desktop session. The Mac
Keychain supplies the manifest key through a pipe. No workspace binary is
installed. See `docs/rules/release-signing.md` and
`docs/rules/ssh-server-access.md` in the workspace for session troubleshooting.

The GitHub qualification workflow verifies Gate on Linux, Windows & macOS.
The local driver publishes the signed release.
