"""Windows-only console observations in a disposable, interactive QA session."""
import ctypes
from ctypes import wintypes as w
import json
import os
from pathlib import Path
import secrets
import shutil
from threading import Event, Thread
import time

from consumer_support import Blocked

IDS = ["RK-CONSOLE-P", "RK-CONSOLE-N"]


def extra_cases():
    cases = []
    for cid, polarity, title in zip(IDS, ("positive", "negative"), (
            "A successful managed background build and named QA open no console",
            "Changing just the child's console creation flag produces a visible owned window")):
        cases.append(dict(id=cid, title=title, action=title, expected=title, group_id="F04",
                          polarity=polarity, record_ids=["L85"], execution_kind="interactive-host",
                          setup="An operator-selected disposable Windows desktop and the real packed RightKit entry.",
                          platforms=["windows-interactive"], paired_case_id=IDS[1-IDS.index(cid)],
                          oracle="A live EVENT_OBJECT_SHOW hook and child PID, console handle, visibility and named QA ledger.",
                          implementation=dict(status="implemented", file="consumers/desktop.py",
                                              function="journey_desktop", test_ids=[cid])))
    return cases


class Observer:
    """The thread that registers an out-of-context event hook must pump messages."""
    def __init__(self):
        self.events = []
        self.failure = ""
        self.ready, self.done = Event(), Event()
        self.worker = Thread(target=self.pump, daemon=True)

    def __enter__(self):
        self.worker.start()
        if not self.ready.wait(5) or self.failure:
            self.done.set()
            raise Blocked(self.failure or "Windows event hook did not start")
        return self

    def __exit__(self, *args):
        self.done.set()
        self.worker.join(5)
        if self.worker.is_alive() or self.failure:
            raise RuntimeError(self.failure or "Windows event hook did not terminate")

    def pump(self):
        try:
            user = ctypes.WinDLL("user32", use_last_error=True)
            kernel = ctypes.WinDLL("kernel32", use_last_error=True)
            def api(name, result, *types):
                f = getattr(user, name)
                f.restype, f.argtypes = result, types
                return f
            def object_name(handle):
                buffer, size = ctypes.create_unicode_buffer(256), w.DWORD()
                if not api("GetUserObjectInformationW", w.BOOL, w.HANDLE, ctypes.c_int, ctypes.c_void_p,
                           w.DWORD, ctypes.POINTER(w.DWORD))(handle, 2, buffer, ctypes.sizeof(buffer), ctypes.byref(size)):
                    raise ctypes.WinError(ctypes.get_last_error())
                return buffer.value

            station = api("GetProcessWindowStation", w.HANDLE)()
            own = api("GetThreadDesktop", w.HANDLE, w.DWORD)(kernel.GetCurrentThreadId())
            desktop = api("OpenInputDesktop", w.HANDLE, w.DWORD, w.BOOL, w.DWORD)(0, False, 1)
            if not desktop:
                raise Blocked("No Windows input desktop")
            try:
                self.session = dict(station=object_name(station), desktop=object_name(desktop),
                                    observer_desktop=object_name(own))
                if (self.session["station"].lower() != "winsta0" or
                        self.session["observer_desktop"] != self.session["desktop"]):
                    raise Blocked("The observer does not own the interactive input desktop")
            finally:
                api("CloseDesktop", w.BOOL, w.HANDLE)(desktop)

            name = api("GetClassNameW", ctypes.c_int, w.HWND, w.LPWSTR, ctypes.c_int)
            owner = api("GetWindowThreadProcessId", w.DWORD, w.HWND, ctypes.POINTER(w.DWORD))
            visible = api("IsWindowVisible", w.BOOL, w.HWND)
            callback = ctypes.WINFUNCTYPE(None, w.HANDLE, w.DWORD, w.HWND, w.LONG, w.LONG, w.DWORD, w.DWORD)

            @callback
            def show(hook, event, hwnd, obj, item, thread, tick):
                if not hwnd or obj != 0 or item != 0:
                    return
                buf, pid = ctypes.create_unicode_buffer(128), w.DWORD()
                name(hwnd, buf, len(buf))
                # Store no window titles, screenshots, or unrelated application text.
                if buf.value in {"ConsoleWindowClass", "CASCADIA_HOSTING_WINDOW_CLASS", "PseudoConsoleWindow"}:
                    owner(hwnd, ctypes.byref(pid))
                    self.events.append(dict(event=event, hwnd=hwnd, host_pid=pid.value, tick=tick,
                                            kind=buf.value, visible=bool(visible(hwnd))))

            hook = api("SetWinEventHook", w.HANDLE, w.DWORD, w.DWORD, w.HMODULE, callback,
                       w.DWORD, w.DWORD, w.DWORD)(0x8002, 0x8002, None, show, 0, 0, 0)
            if not hook:
                raise ctypes.WinError(ctypes.get_last_error())
            try:
                msg = w.MSG()
                pump = api("PeekMessageW", w.BOOL, ctypes.POINTER(w.MSG), w.HWND, w.UINT, w.UINT, w.UINT)
                self.ready.set()
                while not self.done.wait(.005):
                    while pump(ctypes.byref(msg), None, 0, 0, 1):
                        user.TranslateMessage(ctypes.byref(msg))
                        user.DispatchMessageW(ctypes.byref(msg))
            finally:
                api("UnhookWinEvent", w.BOOL, w.HANDLE)(hook)
        except Exception as exc:
            self.failure = str(exc)
            self.ready.set()


CHILD = """
import ctypes, json, os, sys, time
from pathlib import Path
kernel, user = ctypes.windll.kernel32, ctypes.windll.user32
kernel.GetConsoleWindow.restype = ctypes.c_void_p
hwnd = kernel.GetConsoleWindow()
processes = (ctypes.c_uint32 * 32)()
count = kernel.GetConsoleProcessList(processes, 32)
time.sleep(.2)
visible = bool(hwnd and user.IsWindowVisible(ctypes.c_void_p(hwnd)))
result = dict(pid=os.getpid(), parent=os.getppid(), processes=list(processes[:count]),
              hwnd=hwnd, visible=visible, nonce=sys.argv[2])
Path(sys.argv[1]).write_text(json.dumps(result))
time.sleep(.6)
"""
PROBE = """
import subprocess
child = subprocess.Popen([sys.executable, "-I", "-c", {child!r}, str(ledger)+".window", {nonce!r}],
                         creationflags=subprocess.{flag})
if child.wait(timeout=10):
    raise RuntimeError("console witness exited unsuccessfully")
with ledger.open("a", encoding="utf-8") as f:
    f.write(json.dumps(dict(label="probe", pid=os.getpid(), child=child.pid))+"\\n")
"""


def journey_desktop(r):
    if os.name != "nt":
        for cid in IDS:
            r.finish(cid, "not_run", "Requires an interactive Windows host")
        return
    if not r.interactive:
        raise Blocked("A disposable interactive Windows session and --interactive-windows are required")
    from packaged import Fixture, WS, pack_release
    f = Fixture(r, *pack_release(r))
    account = r.out / "managed-account"
    local = account / "Local"
    f.env.update(GITHUB_ACTIONS="", RK_GATE="", HOME=str(account), USERPROFILE=str(account), LOCALAPPDATA=str(local))
    f.bin = local / "RustRight" / "bin" / "gate.exe"
    f.bin.parent.mkdir(parents=True)
    shutil.copy2(r.gate, f.bin)
    producer = f.repo / "package_producer.py"
    original = producer.read_text(encoding="utf-8")
    nonce = secrets.token_hex(16)
    proof = Path(str(f.ledger) + ".window")
    observations = []
    with f.services():
        for cid, flag in zip(IDS, ("CREATE_NO_WINDOW", "CREATE_NEW_CONSOLE")):
            producer.write_text(original + PROBE.format(child=CHILD, nonce=nonce, flag=flag), encoding="utf-8")
            f.commit_qa("initial")
            proof.unlink(missing_ok=True)
            before = len(f.events())
            with Observer() as observer:
                rc, response = f.door("compile", WS)
                time.sleep(.25)
            work = [json.loads(s) for s in f.ledger.read_text(encoding="utf-8").splitlines()][before:]
            witness = json.loads(proof.read_bytes())
            if (not f.passed(rc, response) or f.events()[before:] != ["build","probe","test","body","pass"]
                    or witness["nonce"] != nonce or work[1]["child"] != witness["pid"]
                    or witness["parent"] != work[0]["pid"] or work[1]["pid"] != work[0]["pid"]):
                raise RuntimeError("Missing named QA, owned workload, or matching child identity")
            observed = dict(case=cid, flag=flag, child=witness, workload=work, desktop=observer.session,
                            events=observer.events, commit=f.commit, gate=f.gate_sha, archive=f.sha)
            r.record(observed)
            observations.append(observed)
    good, fault = observations
    child = fault["child"]
    detected = bool(child["visible"] and child["pid"] in child["processes"] and
                    any(e["visible"] and e["hwnd"] == child["hwnd"] for e in fault["events"]))
    if not detected:
        raise Blocked("Could not correlate the deliberate visible console with its owned child and SHOW event")
    # A SHOW event can describe a window that already disappeared by callback time.
    quiet = not good["events"] and not good["child"]["visible"]
    r.check(IDS[0], quiet, good)
    if quiet:
        r.check(IDS[1], detected, fault)
        for cid in IDS:
            r.rows[cid]["interactive_host_witness"] = True
    else:
        r.block(IDS[1], "The valid background path displayed a console")
