from pathlib import Path

text = Path("qualification-gate/src/cli.go").read_text(encoding='utf-8')
has_status = 'str(scope, "status") == "pass"' in text or 'str(doc, "status") == "pass"' in text
has_named = 'strs(scope["named"])' in text or 'strs(doc["named"])' in text
if text.count("classAPassed(") < 2 or not has_status or not has_named:
    print("H056a: grouped stored preflight fallback is missing")
    raise SystemExit(1)
