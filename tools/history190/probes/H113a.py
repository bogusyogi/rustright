from pathlib import Path
def main():
    text = Path('qualification-gate/src/e2e/journey_checks_test.go').read_text(encoding='utf-8')
    if 'import (\n' not in text or '\t"sort"\n' not in text: raise SystemExit('H113a: workspace import block missing')
    print('H113a: workspace test import is retained')
if __name__ == '__main__': main()
