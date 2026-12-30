from pathlib import Path

def fail(message):
    print("H347: " + message)
    raise SystemExit(1)

src = Path("qualification-gate/src/lints.go").read_text(encoding='utf-8')
required = (
    "broken, folders := map[string]bool{}, []string{}",
    "rest := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return broken[name] })",
    "if !l.clean[m[1]] {",
)
missing = [token for token in required if token not in src]
if "clean" not in src or "map[string]bool" not in src:
    missing.append("clean map[string]bool")
if missing:
    fail("joint lint does not isolate failed crates and preserve clean set: " + ", ".join(missing))
if "var crateLint = regexp.MustCompile" not in src or "--message-format=json" not in src:
    fail("joint lint command contract missing")
