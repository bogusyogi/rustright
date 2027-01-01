# Frozen-source test artifacts (Go cross compilation)

Owner-approved test-only operation. It builds **an unsigned test executable
from a previously Gate-qualified exact revision** without asking whether that
old source's dependency pins are newest today. It is not a Gate pass,
release-ready qualification, signing, package, install, tag or publish operation.

## Invocation

On a compilation host with the trusted prior Gate receipts, outputs and locked
Go module cache already available, use the *exact committed clean checkout*:

```sh
gate test-artifact . --commit FULL_COMMIT_SHA \
  --qualified-workspace root --workspace cross-darwin-arm64 \
  --reason "native tester" --json
gate test-artifact . --commit FULL_COMMIT_SHA \
  --qualified-workspace root --workspace cross-windows-amd64 \
  --reason "native tester" --json
```

The qualification workspace must be an actual previously tested non-cross Go
workspace of the same module directory and exact Go toolchain. The artifact
workspace must already be named in the frozen commit and declare the existing
canonical Go cross-compile form, e.g.:

```toml
[workspace.cross-darwin-arm64]
dir = "."
kind = "go"
toolchain = "go1.27.5"
systems = ["linux"]
build = [
  { cmd = 'GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$GATE_TARGET_DIR/bin/darwin-arm64/" ./cmd/...', outputs = ["bin/darwin-arm64/tool"] },
]
tests = ['go version -m "$GATE_TARGET_DIR/bin/darwin-arm64/tool" | grep -q "GOARCH=arm64"']
```

The same canonical form supports `cross-windows-amd64` (declare .exe names)
and other cross OS/architecture combinations listed by the command, subject
to the existing workspace's declared host systems. The target must differ
from the compiling host. One named workspace per invocation. Initial support
is explicitly for Go-only, CGO-disabled compile commands with this existing
declaration shape; arbitrary shell recipes, Cargo, C/C++, native app bundling,
additional flags/steps, replacement modules and package/signing actions are
not admitted. No new workspace declaration key is needed for old qualified
sources. Go's platform linker may create an OS-required ad-hoc signature; no
release-signing identity or signing command is supplied by this route.

Gate reads the exact retained Stage 1 admission, Stage 2 build receipt and
linked Stage 3 test receipt from its existing trusted home, checks commit and
tree and uses the actual `gate stored --to build` validator for the named
prior workspace, including its exact context/output and test outcomes. A
missing, legacy cache-only, dirty-tree, failed, changed, mismatched or
unverifiable receipt is refused. The source checkout must be clean, including
untracked/ignored files, before and after compilation. The Go toolchain must
match, module/lock files are read back and hashed, local replacements are
refused and the offline cache is verified before compile. Committed symlinks,
submodules, non-regular source paths and custom fingerprint commands are
refused by this initial operation; separate repository setups are never run. No pin mutation or
fresh latest-pin bypass is added to any other Gate verb. The existing
`build`, `check`, `ci`, `package`, publication and release paths retain their
normal current admission.

The compile uses the existing owned process runner and timeout. Its ordinary
Go workspace lock prevents overlap with that same Go workspace; it never
takes the Rust compile lane or Rust repository stage lock.

The result is a separate `rustright.test-artifact/1` receipt in Gate's
`test-artifacts/<request>/` folder, with `status=created`,
`qualification=prior-only`, `release_eligible=false`, reason, frozen commit/tree,
prior receipt hashes, module/lock hashes, toolchain, exact target, and each
declared output's SHA-256, size and validated Go executable metadata. No
ordinary Gate build/test pass or publication cache is produced; a failure
advertises no files and removes failed executable output. Do not count
exported bytes as installation, successful native execution, QA or release.

## Hosted, on-demand export

The same command is suitable for a prior-qualified exact checkout on an
authorized CI host, without rerunning a full native test suite. A fresh
hosted worker **must first recover Gate's trusted exact prior qualification
receipt/output/cache state** through an authenticated producer-controlled
handoff; an arbitrary uploaded receipt, caller assertion, hosted green label
or rewritten Gate home must not create admission. The existing workflow and
Gate outbox do not currently supply that cross-host authenticated prior-proof
import. Until that transport exists, a fresh CI worker without that existing
verified state must refuse; no fresh full-suite or raw compiler workaround.

A CI export step must select only the receipt-admitted exact output files and
receipt, read back their hashes and keep the export explicitly unsigned and
test-only. Do not route this through release packaging/publishing or upload
an old output folder. A native target can then validate the exact artifact
in a separate authorized QA session. The Go-only command does not depend on
native execution, signing, release credentials or owner data.
