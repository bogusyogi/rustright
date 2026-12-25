#!/usr/bin/env python3
"""Times three ways to build and test-compile the same crates. For a disposable machine only: it runs Cargo itself, and nothing here is a Gate receipt.

  joint.py witness DIR                       two crates that must fail, against each way
  joint.py time REPO OUT CRATE[:FEATURE,FEATURE]...  [--rounds N] [--cold]

The ways:
  alone     what Gate does today: each crate by its own commands, one after another. Their result is the truth.
  together  one command for all crates. The ceiling, and unsound: it adds up the crates' features, so a crate that does not compile alone
            passed, and so did one whose failing test another crate's feature left out (Gate removed it on 25 December 2026).
  filled    one command for all crates first, whose result decides nothing, and then every command of "alone". What both compile the same
            way is found fresh. What differs is compiled again, alone. So it passes and fails exactly as "alone" does.

SCOPE is printed with every result: what the times cover, and the state all warm rounds begin in.
"""
import argparse, collections, json, os, pathlib, statistics, subprocess, sys, time

import guard

WAYS = ("alone", "together", "filled")
SCOPE = """COMPILE ONLY: the apps and their tests are compiled. No lint, doctest or test program is in a time.
WARM means one common state: every folder was filled by the joint commands and then by the single ones. No way starts from what it alone would leave behind,
so a warm time of "alone" is not that of a machine that never built jointly."""
FLAGS = ["--locked", "--release", "--message-format=json"]


def cargo(repo, target, args):
    """One command: whether it passed, how long it took, and each unit with whether it was fresh."""
    env = dict(os.environ, CARGO_TARGET_DIR=str(target), CARGO_BUILD_JOBS=str(max(1, os.cpu_count() * 8 // 10)), CARGO_INCREMENTAL="0")
    began = time.monotonic()
    done = subprocess.run([os.environ.get("CARGO", "cargo"), *args], cwd=repo, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, encoding="utf-8", errors="replace")
    took, units = time.monotonic() - began, []
    for line in done.stdout.splitlines():
        if line.startswith("{") and (m := json.loads(line)).get("reason") == "compiler-artifact":
            name = (m["package_id"], m["target"]["name"], ",".join(m["target"]["kind"]), m["profile"]["test"], m["profile"]["opt_level"], ",".join(sorted(m["features"])))
            units.append((name, m["fresh"], m.get("executable")))
    return {"args": args, "ok": done.returncode == 0, "s": took, "units": units, "said": done.stderr[-2000:]}


def commands(way, crates):
    """The commands of a way, and which of them judge. A crate's features are the ones Gate's own command names."""
    def of(names):
        split = [c.partition(":") for c in names]
        asked = [f if len(names) == 1 else f"{name}/{f}" for name, _, features in split for f in features.split(",") if f]
        return [x for name, _, _ in split for x in ("-p", name)] + (["--features", ",".join(asked)] if asked else [])
    pair = lambda names: [["build", *of(names), *FLAGS], ["test", *of(names), *FLAGS, "--no-run", "--lib", "--bins", "--tests"]]
    alone = [c for step in zip(*(pair([c]) for c in crates)) for c in step]
    return {"alone": [(c, True) for c in alone], "together": [(c, True) for c in pair(crates)],
            "filled": [(c, False) for c in pair(crates)] + [(c, True) for c in alone]}[way]


def go(way, repo, target, crates, tests=False):
    """Runs a way. With tests, the programs that judge are run too, each once."""
    began = time.monotonic()  # the whole of a way: what fills the folder and what judges
    steps = [dict(cargo(repo, target, args), judges=judges) for args, judges in commands(way, crates)]
    took = time.monotonic() - began
    judged, failed = [s for s in steps if s["judges"]], []
    for program in dict.fromkeys(exe for s in judged for unit, _, exe in s["units"] if exe and unit[3]) if tests else ():
        if subprocess.run([program], cwd=repo, capture_output=True).returncode:
            failed.append(program)
    compiled = [u for s in steps for u, fresh, _ in s["units"] if not fresh]
    return {"way": way, "passed": all(s["ok"] for s in judged) and not failed, "s": took, "compiled": compiled,
            "judged": sorted({u for s in judged for u, _, _ in s["units"]}), "steps": [(s["args"][0], s["args"][2], round(s["s"], 2), s["ok"], s["judges"]) for s in steps],
            "said": next((s["said"] for s in judged if not s["ok"]), "")}


WITNESS = {
    "Cargo.toml": '[workspace]\nmembers = ["base", "leans", "hides", "asks"]\nresolver = "2"\n',
    "base/Cargo.toml": '[package]\nname = "base"\nversion = "0.1.0"\nedition = "2021"\n\n[features]\nextra = []\n',
    "base/src/lib.rs": '#[cfg(feature = "extra")]\npub fn extra() -> u32 { 1 }\npub const EXTRA: bool = cfg!(feature = "extra");\n',
    "asks/Cargo.toml": '[package]\nname = "asks"\nversion = "0.1.0"\nedition = "2021"\n\n[dependencies]\nbase = { path = "../base", features = ["extra"] }\n',
    "asks/src/lib.rs": "pub fn asks() -> u32 { base::extra() }\n",
    "leans/Cargo.toml": '[package]\nname = "leans"\nversion = "0.1.0"\nedition = "2021"\n\n[dependencies]\nbase = { path = "../base" }\n',
    "leans/src/lib.rs": "pub fn leans() -> u32 { base::extra() }\n",  # it uses a feature that only `asks` turns on
    "hides/Cargo.toml": '[package]\nname = "hides"\nversion = "0.1.0"\nedition = "2021"\n\n[dependencies]\nbase = { path = "../base" }\n',
    "hides/src/lib.rs": '#[test]\nfn works_without_the_feature() { assert!(base::EXTRA, "it fails when built alone"); }\n',
    "Cargo.lock": 'version = 4\n\n[[package]]\nname = "asks"\nversion = "0.1.0"\ndependencies = [\n "base",\n]\n\n[[package]]\nname = "base"\nversion = "0.1.0"\n\n'
                  '[[package]]\nname = "hides"\nversion = "0.1.0"\ndependencies = [\n "base",\n]\n\n[[package]]\nname = "leans"\nversion = "0.1.0"\ndependencies = [\n "base",\n]\n',
}


def witness(folder):
    """Both faults that joint building had. A way is sound only if it fails on each, as "alone" does, and passes the crate that is right."""
    repo = pathlib.Path(folder, "witness")
    for name, text in WITNESS.items():
        at = repo / name
        at.parent.mkdir(parents=True, exist_ok=True)
        at.write_text(text, encoding="utf-8")
    said = {}
    for what, crates in {"it does not compile alone": ["asks", "leans"], "its test fails alone": ["asks", "hides"], "both are right": ["asks", "base"]}.items():
        said[what] = {way: go(way, repo, pathlib.Path(folder, f"target-{way}-{crates[1]}"), crates, tests=True)["passed"] for way in WAYS}
    return said


def sound(said):
    return {way: all(answers[way] == answers["alone"] for answers in said.values()) for way in WAYS}


def timed(repo, out, crates, rounds, cold):
    """Each way has a target folder of its own. Before each warm round every folder is brought to the same state by the same commands, those of
    "filled", which are those of all ways. Then the crates' own roots are touched. The order turns each round. Cold: an empty folder."""
    out = pathlib.Path(out)
    out.mkdir(parents=True)
    roots = [f"crates/{c}/src/{x}.rs" for c in (c.partition(":")[0] for c in crates) for x in ("lib", "main") if os.path.exists(os.path.join(repo, f"crates/{c}/src/{x}.rs"))]
    before, rows = guard.look(repo), []
    fail = [f"{len(before['dirty'])} files are not as committed"] if before["dirty"] else []
    for way in WAYS:
        first = go(way, repo, out / way, crates)
        rows.append(dict(first, round="cold" if cold else "fill"))
        if not first["passed"]:
            fail.append(f"{way} did not pass: {first['said'][-600:]}")
    for n in range(0 if fail else rounds):
        for way in WAYS[n % 3:] + WAYS[: n % 3]:
            primed = go("filled", repo, out / way, crates)  # and catches up with the roots that the other ways touched; no time is taken
            if not all(ok for *_, ok, _ in primed["steps"]):
                fail.append(f"round {n + 1}, {way}: the commands that bring the folder to the common state did not all pass")
            idle = go(way, repo, out / way, crates)
            if not idle["passed"]:
                fail.append(f"round {n + 1}, {way}: the unchanged build did not pass, so that it compiled nothing proves nothing")
            elif not idle["judged"]:
                fail.append(f"round {n + 1}, {way}: the unchanged build named no unit")
            if idle["compiled"]:
                fail.append(f"round {n + 1}, {way}: an unchanged build compiled {len(idle['compiled'])} units, so the cache is not warm")
            if fail:  # no time is taken from a round whose controls failed
                break
            for name in roots:
                os.utime(os.path.join(repo, name))
            rows.append(dict(go(way, repo, out / way, crates), round=n + 1))
            if not rows[-1]["passed"]:
                fail.append(f"round {n + 1}: {way} did not pass")
            if guard.drift(before, guard.look(repo), roots):
                fail.append(f"round {n + 1}, {way}: the checkout did not stay as it was")
        if fail:
            break
    fail += guard.drift(before, guard.look(repo), roots)  # also when a round was given up
    judged = {way: {tuple(map(tuple, r["judged"])) for r in rows if r["way"] == way} for way in WAYS}
    if judged["filled"] != judged["alone"] or len(judged["alone"]) != 1:
        fail.append("filled and alone did not judge the same units")
    for way in WAYS:
        work = {tuple(sorted(collections.Counter(r["compiled"]).items())) for r in rows if r["way"] == way and isinstance(r["round"], int)}
        if len(work) > 1:
            fail.append(f"{way} did other work from round to round")
    (out / "rows.json").write_text(json.dumps({"machine": {"cores": os.cpu_count(), "system": sys.platform}, "commit": before["head"], "scope": SCOPE, "crates": crates, "rows": rows, "not valid": fail}, indent=1), encoding="utf-8")
    return rows, fail


def main(args):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="verb", required=True)
    s = sub.add_parser("witness"); s.add_argument("dir")
    s = sub.add_parser("time"); s.add_argument("repo"); s.add_argument("out"); s.add_argument("crates", nargs="+"); s.add_argument("--rounds", type=int, default=3); s.add_argument("--cold", action="store_true")
    o = p.parse_args(args)
    if os.environ.get("DISPOSABLE_MACHINE") != "yes":
        raise SystemExit("joint: this runs Cargo outside Gate. Only on a machine that is thrown away: set DISPOSABLE_MACHINE=yes there.")
    if o.verb == "witness":
        said = witness(o.dir)
        for what, answers in said.items():
            print(f"{what}: " + ", ".join(f"{way} {'passes' if ok else 'fails'}" for way, ok in answers.items()))
        ok = sound(said)
        print("sound: " + ", ".join(f"{way} {'yes' if yes else 'NO'}" for way, yes in ok.items()))
        real = not said["it does not compile alone"]["alone"] and not said["its test fails alone"]["alone"] and said["both are right"]["alone"]
        return 0 if real and ok["filled"] and not ok["together"] else 3
    rows, fail = timed(o.repo, o.out, o.crates, o.rounds, o.cold)
    print(f"{os.cpu_count()} cores, {sys.platform}. This one machine only.\n{SCOPE}")
    for way in WAYS:
        first = next(r for r in rows if r["way"] == way)
        warm = [r for r in rows if r["way"] == way and isinstance(r["round"], int)]
        line = f"{way:9} empty folder {first['s']:.1f} s, {len(first['compiled'])} units" if o.cold else f"{way:9}"
        if warm:
            line += f"; roots touched: median {statistics.median(r['s'] for r in warm):.1f} s of " + " ".join(f"{r['s']:.1f}" for r in warm) + f", {len(warm[0]['compiled'])} units"
        print(line)
    print("NOT VALID:\n  - " + "\n  - ".join(fail) if fail else "VALID: the checkout stayed, the caches were warm, and filled judged the same units as alone")
    return 3 if fail else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
