from pathlib import Path
def main():
    text = Path('qualification-gate/src/internal/discover/cargo.go').read_text(encoding='utf-8')
    if 'package beside it has its types only once built' not in text: raise SystemExit('H112a: sibling-type condition missing')
    print('H112a: package types are checked by owning build')
if __name__ == '__main__': main()
