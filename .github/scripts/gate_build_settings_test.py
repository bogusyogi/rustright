"""The Windows gate.exe is the same program whether the Dell builds it or the Mac packages it (27 December 2026).

Go writes its build settings (CGO_ENABLED, GOFLAGS-driven flags, -trimpath, -buildvcs, -ldflags, GOAMD64) into the
program, so the two command lines in .gate.toml must set the same things. This compares them field by field, so that
one of them cannot change alone.
"""

import re
import tomllib
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
WORKSPACE = "qualification-gate-src"


def steps():
    doc = tomllib.loads((ROOT / ".gate.toml").read_text(encoding="utf-8"))
    ws = doc["workspace"][WORKSPACE]
    dell = [s for s in ws["build"] if s["systems"] == ["windows"]]
    mac = [s for s in ws["package"] if s["outputs"] == ["windows-x86_64/gate.exe"]]
    return dell, mac


def settings(cmd):
    """The environment set before go build, and the go build's flags with its output path and stamp value named apart."""
    env = {}
    # Both forms: cmd's `set NAME=VALUE&&` and the POSIX `NAME=VALUE ` before the command.
    for name, value in re.findall(r"(?:\bset\s+|^|\s)([A-Z_]+)=([^\s&]+)", cmd.split("go build")[0]):
        env[name] = value
    head, _, tail = cmd.partition("go build")
    tail = re.sub(r'-o\s+("[^"]*"|\S+)', "-o OUT", tail)
    tail = re.sub(r'-ldflags\s+"([^"]*)"', lambda m: "STAMP:" + m.group(1).replace("%GATE_COMMIT%", "$GATE_COMMIT").replace(" ", "_"), tail)
    flags = sorted(t for t in tail.split() if t.startswith("-") or t.startswith("STAMP:") or t in ("OUT", "."))
    return env, flags


class GateBuildSettings(unittest.TestCase):
    def test_the_dell_and_the_mac_set_the_same_go_settings(self):
        dell, mac = steps()
        self.assertEqual(len(dell), 1, "one Windows build step in .gate.toml")
        self.assertEqual(len(mac), 1, "one Windows package step in .gate.toml")
        dell_env, dell_flags = settings(dell[0]["cmd"])
        mac_env, mac_flags = settings(mac[0]["cmd"])
        # the package step names its target; the Dell builds for its own, which is windows amd64 and is not named
        mac_env.pop("GOOS", None)
        mac_env.pop("GOARCH", None)
        self.assertEqual(dell_env, mac_env, "CGO_ENABLED, GOFLAGS and the rest must be set the same on both")
        self.assertEqual(dell_flags, mac_flags, "the go build flags must be the same on both")

    def test_the_settings_that_go_records_are_set_explicitly(self):
        dell, mac = steps()
        for name, step in (("the Dell's build", dell[0]), ("the Mac's package", mac[0])):
            env, flags = settings(step["cmd"])
            self.assertEqual(env.get("CGO_ENABLED"), "0", f"{name} sets CGO_ENABLED=0")
            self.assertEqual(env.get("GOFLAGS"), "-mod=readonly", f"{name} sets GOFLAGS=-mod=readonly")
            self.assertIn("-trimpath", flags, f"{name} passes -trimpath")
            self.assertIn("-buildvcs=false", flags, f"{name} passes -buildvcs=false")
            self.assertIn("STAMP:-X_main.commit=$GATE_COMMIT", flags, f"{name} stamps main.commit")


if __name__ == "__main__":
    unittest.main()
