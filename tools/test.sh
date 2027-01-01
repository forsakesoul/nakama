#!/usr/bin/env bash
# 用法：tools/test.sh（在仓库根运行）
# 跑全部 go test。cmd/nakama 的测试都是串行的，单进程会贴着 go test 默认的 10 分钟上限，
# 所以按名字轮流分成 SHARDS 份（默认取 CPU 核数，至少 4）并行；其余包照常跑。任一份失败即以非 0 退出。
# 机器忙时单份也可能超过 10 分钟，每个 go test 的总时限默认放到 20m。命令行的 -timeout 会盖过
# GOFLAGS 里的，要改时限用 TEST_TIMEOUT。
set -euo pipefail

# 非交互或后台 shell 可能继承到被忽略的 SIGHUP，TestPickSignalDuringInput/hangup 会收不到信号。
# bash 恢复不了入口处就被忽略的信号，所以经 python3 恢复后重新执行自己。
if [ -z "${NAKAMA_TEST_SIGNALS_RESET:-}" ] && command -v python3 >/dev/null; then
  export NAKAMA_TEST_SIGNALS_RESET=1
  exec python3 -c 'import os, signal, sys
for s in (signal.SIGHUP, signal.SIGPIPE, signal.SIGXFSZ): signal.signal(s, signal.SIG_DFL)
os.execvp(sys.argv[1], sys.argv[1:])' "$0" "$@"
fi

cores="$(getconf _NPROCESSORS_ONLN)"
shards="${SHARDS:-$((cores > 4 ? cores : 4))}"
out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT

go test -trimpath -list . ./cmd/nakama | grep -E '^(Test|Example|Fuzz)' >"$out/all"
pids=()
for ((i = 0; i < shards; i++)); do
  names="$(awk -v n="$shards" -v i="$i" 'NR % n == i' "$out/all" | paste -sd '|' -)"
  [ -n "$names" ] || continue
  go test -trimpath -count=1 -timeout "${TEST_TIMEOUT:-20m}" -run "^($names)\$" ./cmd/nakama >"$out/$i.log" 2>&1 &
  pids+=($!)
done
go list ./... | grep -v '/cmd/nakama$' | xargs go test -trimpath -count=1 -timeout "${TEST_TIMEOUT:-20m}" >"$out/rest.log" 2>&1 &
pids+=($!)

rc=0
for pid in "${pids[@]}"; do wait "$pid" || rc=1; done
cat "$out"/*.log
echo "cmd/nakama: $(wc -l <"$out/all" | tr -d ' ') tests in $shards shards"
exit $rc
