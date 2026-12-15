"""Package and inspect only files referenced by the coordinator."""
import argparse
from contextlib import contextmanager
from pathlib import Path, PurePosixPath
import shutil
import stat
from tempfile import TemporaryDirectory
from zipfile import ZipFile, ZIP_DEFLATED
from packlib import digest, read_json, safe_relative


def export(root, output):
    report = read_json(root / "results.json")
    with ZipFile(output, "x", ZIP_DEFLATED) as archive:
        archive.write(root / "results.json", "results.json")
        for name, sha in report["evidence_sha256"].items():
            source = safe_relative(root, name)
            if digest(source) != sha:
                raise ValueError("Evidence changed: " + name)
            archive.write(source, name.replace("\\", "/"))


@contextmanager
def evidence_directory(archive):
    """Extract into a fresh directory, refusing non-files and unlisted members."""
    with TemporaryDirectory(prefix="ssot-proof-") as folder, ZipFile(archive) as zipped:
        root = Path(folder)
        members = zipped.infolist()
        names = set()
        for item in members:
            name = item.filename
            mode = stat.S_IFMT(item.external_attr >> 16)
            if (mode not in (0, stat.S_IFREG) or item.is_dir() or item.flag_bits & 1
                    or ":" in name or "\\" in name or PurePosixPath(name).as_posix() != name
                    or name.casefold() in names):
                raise ValueError("Duplicate, ambiguous or non-file evidence: " + name)
            safe_relative(root, name)
            names.add(name.casefold())
        if sum(item.file_size for item in members) > shutil.disk_usage(root).free:
            raise OSError("Insufficient space for evidence verification")
        def copy(item):
            path = safe_relative(root, item.filename)
            path.parent.mkdir(parents=True, exist_ok=True)
            with zipped.open(item) as source, path.open("xb") as dest:
                shutil.copyfileobj(source, dest)
            return path
        report = copy(zipped.getinfo("results.json"))
        expected = read_json(report)["evidence_sha256"]
        if not isinstance(expected, dict) or set(zipped.namelist()) != set(expected) | {"results.json"}:
            raise ValueError("Evidence ZIP inventory differs from results.json")
        for item in members:
            if item.filename != "results.json":
                copy(item)
        yield report


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    export(args.root, args.output)
