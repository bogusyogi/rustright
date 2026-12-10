#!/usr/bin/env python3
"""The gate's own Class A, run by the gate on its own repository (gate.json at
the repository's root): nothing here compiles.

  gofmt    every Go file is formatted
  go vet   the Go source passes the standard analyzers (type-checked, not built)
  python   every Python file of the qualification parses
  mutations every mutation in acceptance/mutation-check.sh still changes the
           source it names (Unix only: it needs sed)

Exit 0 when all pass; each failure is printed with what failed.
"""
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tempfile

HERE = pathlib.Path(__file__).resolve().parent.parent  # qualification-gate
SRC = HERE / "src"
failed = []


def check(name, ok, detail=""):
    print("%-10s %s%s" % (name, "pass" if ok else "FAIL", (": " + detail) if detail and not ok else ""), flush=True)
    if not ok:
        failed.append(name)


out = subprocess.run(["gofmt", "-l", "."], cwd=SRC, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
check("gofmt", out.returncode == 0 and not out.stdout.strip(), out.stdout.strip())
out = subprocess.run(["go", "vet", "./..."], cwd=SRC, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
check("go vet", out.returncode == 0, out.stdout.strip()[-2000:])
bad = []
for path in sorted(HERE.rglob("*.py")):
    try:
        compile(path.read_text(encoding="utf-8"), str(path), "exec")
    except SyntaxError as e:
        bad.append("%s:%s: %s" % (path, e.lineno, e.msg))
check("python", not bad, "\n".join(bad))

if os.name != "nt" and shutil.which("sed"):
    lines = [l for l in (HERE / "acceptance" / "mutation-check.sh").read_text().splitlines() if l.startswith("mutate ")]
    stale = []
    with tempfile.TemporaryDirectory() as work:
        for line in lines:
            done = subprocess.run(["sh", "-c", 'f() { printf "%s\\n%s\\n%s" "$1" "$2" "$3"; }; f ' + line[len("mutate "):]],
                                  stdout=subprocess.PIPE, text=True)
            name, rel, expr = (done.stdout.split("\n") + ["", "", ""])[:3]
            copy = pathlib.Path(work, "x.go")
            shutil.copy(SRC / rel, copy)
            subprocess.run(["sed", "-i.bak", expr, str(copy)], check=False)
            if copy.read_bytes() == (SRC / rel).read_bytes():
                stale.append(name)
    check("mutations", not stale, "these no longer change the source they name: " + ", ".join(stale))

sys.exit(1 if failed else 0)
