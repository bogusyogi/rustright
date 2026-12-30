from pathlib import Path
s = Path("qualification-gate/src/stages.go").read_text(encoding="utf-8")
if not ("tests <- i" in s and "testers.Wait()" in s and "tester()" in s or
        "compiled = append(compiled, i)" in s and 'part.job["in_line"]' in s and 'start()' in s):
    raise SystemExit("H004: no test handoff alongside sibling compiles")
