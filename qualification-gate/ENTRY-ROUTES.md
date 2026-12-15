# Entry routes and preflight capability

The owner's 14 December 2026 instruction adds four public routes through the existing engine. This supersedes the earlier three-route wording and the earlier exception that allowed Go to compile a checker during Class A.

| Public route | Local work | Hosted work |
| --- | --- | --- |
| `preflight` | Pinned admission and declared checks, using prebuilt checkers; no local compilation | None |
| `compile` | Preflight, then declared build work and tests; direct Go QA after preflight | None |
| `ci` | The same local work as `compile` | Dispatch the committed workflow for the exact admitted commit |
| `ci-only` | Preflight only; no local build, package, test, Go QA, or workload toolchain installation | The same exact-commit workflow dispatch and conclusion binding as `ci` |

These are `--to` values for both the resident `gate run` command and the isolated one-shot `gate ci` command. `check` remains an alias for `preflight`; `build` remains the internal compile stage. Existing `b` and `package` requests remain available to the packaging adapter. Internal Class A JSON and floor/source identity stay compatible. Both CI routes are whole-repository requests, enforce the existing dispatch prerequisites, and reuse the same dispatch record rather than starting another workflow for an identical request.

A check or workspace may explicitly declare `kind: node`, `kind: go`, or `kind: cargo`. The default retains Cargo-capable behavior. Node declarations do not resolve an ancestor Cargo workspace, fingerprint or install Rust, or receive Rust/native compiler authority. A wrapper that intentionally invokes Cargo therefore keeps the default or explicitly declares `cargo`. A mixed Node frontend and Cargo product remains a Cargo-capable workspace; its steps retain their own declared reads and outputs. A tests-only Node workspace is valid and uses the existing test phase outside the compile lane.

Preflight checks may execute JavaScript, run nonemitting checks, or start prebuilt native tools. They may not invoke a compiler/linker behind a wrapper. The gate's Rust/native stand-ins, Go driver alias and Go tool adapter enforce that boundary and retain a refusal even if the parent script ignores its child's exit. A missing Go adapter no longer removes the guard from a child's environment. Explicit fingerprints receive the same compile-free environment and refusal witness. This remains the existing process/lease guard, not an operating-system sandbox against deliberately hostile code.

The gate's own source check is exposed as `gate selfcheck [src]`: formatting and mutation-catalog validation run in the prebuilt engine without a subprocess. It reads the candidate's source and mutation catalog. The developer `go run ./selfcheck` wrapper and mutation runner share this implementation. `gate.json` uses the gate-owned `GATE_EXECUTABLE` to select the exact engine, and the checker binary digest participates in the check key. `go vet` is explicitly retained in Go QA, where cold-cache Go compilation is allowed after preflight; it is no longer described or executed as compile-free preflight.

`gate paths --json` is a read-only operational query, not a fifth product route. It reports the account-wide compiler directory, compile lock, local identity registry and package-use directory together with this gate home's private cache, stored artifacts and build outputs. Integrations use those returned paths; `GATE_HOME` cannot select another compiler directory. Jobs hold an OS usage pin through tests so another gate home's trim cannot remove active shared units after the compile lane is released.

## Optional Go product

A Go-only application can declare one executable in the existing build stage.
This example runs QA directly and builds the main package in `app`.

```json
{
  "id": "app",
  "kind": "go",
  "dir": "app",
  "toolchain": "go1.27.5",
  "reads": ["app"],
  "build": [{"cmd": "go build .", "outputs": ["hello{exe}"]}],
  "tests": ["go test -count=1 -v ."]
}
```

The gate takes the compile lane only for the optional product. It passes the
owned output path to Go directly, uses a read-only module graph and disables
network lookup, cgo and VCS stamping. The result includes the actual arguments.
This initial form keys the product on the committed tree so local module
replacements and embedded files cannot escape the key. It accepts a single
plain executable name, appending `.exe` on Windows for `{exe}`. A library
archive is refused. Staged host inputs remain available to QA-only workspaces.

`gate stored --to compile` needs both the intact executable and successful
direct QA for this commit. A QA-only workspace omits the build declaration
and continues to run after Class A without a product job or any Cargo step.

## Direct Go QA and native tools

G20 remains independent of the product compile lane. QA keeps the Rust/native stand-ins in PATH and forces the Rust wrappers, while a separate `go-native` capability permits only C/C++ compiler calls made by the owned Go command or its immediate cgo/link tools. QA declarations refuse `-vettool`, `-exec` and `-toolexec`: a caller-supplied analyzer named `cgo` or `link` cannot claim the toolchain helper exception. The real Go executable is started directly, while the PATH alias refuses arbitrary compiling Go children, including `go tool compile`. It permits neither the Rust `compile` operation nor native build tools such as CMake, and the test binary cannot reuse it for an arbitrary native build. Compiler refusal still vetoes the QA step if its child exit was ignored. Every public request provisions matching guards before any repository command, including fresh resident preflight. Provisioning copies/links the prebuilt gate without a Rust prerequisite; a provisioning failure refuses with installation guidance.

## Native system libraries

Declare a host dependency that has pkg-config metadata using the existing fingerprint list. For example, `"fingerprints": ["pkg-config --modversion zlib"]` makes the version part of the context for that repository. Include any custom `PKG_CONFIG_PATH` or `PKG_CONFIG_LIBDIR` in the committed `env` list. The gate queries the dependency before scheduling a job or reusing a warm pass. A failed probe names the command and stops the request.

The gate cannot infer every library an arbitrary build script might request. When a Cargo build script first reports the standard missing-system-library diagnostic during compilation, the job still fails. The result classifies the missing library as infrastructure. The same text quoted in a compiler diagnostic leaves a source failure classified as a code failure.

The L155 Linux regression uses the host's zlib metadata in a temporary directory. It withdraws the metadata on the same commit, checks refusal on both cold and warm requests and restores it without changing the installed system.
