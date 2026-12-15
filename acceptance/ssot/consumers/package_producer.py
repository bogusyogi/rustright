"""Copy a real npm tarball into the build target and independently count work."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import time


label, source, output = sys.argv[1:]
ledger = Path(os.environ["ACCEPTANCE_LEDGER"])
with ledger.open("a", encoding="utf-8") as f:
    f.write(json.dumps({"kind": "start", "label": label, "pid": os.getpid(),
                        "time": time.time()}) + "\n")
dest = Path(os.environ["CARGO_TARGET_DIR"]) / output
dest.parent.mkdir(parents=True, exist_ok=True)
shutil.copyfile(source, dest)
print(json.dumps({"output": str(dest), "sha256": hashlib.sha256(dest.read_bytes()).hexdigest()}))
