from pathlib import Path

def main():
    cfg = Path('qualification-gate/src/config.go').read_text(encoding='utf-8')
    stages = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
    if 'Parallel' not in cfg or 'r.cfg.Parallel' not in stages:
        raise SystemExit('H076a: explicit repository parallel_tests option is absent from scheduling')

if __name__ == '__main__': main()
