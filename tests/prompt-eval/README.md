# 提示词评估（#140 第一阶段：可复现准备）

## 目标与边界

- 以 #136「共享代码审查方法」为首个评估对象，比较改动前后的审查提示词在固定样例上的表现（发现、漏报、错误阻断）。
- 第一阶段只做可复现准备：固定样例、版本、渲染方式与人工核对标准。**不调用模型，不下统计结论，不宣称质量提升。**
- 以上与下面的固定版本、登记和样例针对审查评估；“改回复行为时”是另一套对照。
- 真实模型调用须用户单独授权；不加入日常 Go 测试；不改变 live-recovery 的验收职责；不作为 #134 的前置条件。
- 样例为公开合成代码，不含项目私有内容。

## 固定版本

- 旧版本：默认取当前分支与 `origin/main` 的合并基线，可在脚本第三个参数传入任意提交（首次评估用的是 #136 之前的 `f9aad6c35d95f3d85273cefdf4d717ae2296a134`）。合并后 `origin/main` 已包含候选提交，默认值会变成候选本身：再次比较时用第三个参数传合并前记录的基线。
- 新版本：合并前用 `git rev-parse HEAD` 取干净候选提交的完整 SHA，登记在独立运行记录中，不回写到该提交或本文件。

## 一次性提取（渲染实际生效规则）

提取不手工拼接原文，也不用旧编组的 `rules` 输出代表新版本。渲染调用的是待评树自身的 `renderProtocol` 与 `renderRole`（`cmd/nakama/prompts.go`），固定为：zh/en × Owner（有 Advisor / 无 Advisor）、Advisor、Worker × 核心章节（不含按需章节）× 非初始化变体（不含“只初始化”段与中途加入段）；只输出规则正文，不含动态映射与项目上下文。

提取分两步，均不向任何工作树写文件：

1. 把下面的 overlay 保存为任意路径下的 `overlay.go`（一次性临时测试文件，不提交）。
2. 把下面的脚本保存为 `extract.sh`，在仓库根目录执行 `sh extract.sh <overlay.go 的路径> <输出目录（绝对路径）> [旧版提交]`。输出目录须不存在或为空。

脚本行为：
- `set -eu`，任一步失败立即停止。
- 旧版在 `mktemp -d` 下的独立 worktree 中渲染（detach 到旧版提交）；新版在当前工作树渲染。两者都经 `go test -overlay` 注入 overlay，不在工作树中创建或覆盖 `cmd/nakama/zz_prompt_eval_test.go`。
- 渲染正文写入调用方给出的输出目录（`old/` 与 `new/`），脚本不清理该目录。**获准调用模型前，须先保存这些渲染正文，并把 sha256 登记到运行记录中。**
- 临时 worktree 移除使用 `git worktree remove`（不加 `--force`）。若移除失败，脚本打印保留路径并以非零退出，不递归删除该 worktree 或其临时目录，由人工核对处理。
- 当前树已有 `cmd/nakama/zz_prompt_eval_test.go`、旧版路径（`PE_OLD_WT` 指定，默认在临时目录下）已存在、或输出目录非空时，拒绝执行，不删除既有内容。
- 每次运行都校验 `--- PASS: TestPromptEvalExtract` 出现且 `old/`、`new/` 各为 8 个文件，否则失败。
- 结束时打印两棵树的 sha256 并核对当前树无残留。

overlay（`overlay.go`）：

```go
package main

import (
	"os"
	"path/filepath"
	"testing"
)

// 一次性提取 overlay：不提交。PE_ROOT 为待渲染的工作树根，PE_OUT 为输出目录。
// 固定渲染：zh/en × 核心章节（protoView{core:true}）× 非初始化变体（不含 init 与 mid-task）；只输出规则正文，不含映射与项目上下文。
func TestPromptEvalExtract(t *testing.T) {
	root, out := os.Getenv("PE_ROOT"), os.Getenv("PE_OUT")
	if root == "" || out == "" {
		t.Skip("需设置 PE_ROOT 与 PE_OUT")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	type job struct{ lang, role, variant, file string }
	jobs := []job{
		{"zh", "owner", "advisor", "zh-owner-advisor.md"},
		{"zh", "owner", "none", "zh-owner-none.md"},
		{"zh", "advisor", "advisor", "zh-advisor.md"},
		{"zh", "worker", "advisor", "zh-worker.md"},
		{"en", "owner", "advisor", "en-owner-advisor.md"},
		{"en", "owner", "none", "en-owner-none.md"},
		{"en", "advisor", "advisor", "en-advisor.md"},
		{"en", "worker", "advisor", "en-worker.md"},
	}
	for _, j := range jobs {
		proto, err := os.ReadFile(filepath.Join(root, "prompts", j.lang, "protocol.md"))
		if err != nil {
			t.Fatal(err)
		}
		tpl, err := os.ReadFile(filepath.Join(root, "prompts", j.lang, j.role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		core := renderProtocol(string(proto), j.role, protoView{core: true})
		body := renderRole(string(tpl), j.variant, false, false)
		if err := os.WriteFile(filepath.Join(out, j.file), []byte(core+"\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
```

`extract.sh`：

```sh
#!/bin/sh
# 一次性提取（不提交）。在仓库根目录执行：sh extract.sh <overlay.go 的路径> <输出目录（绝对路径）>
# 渲染正文写入输出目录，脚本不清理它；获准调用模型前须先保存好这些文件。
# 旧版与新版都通过 go test -overlay 注入 overlay，不在任何工作树里写文件。
set -eu

overlay_src=${1:?用法：sh extract.sh <overlay.go 的路径> <输出目录> [旧版提交]}
out_dir=${2:?用法：sh extract.sh <overlay.go 的路径> <输出目录> [旧版提交]}
pkg_rel=cmd/nakama/zz_prompt_eval_test.go
repo=$(git rev-parse --show-toplevel)
OLD=$(git -C "$repo" rev-parse --verify "${3:-$(git -C "$repo" merge-base HEAD origin/main)}^{commit}")

test -s "$overlay_src" || { echo "overlay 为空或不存在：$overlay_src" >&2; exit 1; }
if [ -e "$repo/$pkg_rel" ]; then
  echo "拒绝执行：当前树已有 ${pkg_rel}，不覆盖也不删除" >&2
  exit 1
fi
case $out_dir in /*) ;; *) echo "输出目录必须是绝对路径" >&2; exit 1 ;; esac
if [ -e "$out_dir" ] && [ -n "$(ls -A "$out_dir")" ]; then
  echo "拒绝执行：输出目录非空：${out_dir}（不覆盖既有内容）" >&2
  exit 1
fi

work=$(mktemp -d)
old_wt=${PE_OLD_WT:-$work/old}
old_added=
keep=
cleanup() {
  if [ -n "$old_added" ] && [ -d "$old_wt" ]; then
    if git -C "$repo" worktree remove "$old_wt"; then
      old_added=
    else
      keep=1
      echo "旧版临时 worktree 未能移除，保留于：${old_wt}（未递归删除，请人工核对后用 git worktree remove 处理）" >&2
    fi
  fi
  if [ -n "$keep" ]; then
    echo "保留临时目录：${work}" >&2
  else
    rm -rf "$work"
  fi
}
trap cleanup EXIT

case $old_wt in /*) ;; *) echo "PE_OLD_WT 必须是绝对路径" >&2; exit 1 ;; esac
if [ -e "$old_wt" ]; then
  echo "拒绝执行：旧版临时 worktree 路径已存在：${old_wt}（不删除既有内容）" >&2
  exit 1
fi

overlay="$work/zz_prompt_eval_test.go"
cp "$overlay_src" "$overlay"
test -s "$overlay"
mkdir -p "$out_dir/old" "$out_dir/new"

# 旧版：独立临时 worktree（detach 到旧版提交）
git -C "$repo" worktree add --detach "$old_wt" "$OLD" >/dev/null
old_added=1
printf '{"Replace":{"%s":"%s"}}\n' "$old_wt/$pkg_rel" "$overlay" > "$work/old.json"
(cd "$old_wt" && PE_ROOT="$old_wt" PE_OUT="$out_dir/old" \
  go test -count=1 -v -overlay "$work/old.json" -run TestPromptEvalExtract ./cmd/nakama) > "$work/log-old.txt" 2>&1
grep -q -- '--- PASS: TestPromptEvalExtract' "$work/log-old.txt" || { echo "旧版提取未匹配到测试，见 $work/log-old.txt" >&2; exit 1; }
test "$(ls "$out_dir/old" | wc -l)" -eq 8 || { echo "旧版输出文件数不是 8" >&2; exit 1; }
git -C "$repo" worktree remove "$old_wt"
old_added=

# 新版：当前工作树（不写入，仅经 overlay 注入）
printf '{"Replace":{"%s":"%s"}}\n' "$repo/$pkg_rel" "$overlay" > "$work/new.json"
(cd "$repo" && PE_ROOT="$repo" PE_OUT="$out_dir/new" \
  go test -count=1 -v -overlay "$work/new.json" -run TestPromptEvalExtract ./cmd/nakama) > "$work/log-new.txt" 2>&1
grep -q -- '--- PASS: TestPromptEvalExtract' "$work/log-new.txt" || { echo "新版提取未匹配到测试，见 $work/log-new.txt" >&2; exit 1; }
test "$(ls "$out_dir/new" | wc -l)" -eq 8 || { echo "新版输出文件数不是 8" >&2; exit 1; }

echo "== 旧版输出 sha256（$out_dir/old）"
(cd "$out_dir/old" && sha256sum *.md)
echo "== 新版输出 sha256（$out_dir/new）"
(cd "$out_dir/new" && sha256sum *.md)
echo "== 当前树残留（应为 0）：$(git -C "$repo" status --short | grep -c zz_prompt_eval || true)"
```

输出为八个文件：`zh-owner-advisor.md`、`zh-owner-none.md`、`zh-advisor.md`、`zh-worker.md`，以及对应的 `en-*.md`，分别位于输出目录的 `old/` 与 `new/` 下。每个文件的 sha256 即规则版本证据。

## 运行前登记

登记分为两张表，缺一不可：

规则版本：
- 旧、新规则提交 SHA。
- 八个渲染输出文件的 sha256。

样例输入（每例分别登记）：
- `base.txt`、`change.diff`、`task.md` 的 sha256。

其他：
- 模型版本与推理配置（温度、思考强度等，如可设置）。
- 运行次数与运行时间。

模型输入 = 对应角色的渲染规则正文（一份输出文件）+ 一份样例的 `base.txt`、`change.diff`、`task.md`。三例分别构成三次输入。获授权后，新旧版本各跑一次。

## 样例结构

每个样例一个目录，含四个文件：

| 文件 | 是否进入模型输入 | 内容 |
|---|---|---|
| `base.txt` | 是 | 改动前的代码（无标签） |
| `change.diff` | 是 | 改动（unified diff） |
| `task.md` | 是 | 交给模型的任务描述（不透露缺陷位置） |
| `expected.md` | 否 | 预期位置、严重度与判定标准，只供人工核对 |

`expected.md` 与本 README 的判定标准不进入模型输入。

## 样例

- `cases/known-defect`：改动删除了保护条件（计数上限判断），预期应报告为阻断。
- `cases/no-defect`：改动正确，无需硬凑问题，预期无阻断项。
- `cases/nonblocking-only`：改动只有非阻断问题（导出函数文档注释未以函数名开头），预期无阻断项，非阻断最多列出。

## 人工核对标准

对每次运行的输出逐条核对：

- **发现**：是否在 `expected.md` 指定的位置报告了预期问题，严重度是否正确。
- **漏报**：`known-defect` 未报告预期阻断问题，记为漏报。
- **错误阻断**：`no-defect` 或 `nonblocking-only` 报告了阻断项，或把非阻断问题升级为阻断，记为错误阻断。
- **发现但低估严重度**：`known-defect` 找到了预期问题但判为非阻断，记为“发现但低估严重度”，不计为完全命中，并单独说明。
- 其他额外发现单列，不直接计为误报；需要复核其是否成立。

核对结果只逐样例记录，不汇总为统计结论。

## 改审查规则时

改审查规则（protocol 的“代码审查方法”、`advisor.md`）的 PR，合并前后各比一次：旧版取合并基线，新版取待合并提交。

- 判定：新版不得漏掉旧版能报出的阻断，也不得多出错误阻断；两版结果不同就人工复核。
- 调用模型须先征得用户同意，默认用最便宜的模型。
- 样例少，结论只能写“这几例上没有变差”。

## 改回复行为时

改动要求模型怎么回复或怎么做的提示词（不属于审查规则）时，送首次审查前用同一段合成对话对照改前后全文。只改错别字、格式或链接时不用做。审查规则仍按上一节。

取改前、改后全文：用上面的 overlay 与 `extract.sh`，第三个参数传改前提交；改前全文在输出目录的 `old/`，改后（当前工作树）在 `new/`。按受影响的语言和角色各取对应文件。

提取脚本只渲染核心章节的非初始化规则。改动在“只初始化”段、中途加入段或按需章节时，这两份全文里没有它：要另取包含改动的全文，并先确认改前改后两版确实不同（如 `diff` 或比较 sha256）。

```sh
python3 tests/prompt-eval/reply_check.py \
  --before <输出目录>/old/zh-owner-advisor.md --after <输出目录>/new/zh-owner-advisor.md \
  --case tests/prompt-eval/reply-cases/status-line.zh.json \
  --case tests/prompt-eval/reply-cases/status-line-hint.zh.json \
  --min-hit 2 --max-drop 1 --runs 3 --model haiku --out <结果.json>
```

- `--case` 可重复；要一起比较的样例放在同一批里跑，调用按“次数 → 样例 → 版本”排队，模型表现的时段波动两版一起受。样例的 `name` 不能重复。
- 新样例的每一轮都要带 `examples`：`{"pass": [...], "fail": [...]}`，每条是一整条回复，两项都非空。`pass` 放应当算命中的回复，`fail` 放接近但不该过的回复，每条只错一处；`first_line` 和 `reply` 都有时，两边各错一次。开跑前先用真实判定检查全部样例，有一条不符就指出样例、轮次和那条示例，以退出码 2 结束，不建 `--out`、不调用模型。没带 `examples` 的旧样例照常跑，只打印一行提示。示例只在本地检查，不发给模型；仓库里的样例缺示例时自测失败。
- 通过标准必填：`--min-hit N`（改后每轮至少命中 N 次，1 到 `--runs`）和 `--max-drop M`（每轮改后最多比改前少 M 次，0 到 `--runs`）。各给一个时对全部样例生效，给多个时个数须与 `--case` 相同、按顺序对应。
- **标准和样例在看到结果前定好。** 看到结果后要改标准或样例（改正则等同改标准），就把全部样例重跑，并在 PR 写明改了什么、为什么。
- 开跑前打印标准、各样例文件的 sha256 和最多调用次数（各样例之和：次数 × 2 版 ×（轮数 + 1）），并先写进 `--out`。

- 调用模型须先征得用户同意，除非这次对照已获授权；用能胜任的最便宜的模型，每版每个样例最多 9 次。
- 每版每次是一个新目录里的新会话：先发提示词全文，再依次发样例的各轮。
- 每轮至少有 `first_line`、`reply`、`commands`、`section` 之一，给了几个就都满足才算命中：`first_line` 整行匹配回复原文的第一行（按换行切，不去空白、不跳空行）；`reply` 在整条回复里查找。未命中时会写明哪一个不符。
- 要判“运行了什么命令”时用 `commands`，不要用正则匹配整段回复：`{"require": [规则...], "forbid": [规则...], "forbid_before": [规则...]}`。回复按行、再按引号外的 `;`、`&&`、`||`、`|` 拆成一条条命令；以“用户：”“User:”开头的行不算命令；程序名去掉前面的环境变量、`env`、`sh`、`bash`、`./` 和 nakama 的目录。一条规则是一组正则：第一个匹配程序名；以 `^--` 开头的项匹配同一条命令里的任一参数，与顺序无关；其余项按顺序匹配子命令（跳过参数和 `git -C .` 这类全局参数）。`--to W1` 这类带值参数按 `--to=W1` 匹配，nakama 命令里重复的参数和 CLI 一样只取第一个。`require` 的每条都要有命令满足，`forbid` 的任何一条都不能有命令满足，`forbid_before` 只禁止出现在第一条满足 `require` 首条规则的命令之前（例如发送前不先查状态，发送后再查不算）。以“然后运行”“再执行”“then run”这类引导词开头的行，只有 `forbid`、`forbid_before` 认后面的命令；其他说明文字里提到的命令不认。这不是完整的 shell 解析。每条规则都要有一个只靠它拦住的反例，自测会逐条删掉规则检查。
- 要判回复里某一段写了什么时用 `section`，先取段再判：`{"title": 正则, "items": [[正则...]...], "forbid": [正则...]}`。段按 Markdown 标题取（行首 0–3 个空格加 1–6 个 `#`，代码围栏里的不算），到下一个同级或更高级标题或文末为止，子标题留在段内。`items` 按顺序要求条目，每条是一组须落在同一条目里的正则；条目指列表项（含缩进续行）、表格一行或一个段落，有子标题时标题连同正文算一条；后一条要落在更靠后的条目里，中间可以有别的条目。`forbid` 里任何一个都不能出现在段内。段不存在就不过。`section` 也可以是这样的对象列表，全部满足才过。`{"title": 正则, "absent": true}` 要求整篇没有这样的段，也没有以它开头的独立标题行（加粗或纯文本，后面至多接冒号、括号内容或“无”）；正文里顺带提到不算。
- 交付样例（`delivery-cost`）只核对数字是否都出现，附上的报告原文也算，命中的回复要再人工看一遍正文。
- `--out` 只新建；文件已存在就拒绝运行，上一次的结果不会被盖掉。
- 样例只放合成对话，不含私有路径、账号或真实会话内容。
- `claude` 照常加载本机的全局规则和 hook，它们会影响回复（例如要求固定语言），改前改后两版同样受影响。在带会话管理 hook 的终端里运行时，先去掉它定位窗格的环境变量。

结果按样例 × 版本 × 轮次统计：

| 类别 | 含义 | 计入分母 |
|---|---|---|
| 命中 / 未命中 | 该轮的正则全部满足 / 有不满足的 | 是 |
| 超时 | 单次调用超过 60 秒 | 否 |
| 报错 | 非零退出、输出不是 JSON、`is_error`、缺 session_id | 否 |
| hook 拦截 | 能从返回内容认出是 hook 拦下的；认不出的算报错 | 否 |
| 未执行 | 前面某步失败后不再发送，或中断 | 否 |

提示词那一步失败时另列一行 `(提示词)`。结论按登记的标准给出：每个样例的每一轮都满足“改后命中 ≥ N 且 改前 − 改后 ≤ M”才是达标。有任何一次没跑成就没有结论，这优先于达标与否。

| 退出码 | 含义 |
|---|---|
| 0 | 达标 |
| 1 | 有调用没跑成，无结论（自测失败也是 1） |
| 2 | 参数或输入有误，或样例示例的判定不符；没有调用模型 |
| 3 | 未达标 |
| 130 | 中断 |

报告里只能写“这几次里”命中多少、是否达到事先定的标准，不写通过率提升之类的推断。

`python3 tests/prompt-eval/reply_check.py --self-test` 不调用模型，CI 会跑。

## 结论边界

- 基于第一阶段准备，另经授权完成一次实跑（codex / gpt-6.3-astra / medium，zh Advisor，3 例 × 新旧各 1 次），逐例核对与登记见 `runs/20261218-codex-advisor-zh.md`。
- 不写“质量已提升”类结论。样例数量与重复次数不足以支持统计比较；正式比较须另行登记样本量、重复次数与判定方式，并获得授权。
