#!/usr/bin/env bash
# 用法：bash tools/test_sh_test.sh。验 tools/test.sh 的结果核对（漏跑、重复、多出来都要报错），
# 并在只有 cmd/nakama 的小模块里真跑一遍：用例打印非 UTF-8 字节不影响结果，失败原因不被截断。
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

mkdir -p "$dir/toy/cmd/nakama"
printf 'module toy\n\ngo 1.24\n' >"$dir/toy/go.mod"
printf 'package main\n\nfunc main() {}\n' >"$dir/toy/cmd/nakama/main.go"
script="$PWD/test.sh"
toy() { # 期望退出码 用例体
  local rc=0
  printf 'package main\n\nimport (\n\t"fmt"\n\t"testing"\n)\n\nfunc TestBytes(t *testing.T) {\n\t%s\n}\n' "$2" >"$dir/toy/cmd/nakama/main_test.go"
  (cd "$dir/toy" && env -u LC_ALL LANG=en_US.UTF-8 SHARDS=2 bash "$script") >"$dir/log" 2>&1 || rc=$?
  [ "$rc" = "$1" ] && return 0
  echo "FAIL toy: rc=$rc, want $1" >&2
  cat "$dir/log" >&2
  exit 1
}
toy 0 'fmt.Println("\xff\xfe")'
toy 1 'fmt.Println("\xff\xfe"); t.Error("reason-after-bad-bytes")'
grep -q reason-after-bad-bytes "$dir/log" || { echo "FAIL toy: 失败原因被截断" >&2; cat "$dir/log" >&2; exit 1; }
echo ok
