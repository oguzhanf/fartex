#!/bin/sh
# Require an actual top-level pass, even when a runner exits zero on skip.
require_pass() {
    name=$1
    shift
    output=$("$@") || { printf '%s\n' "$output" >&2; exit 1; }
    printf '%s\n' "$output"
    printf '%s\n' "$output" | grep -q "^--- PASS: $name (" ||
        { echo "missing required pass for $name" >&2; exit 1; }
}
