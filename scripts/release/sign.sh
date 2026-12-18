#!/usr/bin/env bash
# Offline only. The owner supplies FARTEX_MINISIGN_SECRET_KEY privately.
set +x
set -euo pipefail
umask 077
fail() { printf 'sign.sh: %s\n' "$1" >&2; exit 1; }
[[ $# == 1 ]] || fail 'usage: scripts/release/sign.sh RELEASE_DIR'
[[ -n ${FARTEX_MINISIGN_SECRET_KEY:-} ]] || fail 'FARTEX_MINISIGN_SECRET_KEY is required'
key=$FARTEX_MINISIGN_SECRET_KEY
unset FARTEX_MINISIGN_SECRET_KEY
[[ -f $key && -r $key ]] || fail 'signing input unavailable'
command -v minisign >/dev/null || fail 'minisign is required'
pin=RWT9mKORqrZNYsOGjSOubXX4cBr2Rq9PZKy30YjZ4/Mxid4EiJYfMX+L
dir=$1
sums=$dir/SHA256SUMS
[[ -f $sums && -s $sums && -f $dir/release.json ]] || fail 'missing SHA256SUMS or release.json'
tmp=$(mktemp -d "$dir/.sign.XXXXXXXX" 2>/dev/null) || fail 'cannot stage signature'
trap 'rm -rf "$tmp"' EXIT
# Validate and sign the same bytes, even if the release is being rebuilt.
version=$(python3 - "$tmp" "$dir" 2>/dev/null <<'PY'
import hashlib, json, os, pathlib, re, stat, sys

def unique(fields):
    if len(dict(fields)) != len(fields):
        raise ValueError("duplicate field")
    return dict(fields)

def open_asset(name):
    # Anchor each lookup to an open directory. Never follow a symlink, even
    # if a parent is replaced while the build directory is being checked.
    parts = name.split(b"/")
    if any(part in (b"", b".", b"..") for part in parts):
        raise ValueError("invalid path")
    parent = os.dup(directory)
    try:
        for part in parts[:-1]:
            child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
            os.close(parent)
            parent = child
        fd = os.open(parts[-1], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
    finally:
        os.close(parent)
    if not stat.S_ISREG(os.fstat(fd).st_mode):
        os.close(fd)
        raise ValueError("not a regular file")
    return os.fdopen(fd, "rb")

root = pathlib.Path(sys.argv[1])
directory = os.open(sys.argv[2], os.O_RDONLY | os.O_DIRECTORY)
with open_asset(b"SHA256SUMS") as source:
    manifest = source.read()
(root / "SHA256SUMS").write_bytes(manifest)
seen = set()
for line in manifest.splitlines():
    # build.sh emits lowercase SHA-256, two spaces and a relative filename.
    match = re.fullmatch(rb"([0-9a-f]{64})  ([^\x00-\x20\x7f:\\]+)", line)
    if not match:
        raise ValueError("invalid checksum entry")
    expected, name = match.groups()
    if name in seen or name in (b"SHA256SUMS", b"SHA256SUMS.minisig"):
        raise ValueError("duplicate or reserved entry")
    seen.add(name)
    digest = hashlib.sha256()
    with open_asset(name) as asset:
        if name == b"release.json":
            raw = asset.read()
            digest.update(raw)
            (root / "release.json").write_bytes(raw)
        else:
            for chunk in iter(lambda: asset.read(1024 * 1024), b""):
                digest.update(chunk)
    if digest.hexdigest().encode() != expected:
        raise ValueError("asset digest")
os.close(directory)
if b"release.json" not in seen:
    raise ValueError("release metadata digest")
data = json.loads(raw, object_pairs_hook=unique)
if data.get("channel", "stable") != "stable":
    raise ValueError("unexpected channel")
if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?", data["version"]):
    raise ValueError("invalid version")
print(data["version"])
PY
) || fail 'cannot validate release files against SHA256SUMS (requires Python 3)'
comment="fartex $version stable $(date +%s) SHA256SUMS"
sig=$tmp/SHA256SUMS.minisig
# Keep the input location out of process arguments and child diagnostics.
# Suppress only the shell's open error, which can include the private path.
# Leave stdin and stderr attached for password prompts and diagnostics.
(
    { exec 3<"$key"; } 2>/dev/null || exit 1
    exec minisign -S -s /dev/fd/3 -m "$tmp/SHA256SUMS" -x "$sig" -t "$comment" >/dev/null
) || fail 'signing failed'
verified=$(minisign -V -Q -m "$tmp/SHA256SUMS" -x "$sig" -P "$pin") || fail 'signature verification failed'
[[ $verified == "$comment" ]] || fail 'signed release details differ'
chmod 0644 "$sig" 2>/dev/null || fail 'cannot set signature permissions'
[[ ! -d $sums.minisig ]] || fail 'invalid signature destination'
for input in SHA256SUMS release.json; do
    cmp -s "$tmp/$input" "$dir/$input" || fail 'signing inputs changed'
done
mv -f -- "$sig" "$sums.minisig" 2>/dev/null || fail 'cannot publish signature'
printf '%s\n' '624DB6AA91A398FD SHA256SUMS.minisig'
