from pathlib import Path

text = Path('qualification-gate/src/e2e/journey_checks_test.go').read_text(encoding='utf-8')
old = 'sha = j.commit("committed again") // and an edit of the same size, in the same second'
new = 'j.write("src/a.txt", "committed again\\n")\n\t\tsha = j.commit("committed again")\n\t\tj.write("src/a.txt", "committed AGAIN\\n")'
if old in text or new not in text:
    print('H131: same-second fixture does not commit first value before editing it')
    raise SystemExit(1)
