#!/usr/bin/env python3
"""Prepare or publish Gate from attested hosted products and local RightKit receipts."""
import argparse
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import tempfile
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parent))
from release_evidence import (HEX40, TARGETS, checkout, digest, git,
                              release_settings, require, stored, verify_archive, verify_gate)

ROOT = Path("/Volumes/D/claude/rustright")
RIGHTKIT = ROOT.parent / "rightkit"
SCRATCH = Path("/Volumes/D/scratch")
sys.path.insert(0, str(Path(__file__).resolve().parent / "qualification"))
from hosted import latest, verify


def call(args, **kw):
    return subprocess.run([str(x) for x in args], check=True, **kw)


def capture(args, **kw):
    return call(args, stdout=subprocess.PIPE, text=True, **kw).stdout.strip()


def remote(command):
    return capture(["ssh", "-o", "BatchMode=yes", "win", command])


def transfer(src, dst):
    call(["scp", "-q", src, dst])


def safe_remote(value):
    require(re.fullmatch(r"[A-Za-z]:/[A-Za-z0-9_./-]+", value)
            and all(x not in ("", ".", "..") for x in value[3:].split("/")), "invalid Dell path")
    return value


def dell_action(action, folder, a):
    require(action in ("prepare", "make") and re.fullmatch(r"D:/scratch/rr-release-[0-9a-f]{32}", folder),
            "invalid Dell action")
    command = (f"py -3.11 -I -B {folder}/release-dell.py --action {action} --folder {folder} "
               f"--sha {a.sha} --rightkit {a.rightkit} --version {a.version} "
               f"--gate {safe_remote(a.dell_gate)} --gate-sha256 {a.dell_gate_sha256} "
               f"--rightkit-home {safe_remote(a.dell_rightkit_home)}")
    # RightKit's Windows signing needs the signed-in desktop, including catalog signing.
    return call(["win", "--desktop", command]) if action == "make" else remote(command)


def sign_manifest(tool, out):
    # Stream the key directly to RightKit. Never capture or write it.
    source = subprocess.Popen(["security", "find-generic-password", "-s", "rustright-posix-manifest-p256",
                               "-a", "rustright-posix-ecdsa-v1", "-w"], stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL)
    decode = subprocess.Popen(["base64", "-D"], stdin=source.stdout, stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL)
    source.stdout.close()
    try:
        result = subprocess.run([str(tool), "sign", "--key-stdin", "--out", str(out),
                                 str(ROOT / "right-direct.json")], stdin=decode.stdout, check=False)
    finally:
        decode.stdout.close()
        decode_code, source_code = decode.wait(), source.wait()
    require(result.returncode == decode_code == source_code == 0, "manifest signing failed")


def verify_remote_release(sha, version):
    require(capture(["gh", "api", "repos/bogusyogi/rustright/commits/main", "--jq", ".sha"]) == sha,
            "remote main changed")
    refs = json.loads(capture(["gh", "api", f"repos/bogusyogi/rustright/git/matching-refs/tags/v{version}"]))
    require(isinstance(refs, list) and all(r["ref"] != f"refs/tags/v{version}" for r in refs),
            "release tag already exists")


def verify_assets(out, commit, version, inputs):
    names = {"checksums.json", "release-manifest.json", "release-manifest.cat", "release-manifest.sig",
             "install.sh", "install.ps1"}
    for target in TARGETS:
        ext = "zip" if target.startswith("windows") else "tar.gz"
        names.update((f"rustright-{version}-{target}.{ext}", f"sbom-{target}.cdx.json",
                      f"provenance-{target}.intoto.jsonl"))
    require({p.name for p in out.iterdir()} == names and all(p.is_file() and not p.is_symlink()
            for p in out.iterdir()), "unexpected release files")
    m = json.loads((out / "release-manifest.json").read_bytes())
    require(m["sourceCommit"] == commit and m["version"] == version and m["product"] == "rustright",
            "manifest identity mismatch")
    require(digest(out / "checksums.json") == m["checksumsSha256"], "checksum list changed")
    checks = json.loads((out / "checksums.json").read_bytes())["assets"]
    require(set(checks) == names - {"checksums.json", "release-manifest.json", "release-manifest.cat",
                                   "release-manifest.sig", "install.sh", "install.ps1"}
            and all(digest(out / n) == h for n, h in checks.items()), "asset checksum mismatch")
    require(len(m["assets"]) == len(TARGETS) and {x["target"] for x in m["assets"]} == set(TARGETS),
            "incomplete target list")
    for asset in m["assets"]:
        target = asset["target"]
        ext = "zip" if target.startswith("windows") else "tar.gz"
        require(asset["name"] == f"rustright-{version}-{target}.{ext}", "archive target mismatch")
        verify_archive(out / asset["name"], target, inputs[target])
        require(checks[asset["name"]] == asset["sha256"]
                and checks[asset["sbomName"]] == asset["sbomSha256"]
                and checks[asset["provenanceName"]] == asset["provenanceSha256"],
                "archive or evidence does not match manifest")
    return sorted(names)


def main():
    ap = argparse.ArgumentParser()
    for name in ("sha", "rightkit", "version", "mac-gate", "mac-gate-sha256",
                 "mac-rightkit-home", "dell-gate", "dell-gate-sha256",
                 "dell-rightkit-home"):
        ap.add_argument("--" + name, required=True)
    mode = ap.add_mutually_exclusive_group()
    mode.add_argument("--prepare", action="store_true")
    mode.add_argument("--publish", action="store_true")
    a = ap.parse_args()
    require(sys.platform == "darwin" and platform.machine() in ("arm64", "x86_64"), "run on Mac")
    require(HEX40.fullmatch(a.sha) and HEX40.fullmatch(a.rightkit)
            and re.fullmatch(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)", a.version),
            "invalid release identity")
    require(re.fullmatch(r"[0-9a-f]{64}", a.dell_gate_sha256), "invalid Dell Gate digest")
    safe_remote(a.dell_gate)
    safe_remote(a.dell_rightkit_home)
    gate = verify_gate(a.mac_gate, a.mac_gate_sha256)
    rk_home = Path(a.mac_rightkit_home)
    checkout(ROOT, a.sha)
    settings_sha = release_settings(ROOT / "right-direct.json")
    checkout(RIGHTKIT, a.rightkit)
    require(git(ROOT, "branch", "--show-current") == "main"
            and git(ROOT, "rev-parse", "origin/main") == a.sha, "Gate must be at origin/main")
    rk = stored(gate, rk_home, RIGHTKIT, a.rightkit, "r2-upload-go")
    package, direct = rk["bin/right-package"], rk["bin/right-direct"]
    if not (a.prepare or a.publish):
        verify(a.sha, version=a.version)
        print("Hosted products & Mac RightKit receipts verified. Dell is checked during preparation. Use --prepare or --publish.")
        return
    if a.publish:
        verify_remote_release(a.sha, a.version)
    with tempfile.TemporaryDirectory(prefix="rr-release-", dir=SCRATCH) as tmp:
        tmp = Path(tmp)
        native = tmp / "native"
        evidence = Path(tempfile.mkdtemp(prefix="gate-native-receipts-", dir=SCRATCH))
        print(f"Retained Gate evidence in {evidence}")
        proof = verify(a.sha, evidence, a.version)
        (evidence / "qualification.json").write_text(json.dumps(proof, indent=2) + "\n")
        def recheck(folder):
            require(checkout(ROOT, a.sha) == proof["tree"] and latest(a.sha, True) == proof["run"],
                    "Gate qualification changed during preparation")
            for target, expected in proof["products"].items():
                path = folder / target / "bin" / ("gate.exe" if target.startswith("windows") else "gate")
                require(path.is_file() and not path.is_symlink() and digest(path) == expected,
                        f"CI product changed for {target}")
        inputs = {}
        for target in TARGETS:
            shutil.copytree(evidence / target, native / target)
        folder = "D:/scratch/rr-release-" + uuid.uuid4().hex
        remote(f'powershell -NoProfile -NonInteractive -Command "New-Item -ItemType Directory -Path {folder} -ErrorAction Stop | Out-Null"')
        try:
            for name in ("release-dell.py", "release_evidence.py"):
                transfer(ROOT / "tools" / name, f"win:{folder}/{name}")
            transfer(ROOT / "right-direct.json", f"win:{folder}/right-direct.json")
            dell_action("prepare", folder, a)
            mac = [native / t / "bin/gate" for t in TARGETS if t.startswith("macos")]
            verify_gate(gate, a.mac_gate_sha256)
            rk = stored(gate, rk_home, RIGHTKIT, a.rightkit, "r2-upload-go")
            package, direct = rk["bin/right-package"], rk["bin/right-direct"]
            recheck(native)
            call([package, "sign", *mac])
            call([package, "notarize", *mac])
            for p in mac:
                call(["codesign", "--verify", "--strict", "--all-architectures", p])
            # Signing changes the Mac binaries. Send hashes of the signed bytes.
            for t in TARGETS:
                src = native / t / "bin" / ("gate.exe" if t.startswith("windows") else "gate")
                inputs[t] = digest(src)
                if not t.startswith("macos"):
                    require(inputs[t] == proof["products"][t], "unsigned CI product changed")
                transfer(src, f"win:{folder}/native/{t}/bin/{src.name}")
            (tmp / "native-inputs.json").write_text(json.dumps(inputs, sort_keys=True))
            transfer(tmp / "native-inputs.json", f"win:{folder}/native-inputs.json")
            dell_action("make", folder, a)
            signed = tmp / "gate.exe"
            transfer(f"win:{folder}/native/windows-x86_64/bin/gate.exe", signed)
            inputs["windows-x86_64"] = digest(signed)
            out = tmp / "out"
            out.mkdir()
            call(["scp", "-q", "-r", f"win:{folder}/out/.", out])
            verify_gate(gate, a.mac_gate_sha256)
            rk = stored(gate, rk_home, RIGHTKIT, a.rightkit, "r2-upload-go")
            recheck(evidence)
            require(release_settings(ROOT / "right-direct.json") == settings_sha,
                    "release settings changed during preparation")
            for target in TARGETS:
                ext = "zip" if target.startswith("windows") else "tar.gz"
                verify_archive(out / f"rustright-{a.version}-{target}.{ext}", target, inputs[target])
            sign_manifest(rk["bin/right-direct"], out)
            names = verify_assets(out, a.sha, a.version, inputs)
            # Keep verified public file digests after the temporary assets are removed.
            (evidence / "asset-digests.json").write_text(
                json.dumps({n: digest(out / n) for n in names}, indent=2, sort_keys=True) + "\n")
            if a.publish:
                verify_gate(gate, a.mac_gate_sha256)
                recheck(evidence)
                stored(gate, rk_home, RIGHTKIT, a.rightkit, "r2-upload-go")
                verify_remote_release(a.sha, a.version)
                call(["gh", "release", "create", f"v{a.version}", *[out / n for n in names],
                      "--repo", "bogusyogi/rustright", "--target", a.sha, "--title",
                      f"RustRight Gate {a.version}", "--notes", f"Gate {a.version} at {a.sha}."])
            else:
                saved = SCRATCH / ("rr-prepared-" + uuid.uuid4().hex)
                shutil.copytree(out, saved)
                print(f"Prepared assets: {saved}")
        finally:
            # The UUID folder was created by this invocation and contains only its files.
            remote(f'powershell -NoProfile -NonInteractive -Command "Remove-Item -LiteralPath {folder} -Recurse -Force -ErrorAction Stop"')


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, OSError, ValueError, KeyError, subprocess.CalledProcessError) as e:
        print(f"release: {e}", file=sys.stderr)
        sys.exit(1)
