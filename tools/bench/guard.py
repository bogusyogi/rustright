#!/usr/bin/env python3
"""Says whether a timed build may be compared with another one. It builds nothing and changes nothing but its own snapshot files.

  guard.py snap REPO OUT --reserved CHAT --reserved CHAT   the checkout as it is, before the warm-up and before each timed run
  guard.py same REPO SNAP [--touched FILE]...              the checkout is still that one, but for the files the run touches itself
  guard.py idle LEDGER RUN                                 an unchanged build compiled nothing: the cache is warm
  guard.py judge REPO SNAP --touched FILE... --base LEDGER RUN --run LEDGER RUN --base-samples FILE BEGAN ENDED --samples FILE BEGAN ENDED

Why: on 25 December 2026 another chat switched branches in the checkout and back before a timing. The commit was the same, the times of
some 4,660 files were not, and Cargo compiled 57 units of the app builds instead of 11. The commit alone proves nothing.
A LEDGER is a database of gate-ledger. Exit 0: valid. Exit 3: the sample is not valid, and why. That says nothing about the code built.
"""
import argparse, collections, contextlib, hashlib, json, os, pathlib, sqlite3, statistics, subprocess, sys

RESERVED = 2  # chats that must have agreed to leave the checkout alone
MOST_GAP = 15  # seconds a recording may miss
MOST_APART = 0.15  # how far the median power or clock of two runs may differ


def git(repo, *args):
    done = subprocess.run(["git", "--no-optional-locks", "-C", repo, *args], capture_output=True)
    if done.returncode:
        raise SystemExit(f"guard: git {' '.join(args)}: {done.stderr.decode(errors='replace').strip()}")
    return done.stdout


def look(repo):
    """What Cargo and Git go by: the commit, the reflog, and every tracked file with its size and time."""
    files, missing = {}, []
    for name in git(repo, "ls-files", "-z").decode(errors="surrogateescape").split("\0"):
        if name:
            try:
                info = os.lstat(os.path.join(repo, name))
                files[name] = [info.st_size, info.st_mtime_ns]
            except FileNotFoundError:
                missing.append(name)
    log = os.path.join(repo, git(repo, "rev-parse", "--git-path", "logs/HEAD").decode().strip())
    raw = pathlib.Path(log).read_bytes() if os.path.exists(log) else b""
    return {"repo": os.path.realpath(repo), "head": git(repo, "rev-parse", "HEAD").decode().strip(), "tree": git(repo, "rev-parse", "HEAD^{tree}").decode().strip(),
            "branch": git(repo, "branch", "--show-current").decode().strip(), "dirty": git(repo, "status", "--porcelain").decode(errors="replace").splitlines(),
            "missing": missing, "moves": raw.count(b"\n"), "reflog": hashlib.sha256(raw).hexdigest(), "files": files}


def drift(before, now, touched=()):
    """Every way in which the checkout is not the one before."""
    why = [f"{what} was {before[what]}, is {now[what]}" for what in ("repo", "head", "tree", "branch") if before[what] != now[what]]
    if now["dirty"]:
        why.append(f"{len(now['dirty'])} files are not as committed, such as {now['dirty'][0].strip()}")
    if before["reflog"] != now["reflog"]:
        why.append(f"HEAD was moved {now['moves'] - before['moves']} times since, even if it is back")
    old, new, may = before["files"], now["files"], set(touched)
    if strange := may - old.keys():
        why.append(f"declared as touched and not tracked: {sorted(strange)[:3]}")
    if old.keys() != new.keys():
        why.append(f"{len(old.keys() ^ new.keys())} tracked files came or went")
    both = old.keys() & new.keys()
    times = sorted(n for n in both if old[n][1] != new[n][1] and n not in may)
    if times:
        why.append(f"{len(times)} files have another time and were not declared, such as {times[0]}")
    sizes = sorted(n for n in both if old[n][0] != new[n][0])
    if sizes:
        why.append(f"{len(sizes)} files have another size, such as {sizes[0]}")
    return why


def ledger(path, run):
    """A run's units and phases as gate-ledger read them from Gate's logs."""
    with contextlib.closing(sqlite3.connect(pathlib.Path(path).resolve().as_uri() + "?mode=ro", uri=True)) as db:
        return read_run(db, path, run)


def read_run(db, path, run):
    found = db.execute("select id, outcome from run where run_id >= ?1 and run_id < ?1 || 'x'", (run,)).fetchall()
    if len(found) != 1:
        raise SystemExit(f"guard: {len(found)} runs in {path} begin with {run}")
    one, outcome = found[0]
    units = collections.Counter(db.execute("""select a.phase, coalesce(a.crate, ''), u.package, coalesce(u.version, ''), coalesce(u.role, ''), coalesce(u.features, ''), coalesce(u.profile, '')
        from unit u join attempt a on a.id = u.attempt where a.run = ? and u.state = 'compiled'""", (one,)).fetchall())
    phases = {p: (n, s) for p, n, s in db.execute("select phase, count(*), sum(seconds) from attempt where run = ? group by phase", (one,))}
    fresh, untimed = db.execute("select coalesce(sum(units_fresh), 0), sum(seconds is null and phase != 'lint') from attempt where run = ?", (one,)).fetchone()
    return {"outcome": outcome, "units": units, "phases": phases, "fresh": fresh, "untimed": untimed or 0}


def idle(run):
    """An unchanged build proves a warm cache only if Cargo looked at units and compiled none."""
    why = [] if run["outcome"] == "pass" else [f"the unchanged build ended as {run['outcome']}"]
    if n := sum(run["units"].values()):
        why.append(f"the unchanged build compiled {n} units, such as {next(iter(run['units']))[2]}: the cache is not warm")
    if not run["fresh"]:
        why.append("the unchanged build names no fresh unit: Cargo was not asked, so it proves nothing")
    return why


def work(base, run):
    """The same units, by name, role, features and profile, in the same phases. Equal counts are not enough."""
    why = [f"the {name} run ended as {r['outcome']}" for name, r in (("base", base), ("timed", run)) if r["outcome"] != "pass"]
    for name, only in ("more", run["units"] - base["units"]), ("fewer", base["units"] - run["units"]):
        if only:
            by = collections.Counter(u[0] for u in only.elements())
            u = next(iter(only))
            why.append(f"{sum(only.values())} units {name} than the base run ({', '.join(f'{p} {n}' for p, n in by.items())}), such as {u[2]} {u[3]} as {u[4]} with [{u[5]}]")
    if not run["units"]:
        why.append("the timed run compiled nothing")
    steps = {p: n for p, (n, _) in base["phases"].items()}, {p: n for p, (n, _) in run["phases"].items()}
    if steps[0] != steps[1]:
        why.append(f"other steps: {steps[0]} and {steps[1]}")
    if base["untimed"] or run["untimed"]:
        why.append(f"steps without a time: {base['untimed']} and {run['untimed']}")
    return why


NEEDS = ("clock", "watts", "queue", "busy")


def recorded(path, began, ended):
    """The machine's state over the whole run: one JSON object a line, with t and each of NEEDS. Gives what is wrong with it, and the medians."""
    rows = []
    for line in pathlib.Path(path).read_text(encoding="utf-8").splitlines():
        try:
            rows.append(json.loads(line))
        except ValueError:
            pass  # the last line of a recording that was stopped
    rows = [r for r in rows if began <= r.get("t", 0) <= ended]
    times = sorted(r["t"] for r in rows)
    if not times:
        return ["nothing was recorded of the machine during the run"], {}
    gap = max(b - a for a, b in zip([began, *times], [*times, ended]))
    why = [f"the recording misses {gap:.0f} s of the run"] if gap > MOST_GAP else []
    for what in NEEDS:
        if have := sum(r.get(what) is not None for r in rows) * 100 // len(rows) < 90:
            why.append(f"the recording lacks {what}")
    known = {what: [r[what] for r in rows if r.get(what) is not None] for what in NEEDS}
    return why, {what: statistics.median(values) for what, values in known.items() if values}


def machine(base, run):
    """The same power and clock. The Dell drops from 45 W to 30 W, and to 15 W, by itself under load, whatever Windows is set to (25 December 2026)."""
    (why, a), (more, b) = recorded(*base), recorded(*run)
    why = [f"base run: {w}" for w in why] + more
    for what in ("watts", "clock"):
        if what in a and what in b and abs(a[what] - b[what]) > MOST_APART * max(a[what], b[what]):
            why.append(f"the machine ran at another {what}: median {a[what]:.0f} in the base run, {b[what]:.0f} now")
    return why


def say(why, fine):
    print("VALID: " + fine if not why else "NOT VALID as a comparison:\n" + "\n".join("  - " + w for w in why))
    return 3 if why else 0


def main(args):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="verb", required=True)
    s = sub.add_parser("snap"); s.add_argument("repo"); s.add_argument("out"); s.add_argument("--reserved", action="append", default=[])
    s = sub.add_parser("same"); s.add_argument("repo"); s.add_argument("snap"); s.add_argument("--touched", nargs="*", default=[])
    s = sub.add_parser("idle"); s.add_argument("ledger"); s.add_argument("run")
    s = sub.add_parser("judge"); s.add_argument("repo"); s.add_argument("snap"); s.add_argument("--touched", nargs="*", default=[])
    s.add_argument("--base", nargs=2, required=True); s.add_argument("--run", nargs=2, required=True)
    s.add_argument("--base-samples", nargs=3, required=True); s.add_argument("--samples", nargs=3, required=True)
    o = p.parse_args(args)
    if o.verb == "snap":
        now = look(o.repo)
        why = [f"{len(now['dirty'])} files are not as committed"] if now["dirty"] else []
        if len(set(o.reserved)) < RESERVED:
            why.append(f"{len(set(o.reserved))} chats agreed to leave the checkout alone, {RESERVED} must")
        if not why:
            with open(o.out, "x", encoding="utf-8") as f:  # never over an older one
                json.dump(dict(now, reserved=o.reserved), f)
        return say(why, f"{len(now['files'])} files at {now['head'][:9]}, reserved with {', '.join(o.reserved)}")
    if o.verb == "idle":
        return say(idle(ledger(o.ledger, o.run)), "the unchanged build compiled nothing")
    before = json.loads(pathlib.Path(o.snap).read_text(encoding="utf-8"))
    why = drift(before, look(o.repo), o.touched)
    if o.verb == "same":
        return say(why, "the checkout is as it was")
    base, run = ledger(*o.base), ledger(*o.run)
    why += work(base, run) + machine(*((at, float(began), float(ended)) for at, began, ended in (o.base_samples, o.samples)))
    for phase in sorted(base["phases"].keys() | run["phases"].keys()):
        a, b = (r["phases"].get(phase, (0, 0))[1] or 0 for r in (base, run))
        print(f"  {phase}: {a:.1f} s in the base run, {b:.1f} s now")
    return say(why, f"the same {sum(run['units'].values())} units were compiled from the same files")


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
