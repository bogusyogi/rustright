from pathlib import Path

def fail(message):
    print("H350: " + message)
    raise SystemExit(1)

fetch = Path("qualification-gate/src/fetch.go").read_text(encoding='utf-8')
broker = Path("qualification-gate/src/broker.go").read_text(encoding='utf-8')
for token, source in (
    ('const goSilent, goAnswerS =', fetch),
    ('capture(c, time.Duration(min(left, goAnswerS)*float64(time.Second)))', fetch),
    ('return "", goSilent', fetch),
):
    if token not in source:
        fail("silent Go handling contract missing: " + token)
if 'if silent = !ok; ok && code == 0 {' not in fetch and 'silent = either(' not in fetch:
    fail("silent probe result is not retained")
if 'if silent {' not in fetch and 'else if silent {' not in fetch:
    fail("silent result is not reported")
if 'goProbe(' not in broker and 'capture(c, time.Duration(min(left, goAnswerS)*float64(time.Second)))' not in broker:
    fail("workspace Go probe does not use bounded silent handling")
