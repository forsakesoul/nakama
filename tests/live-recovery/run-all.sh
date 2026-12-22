#!/bin/sh
# Run gain and tight for every given Worker engine in parallel, each in its own private Rex server.
# Usage: run-all.sh <engine>...   Prints one line per case; exits non-zero if any case did not finish.
# FINISHED only means four messages were delivered: read each audit file before recording PASS.
set -u
[ $# -gt 0 ] || { echo "usage: run-all.sh <engine>..." >&2; exit 2; }
umask 077
here=$(cd "$(dirname "$0")" && pwd -P)
out=$(mktemp -d "$(cd /tmp && pwd -P)/nkall.XXXXXX")
rexbin=${REX_BIN_DIR:-"$HOME/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS"}/rex
echo "logs $out"

cleanup() {
    run=$(sed -n 's/^Run directory //p' "$log.start" 2>/dev/null)
    [ -n "$run" ] || return 0
    REX_SERVER="unix://$run/rex.sock" "$rexbin" --autostart=false server stop >/dev/null 2>&1 || :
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
                if [ "$(grep -c ' W1 -> O1 ' "$log.audit")" -ge 2 ]; then result=FINISHED; break; fi
                # Both members idle for 2 minutes with the chain incomplete: nobody is left to move it.
                if [ "$(grep -cE '^  (owner|worker) .* idle=([2-9]|[0-9]{2,})m' "$log.audit")" -eq 2 ]; then result=STALLED; break; fi
                sleep 3
            done
        fi
    fi
    echo "$3 $result $(($(date +%s) - began))s $log.*" | tee "$log.result"
    [ $result = FINISHED ]
}

pids=
trap 'kill $pids 2>/dev/null; wait; exit 130' INT TERM
for engine in "$@"; do
    for mode in gain tight; do
        # Quoted engine names may contain / and :, which do not belong in a file name.
        (one "$engine" "$mode" "$(printf %s "$engine" | tr '/:' '__')-$mode") &
        pids="$pids $!"
    done
done
rc=0
for pid in $pids; do wait "$pid" || rc=1; done
exit $rc
