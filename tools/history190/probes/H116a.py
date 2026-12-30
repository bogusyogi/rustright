from pathlib import Path
def main():
    text = Path('qualification-gate/src/e2e/journey_machine_test.go').read_text(encoding='utf-8')
    if 'lint(0) + ", " + lint(0)' not in text: raise SystemExit('H116a: stored lint transition missing')
    print('H116a: stored lint result remains visible')
if __name__ == '__main__': main()
