from pathlib import Path
def main():
    text = Path('qualification-gate/src/e2e/harness_test.go').read_text(encoding='utf-8')
    if '50 * time.Minute' not in text: raise SystemExit('H111a: extended queue guard missing')
    print('H111a: test limits permit app builds ahead')
if __name__ == '__main__': main()
