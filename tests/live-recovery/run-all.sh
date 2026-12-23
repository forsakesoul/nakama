#!/bin/sh
# Run gain and tight for every given Worker engine in parallel, each in its own private Rex server.
# Usage: run-all.sh <engine>[=gain|=tight]...   Prints one line per case; exits 0 only if audit.py passes them all.
set -u
[ $# -gt 0 ] || { echo "usage: run-all.sh <engine>[=gain|=tight]..." >&2; exit 2; }
for arg in "$@"; do
    case $arg in *=gain | *=tight) ;; *=*) echo "unknown case in $arg" >&2; exit 2 ;; esac
done
umask 077
here=$(cd "$(dirname "$0")" && pwd -P)
out=$(mktemp -d "$(cd /tmp && pwd -P)/nkall.XXXXXX")
rexbin=${REX_BIN_DIR:-"$HOME/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS"}/rex
echo "logs $out"

r() { REX_SERVER="unix://$run/rex.sock" "$rexbin" --autostart=false "$@"; }

# Screens go away with the server and are the only trace of a member that never answered.
# They can show account details: keep them with the local logs.
screens() {
    s=$(r api call session.list 2>/dev/null | python3 -c 'import json, sys
print(json.load(sys.stdin)["sessions"][0]["session_id"])' 2>/dev/null) || return 0
    r api call -s "$s" session.list_blocks 2>/dev/null | python3 -c 'import json, sys
for b in json.load(sys.stdin)["blocks"]: print(b["block_id"], b.get("label") or "anchor")' 2>/dev/null |
        while read -r b label; do r capture -s "$s" -b "$b" --format text </dev/null >"$log.screen-$label" 2>&1 || :; done
}

cleanup() {
    run=$(sed -n 's/^Run directory //p' "$log.start" 2>/dev/null)
    [ -n "$run" ] || return 0
    screens
    r server stop >/dev/null 2>&1 || :
    rm -f "$run/model/auth.json"
}

# Runs in its own subshell, so the trap cleans up exactly this case.
one() {
    log=$out/$3
    trap cleanup EXIT
    trap 'exit 143' TERM
    began=$(date +%s)
    result=START_FAILED
    if "$here/start.sh" "$1" "$2" rex >"$log.start" 2>&1; then
        run=$(sed -n 's/^Run directory //p' "$log.start")
        result=DRIVE_FAILED
        if "$here/drive.sh" "$run" >"$log.drive" 2>&1; then
            result=TIMEOUT
            from=$(date +%s)
            while [ $(($(date +%s) - from)) -lt 720 ]; do
                python3 "$here/audit.py" "$run" >"$log.audit" 2>&1 || :
                if [ "$(grep -c ' W1 -> O1 ' "$log.audit")" -ge 2 ]; then result=$(sed -n 's/^verdict: \([A-Z]*\).*/\1/p' "$log.audit"); break; fi
                # W1 idle for 2 minutes with the chain incomplete: a healthy O1 answers within half a minute,
                # and one that waits on its own background command stays "working" forever.
                if grep -qE '^  worker .* idle=([2-9]|[0-9]{2,})m' "$log.audit"; then result=STALLED; break; fi
                sleep 3
            done
        fi
    fi
    why=$(sed -n 's/^verdict: FAIL/ -/p' "$log.audit" 2>/dev/null)
    echo "$3 ${result:-AUDIT_FAILED} $(($(date +%s) - began))s$why  $log.*" | tee "$log.result"
    [ "$result" = PASS ]
}

pids=
trap 'kill $pids 2>/dev/null; wait; exit 130' INT TERM
for arg in "$@"; do
    engine=${arg%=*} modes="gain tight"
    case $arg in *=gain | *=tight) modes=${arg##*=} ;; esac
    for mode in $modes; do
        # / and : in engine names do not belong in a file name.
        (one "$engine" "$mode" "$(printf %s "$engine" | tr '/:' '__')-$mode") &
        pids="$pids $!"
    done
done
rc=0
for pid in $pids; do wait "$pid" || rc=1; done
exit $rc
