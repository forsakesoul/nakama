# 02 编组语义

编组状态 JSON 是实现私有格式，只有 Nakama 一个写者。本文件只定义语义。

## 成员 `[impl]`

- **TEAM-1** 成员键语法为 `[OWA][1-9][0-9]*`：O 表示 Owner，W 表示 Worker，A 表示 Advisor，数字是实例号。同一角色的实例号按顺序递增，不复用（`state.go` `memberKey` / `nextInstance`）。
- **TEAM-2** 编组恰好有一名 Owner。同时在册的 Worker 为 1–4 名，Advisor 为 0–4 名；上限只限制同时在册的人数，不限制实例号（`state.go` `maxPerRole`）。
- **TEAM-3** 成员状态依次为：已规划 → launched（已启动）→ inited（已初始化并冻结身份）。之后可能变为 stale（身份不可再证实，需要人工处理）或被停用（retired）。只有 `inited` 且非 stale、并持有冻结身份的成员才可接收投递（`state.go` `deliverable`）。
- **TEAM-4** Owner 与最后一名 Worker 不可停用（`rebind.go` `checkRetire`）。已停用的成员不再收发消息。
- **TEAM-3a** 对已 init 成员的身份复核，只有读到与记录不同的值或确认退出才记 stale；字段缺失、观测失败只使本次不报就绪，MUST NOT 记 stale。
- **TEAM-5** `team_rev` 单调递增，只在以下事件变化：建组时初值为 1；成员变更（add、swap、drop）加一；成功提交的 rebind 加一；reopen 把一个在册成员改到新 pane 时加一。init、pending 的写入与清除等其他状态保存不改变 rev。成员变更、reopen 与带 `--retire` 的 rebind 通过 `markUpdate` 为**在册且已 init** 的成员设置“待投递 TEAM_UPDATE”标记；不带停用的 rebind 只加 rev，不设标记（`team.go` 建组，`manage.go` `markUpdate`，`rebind.go` `commitRebind`）。

## 规则冻结 `[impl]`

- **TEAM-6** 建组时记录 `protocol_version`（建组时 protocol.md 的 SHA-256）与 `rules_sha256`（四份规则文件的摘要），并保存规则快照。之后的 init、rules、add、swap 读取快照原文，不读取安装目录中可能已变化的模板（`rule_snapshot.go`）。
- **TEAM-7** 读取规则分两种情况（`rule_snapshot.go` `readRules` / `rulesFor`）：
  - 快照文件不存在**且**编组没有记录 `rules_sha256`（快照机制之前的旧编组）：回退读取安装目录中的模板，并校验其 protocol.md 的 SHA-256 等于 `protocol_version`；
  - 其他情况都读快照：快照缺失、不是普通文件、内部摘要不符、与 `rules_sha256` 不符或缺少任一规则文件，MUST 拒绝；快照的 protocol.md 也须等于 `protocol_version`。即使安装目录的模板与记录完全相同，也不回退。

  拒绝时提示从可信旧版本执行 `restore-rules`。

## 短编号 `[impl]`

- 状态根（Herdr 的状态目录，其他运行时在其下）的 `team-numbers.json`：`{"schema":1,"next":N,"teams":{"<runtime>/<teamID>":n}}`，权限 0600；固定文件 `team-numbers.lock` 上 flock，锁内重读、校验、一次原子替换，锁内不取编组锁、不调宿主。只增不删，号不复用。新文件不属于冻结格式。
- 校验：表与锁都须是普通文件（链接、管道、目录拒绝，只有路径不存在才是空表）；文件内容与重新编码逐字节相同（两格缩进、键有序、末尾换行，重复键因此拒绝）；schema 认识、`teams` 非空、值为正且唯一、键为已知运行时加合法 teamID、`next` 大于最大值。任一不满足整表拒绝，不重建、不分配。
- 分配：`up` 首次落盘后、自动 init 前；已有的组同时补齐。面板发现列出的组没有号时也在后台补齐（同一函数，同一组只试一次）。补号只读状态目录、不问宿主：在册的按状态文件修改时间从新到旧（同时间按 teamID），归档的在后按 teamID。顺序只是第一次补号时的偏好，并发时不保证；保证的只有不重号、不丢号、定下不变。失败只告警。除面板的后台补号外，查询与只读命令不写表。
- 解析：命令实际使用的那一个 `--team` 才换、才定运行时；纯数字的 `--team`、`--to-team`、`reopen` 参数换成（运行时, teamID）；与显式 `NAKAMA_RUNTIME` 冲突即拒绝，不落到另一运行时的同名组。跨编组发送在认证发件 Owner 之后解析，发件会话漂移时按编号直接拒绝、不查表；未知号、别的运行时、不存在、未授权是同一句拒绝，只回显用户输入。台账、消息、授权文件与派生命令一律用 teamID。

## 状态版本 `[impl]`

- **TEAM-8** 实现读到不认识的更高 schema 时 MUST 拒绝写入。Herdr 档案当前为 schema 5，读取上限为 6（`profiles/herdr.md`）。实现整体认识到 8（`state.go`）：schema 7/8 MUST 携带非 Herdr 运行时，运行时与状态目录不一致的记录加载时拒绝；schema 8 只用于有成员收起的 Rex 编组（`profiles/rex.md`），旧实现按本条拒绝打开。

## 待确认副作用 `[impl]`

- **TEAM-9** 有副作用的运行时调用之前 MUST 先持久化意图，结果不明时保留 `UNKNOWN`，不自动重试。各操作的意图载体与核销方式：

| 操作 | 意图载体 | 结果落盘 | 结果不明时 |
|---|---|---|---|
| split | 编组 `pending`（step=split） | 拿到 pane 后先记 UNKNOWN，同 tab 复核通过才清除 | 不能用 `resolve` 核销；人工核对后 `down` 重建 |
| run/launch | 编组 `pending`（step=run） | 成功后转为 step=identity（只读取证，可自动重读），取证成功才清除 | 同 split |
| 首次 init 的 rename | 编组 `pending`（step=rename，先记 NOT_SENT） | 成功清除；失败改为 UNKNOWN | `resolve` |
| init prompt、TEAM_UPDATE | 编组 `pending`（step=prompt/team_update） | 成功清除 | `resolve` |
| 重绑的 rename | 重绑计划 step（`result=started`） | 按名字与 pane 双向复核通过后才记 `done` | 重新执行 rebind 对账 |
| 首个任务交接（`up --handoff`，可选扩展） | 状态目录 `handoffs/` 中的快照与待投标记（按 teamID 隔离，不进 Team 结构），READY 后投递 Owner，pending step=handoff | 投递 Sent 后原子改名标记为已投凭据，再清 pending；崩溃只会留下 UNKNOWN pending，不重投 | `resolve --delivered` 把标记改名为凭据（已无标记即幂等成功），`--not-delivered` 保留标记待下次 init 重投 |
| reopen（在册成员回到编组） | 编组 `pending`（step=reopen，delivery 恒为 UNKNOWN），split 之前写入 | 观测到完整冻结身份后清除（见 `07-rebind.md` RB-10） | 重跑 `reopen` 只对账，绝不再次运行恢复命令；`resolve`、`rebind`、`init` 与成员变更拒绝并指向 `reopen` |
| 收起与恢复（仅 Rex 档案） | 成员的 `rest`（phase 与 op_id），输入 `/exit` 或恢复命令之前写入 | 观测到对应结果后推进或清除（`profiles/rex.md`） | 只对账或观测，绝不重复输入 |
| 面板接回时新建 Rex session 或 Herdr workspace | 状态目录下的标记文件，新建之前写入 | 锚点写入编组后删除标记 | 不再新建；由用户核对那个 session 或 workspace 后处理 |
| 业务投递 | 台账 in-flight 行（`04-messaging.md`） | 追加结果行 | 人工核对后 `send --resend` |

  `resolve` 只接受 step 为 prompt、team_update、rename、handoff 的编组 pending（handoff 为可选扩展：快照与标记不进 Team 结构，Team schema 不变），不处理业务 req（`state.go` `setPending`，`manage.go` `resolvable`）。
