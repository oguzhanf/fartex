#!/bin/sh
# Disposable fixture dispatcher. Its inputs are framed data, never shell code.
set -eu
export LC_ALL=C
export PATH=/usr/bin:/bin
umask 077

deny() {
    printf '%s\n' 'operation denied' >&2
    exit 64
}

operation=${SSH_ORIGINAL_COMMAND-}
case "$operation" in
    identify|journal|audit|state) ;;
    *) deny ;;
esac

work=$(mktemp -d /tmp/fxm2s-ssh.XXXXXX)
trap 'rm -f "$work/request" "$work/body"; rmdir "$work"' EXIT
trap 'exit 1' HUP INT TERM
# Limit both bytes and time spent waiting for the sender to close stdin.
timeout 5 head -c 129 > "$work/request" || deny
[ "$(wc -c < "$work/request")" -lt 129 ] || deny

emit() {
    size=$(wc -c < "$work/body")
    printf 'FARTEX-SSH-1 %s %d %s %s\n' "$1" "$((size + 0))" "$2" "$3"
    cat "$work/body"
}

: > "$work/body"
if [ "$operation" = identify ]; then
    [ ! -s "$work/request" ] || deny
    printf '%s\n' linux brokered:linux-ssh 1 fxm2-linux-fixture-v1 > "$work/body"
    emit ok 0 0
    exit 0
fi

# Preserve and validate the final LF and reject bytes POSIX read could ignore.
od -An -v -tu1 "$work/request" | awk '
    { for (i=1; i<=NF; i++) {
        if ($i == 10) { lines++; last = 10 }
        else if ($i >= 32 && $i <= 126) { last = $i }
        else bad = 1
    } }
    END { exit (bad || lines != 3 || last != 10) }
' || deny
{
    IFS= read -r from && IFS= read -r until && IFS= read -r units
} < "$work/request" || deny

case "$operation:$units" in
    journal:sshd.service,systemd-logind.service|audit:|state:) ;;
    *) deny ;;
esac

# Keep validated request values out of process arguments, including awk -v.
FXM2S_FROM="$from" FXM2S_UNTIL="$until" awk 'BEGIN {
    from = ENVIRON["FXM2S_FROM"]
    until = ENVIRON["FXM2S_UNTIL"]
    exit !(from ~ /^[1-9][0-9]*$/ && until ~ /^[1-9][0-9]*$/ &&
        length(from) <= 16 && length(until) <= 16 &&
        until + 0 <= 4102444800000000 && until + 0 > from + 0 && until - from <= 86400000000)
}' > /dev/null || deny

# The fixture data and coverage metadata are root-managed. These are native
# text-format examples, with no backing journald, auditd or service manager.
fixture_dir=/var/lib/fartex-ssh
case "$operation" in
    journal) source=$fixture_dir/journal.export; missing='missing-journal' ;;
    audit) source=$fixture_dir/audit.log; missing='missing-audit' ;;
    state) source=$fixture_dir/state.tsv; missing=unavailable ;;
esac
if [ -d "$fixture_dir" ] && [ ! -x "$fixture_dir" ]; then
    emit denied 0 0
    exit 0
fi
if [ ! -f "$source" ]; then
    emit "$missing" 0 0
    exit 0
fi
if [ ! -r "$source" ]; then
    emit denied 0 0
    exit 0
fi

if [ "$operation" = state ]; then
    sample=1767227400000000
    if [ "$sample" -lt "$from" ] || [ "$sample" -ge "$until" ]; then
        emit unavailable 0 0
        exit 0
    fi
    cat "$source" > "$work/body" 2>/dev/null || { : > "$work/body"; emit failed 0 0; exit 0; }
    emit ok "$sample" 0
    exit 0
fi

earliest=1767225600000000
export_end=1767229200000000
if [ "$from" -ge "$export_end" ]; then
    emit unavailable 0 0
    exit 0
fi

status=ok
if [ "$from" -lt "$earliest" ]; then
    status=retention
    from=$earliest
fi
if [ "$until" -gt "$export_end" ]; then
    status=truncated
    until=$export_end
fi

export FXM2S_FROM="$from" FXM2S_UNTIL="$until"
if [ "$operation" = journal ]; then
    # The fixture stores complete text-mode export records with LF separators.
    awk 'BEGIN { RS=""; FS="\n" }
        {
            epoch = ""; allowed = 0
            for (i=1; i<=NF; i++) {
                if ($i ~ /^__REALTIME_TIMESTAMP=[0-9]+$/) epoch = substr($i, 22) + 0
                if ($i == "_SYSTEMD_UNIT=sshd.service" || $i == "_SYSTEMD_UNIT=systemd-logind.service") allowed = 1
            }
            if (allowed && epoch != "" && epoch >= ENVIRON["FXM2S_FROM"] + 0 && epoch < ENVIRON["FXM2S_UNTIL"] + 0)
                printf "%s\n\n", $0
        }' "$source" > "$work/body" 2>/dev/null || status=failed
else
    awk '/^type=(USER_AUTH|USER_LOGIN) / && $2 ~ /^msg=audit\([0-9]+[.][0-9][0-9][0-9]:[0-9]+\):$/ {
        split(substr($2, 11), stamp, /[.:]/)
        epoch = stamp[1] * 1000000 + stamp[2] * 1000
        if (epoch >= ENVIRON["FXM2S_FROM"] + 0 && epoch < ENVIRON["FXM2S_UNTIL"] + 0) print
    }' "$source" > "$work/body" 2>/dev/null || status=failed
fi
if [ "$status" = failed ]; then
    : > "$work/body"
    emit failed 0 0
else
    emit "$status" 0 "$earliest"
fi
