# ADR 0001: An edit does not stop a build

**Status:** accepted by Adrian, 22 December 2026 ("go on, yes"). Replaces the write block of Gate 0.6.14.

## Context

Gate builds the files on disk. When a file changed during a step, Gate failed the run, even when the compiler had finished. Agents' edits cost Adrian long builds. Gate 0.6.14 answered with a hook that started Gate before every edit and shell command, all day. He rejected it, and asked for "whatever is the normal process".

The compiler does not stop for an edit. Only Gate did.

## Decision

1. Gate blocks no write and puts nothing in an agent's settings.
2. **Files change after compiling has begun:** the build goes on to its end, names the files, exits 5 and stores no pass. What it made can be used. It is no release: nothing is packaged, and CI is not started.
3. **Files change before anything is compiled** (during the checks or in line): Gate checks and builds the files as they are now, in the same place in line. After three such changes it builds what is there, as in 2.
4. A build asked for by commit, and a package, still need that commit's files and are refused without them.

## Evidence

- Files edited before, while and after their crate compiled: the next build had every edit, on the Mac and the Dell. Cargo finished the edited build normally on both.
- Always-on hook: 6 ms per command on the Mac, 142 ms on the Dell.
- One case of files changing during checks is on record. Building from disk is a day old, so how often it happens is not known.

## Rejected

- **Hook only during a run, or a plugin:** more to build and keep. A plugin's hooks do not switch in an open chat.
- **Stopping the run at the first change:** throws away the work.
- **Locking the files:** `git checkout` then moves the branch and keeps old contents; a lock from October once held a checkout for three hours.
- **A worktree for each agent:** leaves dozens of them behind.

## Consequences

- A half-saved edit can fail the compile. The failure names the files that changed. Crates already compiled are kept.
- If agents edit during most builds, releases need repeat builds. `builds.jsonl` records each as `changed`.
- An edit undone before a step ends is not seen, and ignored files are not compared, as before.

Council reviewed an earlier design, not this one.
