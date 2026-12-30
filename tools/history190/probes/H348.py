from pathlib import Path

def fail(message):
    print("H348: " + message)
    raise SystemExit(1)

config = Path("qualification-gate/src/config.go").read_text(encoding='utf-8')
broker = Path("qualification-gate/src/broker.go").read_text(encoding='utf-8')
stages = Path("qualification-gate/src/stages.go").read_text(encoding='utf-8')
for token, source in (
    ("type stepList func() (*Config, string, error)", config),
    ("read := sync.OnceFunc(func() { cfg, source, err = resolveConfig(repo, sha) })", config),
    ('list, _ := job["list"].(stepList)', broker),
    ("readOnce(r.repo, r.sha)", stages),
):
    if token not in source:
        fail("build step-list reuse contract missing: " + token)
if 'list, stepDigest, named := readOnce(r.repo, r.sha)' not in stages and 'parts, jobs, list := make([]part, len(selected)), make([]M, len(selected)), readOnce(r.repo, r.sha)' not in stages:
    fail("build does not retain one step-list closure")
