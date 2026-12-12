"""Keep only rules/windows/*.yml from the pinned SigmaHQ release archive.

Run as: python3 -I detect-extract-rules.py <zip file> <output directory>

The archive is data from the network. Its SHA-256 is already checked by the
Dockerfile. This script still refuses any name that could leave the output
directory, and any file that is far larger than a rule.
"""
import os
import sys
import zipfile

PREFIX = "rules/windows/"
MAX_FILE = 1 << 20
MAX_COUNT = 20000


def main() -> int:
    archive, out = sys.argv[1], sys.argv[2]
    kept = 0
    with zipfile.ZipFile(archive) as z:
        for info in z.infolist():
            name = info.filename
            if info.is_dir() or not name.startswith(PREFIX) or not name.endswith(".yml"):
                continue
            parts = name.split("/")
            if ".." in parts or "" in parts or name.startswith("/") or "\\" in name:
                print("refused name:", repr(name), file=sys.stderr)
                return 1
            if info.file_size > MAX_FILE:
                print("refused size:", repr(name), file=sys.stderr)
                return 1
            kept += 1
            if kept > MAX_COUNT:
                print("too many files", file=sys.stderr)
                return 1
            target = os.path.join(out, *parts)
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with z.open(info) as src, open(target, "wb") as dst:
                dst.write(src.read(MAX_FILE + 1))
    if kept == 0:
        print("no rules found", file=sys.stderr)
        return 1
    print("kept", kept, "rule files")
    return 0


sys.exit(main())
