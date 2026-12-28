#!/usr/bin/env bash
# 用法：GH_REPO=owner/name BEFORE=<push 前的 main> FORCED=<true|false> tools/tested_on_pr.sh
# 在待发布提交的工作树里运行。能证明 HEAD 的 tree 已在本仓库 PR 的 CI 上测过时 stdout 输出 true，
# 否则输出 false、原因写到 stderr。任何情况都退出 0：探测出问题只应让发布重测一次。
set -u

no() {
  echo "tested_on_pr: $*" >&2
  echo false
  exit 0
}

repo="${GH_REPO:-}"
before="${BEFORE:-}"
[ -n "$repo" ] || no "GH_REPO is empty"
[ "${FORCED:-}" = false ] || no "forced push or FORCED unset"
[[ $before =~ ^[0-9a-fA-F]{40}$ && ! $before =~ ^0+$ ]] || no "BEFORE is not a commit id: $before"
git rev-parse --verify --quiet "$before^{commit}" >/dev/null || no "BEFORE is not available locally: $before"
git diff --quiet "$before" HEAD -- ':(top).github/workflows/ci.yml' ':(top)tools/test.sh' ||
  no "ci.yml or tools/test.sh changed"
tree="$(git rev-parse --verify 'HEAD^{tree}')" || no "cannot resolve the HEAD tree"

name="tested-tree-$tree"
found="$(gh api "repos/$repo/actions/artifacts?name=$name&per_page=100")" || no "artifact query failed"
ids="$(jq -r --arg name "$name" \
  '[.artifacts[] | select(.name == $name) | .workflow_run.id | numbers] | unique | .[]' <<<"$found")" ||
  no "unexpected artifact response"

for id in $ids; do
  run="$(gh api "repos/$repo/actions/runs/$id")" || continue
  ok="$(jq -r --arg repo "$repo" '
    .path == ".github/workflows/ci.yml" and .event == "pull_request"
    and .status == "completed" and .conclusion == "success"
    and .repository.full_name == $repo and .head_repository.full_name == $repo' <<<"$run")" || continue
  if [ "$ok" = true ]; then
    echo "tested_on_pr: $name passed in run $id" >&2
    echo true
    exit 0
  fi
done
no "no successful pull_request run of ci.yml for $name"
