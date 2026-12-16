#!/usr/bin/env bash
# Run in the offline builder from /src. Keep both outputs for inspection.
set -euo pipefail
if [[ ${1:-} != inventory ]] || (( $# > 2 )); then
    echo 'usage: bash scripts/test/m8/release-fixtures.sh inventory [OUT]' >&2
    exit 2
fi
if (( $# == 2 )); then
    root=$2
    mkdir -p -- "$root"
else
    root=$(mktemp -d)
fi
echo "Unsigned fixture outputs in $root"
for child in synthetic first second; do
    if [[ -e $root/$child || -L $root/$child ]]; then
        echo "FAIL expected fresh output at $root/$child" >&2
        exit 1
    fi
done
generate() { bash scripts/release/provenance.sh "$@"; }
verify() {
    (cd "$1" && test -s release.json && sha256sum --check --strict --quiet SHA256SUMS)
}

generate "$root/synthetic" --synthetic
verify "$root/synthetic"
echo 'PASS synthetic single-module fixture only'

generate_full() {
    local report
    status=0
    report=$(generate "$1") || status=$?
    printf '%s\n' "$report"
    # The generator reports its snapshot only after validation returns.
    [[ $report == 'unsigned fixture, provisional, awaiting owner, synthetic=false, snapshot='* ]] ||
        { echo "FAIL generation incomplete for $1" >&2; exit 1; }
}
generate_full "$root/first"
first=$status
generate_full "$root/second"
second=$status
verify "$root/first"
verify "$root/second"
diff -r "$root/first" "$root/second"
echo 'PASS two full unsigned fixture trees are byte-identical, including SBOM and provenance'
if (( first != second )); then
    echo 'FAIL inconsistent validation results' >&2
    exit 1
fi
if (( first != 0 )); then
    echo 'FAIL full inventory refused on both runs, see diagnostics above' >&2
    exit "$first"
fi
echo 'PASS full fixture validation (unsigned, provisional, awaiting owner)'
