from pathlib import Path

def main():
    text = Path('qualification-gate/src/e2e/harness_test.go').read_text(encoding='utf-8')
    if 'removeShared(path, 10*time.Second, os.Remove)' not in text or 'could not be removed' not in text:
        raise SystemExit('H005: held Windows file cleanup drops the delete error or waits indefinitely')

if __name__ == '__main__':
    main()
