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

- 提交：`blocked` 与 `working` 时都不输入，分别返回 `agent_blocked` / `agent_working`（`working` 时粘贴会被排队或吞掉，且无法与本轮区分）。否则以粘贴事件（`block.event`，`type=paste`）输入正文，300 ms 后回车，再观察本轮开始才算送达：`working`，或相对粘贴前记录 `updated_at` 已前进的 `done`/`blocked`；同一条旧的 `done` 不算。回车被吞时最多补按两次，始终无法证明开始则结果不明。例外见下一条。
- 后台命令：claude 停在提示符、后台 shell 未结束时记录仍为 `working`。当生效记录 `owner.pid` 的会话登记与冻结会话一致且 `status=shell`、`statusUpdatedAt` 不早于 `startedAt`、没有更新的 `promptedAt`、会话记录文件唯一时，标准 send 按 MSG-12 的 idle 处理；其余调用方仍按 `working`。提交在粘贴前不论此刻状态词一律复核同一进程、应用为 claude、同一会话且仍为 `shell`，不符即零输入；送达只认会话记录里的本条消息（MSG-21），MUST NOT 以 `working` 或 `updated_at` 判定本轮开始，除 MSG-22 的被拦补按外，MUST NOT 补按回车；取不到记录基准时零输入，记录证据不明记结果不明。
- 读屏：`capture --format vt` 取最后 `size.rows` 行，规范化为与 Herdr 同形的“每行 SGR 文本”：光标右移展开为空格，去掉 OSC 与其余控制序列，只保留 SGR。Rex 读的恒是终端底部一屏，滚动位置记为 0。输入框判定沿用 Herdr 的规则，fixture 见 `conformance/v1/rex/terminal.json`。

## 锁键

Rex 沿用 Herdr 的 D0（`profiles/herdr.md`）：`compact.py` 的 Rex 宿主按上面同一规则算出 `pane_id`、`terminal_id`、`session`，两侧得到同一把锁。`conformance/v1/rex/terminal.json` 的 `open_files` 是 codex、agy 会话解析的共享样例。

- **session 名**：实现不改 Rex 的 session、窗口名，也不在规则里约束成员（试过，模型对照未达标）。建组成功后读一次 `rex skill status --json`，在用引擎的 `session_naming` 为 true 时在 stderr 提醒 `rex skill setup --session-naming=false`；读不到或无该字段时不提醒，不影响结果。

## 存储

- 状态根为 Herdr 状态目录下的 `runtimes/rex/`，任务目录为 `<cwd>/.nakama-rex/<team_id>/`；与 Herdr、Orca 互不读取。
- Rex 编组与 Orca 相同固定为 `runtime = "rex"`、`spec_version = "1"`；schema 为 7，有成员收起时为 8（见「收起与恢复」）。
- `--team` 定位编组：`NAKAMA_RUNTIME=herdr|orca|rex` 显式指定时只查该运行时；未设置时按 id 所在的唯一运行时，同名存在于多个运行时则拒绝并要求设置该变量。

## 运行时选择

与 Orca 档案相同，按三方处理：显式选择优先；多个上下文同时存在拒绝（dual_context）；唯一上下文须通过读回核对。Rex 是 GUI 终端，只会在 Herdr 外层，所以存在 Herdr 上下文时 Herdr pane 继承来的 `REX_BLOCK` 不算第二个上下文。

## 启动与重绑

- 所有引擎都在新 block 的 shell 里手动启动，init 时首次冻结身份，不改名。`split` 带上调用方的 `REX_SERVER`，成员里的 `rex` 调用连回同一个 server。
- Rex server 重启后 block ID 与 label 保留，block 内程序换成原目录下的 shell。`rebind` 先为每个已 init、block 上只剩空闲 shell、且不在本次 `--retire` 中的成员，用冻结的 session 执行该引擎的恢复命令（`claude --resume`、`codex resume`、`pi --session`、`agy --conversation`、`qodercli --resume`，带原启动参数），再走通用重绑：同一 pane、同一 session、新终端。锚点 shell 的新终端仍需 `--confirm-anchor`。block 上已有程序（例如 Rex 自己恢复了它）时只核验，不重复启动。 提交重绑时，由 Nakama 接回的成员 `native_compact_pct` 记为接回时实际注入的比例；未由本次接回的成员记 0。
- **排队消息接续**：派出后台补投（含 `[TEAM_UPDATE]` 重试）时，在放开请求尝试锁之前写 `queued/<编组>/<任务>/<实例>.json`（`[TEAM_UPDATE]` 为 `queued/<编组>/team-update.json`，权限 0600，原子写）：代次、请求号、实际补投者、作者、收件人、三者的冻结身份、首行时间与正文摘要、首次排队时间、24 小时截止、登记时的重绑记录条数；`[TEAM_UPDATE]` 记原来那一批待投成员的身份。登记时先试一下等待锁：被占着时照样写记录，已有的同一条记录不换代；照样派进程（没有记录的不派）。`[TEAM_UPDATE]` 仍是原批（只换终端的重绑也算）时沿用首次排队时间与 24 小时截止，换批才另计；原截止已过不再派。写、比较、删在同一把按编组的短锁（`queued/<编组>.lock`）内。记录写不下或首次派生失败时告警；首次派生失败即删（登记时等待锁被占着的除外：记录可能正被占锁进程使用，保留）。接回重派失败只告警，记录保留，下次接回再派。请求号重新分配、`clean` 删任务目录、`down` 时删掉对应记录。派出的进程（首次与重派同一组参数）只带代次，不带 `--from`，补投者取自记录。后台补投退出时，台账已有结论（送达、结果不明、作废、结清、被 hook 拦下）、进入收件人等待后等满时长（`[TEAM_UPDATE]` 任一待投成员开始等过即算；等到了却取不到编组锁的不算，保留记录）、换会话或换人的删掉记录；还没开始等收件人就到时或收到停止信号的（例如一直没取到等待锁 `resend-<请求号>`，或期限在读台账时用完）保留，下次接回再派，到时或停止后也不再唤醒收起的成员；Rex server 连不上、接回做到一半、成员只是换了 terminal、或过了截止还没列过时保留。后三种保留情形（server 连不上、接回做到一半、只换 terminal）到等满时长的那一刻同样适用；那一刻还 MUST 对收件人做最后一次核对，读不到或发现已可投递时保留且不在本进程投递。末行在途且请求尝试锁仍被持有是正在投：不删记录、不另派；没人持锁的遗留在途按结果不明处理。先落台账，后删记录。
  - 单组、批量和面板接回成功后，以及运行它们时发现编组已无需恢复时，在放开全部锁之后重派本组记录；预检不写不派。重派进程不带 `REX_BLOCK`、`HERDR_PANE_ID`；带记录的进程另持本组这一条的锁 `waiters/recover-<编组>-<请求号>-<代次>`（`[TEAM_UPDATE]` 的请求号位置为 `team-update`，其等待锁为 `team-update-<编组>`），取不到（等 60 秒）说明这一代已有进程在处理，直接退出；等待锁 `resend-<请求号>` 不带编组号，被占着时在本次期限与记录截止内每秒重试，记录被清或换代即退出，取到锁后再核一次停止、期限、代次与截止。等收件人期间（收件人压缩、在忙或停在对话框会顺延本次期限）每个问询批次再核一次代次与截止，换代或过期即放弃并让出等待锁；过期的记录保留到下次接回列出，换代时不动新一代的记录；记录读不出（权限、IO、内容残缺）不算换代：本进程不再输入并让出，台账尚无结论时不删记录，登记时读不动的记录也不覆盖，并告警、不派后台进程（内容残缺的照写新的）。缺代次、编组、截止、消息来源或成员、身份任一项即按内容残缺。等收件人期间因观测不到、会话号或屏幕读不到而放弃时同样保留记录，只有确认退出才清理。还有成员未初始化或 stale 时，[TEAM_UPDATE] 不派后台进程、不登记，提示处理后重跑 `init` 补投。台账整份读失败，或坏行落在该请求最后一条有效行之后时，后台看到的末行不作依据：不输入、不派、不删记录。台账、正文、编组状态或成员观测读不出时同样不删记录；确认不在的依据是台账完整却没有该请求、正文文件不存在、pane 不在或前台只剩 shell。取到后只认指定的那一代，在唤醒之前、尝试锁内输入之前和 hook 拒绝后的补按回车之前按 MSG-6a 核对（补按时末行是本次的在途行），其余走与首次补投相同的全部检查。每次接回重新给 30 分钟，但不越过首次排队起 24 小时：超过的在下一次接回时列一次并删记录（每次输入前还留 30 秒余量），台账仍为 `NOT_SENT`（`[TEAM_UPDATE]` 没有请求台账，待投成员仍是 `team_update=pending`）。
  - `[TEAM_UPDATE]` 只补原来那一批：登记之后只发生过不停用成员的重绑，且待投成员都在记录里、身份链连续、编组里没有未初始化或过期的成员。读不到编组即停；等待中换代或过期的旧进程定期核对记录并让出等待锁；取到编组锁后、每次输入前再按同一条件与代次、截止、未决接回核对，不符即停，不做 `init` 的后续步骤。提交前收到停止信号则不输入，清掉本次 pending，待投标记与记录保留。
- `rex_resume`（`pending.step`，`delivery` 恒为 `UNKNOWN`）：恢复命令运行前原子写入并保存；只有 block 上的 agent 经与首次恢复相同的就绪判定（等待授权，blocked 不算）且 pane 与 kind 同冻结身份、`session` 非空并等于冻结会话（terminal 可变）时才清除，之后该成员记为已接回。`Run` 失败、未观测到或会话不符时保留。重跑 rebind 只对账，绝不再次运行恢复命令或输入；`--retire` 不能跳过它；`--preflight` 只报告；`init`/`resolve` 不处理它（`resolve` 给出到该 block 核对的提示）。codex 成员的恢复未观测到冻结会话时，实现可读一次该 block 当前可见屏幕，仅当同时匹配 “open in another app” 与重试提示（忽略空白与折行）时改用“在那个应用里关掉对话”的说明；屏幕内容不输出、不记录，不代按键，`rex_resume` 的保留与不重发规则不变。恢复输入前，锚点与各将接回的 block 必须先通过 workspace/tab/cwd 核验，任一不符则零输入。
- **锚点换过目录**：锚点没有冻结身份、不是本运行时任何在册编组成员的 pane（有记录读不出即视为查不清，不放宽），block、session、window 与记录一致、当前目录非空、上面没有 agent，并且是空闲 shell 或前台进程就是本次 nakama 调用自己（按进程号核对）时，目录不同也通过；核对不了的照旧拒绝并提示 `cd`。只用于 rebind 的预检、执行、提交前复核与 `status` 分类；成员、收起、唤醒与 `reopen` 不放宽，记录里的目录不改，terminal 变化仍须 `--confirm-anchor`。
- **被打断的请求**：接回成功或中途失败后，列出本次接回的成员（含 Owner）手上全部已送达、仍 WAITING 的业务请求（请求号与标题；调用方看不到的跨组请求不列）；确认会话已接回即计入本次成员，之后落盘失败也列；台账读不全时写明可能不全。只提示，不补发。
- **两处同时接回**：等 `y/N` 时每 2 秒只读本地编组记录。已有未完成计划的按其 OpID 与计划目标认；一般清单要求清单上每个成员都有新提交的记录，且 pane、会话、观测到的 terminal 一致，没有未决项。认定已接回后写“已经接回，不用再选；按回车返回”并继续等这一行，读到什么都只当返回（批量时全部接回才如此）；此前已敲了回车的照常处理，由锁内复核兜底。对不上的变化只提示按 `y` 会重新核对。取锁失败时，持有者是另一个存活的 rebind 进程则最多等 90 秒（锁刚建出、owner 未写出时短暂复核），取到后重新观测，中断立即返回；遗留锁仍立即失败。
- `reopen`（`07-rebind.md` RB-8 至 RB-12）：关闭证据只认 block 不存在；block 仍在（含空闲 shell）走 `rebind`。`pending.step=reopen`（`delivery` 恒为 `UNKNOWN`）；新 block 标签设为成员键，不改成角色名。
- Rex 自带的恢复规则只覆盖部分引擎且会拒绝带额外参数的命令，因此接回不依赖它。`rex/nakama.lua` 另提供默认关闭的 `nakama-codex` / `nakama-agy` 规则（用户在 `dofile` 前设 `NAKAMA_AUTO_RESUME`）；它只启动程序，不改编组记录，恢复出的进程不保证带启动时注入的环境变量。
- **批量接回（`rebind --all`）**：不是新事务。只收"除清单中已展示的锚点 terminal 变化外无需任何确认"的编组；排除需会话确认、缺冻结会话、stale、pending 或 `rebind_pending`、需停用、block 归属冲突、观测失败，以及空闲 shell 上存在受信任的 `program_resume_records` 或该记录读不出者。逐组按 anchor→team 取锁、重新加载，首次输入前重做只读观测，编组记录、观测结果或待接回 block 的终端与展示时不同即整组跳过、零输入。之后走单组流程。锚点 terminal 已变、只有目录与记录不同的编组也列出（归为不能批量处理）。面板可用同一份扫描、清单与执行做一次接回。session 或 block 列举失败时报错、非零、零输入（锁内复核时记未执行），不视为无需恢复。状态已变、无需恢复或不再符合条件记为已跳过（不影响退出码）；锁被占用、记录读不出或未能执行记为未执行、非零退出。成员全部关闭、只有锚点变化的编组不算待接回（与 `attention --notify` 同口径），不列出、提示不计数。检查与输入之间无原子保证。
- **一次性提示**：同一 `host_id` + `instance_id` 只提示一次，标记为状态根 `runtimes/rex/rebind-hint`（锁 `rebind-hint.lock`）；仅 stdout 与 stderr 均为终端且处于前台进程组时写 stderr；整个提示限时 5 秒，超时或列举失败时不提示、不写标记（命名提醒限时 3 秒）。它不是协议状态，删除只会导致再提示一次。
- **resumable（Rex 专属分类）**：有冻结会话、block 上没有 agent 且为空闲 shell 的成员，`status` 输出 `binding=resumable`；预检只读列为“将接回会话”，不计问题，也不观测 agent。它只决定 `rebind` 的入口：实际接回仍走 `rex_resume` 流程，并要求观测到冻结会话。init 对其只提示、不标 stale。锚点不接回：有冻结身份的锚点回到空闲 shell 时预检拒绝并给出手动恢复提示；锚点已关闭且存在 resumable 成员时预检拒绝（接回前须能核验锚点上下文，该校验不放宽）。

## 收起与恢复

只支持 `cc`、`ccenv` 成员。由 `rest` 手动发起；`rest auto on` 后常驻面板也按空闲时长发起（默认关闭，macOS）。

- **父进程托管**：开关打开时，`cc/<model>:<effort>` 的启动与恢复命令经 `run-engine` 启动：别名只展开一次，展开后不是 `claude` 时以退出码 87 返回且什么都不启动，shell 执行原行。父进程在 `engines/<pane>.lock` 上持锁，`engines/<pane>.json`（0600）记 `version`、`pid`、`start`、`team`、`member`、`engine_pid`、`engine_start`、`model`、`effort`、`pct`，不记命令和环境。锁、记录、进程关系三项任一读不到即按未托管。
- **托管的收起**：输入门内复核全部准入 → 取编组锁，复查身份、空闲与输入框后写 `stopping`（输入门内唯一允许取编组锁处，有界重试）→ 自动收起在设置锁内复查开关、角色、身份、空闲、输入框与焦点 → `rest/<op_id>.exit` → 核对 pid 与启动时间后发一次 SIGTERM，不补发、不发 SIGKILL。父进程只在成员为 `stopping` 且 `.exit` 已取得时进入等待，持 `waiters/rest-<op_id>.lock`。
- **终端归还**：父进程只有在拿回前台、清掉输入、还原模式都成功后才交还 shell；括号粘贴未结束时先读到结束标记或安静满 5 秒。
- **恢复**：单独一个回车，或状态变为同一 `op_id` 的 `waking`；写 `waking` 前与启动前各核对 pane、成员、会话、托管标记，不一致即交还 shell。

- **字段**：成员的 `rest = {at, phase, op_id, head?, phase_at?, resume_pct?}`，缺省表示没有收起。`at` 是收起完成（未完成时为开始）的时间，恢复期间 MUST NOT 改写，离开时长按它计算；`phase_at` 是当前阶段起点（缺省同 `at`），超时撤回与卡住提示按它计算；`resume_pct` 是这次收起的恢复命令统一注入的原生压缩比例：在编组锁内先写先得（为空才取当时的配置），输入的命令与提示给用户手工执行的命令 MUST 从落盘值生成；清除 `rest` 时写入 `native_compact_pct`。`phase` 为 `stopping`（已决定收起）、`rested`（旧进程确证退出且 `rest-wait` 在前台等待）、`waking`（已放行恢复，尚未观测到原会话）。任一成员带 `rest` 时编组写 schema 8，全部清除后写回 7；7 里出现 `rest`、8 里没有任何 `rest`、非 Rex 出现 8、`phase` 非法均视为损坏。
- **不变量**：一段会话任何时候最多一个写者；恢复命令对一个 `op_id` 最多运行一次；结果不明只观察、不再输入；读不到不当作已收起、已关闭或已恢复。编组锁（anchor → team）只在改状态时持有、有界重试、只释放自己取得的锁；输入门内 MUST NOT 再取编组锁，写 `stopping` 除外。
- **准入**：Claude、`phase=initialized`、无 pending、无 rebind 计划、无待投 TEAM_UPDATE、非 stale、binding=bound、idle/done、无压缩窗口、无对话框、输入框为空；编组没有 WAITING/PAUSED/BLOCKED 请求与仍会投递的 NOT_SENT/UNKNOWN 消息，跨编组收件箱没有未结或读不懂的行；当前进程期间的会话记录里没有未结束的后台任务与定时任务，进程树里没有命令 shell。任何读取失败即拒绝。
- **次序（未托管）**：输入门内复核 → 锁内复查空闲与输入框并写 `stopping` → 仍在门内以 `rest/<op_id>.exit` 排他占位后输入 `/exit` → 确证进程退出、无程序状态、前台为 shell、`program_resume_records` 为空 → 输入一次 `rest-wait --op <op_id> && { 恢复命令; }`（输入前以 `rest/<op_id>.typed` 排他占位）→ 观测到等待进程持有 `waiters/rest-<op_id>.lock` → `rested`。`rest-wait` 仅在状态变为同一 `op_id` 的 `waking` 时以 0 退出。撤回停住的收起 MUST 在输入门内观测并确保该占位已存在；进不了输入门时保持 `stopping`。
- **恢复**：回车、`wake`、投递三个入口都只把 `rested` 改为 `waking`。等待进程在时不再输入；不在时（Rex 重启、Ctrl-C）核对 pane 的 workspace/tab/cwd、空闲 shell、会话未在别处运行，写 `waking` 后清掉整行输入（Ctrl+E、Ctrl+U）并运行一次恢复命令。`waking` 只观测。原 pane 上同 kind、同 session 的引擎就绪且不在启动对话框时，取编组锁后重新观测一次，仍一致才清除 `rest`。
- **换终端**：terminal 变化时核对 pane 上下文后采用新身份，写 `confirm=["wake"]` 的 rebinds 记录，不标 TEAM_UPDATE。锚点是单独的 pane、没有 identity、上下文核对通过且 terminal 也变了时，在同一条记录里采用（`anchor_old_terminal` / `anchor_new_terminal`）；有未完成的重绑计划时不改锚点记录。投递时只沿这类记录（同成员、同 pane、同 kind、同 session、只换 terminal）更新台账里冻结的 `target` 与 `sender`，并追加一行台账；比较规则不放宽。
- **投递**：请求号与 `NOT_SENT` 先落盘，再恢复收件人，失败保持 `NOT_SENT`（`wake_failed`）。输入门内重读收件编组，发现 `rest` 即退门、恢复，只重来一次。
- **其他**：`rebind`、`rebind --all` 与恢复提示跳过收起成员；在册成员全部收起时不提示锚点重绑；锚点 pane 属于收起成员（本次 `--retire` 的不算）时锚点记录保持不变，也不据此提示重绑；面板回车只恢复目标成员；`init` 与 TEAM_UPDATE 不向其投递、不标 stale；pane 仍在时 `reopen` 拒绝，`reopen` 接回后清除 `rest`。

## 入口

`rex/nakama.lua` 定义 `nakama_pick`、`nakama_panel`、`nakama_up`、`nakama_init`、`nakama_status`、`nakama_rebind` 六个 action；其中 `nakama_rebind` 运行 `pick --rebind`（仅 Rex 接受）：从焦点 block 所属编组进入重绑（预检、y/N 确认），不新建、不解散编组。由用户在 `init.lua` 中 `dofile`；Nakama 不改写用户的 `init.lua`。`nakama_panel` 运行 `open-panel`：记下焦点 block（目录由面板事后读），确保常驻面板在运行，再把该客户端切过去。动作由某个 App 触发时 SHOULD 先走热路径 `open-panel --host <host_id>`（`host_id` 取自进程内的 `server.status`，只用于选状态目录）：面板已就绪且没有退出标记时做同样的同步登记、不启动任何 `rex` 进程，只输出目标 pane（进面板时带记录的 session）；动作 MUST 在进程内（`target.resolve`）核对该 pane 仍在某个 window、进面板时所在 session 等于记录的那个，才切过去。面板不在或没就绪、有退出标记、取不到宿主身份、位置对不上、二进制不认该参数或调用出错时，MUST 在切换任何东西之前改走完整的 `open-panel`；切换发出后 MUST NOT 再做第二次；其余 action 在焦点 block 的目录打开浮层终端运行 nakama，其中 `nakama_pick` 运行 `pick`（所属编组的管理菜单，不属于任何编组时建组）。它们都以焦点 block 为锚点（`--pane`，`nakama_pick` 与 `nakama_rebind` 经 `NAKAMA_ANCHOR_PANE`/`NAKAMA_ANCHOR_CWD`，`nakama_panel` 只经 `NAKAMA_ANCHOR_PANE`，不传目录），锚点仍在 Rex 中读回核验。

面板“需要你”MUST 只认读屏确认过的对话框（被 hook 拦下的消息不计入，见 MSG-22）；宿主报 `blocked` 而读屏失败或看到输入框时按普通状态显示，对话框 MUST 只在宿主报 `blocked` 时认；仅对列明的认不出对话框的引擎（codex、pi、agy）、读屏成功且没有输入框时标为“可能在等授权”。面板 MUST NOT 让发起于成员变化之前的查询结果覆盖较新的状态；成员结果装入画面时 MUST 再核对成员仍在册、版本与订阅代次未变。订阅生效、重连或丢事件后 MUST 重读基线。同一成员较早发起的读取 MUST NOT 覆盖较晚发起的结果。订阅 MUST 仅在本次订阅收到过有效事件后视为生效；成功的宿主查询之后仍没有任何事件时 MUST 按订阅失效处理并重连。

面板列表有编号列（见 02-team.md 的编组编号），只在列出的编组里有号时出现；没有号的编组该格 MUST 留空，窄屏时该列 MUST 先于项目与状态让位。编号表元数据变化后面板 MUST 重读，读不出或被删时 MUST NOT 继续显示旧号。补号在后台进行，MUST NOT 阻塞首屏，失败只记一次且不影响用长编号。搜索词为纯数字时，编号完全相同的编组 MUST 排在文字匹配之前。

面板接回已关闭的编组时，原锚点仍 bound 就沿用，closed 才新建 session；面板按 `n` 只改 Owner 所在 window 的标签（至多 128 字符），写之前复核标签未变化。

面板的鼠标输入 MUST NOT 变成文字、`Esc` 或按键。单击只在按下与松开落在同一画面目标、且目标编组与成员和画面上看到的状态一致时执行，动作走对应按键的同一条路径，归档仍须确认。确认框、改名和选客户端时 MUST 忽略鼠标；进入、恢复或得到焦点后 500 毫秒内的鼠标 MUST 丢弃。

动作由某个 App 触发时，`nakama_panel` 经 `NAKAMA_CLIENT` 传给 `open-panel`，仅用于按设备记住来源 pane：在面板里再按快捷键时各回各的。面板里按回车时，跳转目标依次为：正在操作面板的设备（面板 pane 的当前 owner）；否则唯一已连接的 App；再不行由用户选择，且只对这次有效。跳转时：目标须是 `client.list` 中已连接的 App，没有则拒绝。先 `client.perform` `session.select`，失败、超时或断开即停止且不重试，成功后才 `session.focus_block`；动作前核对目标 block 仍是该成员。打开浮层的 action，触发它的客户端（无客户端时取锚点 block 的 owner）为 iOS 时，浮层打开后请求该客户端执行 `session.select` 翻到浮层；请求被拒绝不影响已打开的浮层，只返回提示。
