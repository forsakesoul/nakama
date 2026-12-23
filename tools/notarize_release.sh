#!/usr/bin/env bash
# 用法：tools/notarize_release.sh <vX.Y.Z> [--dry-run]
# 在发布公开之后，用 Developer ID 签名两个发布包里的程序、交 Apple 公证，再替换线上的两个包和 SHA256SUMS。
# --dry-run 仍会签名并提交 Apple 公证，只是不改线上发布，产物目录保留。
# 需要 gh（对仓库有写权限）、asc（凭据由环境变量或钥匙串提供）和 Developer ID Application 证书；
# 匹配到多个证书时用 NAKAMA_SIGN_IDENTITY 指定。
# 上传中途失败且保留目录也丢了时：用 workflow_dispatch 给该 tag 补包，再重跑本脚本。
set -euo pipefail

repo=forsakesoul/nakama
archs="arm64 amd64"
files="nakama-darwin-arm64.tar.gz nakama-darwin-amd64.tar.gz SHA256SUMS"

usage() { echo "usage: tools/notarize_release.sh <vX.Y.Z> [--dry-run]" >&2; exit 2; }
die() { echo "错误：$*" >&2; exit 1; }

[[ $# -ge 1 && $# -le 2 && $1 =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || usage
[[ $# -eq 1 || $2 == --dry-run ]] || usage
tag=$1
dry="${2:-}"

draft="$(gh release view "$tag" -R "$repo" --json isDraft --jq .isDraft)"
[[ $draft == false ]] || die "${tag} 还是草稿，发布公开后再运行"

work="$(mktemp -d "${TMPDIR:-/tmp}/nakama-notarize.XXXXXX")"
stage=clean # clean：退出时删目录；signed、uploading：保留目录；keep：成功但保留
pids=""
cleanup() {
  # shellcheck disable=SC2086
  [[ -z $pids ]] || kill $pids 2>/dev/null || true
  case $stage in
    clean) rm -rf "$work" ;;
    signed) echo "保留工作目录：${work}" >&2 ;;
    uploading)
      echo "保留工作目录：${work}" >&2
      echo "线上文件可能新旧混合或缺失，重试上传：" >&2
      printf 'gh release upload %s -R %s --clobber %q %q %q\n' "$tag" "$repo" \
        "$work/new/nakama-darwin-arm64.tar.gz" "$work/new/nakama-darwin-amd64.tar.gz" "$work/new/SHA256SUMS" >&2
      ;;
  esac
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

notarized() { codesign --verify --strict -R=notarized --check-notarization "$1" >/dev/null 2>&1; }

# 线上三个文件与目录 $1 里的逐字节一致；给了 $2 时还要求都由该账号上传。
same_as_remote() {
  local dir=$1 login="${2:-}" assets f sum
  assets="$(gh api "repos/$repo/releases/tags/$tag" --jq '.assets[] | .name + " " + .digest + " " + .uploader.login')" || return 1
  for f in $files; do
    sum="$(shasum -a 256 "$dir/$f" | cut -d' ' -f1)"
    if [[ -n $login ]]; then
      grep -qxF "$f sha256:$sum $login" <<<"$assets" || return 1
    else
      grep -qF "$f sha256:$sum " <<<"$assets" || return 1
    fi
  done
}

mkdir "$work/orig" "$work/new"
for f in $files; do
  gh release download "$tag" -R "$repo" -D "$work/orig" -p "$f"
done
for arch in $archs; do
  grep -q "  nakama-darwin-$arch.tar.gz\$" "$work/orig/SHA256SUMS" || die "SHA256SUMS 里没有 ${arch} 包"
done
(cd "$work/orig" && shasum -a 256 -c SHA256SUMS)

todo=""
for arch in $archs; do
  mkdir -p "$work/ex/$arch"
  # -p：否则权限位受本机 umask 影响，重打包后带给所有用户。
  tar -xpzf "$work/orig/nakama-darwin-$arch.tar.gz" -C "$work/ex/$arch"
  bin="$work/ex/$arch/nakama/bin/nakama"
  notarized "$bin" && continue
  info="$(codesign -dvv "$bin" 2>&1 || true)" # 含证书持有人姓名，不打印
  [[ $info != *"Authority=Developer ID Application"* ]] ||
    die "${arch} 已有 Developer ID 签名但公证检查没通过（可能是 Apple 查询暂时失败），稍后重跑；不重新签名"
  todo="$todo $arch"
done
if [[ -z $todo ]]; then
  echo "${tag} 的两个程序都已公证，无需处理"
  exit 0
fi

# 只给 release.yml 自己上传的文件签名。
same_as_remote "$work/orig" 'github-actions[bot]' ||
  die "线上文件不全是 github-actions[bot] 上传的那一份，拒绝签名"

for arch in $todo; do
  codesign --force --timestamp --options runtime --identifier forsakesoul.nakama \
    --sign "${NAKAMA_SIGN_IDENTITY:-Developer ID Application}" "$work/ex/$arch/nakama/bin/nakama"
done
stage=signed

for arch in $todo; do
  ditto -c -k "$work/ex/$arch/nakama/bin/nakama" "$work/nakama-$arch.zip"
  asc notarization submit --file "$work/nakama-$arch.zip" --wait --output json >"$work/notary-$arch.json" 2>&1 &
  pids="$pids $!"
done
echo "已提交公证（${todo# }），等待 Apple"
failed=""
for pid in $pids; do
  wait "$pid" || failed=1
done
pids=""
[[ -z $failed ]] || die "公证提交失败，见 ${work}/notary-*.json"

# 条目名与权限位
listing() { tar -tvzf "$1" | awk '{print $1, $NF}' | sort; }

for arch in $archs; do
  f="nakama-darwin-$arch.tar.gz"
  if [[ " $todo " == *" $arch "* ]]; then
    COPYFILE_DISABLE=1 tar --format ustar --no-xattrs --no-mac-metadata --uid 0 --gid 0 \
      -czf "$work/new/$f" -C "$work/ex/$arch" nakama
  else
    cp "$work/orig/$f" "$work/new/$f"
  fi
  [[ "$(listing "$work/orig/$f")" == "$(listing "$work/new/$f")" ]] || die "${f} 的条目或权限与原包不一致"
  mkdir -p "$work/was/$arch" "$work/chk/$arch"
  tar -xpzf "$work/orig/$f" -C "$work/was/$arch"
  tar -xpzf "$work/new/$f" -C "$work/chk/$arch"
  # asc 对 Invalid、Rejected 之外的状态都返回 0，只认最终包里的程序。
  notarized "$work/chk/$arch/nakama/bin/nakama" || die "${f} 里的程序没通过公证检查，见 ${work}/notary-${arch}.json"
  cp "$work/was/$arch/nakama/bin/nakama" "$work/chk/$arch/nakama/bin/nakama"
  diff -r "$work/was/$arch" "$work/chk/$arch" >/dev/null || die "${f} 除 bin/nakama 外还有内容变化"
done
(cd "$work/new" && shasum -a 256 nakama-darwin-arm64.tar.gz nakama-darwin-amd64.tar.gz >SHA256SUMS)

if [[ -n $dry ]]; then
  stage=keep
  echo "dry-run：没有改线上发布。产物目录：${work}/new"
  cat "$work/new/SHA256SUMS"
  exit 0
fi

same_as_remote "$work/orig" || die "线上文件在处理期间变了，没有上传"
stage=uploading
gh release upload "$tag" -R "$repo" --clobber \
  "$work/new/nakama-darwin-arm64.tar.gz" "$work/new/nakama-darwin-amd64.tar.gz" "$work/new/SHA256SUMS"
same_as_remote "$work/new" || die "上传后线上文件与产物不一致"
stage=clean
echo "${tag} 已替换为公证过的发布包"
