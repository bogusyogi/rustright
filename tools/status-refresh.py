#!/usr/bin/env python3
"""Regenerates the live block of STATUS.md and re-stamps PENDING.md. Read-only towards the brokers."""
import json, os, time, subprocess, datetime, re, sys, collections
REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
HOME = os.path.expanduser("~")
C = f"{HOME}/Library/Application Support/RustRight/build-control"  # the control root (managed-roots contract, 2026-11-04); RightKit/build-control before the migration
if not os.path.isdir(C): C = f"{HOME}/Library/Application Support/RightKit/build-control"
RT = f"{HOME}/Library/Application Support/RustRight"  # the runtime root: final path, apart from the control root
def run(cmd, timeout=40):
    try: return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout).stdout
    except Exception: return ""
def now(): return datetime.datetime.now().astimezone().isoformat(timespec="seconds")
def summarize(text):
    try: d = json.loads(text.strip().splitlines()[0])
    except Exception: return None
    if d.get("unavailable") or d.get("code"): return {"serving": False, "code": d.get("code")}
    f = d.get("inFlight", []); c = collections.Counter(j.get("state") for j in f)
    oldest = None
    q = [j for j in f if j.get("state") == "QUEUED" and j.get("submittedAt")]
    if q:
        t = min(datetime.datetime.fromisoformat(j["submittedAt"].replace("Z", "+00:00")) for j in q)
        oldest = int((datetime.datetime.now(datetime.timezone.utc) - t).total_seconds() // 60)
    return {"serving": True, "running": c.get("RUNNING", 0), "queued": c.get("QUEUED", 0), "oldest": oldest}
def mac():
    try: v = json.load(open(f"{RT}/runtime/runtime-manifest.json"))["version"]
    except Exception: v = "unknown"
    s = summarize(run([f"{RT}/runtime/rustright", "list"]))
    # Physically free space in the APFS container, in GiB with one decimal (what `df` reports). macOS's own
    # "available" figure is far larger because it counts purgeable space (local snapshots); a write can only
    # count on the physical figure, so that is the one reported and the one the 10 GiB rule uses.
    try:
        st = os.statvfs("/System/Volumes/Data")
        free = f"{st.f_bavail * st.f_frsize / 2**30:.1f}"
    except Exception:
        free = "?"
    return v, s, free
# The runtime root is resolved on the host in the order the roots are: RUSTRIGHT_RUNTIME_ROOT, the internal-drive default, then the pre-migration D: root.
XPS_RUNTIME = "$r = @($env:RUSTRIGHT_RUNTIME_ROOT, \"$env:LOCALAPPDATA\\RustRight\", 'D:\\.rustright') | Where-Object { $_ -and (Test-Path \"$_\\runtime\\runtime-manifest.json\") } | Select-Object -First 1; "
XPS_PROBE = ["ssh", "-o", "ConnectTimeout=15", "win", XPS_RUNTIME + "(Get-Content \"$r\\runtime\\runtime-manifest.json\" -Raw | ConvertFrom-Json).version; rustright list 2>&1 | Select-Object -First 1; [math]::Round((Get-PSDrive D).Free/1GB)"]
def xps():
    out = run(XPS_PROBE, timeout=60)
    lines = [l for l in out.splitlines() if l.strip()]
    # One ssh call that does not answer is the link, not the broker: try twice more before saying so, and
    # then say only what is known. "Unreachable" read as "the broker is down" on 12 October when it was serving.
    for _ in range(2):
        if len(lines) >= 3: break
        time.sleep(10)
        out = run(XPS_PROBE, timeout=60)
        lines = [l for l in out.splitlines() if l.strip()]
    if len(lines) < 3: return "no ssh answer in 3 tries (broker not checked)", None, "?"
    return lines[0].strip(), summarize(lines[1]), lines[-1].strip()
def cell(s):
    if s is None: return "no answer"
    if not s["serving"]: return f"NOT SERVING ({s.get('code')})"
    o = f", oldest queued {s['oldest']} min" if s.get("oldest") is not None else ""
    return f"serving: {s['running']} running, {s['queued']} queued{o}"
mv, ms, mfree = mac(); xv, xs, xfree = xps()
live = f"""<!-- live:start -->
| | Mac | XPS (Dell) |
|---|---|---|
| Broker build | `{mv}` | `{xv}` |
| State | {cell(ms)} | {cell(xs)} |
| Free disk | internal {mfree} GiB physically free | D: {xfree} GB |
<!-- live:end -->"""
p = os.path.join(REPO, "STATUS.md"); s = open(p).read()
s = re.sub(r"<!-- live:start -->.*?<!-- live:end -->", live, s, flags=re.S)
s = re.sub(r"\ALast updated: .*", f"Last updated: {now()}", s)
open(p, "w").write(s)
p = os.path.join(REPO, "PENDING.md")
if os.path.exists(p):
    s = open(p).read(); s = re.sub(r"\ALast updated: .*", f"Last updated: {now()}", s); open(p, "w").write(s)
print(now(), mv, cell(ms), "|", xv, cell(xs))
