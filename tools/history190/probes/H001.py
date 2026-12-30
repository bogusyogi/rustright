from pathlib import Path

def main():
    broker = Path('qualification-gate/src/broker.go').read_text(encoding='utf-8')
    exe = Path('qualification-gate/src/testexe.go').read_text(encoding='utf-8')
    pipeline = Path('qualification-gate/src/pipeline.go').read_text(encoding='utf-8')
    # 0.6.37's first implementation gates the automatic doctest on a matching
    # declared step. Later code folds that identity into keyedCmd. Both retain
    # the locked invocation.
    if not ('.docStep(' in broker or 'doctests --locked' in pipeline) or '--locked' not in exe:
        raise SystemExit('H001: library doctest was not keyed and run exactly once with --locked')

if __name__ == '__main__':
    main()
