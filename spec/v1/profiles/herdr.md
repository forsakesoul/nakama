# Herdr 运行时档案

本档案冻结 Herdr 版 Nakama 现有的全部持久化字节。改动其中任何字节都属于协议破坏性变更。

## 身份

- 身份字段为 `{terminal_id, pane_id, kind, session}`（`state.go` `Ident`）。ref 为 `{terminal_id, pane_id}`；“尚未观测”的 session 用空串表示。
- 各操作使用的证据：

| 操作 | 证据 |
|---|---|
| 普通 send / init / TEAM_UPDATE | terminal、pane、kind、session（`verifyIdentity`） |
| split | split 前读 base pane、split 后读新 pane，两者的 workspace/tab 都须等于锚点记录；新 pane 的 terminal_id 记为首次冻结的连续性证据（`runSplit`） |
| launch（本次 split 出的 pane） | 沿用 split 的证据，不再核 tab |
| launch（半组恢复中已有但未启动的 pane） | pane 占用状态为 idle、引擎前置满足；不再核 tab（`ensureRole`） |
| 首次冻结 | 启动取证的身份；pane-run 引擎另核 pane 的 terminal 等于 split 时记录的值（`verifyFirstFreeze`） |
| rebind | 另核 workspace、tab、cwd，名字归属，原生会话 transcript 元数据；提交时按 `pane process-info` 中与引擎同名的进程及其环境变量记录 `native_compact_pct`（读不到记 0），模型或注入缺失只警告 |
| 已有编组的 add / swap / drop / init / up | 锚点 `pane get` 的 workspace、terminal 与身份须与记录一致；`pane get` 报 `pane_not_found` 时改为要求至少一名、且每名已冻结身份的成员仍为 bound（允许 ID-2 补全），此时 Worker 没有前序同类成员就从 Owner 向下 split（`checkAnchorServer`、`splitMember`） |

- reopen 的关闭证据（`07-rebind.md` RB-9）：`pane get` 报 `pane_not_found`；或 pane ID 被复用，即 terminal 与记录不同**且** workspace/tab/cwd 与记录不同；或 terminal 与记录不同且正是记录在该 pane 上的另一成员的身份 terminal（`07-rebind.md` RB-10）。除后一种情况外，同一 tab 内换了终端不算关闭；读不到不算关闭。
- `pending.step=reopen`（`delivery` 恒为 `UNKNOWN`，不新增字段）：语义见 RB-10、RB-11。
- 调用者证据（见 `03-identity.md` ID-5）：
  - 建组锚点：`--pane`，否则插件上下文 `HERDR_PLUGIN_CONTEXT_JSON.focused_pane_id`，否则 `HERDR_PANE_ID`，再用 `pane get` 读回；三者都没有时用 `pane current --current`（`identity.go` `normalizeAnchor`）。
  - 业务发件人：`HERDR_PANE_ID` 对应的在册成员；没有该变量时须 `--from`。`03-identity.md` 的 Codex 误报例外要求 `HERDR_PANE_ID` 存在且等于在册 pane，MUST NOT 只凭 `--from`。
  - Herdr CLI 无法直接证明 server namespace，只能证明 workspace、tab、cwd、pane、terminal 的连续性。

## 锁键 D0

```
D0 = sha256_hex(json.dumps({"pane_id": P, "session": S, "terminal_id": T}, sort_keys=True))
```

- 使用 Python `json.dumps` 的默认设置：`ensure_ascii=True`，分隔符为 `", "` 与 `": "`。空 session 按空串参与计算。
- Go 实现为 `compactgate.go` 的 `ltDigest` / `pyJSONString`，Python 实现为 `compact.py` 的 `identity_digest`。
- 黄金值：`conformance/v1/herdr/lock_key.json`。

## 运行时操作映射

| 能力 | Herdr 命令 |
|---|---|
| anchor / verify | `pane get`、`pane current --current` |
| split | `pane split --pane <base> --direction … --cwd … --no-focus` |
| label | `pane rename <pane> <成员键>`：split 后设一次，只作显示，不参与身份与投递；失败只警告 |
| launch | `agent start`（agent-start 类引擎）或 `pane run`（cc/ccenv/pi/agy） |
| observe | `agent get` |
| screen | `pane read --source visible --format ansi` |
| submit | `agent prompt <name> <text>`；sync 时加 `--wait --timeout 120000` |
| 读回 | `agent read … --source recent-unwrapped --lines 120`（取末尾 16 KB） |
| 首次绑定 | agent-start：启动时即绑定名字；pane-run：核对启动时的身份 → 必要时 `agent rename` → 复核 |
| interrupt | `pane send-keys <pane> esc` |
| enumerate | `agent list` |

## 存储

- 状态目录按优先级取第一个（`state.go` `newStore`）：
  1. `HERDR_PLUGIN_STATE_DIR`；
  2. `<base>/herdr/plugins/forsakesoul.nakama/`，仅当该目录已存在；
  3. `<base>/nakama/`。

  其中 `<base>` 为 `$XDG_STATE_HOME`，未设置时为 `$HOME/.local/state`。编组状态在状态目录的 `teams/` 中，规则快照在 `rule-snapshots/` 中。
- 运行日志在状态目录的 `logs/`（`lock` 与 `YYYYMMDD-NNNN.jsonl`，目录 0700、文件 0600，只接受普通文件，保留 7 天、总量不超过 10 MB），各运行时共用；`nakama bug` 超长时的全文存为状态目录下的 `bug-*.md`（0600）。两者只供排查，不参与任何状态判定，字节格式不冻结。
- 任务目录根为 `<cwd>/.nakama/<team_id>/`。
- 编组状态当前为 schema 5，读取上限为 6；schema 7 属于 Orca 编组，Herdr 状态目录不读写（见 `profiles/orca.md`）。

## 输入框判定

`emptyComposer(kind, screen)` 读取带 ANSI 的可见屏幕。Claude 的会话有名字时，名字画在输入框上边框里（`──── <名字> ─`），上边框可以与下边框不同，输入行仍按原规则判断。fixture 为 `conformance/v1/herdr/composer.json`，键为引擎，值为“样本标签 → 屏幕”；标签是 `empty` 或以 `empty_` 开头时，预期结果为 true。

`compact.py` 尚未支持 qoder；它在 awesome-skills 中的副本是本 fixture 去掉 qodercli 后的内容，P1b 统一。codex 0.174 在提示行上下各画一整行 `─` 边框，`_v0174*` 样本覆盖该布局。
agy 1.5.30 把提示符 `> ` 合进同一个着色段，旧版的分段写法仍然接受；两种写法后面都必须紧接暗色占位段才算空，接普通文字仍判为非空。`_v1530` 样本覆盖该布局。
agy 1.6 不显示只含空白的草稿，空输入行却可能带尾随空格（启动公告显示期间、删完草稿后），所以提示符后只有空格也判为空；`empty_trailing_space`、`empty_banner` 样本覆盖。

## Skill 加载路径（GATE-7 的候选集）

参考实现按下表展开 Skill 根（`compactgate.go` `engineSkillRoots` / `longTaskCandidates`），裁决规则见 GATE-7。

- 可信安装另含显式覆盖目录 `NAKAMA_LONG_TASK_DIR`（不限位置）。
- 项目级目录从 cwd 逐级向上，有 Git 根时止于根，否则到文件系统根。项目级根与可信根是同一目录时的归属、副本裁决、`path` 选择器与威胁模型均以 GATE-7 为准。
- 每个根都递归发现，跟随目录符号链接（按真实路径防环），跳过 `.git` 与 `node_modules`；累计超过 20000 个目录即判覆盖未证实。Codex 自身对 User/Repo/Admin 根同样递归、跟随链接（codex-rs `ext/skills/src/loader/host.rs`）；对其他引擎递归只会多发现，不会少判。
- 宁可多列：多列可信根只会让交集更严，多列项目或额外来源只会更多判为 disabled，都不会误判 enabled。

| 引擎 | 可信根（用户级、管理员） | 项目级根 | 额外根与配置 | 证据 |
|---|---|---|---|---|
| Claude Code | `${CLAUDE_CONFIG_DIR:-~/.claude}/skills`（含 `synced/`）、企业托管 `/Library/Application Support/ClaudeCode/.claude/skills`（Linux 为 `/etc/claude-code/.claude/skills`） | `.claude/skills`；cwd 子树中的每个 `.claude/skills`（子目录按需加载） | 插件 `${CLAUDE_CONFIG_DIR:-~/.claude}/plugins` | 官方文档 `code.claude.com/docs/en/skills.md`「Where skills live」列出 Enterprise、Personal、Project、Nested、Additional directory、Plugin、claude.ai 七类；`permissions.additionalDirectories` 不加载 Skill。`CLAUDE_CONFIG_DIR` 替换全部 `~/.claude` 路径（`claude-directory.md`） |
| Codex | `${CODEX_HOME:-~/.codex}/skills`（含 `.system/`）、`~/.agents/skills`、系统配置层 `/etc/codex/skills` | `.agents/skills`、项目配置层 `.codex/skills` | 插件 `${CODEX_HOME}/plugins`；用户级、系统级与各级项目 `config.toml` 的非注释行提到 `project_root_markers` 或 `long-task`、含 `\u`/`\U` 转义，或 `path =` 选择器（相对路径按配置文件所在目录解析）指向某份可信安装的 `SKILL.md` 或目录时，覆盖未证实 | codex-rs `rust-v0.172.0`：`ext/skills/src/host_roots.rs`（配置层根：User 层 `skills`、`~/.agents/skills`、`.system`，Project 层 `.codex/skills`，System 层 `/etc/codex/skills`；cwd 至项目根的 `.agents/skills`，项目根由 `project_root_markers` 决定）、`config/src/skills_config.rs`（`[[skills.config]]` 只按 name/path 启停已发现的 Skill，可停用唯一安装）、`skills/src/parser.rs`（frontmatter 按 YAML 解析 `name`） |
| Pi | `${PI_CODING_AGENT_DIR:-~/.pi/agent}/skills`、`~/.agents/skills` | `.pi/skills`、`.agents/skills` | — | `@earendil-works/pi-coding-agent` 1.7.0 `docs/skills.md`「Add it to Pi」、`docs/cli.md`、`dist/core/package-manager.js` `collectAncestorAgentsSkillDirs`。Pi 的 idle 不可靠，判定在第 2 步 disabled，不展开候选集 |
| agy | `~/.gemini/config/skills`、`~/.agents/skills` | `.agents/skills`、`_agents/skills`、`.gemini/skills`、`.claude/skills`、`.cursor/skills` | 插件 `~/.gemini/config/plugins`；`~/.agents/skills.json`、`~/.gemini/config/skills.json`、各级 `.agents/skills.json` 与 `.agents/plugins.json` 存在即覆盖未证实（可指向共享目录，格式无公开文档） | agy 二进制中的字符串（`~/.gemini/config/skills/`、`~/.agents/skills`、工作区 `.agents/skills`、`.agents/skills.json`、`plugins/<name>/`），无可引用文档 |
| Qoder | — | — | — | 不支持原生压缩，第 2 步 disabled |

保证范围之外（用户决定，见 GATE-7「保证范围」）：会话中手动 `/add-dir`，`--add-dir`、`--plugin-dir` 等启动参数引入的来源，以及只有完整 YAML/TOML 解析才能识破的刻意编码。Nakama 启动成员时不传这类参数（`engine.go` `paneCommand` / `startArgs`）。`cc`、`ccenv` 附加的 `--settings` 只含一个 `SessionStart`/`compact` hook（`compacthint.go`，运行只读的 `compact-hint`），不引入 Skill 来源。Pi 的 `--skill`、settings 资源与包在 Pi 获得自动压缩资格（idle 可靠）之前不展开。

## 编组面板

- 编组状态不记录所在的 Herdr 会话。面板只操作当前会话：查不到编组时只能显示“找不到”，不得断言已关闭。
- 面板的单击与滚轮按 Rex Profile 的面板鼠标条款执行。
- 跳转：核对角色名、pane 与冻结身份后按角色名切焦点，之后再核对一次；结果不确定时不重试。
- 接回：原锚点仍 bound 时沿用原锚点。锚点查不到时须由用户确认才新建 workspace，并在锁内复核锚点；编组含无法确认会话已结束的成员时拒绝。标记文件按行记录名字、pane、workspace、terminal；标记指向的对象可能仍在时不再新建：只有宿主明确回 `workspace_not_found`，或成功读到且没有 pane，才算不在；读不到按仍在处理。只有读到锚点已落盘，或确认本次建的 workspace 已关掉，才删标记。
- 失败清理只关闭能证明仍空的本次新建 workspace：只有那一个 pane、没有 agent、前台是空闲 shell；任一项读不到即保留。
- 新 pane ID 与任何别的编组记录过的 pane 相同时拒绝接回，编组状态不变。
- 改名只改 Owner 所在 tab 的标签，写之前复核标签未变化，不改 agent 名。

## 跨编组收件箱布局 `[impl]`

跨编组消息（见 `04-messaging.md`）在收件编组的任务目录下使用 `.inbox/`：`ledger.jsonl`（入站行，以 `From=<编组>:<成员键>` 与 `Req` 为键）与副本文件 `<发件编组>__<task>__<inst>.md`。这些字节不属于已冻结的持久化格式，但目录名与文件名按此布局固定。`clean --task` 只删除台账列出的任务目录，不触及 `.inbox`；`down` 对任务目录只做非递归删除，`.inbox` 存在时目录保留并提示用户自行处理。

关联仓库授权（见 `04-messaging.md`）存放在各运行时状态根的 `grants/<编组>__<编组>.json`（编组 ID 按字典序，0700/0600）；授权锁 `.grant.lock` 与 unlink 失效标记 `unlinks.json` 与 `projects/relations.json` 同目录。这些字节不属于已冻结的持久化格式。

编组补绑的仓库（见 `04-messaging.md`）存放在各运行时状态根的 `repos/<编组>.json`（0700/0600），编组状态文件不变。不属于冻结格式。

## 历史小结文件布局 `[impl]`

`clean` 删除任务目录前向状态根（Herdr 状态目录；其他运行时共用同一文件）的 `history.jsonl` 追加一行 JSON 对象（见 `08-acceptance.md` ACC-38）。文件权限 0600，非普通文件拒绝写入；单次追加后落盘，末字节不是换行时先补一个，读取时跳过坏行。行内除计数、时间、金额与代码外，还有编组 ID、任务名（Owner 自取，可能带业务名）、成员键、角色与引擎名、运行时、版本与规则指纹，以及归属标记（本任务里收发过消息的成员键、部分成员实际计入的时间段（没读到用量的成员记空列表）、无法拆分的任务名、带未结请求清理时仍欠回报的收件成员键及其最后一次收发时间）与是否没有任何执行交接送达过；不含标题、正文、路径、会话 id、证据 id 与错误原文。每行带自己的 `schema`。这些字节不属于已冻结的持久化格式，但文件名与位置按此固定。

同在状态根的 `rejections.jsonl` 记录 `send` 因结构化块、backfills 或自引用拒绝的次数：每行一个 JSON 对象（时间、运行时、编组、任务、收发成员键、种类、版本），不含标题、正文、路径与报错原文。`clean` 删除任务目录成功后向已存在的该文件追加清理标记行（时间、运行时、编组、任务、`"cleaned":true`，没有 `kinds`）；读取按文件顺序，遇到同运行时、编组、任务的标记即清零此前的次数。权限 0600，非普通文件不写，不落盘同步、不加锁，`send` 的写入失败忽略，清理标记写入失败只告警、不改变退出码。同样不属于冻结格式。

同在状态根的 `member-sessions.jsonl` 记录用过的会话号，供编组累计在台账删除后找回记录：每行一个 JSON 对象（`schema`、运行时、编组、成员键、引擎种类、会话号）。`clean` 删除任务目录前、`swap` / `drop` / `rebind` 移出成员前追加，已有的不重复写；权限 0600，非普通文件拒绝写入，读取跳过坏行。写入失败时 `clean` 不删任务目录，其余命令只告警。会话号不进公开上报、诊断包与 `--json` 输出。不属于冻结格式。

同在状态根的 `attention-seen.json` 与 `attention-seen.lock` 由 `attention --notify` 使用（见 `04-messaging.md` MSG-20）。`attention-seen.json` 记录检查见过的事项，含尚未通知的：运行时、编组、类别、成员、请求号与首次、最后、缺席、通知时间，以及可选的 `unreadable`（最近一次检查读不到的 `<编组>` 或 `<编组>/<任务>`，排序去重，每次检查整体替换，空时省略），可删除。锁文件只能在没有检查运行时删除。两者都不属于已冻结的持久化格式。
