"""Shared process recorder for real RightKit operations."""
import json
import os
from pathlib import Path
import subprocess


class Blocked(Exception):
    """A required dependency, host or upstream phase is unavailable."""


class Journey:
    def __init__(self, args, name, cases, rows):
        self.root = args.rightkit
        self.native = args.native
        self.interactive = args.interactive_windows
        self.product, self.product_commit, self.product_config = args.disposable_product, args.product_commit, args.product_config
        self.gate = args.gate
        self.standard = args.standard
        self.commit = args.candidate_commit
        self.pin = args.rightkit_commit
        self.out = args.out / name
        self.out.mkdir()
        self.env = {k: v for k, v in os.environ.items()
                    if k not in ('GH_TOKEN', 'GITHUB_TOKEN', 'NPM_TOKEN', 'AWS_SECRET_ACCESS_KEY')}
        self.cases = cases
        self.rows = rows
        self.logs = []

    def record(self, data):
        path = self.out / f'{len(self.logs):03}.json'
        path.write_text(json.dumps(data, indent=2, default=str) + '\n', encoding='utf-8')
        self.logs.append(path.relative_to(self.out.parent).as_posix())

    def run(self, argv, cwd=None, env=None, timeout=120):
        cwd = Path(cwd or self.root)
        argv = list(map(str, argv))
        try:
            proc = subprocess.run(argv, cwd=cwd, env={**self.env, **(env or {})},
                                  creationflags=subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0,
                                  timeout=timeout, capture_output=True, encoding='utf-8', errors='replace')
        except (OSError, subprocess.TimeoutExpired) as exc:
            self.record(dict(argv=argv, cwd=cwd, error=str(exc)))
            raise
        self.record(dict(argv=argv, cwd=cwd, exit_code=proc.returncode,
                         stdout=proc.stdout, stderr=proc.stderr))
        return proc

    def finish(self, cid, status, observed):
        case = self.cases[cid]
        if cid in self.rows:
            raise ValueError('Repeated consumer result ' + cid)
        self.record(dict(case_id=cid, status=status, observed=observed))
        self.rows[cid] = dict(case_id=cid, status=status,
                              observed=observed if case.get("execution_kind") == "installed-application" else str(observed),
                              group_id=case['group_id'], polarity=case['polarity'],
                              gate_mocked=False, evidence=self.logs.copy())

    def check(self, cid, condition, observed):
        self.finish(cid, 'pass' if condition else 'fail', observed)

    def block(self, cid, reason):
        self.finish(cid, 'blocked', reason)
