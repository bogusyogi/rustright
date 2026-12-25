#!/usr/bin/env python3
"""A stand-in for Cargo in the tests: crates of a workspace that use `base`, features added up over one command, and a cache of what was built."""
import hashlib, json, os, sys, tomllib

args, target, repo = sys.argv[1:], os.environ["CARGO_TARGET_DIR"], os.getcwd()
names = [args[i + 1] for i, a in enumerate(args) if a == "-p"]
root = repo if os.path.exists(os.path.join(repo, "asks")) else os.path.join(repo, "crates")
wants = {n: tomllib.load(open(os.path.join(root, n, "Cargo.toml"), "rb")).get("dependencies", {}) for n in names}
extra = any("extra" in d.get("base", {}).get("features", []) for d in wants.values())
os.makedirs(target, exist_ok=True)
cache = os.path.join(target, "cache.json")
built = json.load(open(cache)) if os.path.exists(cache) else {}
ok = True


def unit(name, test):
    source = os.path.join(root, name, "src", "lib.rs")
    key = f"{name} test={test} extra={extra}"
    fresh = built.get(key) == os.stat(source).st_mtime_ns
    exe = os.path.join(target, hashlib.sha256(key.encode()).hexdigest()[:12]) if test else None
    if test and not fresh:
        with open(exe, "w") as f:
            f.write(f"#!/bin/sh\nexit {1 if name == 'hides' and not extra else 0}\n")
        os.chmod(exe, 0o755)
    built[key] = os.stat(source).st_mtime_ns
    print(json.dumps({"reason": "compiler-artifact", "package_id": name, "target": {"name": name, "kind": ["lib"]}, "profile": {"test": test, "opt_level": "3"},
                      "features": ["extra"] if name == "base" and extra else [], "fresh": fresh, "executable": exe}))


print("   Compiling")  # a line that is no message
if any(wants.values()) and "base" not in names:
    unit("base", False)
for n in names:
    if n == "leans" and not extra:
        print("error[E0425]: cannot find function `extra`", file=sys.stderr)
        ok = False
        continue
    unit(n, False)
    if args[0] == "test":
        unit(n, True)
if os.environ.get("FAKE_SPOILS"):
    os.utime(os.path.join(root, "base", "src", "lib.rs"))
json.dump(built, open(cache, "w"))
if (when := os.environ.get("FAKE_FAILS_AT")) and os.path.basename(target) == "alone":  # these calls of that folder fail, though they name all their units
    count = os.path.join(target, "calls")
    n = 1 + (int(open(count).read()) if os.path.exists(count) else 0)
    open(count, "w").write(str(n))
    first, last = map(int, when.split("-"))
    ok = ok and not first <= n <= last
sys.exit(0 if ok else 101)
