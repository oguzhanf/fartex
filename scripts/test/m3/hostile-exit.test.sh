#!/bin/sh
# Exercise the real controller with disposable sibling scripts. No engine or kit.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir "$tmp/m3" "$tmp/input"
cp "$here/../m3-exit.sh" "$tmp/"
cat > "$tmp/m3/stack.sh" <<'EOF'
require_private_engine() { :; }
stack_container() { echo fake; }
docker() { echo "$1" >> "$FXM3_RESULTS/calls"; }
jq() { cat >/dev/null; }
valid_id() { :; }
fail() { exit 1; }
EOF
cat > "$tmp/m3/hostile.sh" <<'EOF'
[ "${FXM3H_OFFLINE:-}" = 1 ] || exit 42
echo "hostile $1" >> "$FXM3_RESULTS/calls"
exit "$gate_status"
EOF
echo 'echo pressure >> "$FXM3_RESULTS/calls"' > "$tmp/m3/pressure.sh"
export FXM3_PRIVATE_ENGINE=fxm3i FXM3_NET=synthetic FXM3_RESULTS="$tmp"
export FXM3_INPUT="$tmp/input" FXM3_SESSION_FILE="$tmp/input/session" FXM3_CASE=synthetic
export FXM3_PORTAL_URL=http://127.0.0.1:7780
for file in receipt.json ground-truth.json session; do echo fixture > "$FXM3_INPUT/$file"; done
for gate_status in 37 0; do
    export gate_status
    status=0
    : > "$tmp/calls"
    sh "$tmp/m3-exit.sh" synthetic >/dev/null || status=$?
    expected=37
    if [ "$gate_status" = 0 ]; then expected=1; fi
    [ "$status" = "$expected" ] && [ "$(tail -1 "$tmp/calls")" = 'hostile all' ] ||
        { echo 'FAIL: browser gate failure did not stop qualification' >&2; exit 1; }
done
for file in "$tmp"/synthetic.*/status.json; do
    grep -q '"status":"failed","milestone":false' "$file"
done
echo 'PASS: failed browser gate and missing report both stop qualification'
