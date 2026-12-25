#!/usr/bin/env python3
"""Mutation of the Go lines a change adds (standard library only).

  mutate_diff.py plan BASE OUT.json     git diff -U0 BASE...HEAD -- '*.go', one break per added line
  mutate_diff.py apply PLAN.json N BACKUP   put break N into its file; the original bytes go to BACKUP
  mutate_diff.py restore BACKUP FILE    put the original bytes back

Kinds, the first that fits a line wins: condition (== and !=, < and >=, && and ||), number (+1),
return-err (the err result becomes nil), bool (true and false exchanged), call (a bare call statement removed).
Lines that are blank, comments, message strings, braces, package or import lines, or fit no kind are skipped and
counted. Test files (_test.go) and testdata folders are not planned. Strings and trailing comments are not mutated.
"""
import json
import posixpath
import re
import subprocess
import sys

HUNK = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")
STRING = re.compile(r'"(?:\\.|[^"\\])*"|`[^`]*`|\'(?:\\.|[^\'\\])*\'')
NUMBER = r"(?<![\w.])\d+(?![\w.])"
RETURN_ERR = re.compile(r"^(\s*return\s+.*,\s*)err(\s*)$")
CALL = re.compile(r"^\s*[A-Za-z_][\w.]*\(.*\)\s*$")
CALL_EXCLUDED = re.compile(r"^\s*(if|for|switch|return|go|defer|select|case|else|func|var|const|type)\b")
ASSIGNMENT = r"(?<![=!<>:])=(?!=)"
CONDITIONS = [
    (r"==", "!="),
    (r"!=", "=="),
    (r"&&", "||"),
    (r"\|\|", "&&"),
    (r">=", "<"),
    (r"(?<![<\-])<(?![<=\-])", ">="),
]
BOOLS = [(r"\btrue\b", "false"), (r"\bfalse\b", "true")]


def added_lines(diff_text):
    """(path, line number in the new file, text) for each added line of a -U0 diff."""
    path = None
    line_no = 0
    found = []
    for raw in diff_text.splitlines():
        if raw.startswith("+++ "):
            name = raw[4:]
            if name == "/dev/null":
                path = None
            else:
                path = name[2:] if name.startswith("b/") else name
        elif raw.startswith("@@"):
            match = HUNK.match(raw)
            line_no = int(match.group(1)) if match else 0
        elif raw.startswith("+") and path is not None:
            found.append((path, line_no, raw[1:]))
            line_no += 1
    return found


def _allowed(text):
    """Predicate: a position is code, not inside a string literal and not after a // comment."""
    inside = set()
    for match in STRING.finditer(text):
        inside.update(range(match.start(), match.end()))
    limit = len(text)
    for match in re.finditer(r"//", text):
        if match.start() not in inside:
            limit = match.start()
            break
    return lambda pos: pos < limit and pos not in inside


def _first(pattern, text):
    allowed = _allowed(text)
    for match in re.finditer(pattern, text):
        if allowed(match.start()):
            return match
    return None


def _replace(text, match, replacement):
    return text[: match.start()] + replacement + text[match.end():]


def _earliest(text, table):
    best = None
    for pattern, replacement in table:
        match = _first(pattern, text)
        if match and (best is None or match.start() < best[0].start()):
            best = (match, replacement)
    return _replace(text, *best) if best else None


def _condition(text):
    return _earliest(text, CONDITIONS)


def _number(text):
    match = _first(NUMBER, text)
    return _replace(text, match, str(int(match.group()) + 1)) if match else None


def _return_err(text):
    match = RETURN_ERR.match(text)
    if not match:
        return None
    return match.group(1) + "nil" + match.group(2)


def _bool(text):
    return _earliest(text, BOOLS)


def _call(text):
    if not CALL.match(text) or CALL_EXCLUDED.match(text):
        return None
    if _first(ASSIGNMENT, text):
        return None
    return ""


KINDS = [
    ("condition", _condition),
    ("number", _number),
    ("return-err", _return_err),
    ("bool", _bool),
    ("call", _call),
]


def mutate_line(text):
    """(kind, new line) for the first kind that fits, or (None, reason) for a skipped line."""
    code = text.strip()
    if not code:
        return None, "blank"
    if code.startswith(("//", "/*", "*")):
        return None, "comment"
    if code.startswith(('"', "`")):
        return None, "message"
    if code.startswith(("}", ")", "{", "]")) or re.match(r"(import|package)\b", code):
        return None, "structure"
    for kind, fn in KINDS:
        new = fn(text)
        if new is not None:
            return kind, new
    return None, "no-kind"


def make_plan(diff_text):
    patches = []
    skipped = {}
    for path, line_no, text in added_lines(diff_text):
        if path.endswith("_test.go") or "testdata/" in path:
            skipped["test-file"] = skipped.get("test-file", 0) + 1
            continue
        kind, value = mutate_line(text)
        if kind is None:
            skipped[value] = skipped.get(value, 0) + 1
            continue
        patches.append({
            "id": len(patches) + 1,
            "file": path,
            "line": line_no,
            "kind": kind,
            "old": text,
            "new": value,
            "package": "./" + posixpath.dirname(path),
        })
    return {"patches": patches, "skipped": skipped}


def apply_patch(plan, number, backup):
    patch = next(p for p in plan["patches"] if p["id"] == number)
    with open(patch["file"], "rb") as handle:
        original = handle.read()
    lines = original.decode("utf-8").splitlines(keepends=True)
    index = patch["line"] - 1
    body = lines[index].rstrip("\r\n")
    if body != patch["old"]:
        raise ValueError(f"{patch['file']}:{patch['line']} is no longer the planned line")
    ending = lines[index][len(body):]
    lines[index] = patch["new"] + ending
    with open(backup, "wb") as handle:
        handle.write(original)
    with open(patch["file"], "wb") as handle:
        handle.write("".join(lines).encode("utf-8"))
    return patch


def restore(backup, path):
    with open(backup, "rb") as handle:
        data = handle.read()
    with open(path, "wb") as handle:
        handle.write(data)


def main(argv):
    command = argv[1] if len(argv) > 1 else ""
    if command == "plan" and len(argv) == 4:
        result = subprocess.run(
            ["git", "diff", "-U0", f"{argv[2]}...HEAD", "--", "*.go"],
            check=True, capture_output=True, text=True,
        )
        plan = make_plan(result.stdout)
        plan["base"] = argv[2]
        with open(argv[3], "w", encoding="utf-8") as handle:
            json.dump(plan, handle, indent=1)
        print(f"breaks {len(plan['patches'])} skipped {plan['skipped']}")
        return 0
    if command == "apply" and len(argv) == 5:
        with open(argv[2], encoding="utf-8") as handle:
            plan = json.load(handle)
        patch = apply_patch(plan, int(argv[3]), argv[4])
        print(f"applied {patch['id']} {patch['file']}:{patch['line']} {patch['kind']}")
        return 0
    if command == "restore" and len(argv) == 4:
        restore(argv[2], argv[3])
        print(f"restored {argv[3]}")
        return 0
    print(__doc__)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
