# Rex 运行时档案

Rex 版 Nakama 的运行时档案，与 Herdr 同等支持全流程（建组、初始化、收发、增删成员、自动压缩、重启后重绑）和五个引擎。依据 Rex 1.0.1 的实测；本档案不改变 Herdr 档案的任何字节。

## 身份

- 身份字段沿用 `{terminal_id, pane_id, kind, session}`，映射为：
  - `pane_id` = block ID（`block:<uuid>`）。Rex server 重启后不变，所以重启后按同一 pane 核验；
  - `terminal_id` = `pid:<block 顶层进程 pid>`（shell block 的顶层是 `login`）。重启后换成新进程，表现为终端变化；
  - `kind` 取自 block 的 `program_status`（OSC 7501）上报的 app：`claude-code`→claude、`codex`→codex、`pi`→pi、`antigravity`→agy、`qodercli`→qodercli；其他 app 不是成员；
  - `session` 由上报状态的进程 pid 反查，只在恰好得到一个候选时成立：claude 读 `<CLAUDE_CONFIG_DIR|~/.claude>/sessions/<pid>.json` 的 `sessionId`（其中 `pid` 必须一致）；codex（以 `--no-daemon` 启动）、agy、qodercli 取进程打开的 rollout、`brain/<uuid>`、`sessions/<slug>/<id>/segments/`；pi 取 Rex 记录的恢复命令 `pi --session <id>`，同一 pid 与程序的所有记录去重后须唯一（`chosen` 表示下次重启的恢复目标，不能证明当前会话，不作依据）。codex、agy 首条 prompt 之前为空串，与 Herdr 相同。
- Rex 没有 agent 名字，block label 只用于显示（Nakama 建组时设为成员键 O1、A1…、W1…）。身份比对不看名字，成员以已核实的 block ID 寻址。
- 状态：`working`、`blocked`、`done`、`idle` 原样使用；`error`（一轮失败后回到输入框）与未知值按 `idle`。子记录处于 `blocked`（启动对话框、信任目录）时整体为 `blocked`。
- 调用者证据：`REX_BLOCK` 存在，且 `rex whoami` 读回同一 block；否则分别为 `rex_context_missing`、`rex_unreachable`、`rex_context_mismatch`。
- 每次调用都带 `--autostart=false`，从不自动拉起 Rex server；`rex` 依次取 `NAKAMA_REX_BIN`、`REX_BIN_DIR/rex`、`PATH`、Rex for Mac 的默认安装位置。

## 输入与读屏

- 提交：`blocked` 与 `working` 时都不输入，分别返回 `agent_blocked` / `agent_working`（`working` 时粘贴会被排队或吞掉，且无法与本轮区分）。否则以粘贴事件（`block.event`，`type=paste`）输入正文，300 ms 后回车，再观察本轮开始才算送达：`working`，或相对粘贴前记录 `updated_at` 已前进的 `done`/`blocked`；同一条旧的 `done` 不算。回车被吞时最多补按两次，始终无法证明开始则结果不明。
- 读屏：`capture --format vt` 取最后 `size.rows` 行，规范化为与 Herdr 同形的“每行 SGR 文本”：光标右移展开为空格，去掉 OSC 与其余控制序列，只保留 SGR。Rex 读的恒是终端底部一屏，滚动位置记为 0。输入框判定沿用 Herdr 的规则，fixture 见 `conformance/v1/rex/terminal.json`。

## 锁键

Rex 沿用 Herdr 的 D0（`profiles/herdr.md`）：`compact.py` 的 Rex 宿主按上面同一规则算出 `pane_id`、`terminal_id`、`session`，两侧得到同一把锁。`conformance/v1/rex/terminal.json` 的 `open_files` 是 codex、agy 会话解析的共享样例。

- **session 名**：实现不改 Rex 的 session、窗口名，也不在规则里约束成员（试过，模型对照未达标）。建组成功后读一次 `rex skill status --json`，在用引擎的 `session_naming` 为 true 时在 stderr 提醒 `rex skill setup --session-naming=false`；读不到或无该字段时不提醒，不影响结果。

## 存储

- 状态根为 Herdr 状态目录下的 `runtimes/rex/`，任务目录为 `<cwd>/.nakama-rex/<team_id>/`；与 Herdr、Orca 互不读取。
- Rex 编组与 Orca 相同固定为 schema 7、`runtime = "rex"`、`spec_version = "1"`。
- `--team` 定位编组：`NAKAMA_RUNTIME=herdr|orca|rex` 显式指定时只查该运行时；未设置时按 id 所在的唯一运行时，同名存在于多个运行时则拒绝并要求设置该变量。

## 运行时选择

与 Orca 档案相同，按三方处理：显式选择优先；多个上下文同时存在拒绝（dual_context）；唯一上下文须通过读回核对。Rex 是 GUI 终端，只会在 Herdr 外层，所以存在 Herdr 上下文时 Herdr pane 继承来的 `REX_BLOCK` 不算第二个上下文。

## 启动与重绑

- 所有引擎都在新 block 的 shell 里手动启动，init 时首次冻结身份，不改名。`split` 带上调用方的 `REX_SERVER`，成员里的 `rex` 调用连回同一个 server。
- Rex server 重启后 block ID 与 label 保留，block 内程序换成原目录下的 shell。`rebind` 先为每个已 init、block 上只剩空闲 shell、且不在本次 `--retire` 中的成员，用冻结的 session 执行该引擎的恢复命令（`claude --resume`、`codex resume`、`pi --session`、`agy --conversation`、`qodercli --resume`，带原启动参数），再走通用重绑：同一 pane、同一 session、新终端。锚点 shell 的新终端仍需 `--confirm-anchor`。block 上已有程序（例如 Rex 自己恢复了它）时只核验，不重复启动。 提交重绑时，由 Nakama 接回的成员 `native_compact_pct` 记为接回时实际注入的比例；未由本次接回的成员记 0。
- `rex_resume`（`pending.step`，`delivery` 恒为 `UNKNOWN`）：恢复命令运行前原子写入并保存；只有 block 上的 agent 经与首次恢复相同的就绪判定（等待授权，blocked 不算）且 pane 与 kind 同冻结身份、`session` 非空并等于冻结会话（terminal 可变）时才清除，之后该成员记为已接回。`Run` 失败、未观测到或会话不符时保留。重跑 rebind 只对账，绝不再次运行恢复命令或输入；`--retire` 不能跳过它；`--preflight` 只报告；`init`/`resolve` 不处理它（`resolve` 给出到该 block 核对的提示）。恢复输入前，锚点与各将接回的 block 必须先通过 workspace/tab/cwd 核验，任一不符则零输入。
- `reopen`（`07-rebind.md` RB-8 至 RB-12）：关闭证据只认 block 不存在；block 仍在（含空闲 shell）走 `rebind`。`pending.step=reopen`（`delivery` 恒为 `UNKNOWN`）；新 block 标签设为成员键，不改成角色名。
- Rex 自带的恢复规则只覆盖部分引擎且会拒绝带额外参数的命令，因此接回不依赖它。`rex/nakama.lua` 另提供默认关闭的 `nakama-codex` / `nakama-agy` 规则（用户在 `dofile` 前设 `NAKAMA_AUTO_RESUME`）；它只启动程序，不改编组记录，恢复出的进程不保证带启动时注入的环境变量。
- **批量接回（`rebind --all`）**：不是新事务。只收"除清单中已展示的锚点 terminal 变化外无需任何确认"的编组；排除需会话确认、缺冻结会话、stale、pending 或 `rebind_pending`、需停用、block 归属冲突、观测失败，以及空闲 shell 上存在受信任的 `program_resume_records` 或该记录读不出者。逐组按 anchor→team 取锁、重新加载，首次输入前重做只读观测，编组记录、观测结果或待接回 block 的终端与展示时不同即整组跳过、零输入。之后走单组流程。session 或 block 列举失败时报错、非零、零输入（锁内复核时记未执行），不视为无需恢复。状态已变、无需恢复或不再符合条件记为已跳过（不影响退出码）；锁被占用、记录读不出或未能执行记为未执行、非零退出。成员全部关闭、只有锚点变化的编组不算待接回（与 `attention --notify` 同口径），不列出、提示不计数。检查与输入之间无原子保证。
- **一次性提示**：同一 `host_id` + `instance_id` 只提示一次，标记为状态根 `runtimes/rex/rebind-hint`（锁 `rebind-hint.lock`）；仅 stdout 与 stderr 均为终端且处于前台进程组时写 stderr；整个提示限时 5 秒，超时或列举失败时不提示、不写标记（命名提醒限时 3 秒）。它不是协议状态，删除只会导致再提示一次。
- **resumable（Rex 专属分类）**：有冻结会话、block 上没有 agent 且为空闲 shell 的成员，`status` 输出 `binding=resumable`；预检只读列为“将接回会话”，不计问题，也不观测 agent。它只决定 `rebind` 的入口：实际接回仍走 `rex_resume` 流程，并要求观测到冻结会话。init 对其只提示、不标 stale。锚点不接回：有冻结身份的锚点回到空闲 shell 时预检拒绝并给出手动恢复提示；锚点已关闭且存在 resumable 成员时预检拒绝（接回前须能核验锚点上下文，该校验不放宽）。

## 入口

`rex/nakama.lua` 定义 `nakama_pick`、`nakama_up`、`nakama_init`、`nakama_status`、`nakama_rebind` 五个 action；其中 `nakama_rebind` 运行 `pick --rebind`（仅 Rex 接受）：从焦点 block 所属编组进入重绑（预检、y/N 确认），不新建、不解散编组。由用户在 `init.lua` 中 `dofile`；Nakama 不改写用户的 `init.lua`。每个 action 在焦点 block 的目录打开浮层终端运行 nakama，以焦点 block 为锚点（`--pane`，pick 经 `NAKAMA_ANCHOR_PANE`/`NAKAMA_ANCHOR_CWD`），锚点仍在 Rex 中读回核验。触发动作的客户端（无客户端时取锚点 block 的 owner）为 iOS 时，浮层打开后请求该客户端执行 `session.select` 翻到浮层；请求被拒绝不影响已打开的浮层，只返回提示。
