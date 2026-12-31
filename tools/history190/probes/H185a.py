from pathlib import Path

path = Path("qualification-gate/src/testexe_test.go")
text = path.read_text(encoding="utf-8") if path.exists() else ""
if "filepath.ToSlash(t.TempDir())" not in text:
    print("H185a: test executable log paths are not slash-normalized")
    raise SystemExit(1)
