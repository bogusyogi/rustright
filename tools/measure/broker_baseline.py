"""Broker baseline: control-plane latency, trivial-job latency with per-phase breakdown, and 24 h event-log statistics.

usage: measure.py <client> <events.ndjson> <workspace> <label> [hours]
Prints one JSON document. Reads the event log; runs only `LIST` and `cargo --version` through the broker.
"""
import json, os, re, subprocess, sys, time, statistics, collections, datetime

client, events_path, workspace, label = sys.argv[1:5]
hours = float(sys.argv[5]) if len(sys.argv) > 5 else 24.0


def pct(values, p):
    if not values:
        return None
    values = sorted(values)
    k = (len(values) - 1) * p / 100
    lo, hi = int(k), min(int(k) + 1, len(values) - 1)
    return round(values[lo] + (values[hi] - values[lo]) * (k - lo), 1)


def summary(values):
    return {"n": len(values), "p50": pct(values, 50), "p95": pct(values, 95), "max": round(max(values), 1) if values else None}


def ms_since(t0):
    return (time.perf_counter() - t0) * 1000


out = {"label": label, "at": datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="seconds")}

# 1. Control plane: LIST round trip.
lat, tokens = [], None
for _ in range(50):
    t0 = time.perf_counter()
    r = subprocess.run([client, "list"], capture_output=True, text=True)
    lat.append(ms_since(t0))
    if r.returncode == 0 and tokens is None:
        try:
            tokens = json.loads(r.stdout)["broker"].get("tokens")
        except Exception:
            pass
out["list_ms"] = summary(lat)
out["tokens"] = tokens

# 2. Trivial job: `cargo --version`, end to end, then its phases from the event log.
ids, e2e = [], []
for _ in range(20):
    t0 = time.perf_counter()
    r = subprocess.run([client, "cargo", "--version"], capture_output=True, text=True, cwd=workspace)
    e2e.append(ms_since(t0))
    m = re.search(r"request ([0-9a-f-]{36})", r.stderr + r.stdout)
    if m:
        ids.append(m.group(1))
out["trivial_job_ms"] = summary(e2e)

# 3. Event log.
since = (datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%S")
phase = collections.defaultdict(dict)  # id -> {QUEUED: t, SCHEDULER_PERMIT: t, STARTED: t, TERMINAL: t}
meta = {}
types, refusals = collections.Counter(), collections.Counter()
recover, ready = [], []
starts = []
want = set(ids)


def t(at):
    return datetime.datetime.fromisoformat(at.replace("Z", "+00:00")).timestamp() * 1000


with open(events_path, encoding="utf-8", errors="replace") as f:
    for line in f:
        if '"at":"' not in line:
            continue
        try:
            e = json.loads(line)
        except ValueError:
            continue
        at = e.get("at", "")
        if at < since and e.get("id") not in want:
            continue
        kind = e.get("type")
        types[kind] += 1
        if kind == "ADMISSION_REJECTED":
            refusals[e.get("code") or "?"] += 1
        if kind == "RECOVERY_COMPLETE":
            recover.append(e.get("ms", 0))
        if kind in ("LISTENING", "BROKER_READY"):
            starts.append((kind, t(at)))
        jid = e.get("id")
        if jid and kind in ("QUEUED", "SCHEDULER_PERMIT", "STARTED", "TERMINAL"):
            phase[jid].setdefault(kind, t(at))
            if kind == "QUEUED":
                meta[jid] = {"command": (e.get("command") or "")[:60], "lane": e.get("lane")}
            if kind == "TERMINAL":
                meta.setdefault(jid, {})["status"] = e.get("status")

# LISTENING -> BROKER_READY: time from the endpoint opening to READY, per start.
for (k1, t1), (k2, t2) in zip(starts, starts[1:]):
    if k1 == "LISTENING" and k2 == "BROKER_READY":
        ready.append(t2 - t1)


def phases(selected):
    queue, start, run, total = [], [], [], []
    for jid in selected:
        p = phase.get(jid, {})
        if "QUEUED" in p and "SCHEDULER_PERMIT" in p:
            queue.append(p["SCHEDULER_PERMIT"] - p["QUEUED"])
        if "SCHEDULER_PERMIT" in p and "STARTED" in p:
            start.append(p["STARTED"] - p["SCHEDULER_PERMIT"])
        if "STARTED" in p and "TERMINAL" in p:
            run.append(p["TERMINAL"] - p["STARTED"])
        if "QUEUED" in p and "TERMINAL" in p:
            total.append(p["TERMINAL"] - p["QUEUED"])
    return {"queue_wait_ms": summary(queue), "permit_to_start_ms": summary(start), "run_ms": summary(run), "queued_to_terminal_ms": summary(total)}


out["trivial_job_phases"] = phases(ids)
window = [j for j, p in phase.items() if j not in want and "QUEUED" in p]
out["window_hours"] = hours
out["jobs_in_window"] = len(window)
out["all_jobs_phases"] = phases(window)
by_kind = collections.defaultdict(list)
for j in window:
    cmd = meta.get(j, {}).get("command", "")
    word = cmd.split()[1] if cmd.startswith("cargo ") and len(cmd.split()) > 1 else cmd.split()[0] if cmd else "?"
    by_kind[word].append(j)
out["by_command"] = {k: dict(phases(v), jobs=len(v)) for k, v in sorted(by_kind.items(), key=lambda kv: -len(kv[1]))[:8]}
out["terminal_status"] = dict(collections.Counter(meta[j].get("status") for j in window if meta.get(j, {}).get("status")))
out["refusals"] = dict(refusals.most_common())
out["event_counts_top"] = dict(types.most_common(20))
out["recovery_complete_ms"] = summary(recover)
out["listening_to_ready_ms"] = summary(ready)
print(json.dumps(out, indent=1))
