"""Runs tools/release-local.mjs whole, with stand-ins for gh, git and every other command it calls (P234, 26 December 2026).

The resume branch and the create path's tag check are reached only when the script gets through its preconditions, the
builds and the signing, so these tests start the whole script once per case. A missing import in the branch fails here.
Run: python3 -m unittest <this file>, from anywhere.
"""
import hashlib
import json
import os
import shutil
import subprocess
import tempfile
import unittest

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
SCRIPT = os.path.join(ROOT, "tools", "release-local.mjs")
NODE = shutil.which("node")
SHA = "a" * 40
OTHER = "b" * 40
RK_SHA = "c" * 40
TAG = "v1.2.3"
RIGHTKIT_PIN = "0.6.104"  # the @rightkit/release that right-release.config.mjs pins
NATIVES = ["macos-arm64/gate", "macos-x86_64/gate", "linux-x86_64/gate", "linux-arm64/gate", "windows-x86_64/gate.exe"]
VERSION = "1.2.3"  # the one release version: right-release.config.mjs and qualification-gate/src/cli.go both carry it
TAG_LINE = "refs/tags/v1.2.3^{}"
ASSET = "gate-test.tar.gz"
UNSIGNED = ["release-manifest.json", "release-manifest.cat", "install.sh", "install.ps1"]
CONTENT = {name: f"data {name}".encode() for name in [ASSET] + UNSIGNED}
CONTENT["release-manifest.sig"] = b"sig"  # the signing stand-in writes the same bytes
WANTED = sorted([ASSET, "release-manifest.sig", "checksums.json"] + UNSIGNED)
COMMANDS = ["git", "gh", "gate", "ssh", "scp", "security", "go", "codesign", "ditto"]

# Each stand-in is a copy of this program that answers for one command, named by NAME; the test sets the answers in the
# environment and reads the log. Behaviour the release script must have is asserted by the tests, not by this stand-in.
STUB = '''#!/usr/bin/env python3
# A stand-in for one command the release script calls; the test sets its answers in the environment.
import base64
import os
import shutil
import sys

NAME = "__NAME__"
ARGS = sys.argv[1:]
with open(os.environ["STUB_LOG"], "a", encoding="utf-8") as log:
    log.write(NAME + " " + " ".join(ARGS) + "\\n")


def refuse(message):
    sys.stderr.write("stub " + NAME + ": " + message + "\\n")
    sys.exit(1)


if NAME == "git":
    joined = " ".join(ARGS)
    if ARGS[:1] == ["-C"] and ARGS[-2:] == ["status", "--porcelain"]:
        sys.stdout.write(os.environ["STUB_RK_STATUS"])
    elif ARGS[:1] == ["-C"]:
        print(os.environ["STUB_RK_SHA"])
    elif joined == "rev-parse --show-toplevel":
        print(os.environ["STUB_ROOT"])
    elif joined == "rev-parse --abbrev-ref HEAD":
        print(os.environ["STUB_BRANCH"])
    elif joined == "rev-parse HEAD":
        print(os.environ["STUB_HEAD"])
    elif joined == "rev-parse origin/main":
        print(os.environ["STUB_ORIGIN"])
    elif joined == "rev-parse --git-dir":
        print(os.environ["STUB_GIT_DIR"])
    elif joined == "rev-parse --git-common-dir":
        print(os.environ["STUB_GIT_COMMON"])
    elif joined == "status --porcelain":
        sys.stdout.write(os.environ["STUB_STATUS"])
    elif joined.startswith("fetch "):
        pass
    elif ARGS[:2] == ["ls-remote", "--tags"]:
        sys.stdout.write(os.environ["STUB_TAG_LINES"])
    else:
        refuse("unexpected " + joined)
elif NAME == "gh":
    # The release is kept in the view file: create, upload, delete-asset and edit change it, as GitHub would.
    import hashlib
    import json
    state = os.environ["STUB_VIEW"]

    def load():
        with open(state, encoding="utf-8") as handle:
            return json.load(handle)

    def store(doc):
        with open(state, "w", encoding="utf-8") as handle:
            json.dump(doc, handle)

    def files_of(args):
        made = []
        for arg in args:
            if os.path.isfile(arg):
                with open(arg, "rb") as handle:
                    data = handle.read()
                made.append({"name": os.path.basename(arg), "size": len(data), "digest": "sha256:" + hashlib.sha256(data).hexdigest()})
        return made

    if ARGS[:2] == ["release", "view"]:
        if not os.path.exists(state):
            refuse("release not found")
        with open(state, encoding="utf-8") as view:
            sys.stdout.write(view.read())
    elif ARGS[:2] == ["release", "download"]:
        shutil.copy(os.path.join(os.environ["FIX"], "checksums.json"), ARGS[ARGS.index("--dir") + 1])
    elif ARGS[:2] == ["release", "create"]:
        store({"tagName": ARGS[2], "targetCommitish": os.environ["STUB_HEAD"], "isDraft": "--draft" in ARGS, "assets": files_of(ARGS)})
    elif ARGS[:2] == ["release", "upload"]:
        doc, new = load(), files_of(ARGS)
        doc["assets"] = [a for a in doc["assets"] if a["name"] not in [n["name"] for n in new]] + new
        store(doc)
    elif ARGS[:2] == ["release", "delete-asset"]:
        doc = load()
        doc["assets"] = [a for a in doc["assets"] if a["name"] != ARGS[3]]
        store(doc)
    elif ARGS[:2] == ["release", "edit"]:
        doc = load()
        if "--draft=false" in ARGS:
            doc["isDraft"] = False
        store(doc)
    else:
        refuse("unexpected " + " ".join(ARGS))
elif NAME == "gate":  # `gate stored` answers with what Gate keeps; the other verbs are not called here
    if ARGS[:1] == ["stored"]:
        sys.stdout.write(os.environ["STUB_STORE_JSON"])
elif NAME == "ssh":
    command = ARGS[-1]
    if "GetTempPath" in command:
        print("C:\\\\Temp\\\\")
    elif " prep " in command:
        if os.environ.get("STUB_PREP_FAILS"):
            refuse("prep failed after it made its folder")
        print("C:\\\\stub\\\\rr-dir")
    elif "gate stored" in command:  # the Dell's own Gate build of the commit
        print(os.environ["STUB_DELL_JSON"])
elif NAME == "scp":
    if not ARGS[-1].startswith(os.environ["RUSTRIGHT_DELL_HOST"] + ":"):
        for name in os.listdir(os.environ["FIX"]):
            shutil.copy(os.path.join(os.environ["FIX"], name), ARGS[-1])
elif NAME == "security":
    print(base64.b64encode(b"PEM").decode())
elif NAME == "go":
    # The built gate answers `version` as the real one does: its version and the commit it was stamped with.
    out = ARGS[ARGS.index("-o") + 1]
    with open(out, "w", encoding="utf-8") as binary:
        binary.write("#!/bin/sh\\necho 'simple-gate " + os.environ["STUB_BUILT_VERSION"] + " " + os.environ["STUB_BUILT_COMMIT"] + "'\\n")
    os.chmod(out, 0o755)
elif NAME not in ("gate", "codesign", "ditto"):
    refuse("no such stand-in")
sys.exit(0)
'''

RK_FILES = {
    "sign-macos.mjs": 'import { writeFileSync } from "node:fs";\n'
                      'const at = process.argv.indexOf("--receipt");\n'
                      'writeFileSync(process.argv[at + 1], "{}");\n',
    "notarize-macos.mjs": "process.exit(0);\n",
    "direct-bootstrap.mjs": 'import { writeFileSync } from "node:fs";\n'
                            "export function signReleaseManifestPosix({ signaturePath }) { writeFileSync(signaturePath, \"sig\"); }\n"
                            "export function verifyReleaseManifestPosix() { return true; }\n",
}


def digest(content):
    return hashlib.sha256(content).hexdigest()


def checksums_bytes():
    """checksums.json as the release writes it: every file's digest, the signature's included (its bytes never change)."""
    sums = {name: digest(CONTENT[name]) for name in CONTENT}
    return json.dumps({"assets": sums}, sort_keys=True).encode()


def view_assets(digests=True, extra=()):
    """What GitHub shows for the release. checksums.json always carries its digest: a file cannot list its own."""
    listed = []
    for name in WANTED:
        content = CONTENT[name] if name in CONTENT else checksums_bytes()
        entry = {"name": name, "size": len(content)}
        if digests or name == "checksums.json":
            entry["digest"] = "sha256:" + digest(content)
        listed.append(entry)
    return {"tagName": TAG, "targetCommitish": SHA, "assets": listed + list(extra)}


def run_release(test, view=None, tag_lines="", mutate=None, branch="main", head=SHA, origin=SHA, status="",
                git_dir=".git", common=".git", parent=None, rk_status="", cli_version=VERSION, built=None,
                dell_exe=None, rk_version=RIGHTKIT_PIN, prep_fails=False, reported_root=None):
    """Starts the whole script once in a fresh folder. Returns the finished process and the stand-ins' log.

    The checkout's answers (branch, HEAD, origin/main, status, git dirs) are the stand-ins' too; parent puts the folder elsewhere."""
    base = tempfile.mkdtemp(prefix="release-local-test-", dir=parent)
    test.addCleanup(shutil.rmtree, base, True)
    root, bin_dir, fix, rk = (os.path.join(base, name) for name in ("repo", "bin", "fix", "rk"))
    for folder in (os.path.join(root, ".github", "scripts"), os.path.join(root, "qualification-gate", "src"), bin_dir, fix, rk):
        os.makedirs(folder)
    with open(os.path.join(root, "right-release.config.mjs"), "w", encoding="utf-8") as handle:
        handle.write(
            "export default {\n  version: \"" + VERSION + "\",\n  rightkitRelease: \"" + RIGHTKIT_PIN + "\",\n  directRelease: {\n"
            "    product: \"RustRight Gate\",\n    repository: \"example/gate\",\n"
            f"    assets: [{{ name: \"{ASSET}\" }}],\n"
            "    bootstrap: { macosTeamId: \"TEAMID\", acceptedPosixManifestSigners: [{ id: \"k1\", publicKeyPem: \"PUB\" }] },\n"
            "  },\n};\n")
    if cli_version is not None:  # None: the file is missing
        with open(os.path.join(root, "qualification-gate", "src", "cli.go"), "w", encoding="utf-8") as handle:
            handle.write("package main\n\n// version is the gate's version.\nvar version = \"" + cli_version + "\"\n")
    with open(os.path.join(root, ".github", "scripts", "require_qualification.py"), "w", encoding="utf-8") as handle:
        handle.write("import sys\nsys.exit(0)\n")
    with open(os.path.join(rk, "package.json"), "w", encoding="utf-8") as handle:
        json.dump({"name": "@rightkit/release", "version": rk_version}, handle)
    for name, body in RK_FILES.items():
        with open(os.path.join(rk, name), "w", encoding="utf-8") as handle:
            handle.write(body)
    for name in CONTENT:
        with open(os.path.join(fix, name), "wb") as handle:
            handle.write(CONTENT[name])
    with open(os.path.join(fix, "checksums.json"), "wb") as handle:
        handle.write(checksums_bytes())
    for command in COMMANDS:
        stub = os.path.join(bin_dir, command)
        with open(stub, "w", encoding="utf-8") as handle:
            handle.write(STUB.replace("__NAME__", command))
        os.chmod(stub, 0o755)
    # Gate's store holds the five natives, each with its sum; the Mac's gate answers `version` as the release says (built).
    store, built_version, built_commit = os.path.join(base, "store"), *(built or (VERSION, head))
    sums = {}
    for rel in NATIVES:
        content = ("#!/bin/sh\necho 'simple-gate " + built_version + " " + built_commit + "'\n").encode() if rel == "macos-arm64/gate" else ("native " + rel).encode()
        os.makedirs(os.path.dirname(os.path.join(store, rel)), exist_ok=True)
        with open(os.path.join(store, rel), "wb") as handle:
            handle.write(content)
        os.chmod(os.path.join(store, rel), 0o755)
        sums[rel] = digest(content)
    dell_bytes = dell_exe if dell_exe is not None else ("native " + "windows-x86_64/gate.exe").encode()
    gate_json = {"workspaces": {"qualification-gate-src": {"stored": [{"step": "package:1", "class": "package", "folder": store, "sha256": sums}]}}}
    dell_json = {"workspaces": {"qualification-gate-src": {"stored": [{"step": "build:2", "class": "build", "folder": base, "sha256": {"gate.exe": digest(dell_bytes)}}]}}}
    view_path = os.path.join(base, "view.json")
    if view is not None:
        if mutate:
            mutate(view)
        with open(view_path, "w", encoding="utf-8") as handle:
            json.dump(view, handle)
    log = os.path.join(base, "log.txt")
    node_dir = os.path.dirname(NODE)
    env = {
        **os.environ,
        "PATH": os.pathsep.join([bin_dir, node_dir, os.environ["PATH"]]),
        "STUB_LOG": log,
        "STUB_ROOT": reported_root or root,  # what git reports as the checkout's root (a case may name another)
        "STUB_SHA": SHA,
        "STUB_BRANCH": branch,
        "STUB_HEAD": head,
        "STUB_ORIGIN": origin,
        "STUB_STATUS": status,
        "STUB_GIT_DIR": git_dir,
        "STUB_GIT_COMMON": common,
        "STUB_RK_SHA": RK_SHA,
        "STUB_RK_STATUS": rk_status,  # the RightKit folder is clean unless a case says otherwise
        "STUB_PREP_FAILS": "1" if prep_fails else "",
        "STUB_BUILT_VERSION": built_version,
        "STUB_BUILT_COMMIT": built_commit,
        "STUB_STORE_JSON": json.dumps(gate_json),
        "STUB_DELL_JSON": json.dumps(dell_json),
        "STUB_TAG_LINES": tag_lines,
        "STUB_VIEW": view_path,  # the release as GitHub holds it; absent until a case makes one
        "FIX": fix,
        "RIGHTKIT_RELEASE_DIR": rk,
        "RUSTRIGHT_DELL_HOST": "win",
    }
    done = subprocess.run([NODE, SCRIPT], cwd=root, env=env, text=True, capture_output=True, timeout=240)
    with open(log, encoding="utf-8") as handle:
        return done, handle.read()


@unittest.skipUnless(NODE, "node is not installed on this machine")
class ResumeBranchRunsWhole(unittest.TestCase):
    def test_the_resume_branch_runs_whole_for_this_commit(self):
        # The one run that reaches the branch with nothing missing: a missing import in it fails here, with a ReferenceError.
        done, log = run_release(self, view=view_assets(), tag_lines=f"{SHA}\t{TAG_LINE}\n")
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertIn(f"{TAG} exists: 0 missing uploaded", done.stdout)
        self.assertIn("gh release view", log)
        self.assertNotIn("gh release create", log)
        self.assertNotIn("gh release upload", log)

    def test_a_release_without_digests_is_checked_against_checksums_json(self):
        done, log = run_release(self, view=view_assets(digests=False), tag_lines=f"{SHA}\t{TAG_LINE}\n")
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertIn("gh release download", log)
        self.assertIn(f"{TAG} exists: 0 missing uploaded", done.stdout)

    def test_a_tag_on_another_commit_stops_the_resume_and_uploads_nothing(self):
        done, log = run_release(self, view=view_assets(), tag_lines=f"{OTHER}\t{TAG_LINE}\n")
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("points to", done.stderr)
        self.assertIn("nothing is overwritten", done.stderr)
        self.assertNotIn("gh release upload", log)

    def test_a_file_the_release_holds_that_this_run_does_not_make_stops_the_resume(self):
        done, log = run_release(self, view=view_assets(extra=[{"name": "extra.bin", "size": 1, "digest": "sha256:" + "0" * 64}]),
                                tag_lines=f"{SHA}\t{TAG_LINE}\n")
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("holds extra.bin, which this run does not make", done.stderr)
        self.assertNotIn("gh release upload", log)

    def test_a_digest_that_differs_stops_the_resume(self):
        def wrong(view):
            for entry in view["assets"]:
                if entry["name"] == ASSET:
                    entry["digest"] = "sha256:" + "0" * 64
        done, log = run_release(self, view=view_assets(), tag_lines=f"{SHA}\t{TAG_LINE}\n", mutate=wrong)
        self.assertNotEqual(done.returncode, 0)
        self.assertIn(f"holds another {ASSET}", done.stderr)
        self.assertNotIn("gh release upload", log)

    def test_a_new_release_is_not_created_over_a_tag_on_another_commit(self):
        done, log = run_release(self, view=None, tag_lines=f"{OTHER}\t{TAG_LINE}\n")
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("points to", done.stderr)
        self.assertIn("nothing is created", done.stderr)
        self.assertNotIn("gh release create", log)

    def test_a_new_release_is_created_when_the_tag_is_absent(self):
        done, log = run_release(self, view=None, tag_lines="")
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertIn("gh release create", log)
        self.assertIn(f"published {TAG}", done.stdout)


@unittest.skipUnless(NODE, "node is not installed on this machine")
class ASecondTryOfTheSameCommit(unittest.TestCase):
    # 26 December 2026: a release is a draft until its last step. A draft is replaced by this run's files and published; a public
    # release is never changed by a run whose files differ (each signature carries a time, so a rebuilt file always differs).
    @staticmethod
    def drafted(view, target=SHA, stale=True):
        view["isDraft"] = True
        view["targetCommitish"] = target
        if stale:
            for asset in view["assets"]:
                asset["digest"] = "sha256:" + "0" * 64

    def test_a_draft_of_this_commit_has_its_files_replaced_and_is_published(self):
        done, log = run_release(self, view=view_assets(), mutate=lambda view: self.drafted(view))
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertIn("gh release delete-asset", log)
        self.assertIn("gh release upload", log)
        self.assertIn("gh release edit", log)
        self.assertIn("--draft=false", log)
        self.assertIn(f"published {TAG}", done.stdout)

    def test_a_draft_of_another_commit_is_refused_and_nothing_on_it_is_deleted(self):
        done, log = run_release(self, view=view_assets(), mutate=lambda view: self.drafted(view, target=OTHER, stale=False))
        self.assertNotEqual(done.returncode, 0, done.stdout)
        self.assertIn("is a draft made from", done.stderr)
        self.assertNotIn("delete-asset", log)
        self.assertNotIn("gh release upload", log)

    def test_a_public_release_missing_files_is_refused_and_nothing_is_uploaded(self):
        def drop(view):
            view["assets"] = [asset for asset in view["assets"] if asset["name"] != "install.sh"]
        done, log = run_release(self, view=view_assets(), mutate=drop, tag_lines=f"{SHA}\t{TAG_LINE}\n")
        self.assertNotEqual(done.returncode, 0, done.stdout)
        self.assertIn("install.sh", done.stderr)
        self.assertNotIn("gh release upload", log)

    def test_a_public_release_holding_other_files_is_refused_and_never_changed(self):
        done, log = run_release(self, view=view_assets(), mutate=lambda view: [asset.update(digest="sha256:" + "0" * 64) for asset in view["assets"] if "digest" in asset])
        self.assertNotEqual(done.returncode, 0, done.stdout)
        self.assertIn("holds another", done.stderr)
        for word in ("delete-asset", "gh release upload", "gh release edit", "gh release create"):
            self.assertNotIn(word, log)

    def test_a_new_release_is_made_as_a_draft_and_published_after_its_files_are_checked(self):
        done, log = run_release(self, view=None, tag_lines="")
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertIn("gh release create", log)
        self.assertIn("--draft", log)
        self.assertLess(log.index("gh release create"), log.index("gh release edit"))
        self.assertIn(f"published {TAG}", done.stdout)


@unittest.skipUnless(NODE, "node is not installed on this machine")
class TheDellFolderIsRemovedWhenPrepFails(unittest.TestCase):
    # 26 December 2026: nothing persists. A prep that fails after it made its folder is cleaned by the driver's finally.
    def test_a_failed_prep_is_followed_by_a_clean_of_the_folder_it_names(self):
        done, log = run_release(self, prep_fails=True)
        self.assertNotEqual(done.returncode, 0, done.stdout)
        self.assertIn("clean -Dir", log)
        self.assertIn("rr-release-" + SHA[:12], log)


class ReleaseNativesAndRightKit(unittest.TestCase):
    # Round 22: Gate compiles the natives (a package step, copied from Gate's store, sums checked); the Windows gate.exe must be the one
    # the Dell's Gate built for this commit; the RightKit checkout must be the version the config pins.
    def assertNothingUploaded(self, done, log):
        self.assertNotEqual(done.returncode, 0, done.stdout)
        for word in ("gh release create", "gh release upload", "scp "):
            self.assertNotIn(word, log)

    def test_the_natives_come_from_gates_store_and_no_go_build_runs(self):
        done, log = run_release(self)
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertNotIn("go build", log)
        self.assertIn("gate stored", log)

    def test_a_windows_binary_the_dell_did_not_build_is_refused_before_anything_is_uploaded(self):
        done, log = run_release(self, dell_exe=b"another build of gate.exe")
        self.assertNothingUploaded(done, log)
        self.assertIn("gate.exe", done.stderr)
        self.assertIn("Dell", done.stderr)

    def test_a_rightkit_checkout_at_another_version_than_the_config_pins_is_refused(self):
        done, log = run_release(self, rk_version="0.6.103")
        self.assertNothingUploaded(done, log)
        self.assertIn("0.6.103", done.stderr)
        self.assertIn(RIGHTKIT_PIN, done.stderr)


@unittest.skipUnless(NODE, "node is not installed on this machine")
class ReleaseVersionsAgree(unittest.TestCase):
    # 26 December 2026: the gate's version (cli.go) and the release version (right-release.config.mjs) are one number, checked before
    # the build; the built Mac gate must say that version and the commit released, before anything is signed or uploaded.
    def assertNothingUploaded(self, done, log):
        self.assertNotEqual(done.returncode, 0, done.stdout)
        for word in ("gh release create", "gh release upload", "scp "):
            self.assertNotIn(word, log)

    def test_cli_go_naming_another_version_is_refused_before_the_build_and_both_are_named(self):
        done, log = run_release(self, cli_version="9.9.9")
        self.assertNothingUploaded(done, log)
        self.assertIn("9.9.9", done.stderr)
        self.assertIn(VERSION, done.stderr)
        self.assertIn("qualification-gate/src/cli.go", done.stderr)
        self.assertNotIn("go build", log)

    def test_a_missing_cli_go_is_a_named_refusal_with_no_stack_trace(self):
        done, log = run_release(self, cli_version=None)
        self.assertNothingUploaded(done, log)
        self.assertIn("qualification-gate/src/cli.go is missing", done.stderr)
        self.assertNotIn("ENOENT", done.stderr)
        self.assertNotIn("go build", log)

    def test_a_built_mac_gate_saying_another_version_is_refused_before_anything_is_signed_or_uploaded(self):
        done, log = run_release(self, built=("9.9.9", SHA))
        self.assertNothingUploaded(done, log)
        self.assertIn("9.9.9", done.stderr)
        self.assertNotIn("ditto", log)  # the notary zip is made after signing

    def test_a_built_mac_gate_saying_another_commit_is_refused_before_anything_is_uploaded(self):
        done, log = run_release(self, built=(VERSION, OTHER))
        self.assertNothingUploaded(done, log)
        self.assertIn(OTHER, done.stderr)
        self.assertNotIn("ditto", log)  # the notary zip is made after signing


@unittest.skipUnless(NODE, "node is not installed on this machine")
class ReleasesOnlyFromTheMainFolder(unittest.TestCase):
    # OD-21 (24 December 2026): a release builds in the repository's own folder, on origin/main, with a clean tree; never in a
    # worktree or under scratch. A refusal names every difference and runs no build and no upload.
    def assertRefused(self, done, log, *words):
        self.assertNotEqual(done.returncode, 0, done.stdout)
        for word in words:
            self.assertIn(word, done.stderr)
        self.assertNotIn("go build", log)
        self.assertNotIn("gh release create", log)

    def test_a_dirty_tree_is_refused_and_its_paths_are_named(self):
        done, log = run_release(self, status=" M tools/release-local.mjs\n?? notes.txt\n")
        self.assertRefused(done, log, "the working tree is not clean", "tools/release-local.mjs", "notes.txt")

    def test_a_dirty_rightkit_is_refused_because_the_mac_signs_with_it(self):
        done, log = run_release(self, rk_status=" M packages/release/sign-macos.mjs\n")
        self.assertRefused(done, log, "RightKit checkout", "packages/release/sign-macos.mjs")

    def test_a_head_other_than_origin_main_is_refused_and_both_are_named(self):
        done, log = run_release(self, head=OTHER)
        self.assertRefused(done, log, "HEAD is not origin/main", OTHER[:12], SHA[:12])

    def test_a_branch_other_than_main_is_refused(self):
        done, log = run_release(self, branch="feature/x")
        self.assertRefused(done, log, "not on main: the checkout is on feature/x")

    def test_a_linked_worktree_is_refused(self):
        done, log = run_release(self, git_dir="/x/.git/worktrees/gate-c", common="/x/.git")
        self.assertRefused(done, log, "is a linked worktree")
        self.assertNotIn("worktree add", log)

    def test_a_checkout_named_under_scratch_is_refused_before_the_script_enters_it(self):
        # The script is told a root under /Volumes/D/scratch (the folder need not exist: the name is judged before it is entered),
        # so the refusal runs on every machine, the hosted runner included. OD-21 (26 December 2026).
        done, log = run_release(self, reported_root="/Volumes/D/scratch/release-test/repo")
        self.assertRefused(done, log, "lies under /Volumes/D/scratch")

    def test_every_difference_is_named_in_one_refusal(self):
        done, log = run_release(self, head=OTHER, status=" M x.txt\n", git_dir="/x/.git/worktrees/w", common="/x/.git")
        self.assertRefused(done, log, "HEAD is not origin/main", "the working tree is not clean", "is a linked worktree")

    def test_a_clean_main_checkout_builds_in_dist_and_never_in_a_worktree(self):
        done, log = run_release(self, view=None, tag_lines="")
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertNotIn("go build", log)  # the natives are Gate's package, copied from its store
        self.assertIn("gate stored", log)
        self.assertIn("/dist/release-local-", log)
        self.assertNotIn("worktree", log)
        self.assertIn("gh release create", log)


if __name__ == "__main__":
    unittest.main()
