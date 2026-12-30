from pathlib import Path

def main():
    s = Path('qualification-gate/src/stages.go').read_text(encoding='utf-8')
    need = ('forecast(r.repo, strings.Join(asked, " "))',
            '"forecast_seconds": round3(expect)',
            '"worked_seconds": round3(took - waited)')
    if not all(x in s for x in need):
        raise SystemExit('H069: build does not forecast exact workspace history or separate queue wait')

if __name__ == '__main__': main()
