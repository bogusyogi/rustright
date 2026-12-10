# RustRight

RustRight is the gate that every build goes through. It is one program,
written in Go with the standard library only.

It was rewritten from scratch in December 2026. The previous Rust broker and
its tooling were removed from this repository on 6 December 2026. They remain
in this repository's history at commit `ca84ba6`, and nothing here depends on
them.

**Status: in qualification. Not in production.** See the handoff.

## What it does

- Runs the cheap checks first. Nothing compiles until the checks that compile
  nothing have passed on the exact commit.
- Builds the exact commit you name, in its own copy. It never builds a
  developer's working folder.
- Reuses every result that is still valid, and keeps one permanent build
  folder per workspace so Cargo reuses its own work.
- Runs one job per workspace at a time, and different workspaces side by side
  while the machine has cores and memory for them.
- Refuses any compile that did not come through it.

## Where things are

| Path | What it is |
| --- | --- |
| `qualification-gate/src/` | The gate. 7,100 lines of Go, with a test that fails if it grows past the cap of 7,100. |
| `qualification-gate/acceptance/` | The acceptance tests. They drive the real program with real Cargo. |
| `qualification-gate/sample-app/` | Two Rust workspaces (33 crates, written by `generate.py`) shaped like RightKit's and CodeRight's, which the gate must take through every stage on every push: cold, warm, and six edits. |
| `qualification-gate/ARCHITECTURE.md` | How it is built and why. |
| `qualification-gate/HANDOFF.md` | What is required of it, what is proven, and what work remains. |
| `qualification-gate/DECISIONS.md` | The owner's decisions that bind the gate, quoted with their dates. |
| `qualification-gate/LINE-AUDIT.md` | Each source file's size, what can be cut, and what the work still to come costs against the cap. |
| `.github/workflows/` | The qualification run on Linux, Windows and macOS. |

## Build and test

```
cd qualification-gate/src
go build -o gate .
go vet ./... && go test ./...
cd .. && python3 -m unittest discover -s acceptance -v
```

The acceptance tests need Go, Python 3, Git and a Rust toolchain.

## Use

```
gate serve                      # the gate service, always on
gate broker                     # the broker, always on
gate run --to check             # the cheap checks on the commit at HEAD
gate run --to build             # checks, then queue what still has to compile
gate status [job]               # the queue and recent jobs, or one job
gate cancel <job>               # stop a job by name
gate ci <path> --to build --commit <sha>   # the same pipeline in one process, for hosted CI
```

`gate help` lists every command and the exit codes.
