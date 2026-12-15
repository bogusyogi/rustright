"""Own the process-independent compiler lock or deliberately wait for it."""
import os
import sys

def lock(file, block):
    file.seek(0)
    if os.name == "nt":
        import msvcrt
        msvcrt.locking(file.fileno(), msvcrt.LK_LOCK if block else msvcrt.LK_NBLCK, 1)
    else:
        import fcntl
        fcntl.flock(file.fileno(), fcntl.LOCK_EX | (0 if block else fcntl.LOCK_NB))

if __name__ == "__main__":
    with open(sys.argv[1], "a+b") as lane:
        if len(sys.argv) > 2:
            try:
                lock(lane, False)
            except OSError:
                print("contended", flush=True)
                lock(lane, True)
                print("released", flush=True)
            else:
                raise RuntimeError("expected a live independent owner")
        else:
            lock(lane, False)
            print("owned", flush=True)
            if sys.stdin.readline().strip() != "release":
                raise RuntimeError("lost parent")
