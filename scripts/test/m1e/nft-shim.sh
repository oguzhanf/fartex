#!/bin/sh
# Test-lane shim, not part of Fartex. The kernel of the machine that runs the lanes (Docker Desktop,
# WSL2 6.6) has no nft_fib module, so `nft` refuses the rule "fib daddr type local jump
# NETAVARK-HOSTPORT-DNAT" that netavark 1.14 and 2.x install for every network. On a normal host that
# module exists. lane-entry.sh installs this wrapper first in PATH only when a probe shows the module
# is missing. It removes the `fib` match from rules that netavark sends (the jump then runs for all
# packets; the chain it jumps to matches address and port itself) and passes everything else through.
if [ ! -f /.dockerenv ] || [ ! -f /usr/local/share/fartex-m1e-test-lane ]; then
    printf '%s\n' 'The nft shim requires the disposable M1e test lane image.' >&2
    exit 1
fi
real=/usr/sbin/nft
[ -x "$real" ] || real=/sbin/nft
case " $* " in
*" -j -f - "*|*" -j -f /dev/stdin "*)
    jq -c '
      def nofib: if type == "object" and has("match") and (.match.left | type == "object") and (.match.left | has("fib")) then empty else . end;
      .nftables |= map(if (.add.rule.expr? // null) != null then .add.rule.expr |= map(nofib) else . end)
    ' | exec "$real" "$@"
    ;;
*) exec "$real" "$@" ;;
esac
