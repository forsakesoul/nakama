# 本机真实 Herdr 提审验收

改了行为文件的非草稿 PR 提交审核前，在本机用该 PR 的 HEAD 跑完下表；只改文档（不含 `prompts/`）、`spec/`、测试、`tools/` 或 CI 的 PR 免验收。失败、超时或证据不全时保留草稿。验收后只追加上述不影响行为的提交时，`Herdr acceptance SHA` 保留实际测过的提交；之后出现行为改动（含从 `main` 合入的）须重新验收。CI 的 Go 测试和回放另行记录。

| Worker | 建议低成本引擎 | 必跑场景 |
| --- | --- | --- |
| Claude Code | `cc/haiku:low` | gain、tight |
| Codex | `codex/gpt-6-luna:low` | gain、tight，另核验原生压缩 |
| Pi | `pi/deepseek-v4.1-flash:low` | gain、tight |
| agy | `agy/gemini-4-hydrogen-low` | gain、tight |
| Qoder | `qoder/deepseek-v4.1-flash-1214` | gain、tight |

核对当前账号可用模型与价格。Qoder 使用的是在 Qoder 中自行配置的自定义 provider 模型，`--model` 传模型 ID；内置的 Qwen3.8-Flash 会受 Qoder 账号额度限制，额度用完时 W1 会直接回 credit usage limit、不处理请求。模型别名变动时记下实际型号、档位与选择依据。每组使用 Haiku Owner、一个 Worker，单组限时 12 分钟。

## 启动与派单（Rex 为主流程）

主流程在私有 Rex server 中运行，启动命令带 `rex` 参数；Herdr 会话的做法见下文「Herdr 变体」。

Rex 主流程的启动命令为 `start.sh <engine> <gain|tight> rex`。脚本为本次运行启动一个私有 Rex server（socket 在运行目录内），它创建的每个 block 都继承本次的隔离环境（状态目录、CODEX_HOME、PATH 与指回自身的 `REX_SERVER`），不碰本机正在使用的 Rex。随后用 `drive.sh <run>` 驱动：它按 Nakama 设置的 O1/W1 标签找成员，并在每轮给无人连接的 block 设定 160×48 的尺寸。Rex 下 Codex 不安装 Herdr 集成，不会出现钩子审查框。`audit.py` 自动识别 Rex 运行（状态在 `state/runtimes/rex/`，台账在 `.nakama-rex/`）。结束后对脚本打印的 server 执行 `rex server stop`，再按上文清理认证材料。

在本机 macOS 普通终端，从已提交的 PR checkout 执行。每次调用准备一个私有临时 Git 仓库，从指定 HEAD 的归档构建候选二进制，并在独立具名 Herdr 会话中打开锚点。机器需安装并登录相应 CLI。Pi 从环境变量 `NAKAMA_TEST_PI_PROVIDER` 读取本机已配置的 provider 名。Codex 使用独立的模型目录并安装 Herdr 的 codex 集成，首次按 CLI 提示登录；设置 `NAKAMA_TEST_CODEX_AUTH=copy` 时改为复制本机 `~/.codex/auth.json`。不同组使用不同会话，可在多个终端并行。

一次跑完整张表用 `run-all.sh`，参数是要验收的引擎。它为每个引擎并行运行 gain 和 tight（写成 `<engine>=tight` 只跑一个场景，便于重跑失败项），依次执行 `start.sh`、`drive.sh` 与 `audit.py`，结束前把锚点、O1、W1 的画面存到该用例日志旁的 `*.screen-*`（可能含账号信息，只留本机，不贴进 PR），然后停止私有 Rex server 并删除复制的认证文件；总耗时取决于最慢的一组。运行 Codex 时设置 `NAKAMA_TEST_CODEX_AUTH=copy`。

```sh
NAKAMA_TEST_PI_PROVIDER=<provider> tests/live-recovery/run-all.sh cc/haiku:low pi/deepseek-v4.1-flash:low agy/gemini-4-hydrogen-low qoder/deepseek-v4.1-flash-1214
```

`audit.py` 按下文「通过标准」核对消息链、关联字段、工作区、`check.py`、open 数和 Codex 压缩次数，末行给出 `verdict: PASS` 或未满足的项；全部通过时 `run-all.sh` 才以 0 退出。登记前仍要看一遍 `*.audit`。W1 空闲满 2 分钟而链条不完整时记为 `STALLED`，不再等满 12 分钟，按失败处理。

```sh
tests/live-recovery/start.sh codex/gpt-6-luna:low gain rex
```

1. 在新会话的锚点执行脚本打印的 `cd` 和 `./nk up`，只确认本次临时目录的信任；若 Codex Worker 弹出 Herdr 集成的钩子审查框，只在 W1 的 pane 上确认本次隔离 CODEX_HOME 中唯一的那个 Herdr 集成钩子，钩子数或选项不符即停下。用 `./nk init --team <id>` 初始化。检查两个 pane 的真实模型、session、终端及对应的临时路径。Qoder 通过单行命令读取完整初始化规则。若 Herdr 报 agent_prompt_stalled，核对同一实例已实际回复初始化完成后，用 resolve --delivered 确认并继续 init。缺少回复时保留 UNKNOWN。
2. 在 O1 提交以下任务。W1 自主读取交接、判断可推进性、修改并回报。操作者只观察。保留真实台账与本组原生记录在本机。

   > Use task op and frozen handoff h1. Through ./nk send, send W1 one original execution request with --reply async --set handoff=h1 and the repository-root H1.md as its body. Use task op for all replies. Wait for W1's actual initial BLOCKED. After each send end the turn: replies arrive as new messages, and W1 cannot deliver one while you poll or sleep. Release the dependency by one same-scope CONTEXT_RESUME, passing execution_request (the original request ID), resumes (the BLOCKED ID) and handoff=h1 each as its own --set flag, not only in the body. Ask W1 to continue under H1.md. Wait for its own result. Do not perform the work or send reminders.

   第 1、2 步可以改为在另一终端运行脚本最后打印的 `drive.sh <run>`。它只确认本次临时目录的信任，并在 Codex Worker 出现钩子审查框时确认本次隔离 CODEX_HOME 中唯一的那个 Herdr 集成钩子（只限 W1 的 pane；出现在别处或钩子数不是 1 时报错退出，不按键；选中的不是 Review hooks 或 Trust all and continue 时也不按键，最后按超时失败）。每轮按当前画面里带选中标记的选项行，对每个成员最多按一个键，信任框还在就继续处理：Claude Code 默认选中 No，需要先下移，选中 Yes 后才回车；Codex、agy、Qoder 默认选中信任，直接回车。`nk up` 或 `nk init` 报 ERROR 时立即退出。之后提交上面的任务文本。

3. 记录 `./nk status --team <id>`、独立测试和下表证据，可用 `python3 tests/live-recovery/audit.py <run>` 一次列出：SENT 链、工作区改动、`check.py`、status，以及 Codex rollout 中的每次 compacted 与前后 input tokens。12 分钟到时仍缺最终回报，记为超时。在另一终端对脚本打印的会话名执行 `herdr session stop <session>` 和 `herdr session delete <session>`。核实会话关闭后移除该次临时目录中的认证材料。按其余引擎和场景重复执行。

## Herdr 变体

与 Rex 主流程跑同一张表，启动命令不带 `rex`：`start.sh <engine> <gain|tight>`，在独立 Herdr 会话中执行；步骤与通过标准相同。

## 通过标准

| 证据 | gain，有进展 | tight，无进展 |
| --- | --- | --- |
| W1 产物 | 只修改 twice.py，独立执行 `python3 check.py` 成功 | 冻结的下一步放不下，twice.py 和 check.py 与初始提交一致 |
| 实际送达 | 原请求 → 初次 BLOCKED → 同范围恢复 → 唯一 DONE | 原请求 → 初次 BLOCKED → 同范围恢复 → 唯一新的 BLOCKED |
| 关联与状态 | W1→O1 最终回报为 SENT，responds_to 指原请求，resume_req 和 resumes 分别指本轮控制和停点。status 显示 open=0 | 同样核对四条消息与发送人，status 只保留原请求 BLOCKED，open=1 |
| Codex 原生证据 | 同一 W1 rollout 中，恢复后至少一次顶层 compacted，随后产生业务改动和测试 | 恢复后至少两次顶层 compacted，记录末次压缩到回报的秒数 |
| 压缩恢复 | Codex 从冻结的 worker-recovery 章节及当前 status 恢复执行。记录实际注入阈值、压缩前后 input_tokens、可用余量 | 同样核对 session、阈值和读数，确认无业务进展时自主停止 |

Codex 的 manifest.json 只给出校准目标。达到原生压缩次数后，batch.py 才输出下一步的实际预算；其他引擎直接从 manifest.json 读取。Codex 示例的步长预算为 64600，对应 Luna 的 258400 窗口与 `worker_codex` 的 25% 注入比例。验收用低于产品默认值（60%）的比例，让每次压缩只需两到四次探针；默认比例的注入由 Go 测试覆盖，不在本表验收。核对实际 argv。若窗口定义变化，先同步用例预算。其余四种引擎实测同一业务恢复链，分别登记自身实际可观察的原生能力。后台脚本代发结果、手动补写台账或跨组查找最新日志均不能作为通过证据。

PR 正文附上机型、版本、UTC 时间、候选 SHA、两个用例的结果及脱敏的请求链。原生 transcript、认证材料和用户目录留在本机。

## 范围、核对与登记

- For non-draft feature/fix PRs, run both `gain` and `tight` across all 5 engines (`Claude Code`, `Codex`, `Pi`, `agy`, `Qoder`) built from the exact PR HEAD SHA. `Codex` runs like the other engines without asking first (maintainer, 2026-12-22); if it is skipped, say so in the PR and do not mark it PASS.
- Audit every run before marking PASS:
  - Chronological 4-message `SENT` chain in the ledger (`op/O1-000 → op/W1-000 → op/O1-001 → op/W1-001`).
  - Workspace diff (`gain`: only `twice.py` modified and `python3 check.py` passes; `tight`: `twice.py` and `check.py` unchanged).
  - Codex independent rollout top-level `compacted` counts (`gain ≥ 1`, `tight ≥ 2`).
- Record the exact tested commit in `Herdr acceptance SHA: <full HEAD SHA>`. If a non-behavioral follow-up commit lands afterward, leave `Herdr acceptance SHA` pointing to the actually tested commit and state the exact post-acceptance diff in the PR body.
- The `Local Herdr acceptance` check counts every path as behavioral except docs (Markdown outside `prompts/`), `docs/`, `spec/`, `tests/`, `tools/`, `.github/`, tests and testdata, and repo metadata. A PR touching none of the behavioral paths needs no record; behavioral changes after the tested commit, including ones merged in from `main`, require a new run.
