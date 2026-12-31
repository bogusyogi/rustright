from pathlib import Path

def main():
    s = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
    waited = ('run.waited += now() - asked' in s or
              'defer func() { r.waited += now() - asked }()' in s)
    if not waited or '"crates_built": built' not in s or '"crates_reused": reused' not in s:
        raise SystemExit('H088: same-repository wait or crate cache totals are absent from build record')

if __name__ == '__main__': main()
