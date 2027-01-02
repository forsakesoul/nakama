# 07 重绑

电脑或宿主重启后，用显式的 `nakama rebind` 找回同一编组。本文转写参考实现（`rebind.go`），不另行发明规则。

## 适用范围 `[impl]`

- **RB-1** 只适用于 phase 为 `initialized` 或 `launched` 的稳定编组。以下情况拒绝：phase 为 `changing` 或其他值、存在编组 pending、缺少锚点、有成员未 init 或缺少冻结身份、有成员为 stale（stale 不会因为身份再次匹配而自动恢复；唯一例外是 reopen 观测到原会话后清除，见 RB-10）。被 `--retire` 停用的成员不参与上述检查（`rebindApplicable`）。

## 逐成员证据 `[impl]`

- **RB-2** 对每个成员按冻结的 pane **定点**核验：
  - pane 读回完整，且 workspace、tab、cwd 与编组记录一致；
  - agent 观测完整、pane 一致、agent 与 pane 报告的 terminal 一致；
  - kind 未变。
  任何一项不满足即拒绝（`rebindPaneCtx` / `observeRebindRole`）。
- **RB-3** session 判定（`checkRebindSession`），其中“稳定”的计算：成员为“原 terminal 未变且当前名字是原角色名”；agent 锚点（RB-5a）只比较 terminal 未变，没有名字约束：

| 记录 | 观测 | 稳定 | 结果 |
|---|---|---|---|
| 任意 | 空 | — | 拒绝 |
| 非空 | 与记录相同 | — | 通过；若给了 `--confirm-session` 却与观测不同，拒绝 |
| 非空 | 与记录不同 | 否 | 拒绝（terminal 与 session 同时变化，无法区分重启还是换人，应改用 swap/up） |
| 非空 | 与记录不同 | 是 | 先过 RB-5 的 transcript 检查，再需要 `--confirm-session <键>=<观测值>` |
| 空 | 非空 | — | 需要 `--confirm-session <键>=<观测值>` |

  fixture：`conformance/v1/common/rebind_session.json`（含 RB-5）。

- **RB-4** 名字归属：
  - 当前名字等于原角色名：通过；
  - 当前名字为空，或是运行时为该 terminal 生成的自动名：计划中加入改名一步，且目标名字不能被其他 pane 占用；无法确认是否被占用时拒绝；
  - 其他名字：拒绝，可能被他人占用。
- **RB-5** transcript 检查（`rebind.go` `sessionEvidence`）只在“稳定、记录与观测的 session 都非空且不同”时进行，读取原生会话 transcript 的元数据（不是压缩记录）。只有当引擎为 claude 或 codex、**冻结 session 的 transcript 可读**、**而候选 session 的 transcript 不可核实**（未找到或无法判定）时，才暂停并要求先核对前台会话；冻结 transcript 不可得时仍按显式确认路径处理。session 相同时不读 transcript。会话号纠正后回读身份恢复 `bound` 的成员无需重绑；本检查与锚点校验不因此放宽。
- **RB-5a 锚点**（`observeRebindAnchor`）与成员分开判定，锚点 pane 的 workspace、tab、cwd 也须与记录一致（不一致即拒绝；实现应分别说明 workspace/tab 变化与目录变化，目录变化时写出记录目录和当前目录）。宿主档案 MAY 只放宽目录一项，且仅限没有 agent 身份、不是任何成员 pane 的 shell 锚点（Rex 见 `profiles/rex.md`）：
  - 锚点有冻结的 agent 身份：agent 观测完整、pane 一致、agent 与 pane 报告的 terminal 一致、kind 未变，session 再按 RB-3 / RB-5 判定（键为 `anchor`）；
  - shell 锚点（无 agent 身份）：没有记录的 terminal 时拒绝；terminal 未变时通过（若给了 `--confirm-anchor` 却与观测不同，拒绝）；terminal 变化时需要 `--confirm-anchor <观测值>`，值不同则拒绝。
  - 锚点已关闭（运行时确证 pane 不存在，Herdr 为 `pane_not_found`；须有冻结身份或记录的 terminal）：不核对锚点，计划的锚点快照新值等于旧值，提交时锚点记录不变，只重绑成员；此时 `--confirm-anchor` 与 `--confirm-session anchor=…` 视为未使用而拒绝。执行与提交前的复核同样只在锚点仍确证不存在且快照未变时跳过锚点。其他读取失败照旧拒绝。锚点只读分类（`rebindAnchorBinding`，`status` 的 `binding`）相应为 `closed`。
- **RB-5b 绑定分类**（只读，`status` 与 init 共用，`rebindRoleBinding`；运行时档案可在第 1 行之前增加分类：Rex 的 resumable，见 profiles/rex.md）：

按顺序取第一个命中的分类：

| 顺序 | 分类 | 条件 |
|---|---|---|
| 1 | unverified | 没有冻结身份、观测失败、观测不完整或 pane 不是原 pane |
| 2 | bound | 观测身份与冻结身份完全相同，且当前名字等于角色名 |
| 3 | unverified | 观测身份与冻结身份完全相同，但名字不是角色名（含无名字） |
| 4 | candidate | 身份不同（terminal 或 session 变化），kind 相同，且观测 session 非空或冻结 session 本就为空 |
| 5 | unverified | 其余，包括 kind 变化、观测 session 为空而冻结非空 |

  init 复核已 init 成员时：candidate 只提示可能需要 rebind，不写状态；resumable 同样只提示、不标 stale；其余漂移标记 stale（stale 不自动清除）。candidate 不保证能通过重绑预检。fixture：`conformance/v1/common/rebind_binding.json`。

## 流程 `[impl]`

- **RB-6** 流程依次为：
  1. 整组计划先落盘（`rebind_pending`）；
  2. 逐步改名并核对：每步先记 `result=started`，改名后按名字与 pane 双向复核通过才记 `done`；
  3. 提交前全量复核；
  4. **一次原子状态提交**，一并写入身份、启动压缩阈值清零、anchor、审计记录、清除计划、rev 与停用；
  5. 之后只剩输出提示，以及通过 init 投递 TEAM_UPDATE。

  计划与逐步改名阶段存在可恢复的中间状态：崩溃后重新执行 rebind 会按计划对账，或用 `--discard-pending` 丢弃计划（已完成的改名保留在运行时中）。“只能看到完整的旧身份或完整的新身份”只针对第 4 步的提交。第 4 步中，不带 `--retire` 的提交只把 `team_rev` 加一，不设置 TEAM_UPDATE 标记；带 `--retire` 的提交停用对应成员后调用 `markUpdate`，只为在册且已 init 的成员设置标记（见 `02-team.md` TEAM-5）。
  fixture：`conformance/v1/common/rebind_flow.json`（含 RB-7 与 TEAM-5 的 rev/标记）。
- **RB-7** `--retire` 只能停用 Worker 或 Advisor，Owner 与最后一名 Worker 不可停用。被停用者的 pane 保留。

## 重开已关闭的成员（reopen） `[impl]`

- **RB-8** `reopen <编组 id|角色名>` 只做精确匹配：先查各运行时的在册编组，没有再查归档；多个命中即列出并拒绝。不带 `--member`/`--all` 只读。Orca 编组拒绝（无法确证终端已关闭）。
- **RB-9** 在册成员回到编组的前提，任一不满足即零写入：phase 为 `initialized` 或 `launched`；无 `rebind_pending` 与其他 pending；成员已 init、有身份且 session 非空（stale 可接受）；引擎前置满足；编组 cwd 存在；找得到会话的原生记录（qoder 无查找，只警告）；pane 按档案确证已关闭；存活探测结果为已结束。存活探测与宿主无关，返回 live / dead / unknown，live 与 unknown 都拒绝：claude 查 `sessions/<pid>.json`（含转入后台作业的记录，有记录读不出且未找到存活进程即 unknown）；codex、agy、qoder 查本用户进程打开的文件（`lsof` 失败或超时即 unknown）；pi 恒为 unknown，仅它可由 `--yes` 接受。探测在 split 前与运行恢复命令前各做一次。
- **RB-10** 关闭证据还包括：读到的 terminal 与记录不同，且正是记录在该 pane 上的另一成员的身份 terminal（Herdr 复用 workspace 号时新 pane 可能拿到别人记录过的 ID）。split 起点为仍在记录 tab 内的锚点，否则同一 tab 内的其他在册成员；起点还必须仍是记录的那个 pane（未按 RB-9 的关闭证据判为关闭），复用了记录 ID 的别家 pane 即使 workspace/tab 编号相同也不能用；同一 tab 内换了 terminal 仍可用。只有锚点与全部在册成员都确证关闭时，才以调用者 pane（不属于任何编组、cwd 等于编组 cwd）为新锚点；有成员存活时关闭的锚点保持记录。顺序：写 `pending{reopen, UNKNOWN}` → split 并读回核对 tab 与 terminal → **一次**原子保存 pane、terminal、`identity`=`launch_identity`、`native_compact_pct=0`、新锚点、`rebinds` 审计行（`committed`）、rev 与 TEAM_UPDATE 标记（不使用重绑计划）→ 复探 → 恢复命令**运行一次** → 观测到完整身份（含 session）且无启动对话框 → Herdr 恢复角色名（当前名为空或 Bridge 自动名；Rex 不改名）→ 清 pending 与 stale。
- **RB-11** pending 为 reopen 时重跑绝不输入：成员 pane 上已是原会话则完成收尾；该 pane 已确证关闭且会话未在运行则清 pending、从头开始；否则打印恢复命令（会话正在运行时只报告、不打印），由用户在该 pane 运行或关闭该 pane 后重跑。观测 session 为空不算匹配，不补写冻结值。多个成员逐个处理，首个失败即停；已在线的成员跳过；身份一致但标记 stale 的在线成员不清 stale、不算在线，提示关闭该 pane 后重跑，显式指定时以非零退出（stale 只在观测到一次续接后清除）。有未确认的 pending 时不提示 `init`。旧的未送达消息不重发。
- 收起的成员（`profiles/rex.md`「收起与恢复」）不参与重绑与自动续接，其 pane 上的锚点记录也不改动；pane 仍在时 `reopen` 拒绝并指向 `wake`，pane 关闭后 `reopen` 接回并清除 `rest`。`wake` 换终端时追加 `confirm=["wake"]` 的 rebinds 记录；单独的无 identity 锚点 pane 同时换了终端的，在同一条记录里采用，有 `rebind_pending` 时不动。
- 重绑计划用可选字段 `rested` 记下因收起而没有步骤的成员键。计划的一致性校验、执行前复核与提交 MUST 放行这些成员（即使之后已被唤醒）；未记在 `rested` 或 `retire` 里的缺失成员仍判损坏。本次 `retire` 的收起成员不算收起锚点。`rested` 中有成员的 pane 就是锚点时，计划不改锚点记录，复核也不核对锚点。步骤全部因收起而为空时 `steps` 为空数组。
- **RB-12** 已停用成员与归档编组只打开历史对话：同样核对记录与存活，在**调用者宿主**的调用者 pane 旁 split 并运行一次恢复命令，持编组锁直到观测结束；不写编组状态、不占角色名。已停用成员的会话取台账中同成员键、pane、kind 的最近 `sender`/`target`；没有时取 `committed` 的 `rebinds` 审计行中该成员键、新 pane 等于停用记录 pane 且 kind 相符的身份；仍没有即“没有记录会话”。pi 另须先问编组自己的宿主：记录的 pane 上仍是同一 kind 与 session 时按会话在运行拒绝（`--yes` 不放行），读不到宿主时不据此拒绝。
