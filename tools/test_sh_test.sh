#!/usr/bin/env bash
# 用法：bash tools/test_sh_test.sh。验 tools/test.sh 的结果核对：漏跑、重复、多出来都要报错。
set -euo pipefail
cd "$(dirname "$0")"
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
printf '%s\n' TestA TestB TestC >"$dir/all"

check() { # 说明 期望退出码 结果里应提到的内容 实际跑完的用例…
  local name="$1" want="$2" says="$3" rc=0 out
  shift 3
  printf '%s\n' "$@" >"$dir/ran"
  out="$(bash ./test.sh --verify "$dir/all" "$dir/ran" 2>&1)" || rc=$?
  [ "$rc" = "$want" ] && [[ $out == *"$says"* ]] && return 0
  echo "FAIL $name: rc=$rc, output: $out" >&2
  exit 1
}

check 一致 0 "" TestC TestA TestB
check 漏一条 1 TestB TestA TestC
check 重复一条 1 "不止一次" TestA TestB TestB TestC
check 名单外 1 TestD TestA TestB TestC TestD
check 空结果 1 TestA ""
echo ok
