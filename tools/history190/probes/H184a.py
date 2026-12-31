from pathlib import Path

text = "\n".join(p.read_text(encoding="utf-8") for p in Path("qualification-gate/src").rglob("*.go"))
if "key[1] == ':'" not in text or "strings.ToLower(key[:1])" not in text:
    print("H184a: Windows drive-letter result key is not normalized")
    raise SystemExit(1)
