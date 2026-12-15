"""Package only files referenced by the coordinator. Never walk fixture homes."""
import argparse
from pathlib import Path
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


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    export(args.root, args.output)
