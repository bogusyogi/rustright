from pathlib import Path
def main():
    text = Path('qualification-gate/src/classa.go').read_text(encoding='utf-8')
    if '"reason": "setup-failed"' not in text: raise SystemExit('H114a: setup failure reason missing')
    print('H114a: named checks retain scope')
if __name__ == '__main__': main()
