from pathlib import Path

text = Path("qualification-gate/src/failclosed_test.go").read_text(encoding='utf-8')
if 'strings.Replace(string(whole), key, "another", 1)' not in text or 'if cacheGet(key)' not in text or 'the next pass did not replace' not in text:
    print("H052a: broken-cache regression test is missing")
    raise SystemExit(1)
