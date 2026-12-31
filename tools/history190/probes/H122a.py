from pathlib import Path
def main():
    text = Path('qualification-gate/src/e2e/journey_queue_test.go').read_text(encoding='utf-8')
    if 'an edit under a build does not stop it: it ends' not in text and 'an edit does not stop a build: it ends and names the files and stores no pass' not in text: raise SystemExit('H122a: edited-build journey missing')
    print('H122a: edited journey retains edit')
if __name__ == '__main__': main()
