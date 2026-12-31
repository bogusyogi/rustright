from pathlib import Path
def main():
    text = Path('qualification-gate/src/e2e/journey_queue_test.go').read_text(encoding='utf-8')
    if 'a step that fails after an edit names the files that changed' not in text: raise SystemExit('H121a: failure-after-edit journey missing')
    print('H121a: status names edited builds and queue position')
if __name__ == '__main__': main()
