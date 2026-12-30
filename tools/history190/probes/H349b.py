from pathlib import Path

def fail(message):
    print("H349b: " + message)
    raise SystemExit(1)

fixture = Path("qualification-gate/src/e2e/testdata/teststep/main.go").read_text(encoding='utf-8')
broker = Path("qualification-gate/src/broker.go").read_text(encoding='utf-8')
if 'crate, file, _ := strings.Cut(string(edits), "\\n")' not in fixture:
    fail("edit fixture does not retain crate identity")
if 'strings.HasPrefix(args, "build -p "+crate+" ")' not in fixture:
    fail("compile edit is not scoped to the named crate")
if 'job["changed"] != nil' not in broker or 'either(job["changed"] != nil, "changed", "pass")' not in broker:
    fail("changed compile result could still be stored as a pass")
