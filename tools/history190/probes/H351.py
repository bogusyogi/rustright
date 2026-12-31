from pathlib import Path

def fail(message):
    print("H351: " + message)
    raise SystemExit(1)

classa = Path("qualification-gate/src/classa.go").read_text(encoding='utf-8')
stages = Path("qualification-gate/src/stages.go").read_text(encoding='utf-8')
broker = Path("qualification-gate/src/broker.go").read_text(encoding='utf-8')
for token, source in (
    ("func historyOf(repo, sha, trunk string) (string, error)", classa),
    ('return sha + ":" + trunk + ":" + head, err', classa),
    ("func (r *stageRun) holdHistory() (err error)", stages),
    ('r.cfg.history, err = historyOf(r.repo, r.sha, r.trunk)', stages),
    ('"trunk": r.trunk', stages),
    ('cfg.history = str(job, "history")', broker),
):
    if token not in source:
        fail("history identity binding contract missing: " + token)
