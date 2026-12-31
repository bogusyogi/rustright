from pathlib import Path

text = Path("qualification-gate/src/e2e/helpers_test.go").read_text(encoding='utf-8')
if "list, _ := doc[\"checks\"].([]any)" not in text:
    print("H050b: absent checks response still panics in helper")
    raise SystemExit(1)
