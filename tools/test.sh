#!/usr/bin/env bash
# 用法：tools/test.sh（在仓库根运行）
# 跑全部 go test。cmd/nakama 的测试都是串行的，单进程会贴着 go test 默认的 10 分钟上限，
# 所以编一次测试二进制，把用例切成很多小块，SHARDS 个进程（默认取 CPU 核数，至少 4）谁空谁领下一块；
# 其余包照常跑。跑完核对每个顶层用例恰好有一条结果。任一块失败或核对不上即以非 0 退出。
# 机器忙时一块也可能很慢，每个 go test 和每一块的总时限默认放到 20m。命令行的 -timeout 会盖过
# GOFLAGS 里的，要改时限用 TEST_TIMEOUT。
# 各块的输出写进文件：用例残留的子进程一直占着输出时，这里不会像 go test 那样报错。
# 这个脚本须自包含：release.yml 补包时拿它在旧 tag 的树里跑。
set -euo pipefail

# verify_ran 名单 结果：两个文件各一行一个顶层用例名，结果须与名单一致且没有重复。
verify_ran() {
  local missing extra twice
  missing="$(LC_ALL=C comm -23 <(LC_ALL=C sort -u "$1") <(LC_ALL=C sort -u "$2"))"
  extra="$(LC_ALL=C comm -13 <(LC_ALL=C sort -u "$1") <(LC_ALL=C sort -u "$2"))"
  twice="$(LC_ALL=C sort "$2" | uniq -d)"
  [ -n "$missing$extra$twice" ] || return 0
  [ -z "$missing" ] || printf 'test.sh: 名单里的用例没有结果：\n%s\n' "$missing" >&2
  [ -z "$extra" ] || printf 'test.sh: 结果里有名单外的用例：\n%s\n' "$extra" >&2
  [ -z "$twice" ] || printf 'test.sh: 用例跑了不止一次：\n%s\n' "$twice" >&2
  return 1
}
if [ "${1:-}" = --verify ]; then
  verify_ran "$2" "$3"
  exit
fi

# 非交互或后台 shell 可能继承到被忽略的 SIGHUP 或 SIGINT，发信号的用例会收不到。
# bash 恢复不了入口处就被忽略的信号，所以经 python3 恢复后重新执行自己。
if [ -z "${NAKAMA_TEST_SIGNALS_RESET:-}" ] && command -v python3 >/dev/null; then
  export NAKAMA_TEST_SIGNALS_RESET=1
  exec python3 -c 'import os, signal, sys
for s in (signal.SIGHUP, signal.SIGINT, signal.SIGPIPE, signal.SIGXFSZ): signal.signal(s, signal.SIG_DFL)
os.execvp(sys.argv[1], sys.argv[1:])' "$0" "$@"
fi

cores="$(getconf _NPROCESSORS_ONLN)"
jobs="${SHARDS:-$((cores > 4 ? cores : 4))}"
chunks=$((jobs * 15))
# 单条在 CI 上要八秒以上的用例各占一块、最先领，免得最后由一个进程单独收尾。改名或删掉的忽略即可。
slow="TestHostedEnginePasteLostOrHuge TestHostedEnginePasteHandBack TestNotifyRealEntry
TestDeliveryGateForEveryRole TestSnapshotGapsOnly TestCrossPaneRegistrationMirrorFailures"
out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT

export timeout="${TEST_TIMEOUT:-20m}" bin="$out/nakama.test"
go test -trimpath -c -o "$bin" ./cmd/nakama
(cd cmd/nakama && "$bin" -test.list .) | grep -E '^(Test|Example|Fuzz)' >"$out/all"

awk -v n="$chunks" -v slow="$(echo $slow)" -v dir="$out" '
  function put(names) { f = sprintf("%s/chunk.%04d", dir, ++k); print names >f; close(f) }
  BEGIN { split(slow, s); for (i in s) is[s[i]] = 1 }
  $0 in is { put($0); next }
  { i = r++ % n; block[i] = block[i] (block[i] == "" ? "" : "|") $0 }
  END { for (i = 0; i < n; i++) if (block[i] != "") put(block[i]) }' "$out/all"
total=("$out"/chunk.????)

run_chunk() {
  local f="$1" rc=0 start=$SECONDS
  (cd cmd/nakama && "$bin" -test.paniconexit0 -test.count=1 -test.timeout="$timeout" \
    -test.v=test2json -test.run "^($(cat "$f"))\$" </dev/null >"$f.raw" 2>&1) || rc=$?
  go tool test2json -p cmd/nakama <"$f.raw" >"$f.json"
  if [ "$rc" = 0 ]; then
    echo "ok   ${f##*/} $((SECONDS - start))s"
  else
    # 一次写出，免得和别的块交错。
    printf 'FAIL %s %ss rc=%s\n%s\n' "${f##*/}" "$((SECONDS - start))" "$rc" "$(LC_ALL=C tr -d '\026' <"$f.raw")"
    return 1
  fi
}
export -f run_chunk

rc=0
# 最早的几个 tag 只有 cmd/nakama 一个包，没有其他包就跳过。
others="$(go list ./... | sed '/\/cmd\/nakama$/d')"
rest=""
if [ -n "$others" ]; then
  echo "$others" | xargs go test -trimpath -count=1 -timeout "$timeout" >"$out/rest.log" 2>&1 &
  rest=$!
fi
printf '%s\n' "${total[@]}" | xargs -n 1 -P "$jobs" bash -c 'run_chunk "$0"' || rc=1
if [ -n "$rest" ]; then
  wait "$rest" || rc=1
  cat "$out/rest.log"
fi

LC_ALL=C sed -nE 's/.*"Action":"(pass|fail|skip)".*"Test":"([^"/]*)".*/\2/p' "$out"/chunk.*.json >"$out/ran"
verify_ran "$out/all" "$out/ran" || rc=1
echo "最慢的用例："
# test2json 的事件不一定带 Elapsed，从原始输出的结果行取。
cat "$out"/chunk.*.raw | LC_ALL=C tr -d '\026' | LC_ALL=C sed -nE 's/^--- (PASS|FAIL): ([^ /]+) \(([0-9.]+)s\)$/\3s \2/p' |
  LC_ALL=C sort -rn | LC_ALL=C awk 'NR <= 10' || true # 只是打印，不影响结果
echo "cmd/nakama: $(wc -l <"$out/all" | tr -d ' ') tests in ${#total[@]} chunks, $jobs at a time"
exit $rc
