from pathlib import Path

text = Path("qualification-gate/src/e2e/journey_refusals_test.go").read_text(encoding='utf-8')
for needle in ('{"preflight", ".", "more"}', '{"build", ".", "more", "--workspace", "alpha"}', '{"stored", ".", "more"}'):
    if needle not in text:
        print("H052c: second-folder refusal scenario is missing")
        raise SystemExit(1)
if 'code != 2' not in text or 'strings.Contains(said, `"status": "pass"`)' not in text:
    print("H052c: refusal does not assert non-success")
    raise SystemExit(1)
