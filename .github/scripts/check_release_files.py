#!/usr/bin/env python3
"""Checks a release candidate before its steps end: the five native archives RELEASING.md asks for, all of one version,
each with the digest checksums.json gives it. Standard library only (26 December 2026).

Usage: check_release_files.py ARCHIVES_DIR CHECKSUMS_JSON. Exit 0 when all is there; 1 with each problem on stderr.
"""
import hashlib
import json
import os
import re
import sys

TARGETS = ("macos-arm64.tar.gz", "macos-x86_64.tar.gz", "linux-x86_64.tar.gz", "linux-arm64.tar.gz", "windows-x86_64.zip")
ARCHIVE = re.compile(r"^rustright-(\d+\.\d+\.\d+)-(" + "|".join(re.escape(t) for t in TARGETS) + r")$")


def sha256(path):
    with open(path, "rb") as handle:
        return hashlib.sha256(handle.read()).hexdigest()


def problems(archives, checksums):
    if not os.path.isfile(checksums):
        return ["checksums.json is missing: " + checksums]
    try:
        with open(checksums, encoding="utf-8") as handle:
            listed = json.load(handle)["assets"]
    except (ValueError, KeyError, TypeError) as error:
        return [f"checksums.json has no assets object: {error}"]
    found = sorted(name for name in os.listdir(archives) if name.startswith("rustright-"))
    out = []
    for name in found:
        if not ARCHIVE.match(name):
            out.append(f"{name} is not one of the five archives")
    versions = {ARCHIVE.match(name).group(1) for name in found if ARCHIVE.match(name)}
    if len(versions) > 1:
        out.append("the archives name more than one version: " + ", ".join(sorted(versions)))
    for target in TARGETS:
        matches = [name for name in found if name.endswith("-" + target)]
        if not matches:
            out.append(f"missing an archive for {target}")
        elif len(matches) > 1:
            out.append(f"more than one archive for {target}: " + ", ".join(matches))
        for name in matches:
            if name not in listed:
                out.append(f"{name} is not listed in checksums.json")
            elif sha256(os.path.join(archives, name)) != listed[name]:
                out.append(f"{name} does not match its digest in checksums.json")
    return out


def main(argv):
    if len(argv) != 3:
        print("usage: check_release_files.py ARCHIVES_DIR CHECKSUMS_JSON", file=sys.stderr)
        return 2
    wrong = problems(argv[1], argv[2])
    for line in wrong:
        print("release files: " + line, file=sys.stderr)
    if wrong:
        return 1
    print("release files: the five archives are there, each with its digest")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
