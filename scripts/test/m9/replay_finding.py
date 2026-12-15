"""Clean process. Recompute a synthetic finding directly from restored bytes."""
import hashlib
from pathlib import Path
import re
import sys

sys.path.insert(0, "/src/scripts/test/m9")
from drill_driver import audit_sql, engine, require


def replay():
    engine()
    raw = audit_sql("""
        SELECT e.sha256, e.size_bytes, f.title, f.summary, f.source->>'sha256'
        FROM evidence e JOIN finding_evidence l ON l.evidence_id=e.id
        JOIN findings f ON f.id=l.finding_id AND f.case_id=e.case_id
        WHERE f.evidence_id=e.id AND f.kind='manual' AND f.certainty='observed'
    """)
    digest, size, title, text, source = raw.decode().split("|")
    require(re.fullmatch("[0-9a-f]{64}", digest))
    obj = Path("/var/lib/docker/volumes/fartex-evidence/_data/sha256") / digest[:2] / digest[2:4] / digest
    require(obj.resolve() == obj and obj.stat().st_size == int(size) <= 4096)
    data = obj.read_bytes()
    require(hashlib.sha256(data).hexdigest() == digest == source)
    require(data.splitlines() == [b"synthetic M2 offline custody sample"])
    require(title == "Synthetic custody marker" and text == data.decode().strip())
    print("linked-finding-reproduced")


if __name__ == "__main__":
    replay()
