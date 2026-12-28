#!/usr/bin/env bash
# 用法：bash tools/tested_on_pr_test.sh
# 在临时 git 仓库里跑真实的 tested_on_pr.sh，gh 用假的，不联网。
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/tested_on_pr.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp:?}"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid
export GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid

mkdir "$tmp/bin" "$tmp/api"
cat >"$tmp/bin/gh" <<'GH'
#!/usr/bin/env bash
[ "$1" = api ] || exit 2
case "$2" in
  repos/o/r/actions/artifacts\?name=*)
    name="${2#*name=}"
    file="$FAKE_API/artifacts-${name%%&*}"
    [ -e "$FAKE_API/artifacts-error" ] && exit 1
    if [ -e "$file" ]; then cat "$file"; else echo '{"total_count":0,"artifacts":[]}'; fi
    ;;
  repos/o/r/actions/runs/*) cat "$FAKE_API/run-${2##*/}" ;;
  *) echo "unexpected gh api $2" >&2; exit 2 ;;
esac
GH
chmod +x "$tmp/bin/gh"
export PATH="$tmp/bin:$PATH" FAKE_API="$tmp/api"

cd "$tmp"
git init -q -b main repo
cd repo
mkdir -p .github/workflows tools
echo ci >.github/workflows/ci.yml
echo test >tools/test.sh
echo a >a
git add -A
git commit -qm base
base="$(git rev-parse HEAD)"

# commit <parent> <path> <content>：在 parent 上改一个文件，输出新提交。
commit() {
  git checkout -q --detach "$1"
  echo "$3" >"$2"
  git add -A
  git commit -qm "$2=$3"
  git rev-parse HEAD
}
release="$(commit "$base" f feature)"
tree="$(git rev-parse "$release^{tree}")"

artifacts() { # artifacts <查询名里的 tree> <条目里的 tree> <run id>...
  local query="$1" entry="$2" items="" id
  shift 2
  for id in "$@"; do
    items="$items${items:+,}{\"name\":\"tested-tree-$entry\",\"workflow_run\":{\"id\":$id}}"
  done
  echo "{\"artifacts\":[$items]}" >"$FAKE_API/artifacts-tested-tree-$query"
}
run() { # run <id> [改写字段的 jq 表达式]
  jq -n '{path: ".github/workflows/ci.yml", event: "pull_request", status: "completed", conclusion: "success",
    repository: {full_name: "o/r"}, head_repository: {full_name: "o/r"}}' | jq "${2:-.}" >"$FAKE_API/run-$1"
}
# 每个用例从能通过的状态出发，只改一处。
reset() {
  rm -f "${FAKE_API:?}"/*
  artifacts "$tree" "$tree" 1
  run 1
  git -C "$tmp/repo" checkout -q --detach "$release"
  BEFORE="$base" FORCED=false
}

failed=0 total=0
expect() { # expect <true|false> <说明>
  local want="$1" got rc=0
  total=$((total + 1))
  got="$(GH_REPO=o/r BEFORE="$BEFORE" FORCED="$FORCED" "$script" 2>"$tmp/stderr")" || rc=$?
  if [ "$got" != "$want" ] || [ "$rc" != 0 ]; then
    echo "FAIL: $2: want $want, got '$got' rc=$rc" >&2
    cat "$tmp/stderr" >&2
    failed=$((failed + 1))
  elif [ "$want" = false ] && [ ! -s "$tmp/stderr" ]; then
    echo "FAIL: $2: no reason on stderr" >&2
    failed=$((failed + 1))
  fi
}

reset
expect true "passed PR run"

reset
squash="$(git commit-tree "$tree" -p "$base" -m squash)"
git checkout -q --detach "$squash"
[ "$(git rev-parse HEAD)" != "$release" ] && [ "$(git rev-list --count HEAD)" = 2 ]
expect true "squash merge with the same tree"

reset
artifacts "$tree" "$tree" 1 2 3 3
run 1 '.conclusion = "failure"'
run 3
expect true "one qualifying run among several, another query failing"

reset
rm "${FAKE_API:?}"/artifacts-*
expect false "no artifact"
reset
artifacts "$tree" 0000000000000000000000000000000000000000 1
expect false "artifact name differs"

# PR 测的是旧 main 上的合并树；main 改回一处后再合并，发布树与它不同。
reset
reverted="$(commit "$base" a reverted)"
merged="$(commit "$reverted" f feature)"
git checkout -q --detach "$merged"
BEFORE="$reverted"
expect false "released tree differs from the tested tree"

for change in \
  '.head_repository.full_name = "fork/r"' \
  '.repository.full_name = "fork/r"' \
  '.path = ".github/workflows/other.yml"' \
  '.event = "push"' \
  '.event = "workflow_dispatch"' \
  '.status = "in_progress"' \
  '.conclusion = "failure"' \
  '.conclusion = "cancelled"' \
  'del(.path)' 'del(.event)' 'del(.status)' 'del(.conclusion)' \
  'del(.repository)' 'del(.head_repository)' '.head_repository = null'; do
  reset
  run 1 "$change"
  expect false "run with $change"
done

for path in .github/workflows/ci.yml tools/test.sh; do
  reset
  changed="$(commit "$base" "$path" changed)"
  changedtree="$(git rev-parse "$changed^{tree}")"
  artifacts "$changedtree" "$changedtree" 1
  expect false "$path changed"
done

reset; FORCED=true; expect false "forced push"
reset; FORCED=""; expect false "FORCED empty"
reset; BEFORE=0000000000000000000000000000000000000000; expect false "BEFORE all zeros"
reset; BEFORE=""; expect false "BEFORE empty"
reset; BEFORE=1111111111111111111111111111111111111111; expect false "BEFORE unknown"
reset; BEFORE=main; expect false "BEFORE is not a commit id"

reset; : >"$FAKE_API/artifacts-error"; expect false "gh fails on artifacts"
reset; rm "${FAKE_API:?}/run-1"; expect false "gh fails on the run"
reset; echo 'not json' >"$FAKE_API/artifacts-tested-tree-$tree"; expect false "artifacts not JSON"
reset; echo '{"message":"Not Found"}' >"$FAKE_API/artifacts-tested-tree-$tree"; expect false "artifacts without a list"
reset; : >"$FAKE_API/artifacts-tested-tree-$tree"; expect false "empty artifacts response"
reset; echo 'not json' >"$FAKE_API/run-1"; expect false "run not JSON"
reset; : >"$FAKE_API/run-1"; expect false "empty run response"

echo "tested_on_pr_test: $((total - failed))/$total passed"
[ "$failed" = 0 ]
