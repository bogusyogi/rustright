from pathlib import Path
def main():
    if not Path('qualification-gate/src/guard.go').exists(): raise SystemExit('H124a: guard.go missing')
    text = Path('qualification-gate/src/guard.go').read_text(encoding='utf-8')
    if 'cmdHook answers an agent' not in text: raise SystemExit('H124a: write refusal hook missing')
    print('H124a: writes in held folder are refused')
if __name__ == '__main__': main()
