# 04 消息与投递

## 编号与任务目录 `[impl]`

- **MSG-1** req 的格式为 `<task_id>/<成员键>-<序号>`，例如 `op_x/W2-003`：
  - `task_id` 满足 `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`（首字符为字母或数字，最长 64 字符）；
  - 斜杠右侧满足 `^[OWA][1-9][0-9]*-[0-9]{3,}$`。序号在同一任务内按**发送实例**递增，至少 3 位，因此 O1-000 与 W1-000 可以共存。

  分配方式由实现决定，但 MUST 唯一且单调：下一个序号 MUST 大于该实例在任务目录消息文件与台账中出现过的最大序号（含只登记、未送达的请求号，以及坏行中仍可识别的本实例请求号），删除正文后 MUST NOT 复用；台账存在但读不出、或任务目录读取失败时 MUST 拒绝发送，台账不存在按空处理，坏行本身不拒绝发送；已用序号大到实现无法安全递增时 MUST 拒绝发送且不写文件，MUST NOT 忽略该号。参考实现借助硬链接的排他语义在任务目录内无锁分配（`send.go` `allocMessage`，`manage.go` `taskNameRe`）。fixture：`conformance/v1/common/req.json`。
- **MSG-2** 消息字段键满足 `^[a-z][a-z_]{0,31}$`，`--set` 的值非空，且不含 ASCII 空格、制表符（U+0009）、CR、LF 这四个字符；其他 Unicode 空白（如 U+00A0）不禁止，按原样写入消息头。保留字段 `task req from to file status responds_to reply relayed_by from_team to_team` 不能通过 `--set` 覆盖。**兼容性变化**：`from_team` 与 `to_team` 由跨编组消息引入，本次起 `--set` 拒绝这两个字段（此前它们可用）。
- **MSG-3** 消息头恰好两行（`send.go` `header`）：
  - 第 1 行：`[<成员键>-<序号>｜<标题>]`，分隔符是全角竖线 U+FF5C，标题不含换行；
  - 第 2 行：以单个空格分隔的 `key=value`，依次为 `task req from to`，然后是存在的 `status responds_to reply reply_to`，其余字段按键名排序，最后是 `relayed_by`（存在时）。

  消息文件 = 消息头 + 空行 + 正文。投递给收件人的 prompt = 消息头 + `\nfile=<消息文件路径>\n` + 一行规则提示，其后可以再跟可选的尾段（如跨编组提示，或给 Owner 的状态行）；提示与尾段的文字随语言变化，不属于冻结字节，也不写入消息文件与台账。黄金样例：`conformance/v1/common/header.json`。
- **MSG-3a 大小上限**：正文按字节不超过 64 KiB（65536），去掉首尾空白后不能为空；消息头按字节不超过 2 KiB（2048），以实际分配的 req、收件人与 `relayed_by` 计算。超限或格式不合法时拒绝，且 MUST 不留下消息文件、不追加台账行（`send.go` `maxBody` / `maxHeader` / `checkHeader`）。fixture：`conformance/v1/common/req.json`。
- **附注（结构化块预检）**：投递前对正文中的 nakama-evidence、nakama-acceptance、nakama-declaration 块做与 accept 相同的解析预检（规则见 ACC-5），不合规则 MUST 拒绝且不留下消息文件、不追加台账行（`send.go` `checkSendBlocks`）。

## 台账 `[impl]`

- **MSG-4** 台账文件为 `<任务目录>/<task_id>/ledger.jsonl`，只追加写入。同一 req 的最终状态以**追加顺序**的最后一行为准，不按时间戳判断（`send.go` `indexLedger`）。
- **MSG-5** delivery 的取值：
  - `NOT_SENT`：确证未送达；
  - `SENT`：运行时确认已提交；
  - `UNKNOWN`：结果不明；
  - `SYNC`：同步答复，只落盘，不反向输入。
- **MSG-6** 投递记录可以携带首次发送时冻结的收件人身份 `target` 与发件人身份 `sender`。两者都是可选字段：登记时对方还没有冻结身份（例如尚未 init）就不写；旧台账也没有。
  - **自动补投资格**：最后一行为 `NOT_SENT`、有 `target`、请求仍有效（MSG-9）、收件人在册且在册身份与 `target` 兼容（允许任一方单向补全）、收件人引擎的 idle 状态可靠；若补投者就是原作者且有 `sender`，还要求发件人的在册身份与 `sender` 兼容。自动补投只认冻结身份，不认之后重绑得到的新身份（`send.go` `autoResend` / `rosterMatches`）。漂移登记的消息在作者在册身份与 `sender` 重新兼容之前不得自动补投。
  - 没有 `target` 的行 MUST NOT 自动补投，也 MUST NOT 按当前 roster 猜测身份；人工核对后仍可显式 `send --resend`（MSG-10）。

## 至多一次 `[impl]`

- **MSG-7** 请求尝试锁覆盖从“首次登记之前”到“结果落盘”的整个过程（flock，进程退出时由内核释放）。
- **MSG-8** 提交前 MUST 先追加 `delivery=UNKNOWN, note=in-flight` 行。追加失败即停止，不提交。
- **MSG-9** 接手的进程看到 in-flight 或 UNKNOWN 时 MUST NOT 自动重发。后台只补投可以证实为 `NOT_SENT` 的消息，并在锁内重新核对收件人有效性（在册、已 init、在册身份与冻结 `target` 兼容，见 MSG-6），以及请求本身仍然有效（未出现在任何 `cancels`、`replaces`、`invalidates` 中；关联的 `execution_request`、`resumes`、`responds_to` 也没有被这样作废）（`send.go` `autoResend` / `requestLive`）。fixture：`conformance/v1/common/ledger_recovery.json`。
- **MSG-10** 显式重投 `send --resend` 由角色在人工核对后发起，包括 RESULT_REPLAY 与转交；转交者记为 `relayed_by`。首行为 `sender_identity_drift`、`sender` 与在册身份只差 session 且该 session 确证没有原生记录、冻结 session 恰有一条记录（两项都须查询可核实）的消息，原作者 MAY 在自己的 pane 中不经重绑显式补投（与其他消息一样不限末行结果；末行为 `UNKNOWN` 时须先核对是否已送达）；实现 MUST 拒绝转交、改投与自动补投，并沿用原 req，不改旧行。
- **MSG-11** 保证边界：进程崩溃后，**自动**提交仍至多一次；显式 `--resend`（含 RESULT_REPLAY）可以再次提交同一 req，由接收方按 ROLE-4 去重。**不**保证断电后台账完整：读取会忽略坏行，写入不 fsync。

## 收件人检查 `[impl]`

- **MSG-12** 只有在以下条件全部满足时才投递：
  - 收件人在册且已 init，身份与冻结身份相等（允许 ID-2 补全）；
  - 运行时连续两次观测到 idle 或 done；
  - 引擎特有的原生输入检查通过；
  - 输入框可证明为空（`05`、`06`）；
  - 不在压缩窗口内。

  收件人 working 时最多等待 60 秒；不满足条件则记 `NOT_SENT` 并给出原因，原因包括 `compacting`、`context_full`、`awaiting_user`、草稿未清等。收件人停在等待用户答复的对话框时记 `awaiting_user` 且不投递；后台补投在此期间不消耗等待额度，累计硬上限 24 小时。忙态 `NOT_SENT`（收件人在册、同编组、非同步、非 `--no-deliver`，且收件人引擎的空闲状态可靠）时，`send` 在释放尝试锁后派生 `send --resend <req> --wait-idle 30m`，由子进程沿用 `autoResend` 的全部校验；同一请求只留一个等待者（`waiters/` 非阻塞锁）。派生不满足条件时只保留 `NOT_SENT`，由人工补投。发件人仅会话漂移时，MUST 登记 NOT_SENT（`note=sender_identity_drift`）且不投递，sender 记录观测身份；作者重绑之前，除 MSG-10 所述的原作者人工补投外，MUST 拒绝任何成员对这条消息的转交与补投；登记后实现 SHOULD 通知（只含编组、发件人、请求号与原因）。

## 投递后核对 `[impl]`

宿主看到收件人开始处理之后，Claude 的 `UserPromptSubmit` hook 仍可能拒绝这条输入，只有会话记录能区分两者。

- **MSG-21** 对 cc、ccenv 收件人，实现 SHOULD 在提交前记下其当前会话记录文件的身份与末尾位置（文件须唯一定位，ccenv 的 env 文件可另指配置目录），提交成功后、退出输入门之后、写终态行之前只读新增的完整行。此间台账保持 `UNKNOWN, note=in-flight`，终态只写一次，MUST NOT 先写 `SENT` 再改判。
  - 见到本条的用户输入（`type=user`，非元信息、非子代理、非工具结果，去掉已知的 `<pasted_content>` 外包装后以本条消息头与 `file=` 行开头）即按送达结算；
  - 见到本条被拒绝（`type=system`、`subtype=informational`、`promptSubmitEnding.ending.kind=blocked_by_hook`、`promptSubmitEnding.promptKept` 显式为 `false`，且 `Original prompt: ` 之后的消息头 `req`、`from`、`to` 与 `file` 全部一致）即记 `NOT_SENT, note=hook_blocked`，跨编组先写发件台账再写收件箱；
  - 最多等 30 秒，同步请求并入既有的 120 秒，超时只再读一次；没有基准、文件被轮转或截断、字段缺失时维持原判定。
- **MSG-22** `hook_blocked` 保留原请求号，只接受人工处理：收件人 pane 里按回车，或清空输入框后 `--resend`（Claude 会把被拒的原文放回输入框，实现 MUST NOT 代为清空）；实现 MUST NOT 派生后台补投；最后一次真正提交以 `hook_blocked` 结束时（其后只有未提交的 `NOT_SENT` 也算），`--wait-idle` MUST 拒绝。hook 给出的原因文字 MUST NOT 写进台账、收件箱、通知或发给成员的消息。
  - **何时判断不了**：判断该消息事后是否已在收件人 pane 提交时，按被拦那一行的时间取当时的会话（`rebinds` 中此后第一次换会话的旧身份；没有则是当前会话），先读当时那份记录，确定没有才读之后会话的记录。台账的 `target` 是首次冻结的身份，不当作这次的会话。记录读不到、读不全，或会话换过而没有重绑记录可定位，即为判断不了：MUST NOT 投递。手动 `--resend` 遇此追加一行 `UNKNOWN`（`hook_unverified`）并提示人工核对；这一行不是一次提交，拦截结论保留。末行已是它且仍判断不了时，再一次手动 `--resend` 视为人已核对：MUST 在尝试锁内先追加一行 `NOT_SENT`（`hook_verified`）认领，写不进则不投递；该次未送达或中断时结论不沿用。后台补投与输入门 MUST NOT 把判断不了当作已核对；输入门对一次投递 MUST 只判断一次，已提交只登记、判断不了记 `NOT_SENT`（`hook_unverified`）、确定没提交过才提交。
  - **谁能证明送达**：判断不了时，回报即为送达证据的条件是：回报人会话身份核实过且是该请求（或恢复控制）当前的收件人，回报实际发给该请求的发件人，`handoff` 对得上。记录明确显示没提交过的不适用。转交与改投给别人的回报 MUST NOT 作为证据。
  - **怎样补记**：首次登记、手动 `--resend` 与 `--wait-idle` 补投回报时适用同一判断：MUST 先补记原请求（或被消费的恢复控制）`SENT, note=reply_confirmed` 或 `pane_submitted`（跨编组同样镜像收件箱），再登记或投递回报；先原请求、后回报取锁，不嵌套；补记 MUST 在取得尝试锁后再核对收件人仍是回报者。取到回报的尝试锁后其收件人已改变的，MUST 停止。已登记的回报缺少恢复字段，而此前发出的恢复控制可能正是它所消费的，或它从未投递过、原请求正在等一条已送达且带 `execution_request` 的恢复控制时，MUST 拒绝补投并要求重新登记一条回报，MUST NOT 改旧回报。事后补记的请求或恢复控制，在被 hook 拒绝的那次投递之后登记的回报即可将其结清，即使补记行排在回报登记之后。末行为 `hook_unverified` 而记录恢复可读、确定没提交过的请求，任务清单与待办 MUST 只按未送达列一次。
- **MSG-23** 超过等待上限才出现的拒绝只提示，MUST NOT 改台账：状态视图、停滞提示与 `attention` 用同一结果，有上限地扫描成员记录末尾，仅当拒绝记录不早于该请求最后一次 `SENT`、之后没有同一条的用户输入，且该请求仍然有效（未被 `cancels`、`replaces`、`invalidates`，关联请求未作废）、收件人没有回报过时提示。该请求的尝试锁被独占持有（正在补投）时不提示，跨编组查发件编组的锁；锁文件存在时 MUST 持非阻塞共享锁读取并判断，末行、活性与是否回报取自同一次读数，MUST NOT 为此创建锁文件。跨编组按发件编组的台账判断，读不到时只说明被拦下，MUST NOT 给补投命令。补投命令写明由哪个发件人的 pane 运行。限制：这次投递仍算有效的生效位置；超出扫描范围、其他引擎与读不到原生记录的运行时不提示。
- **MSG-24** 最后一次真正提交以 `hook_blocked` 结束（其后只有未提交的 `NOT_SENT`），而收件人记录在该次拒绝之后有同一消息头与 `file=` 的真实用户输入时，视为已送达：
  - `--resend`（不改投时）与自动补投 MUST NOT 再提交，只补记 `SENT, note=pane_submitted`，跨编组同步镜像；除取尝试锁后的检查外，等待收件人之后 MUST 在提交前的输入门内再查一次；
  - 收件人登记对该请求的回报（`responds_to`）之前，MUST 先补记同样的 `SENT`；取不到尝试锁且请求仍未结清时 MUST 拒绝登记这条回报；
  - 收件人仍在忙时，身份与准入核对通过后 MUST 同样认这份记录，按已送达结清；
  - 状态视图与 `attention` 只读，提示运行 `--resend` 登记；
  - 补记持请求尝试锁并在锁内重读台账；证据不足时维持原状。
  - 跨编组补记 MUST 先写收件箱在途行（`UNKNOWN, note=in-flight`，含正文副本），成功后才写发件终态 `SENT`，再写收件箱终态；在途行只写收件箱。在途行写不进时返回错误、发件台账不变，MUST NOT 因此再提交。原发件人 `--resend` 时发件末行为 `SENT, note=pane_submitted` 而收件箱对应行不是 `SENT` 的，MUST 只在尝试锁内补写收件箱终态，不提交；核对不过或写不进时非零退出。补记时收件箱终态行写不进，告警 SHOULD 说明再运行 `--resend` 只补写记录。原发件人 `--resend` 时发件末行仍是 `hook_blocked` 之后的 `NOT_SENT`、收件箱同号末行为 `UNKNOWN, note=in-flight`、且证明不了用户提交过的，MUST NOT 提交，非零退出并要求人工核对收件人 pane。

## 同步回报 `[impl]`

- **MSG-13** 提交结果与答复证据分开记录：
  - 提交结果：`unproven` 对应 UNKNOWN（可证未写入时为 NOT_SENT）；`submitted` 对应 SENT。异步发送到这一步为止。
  - sync 的答复证据：`none`（未取得可归属的答复）/ `unattributed`（读回了文本，但不能证明属于本 req）/ `attributed`（收件方以 `responds_to=<req>` 记录的 SYNC 行，或档案提供的同等关联收据）。
- **MSG-14** Herdr 台账映射（现状）：
  - 等待**超时**：追加 `SENT, note=read_pending`；
  - 等待**成功**：追加普通 `SENT`，回读成功、失败或为空都一样。

  答复证据状态不改写台账 note。任何答复证据状态都不触发原请求重发。Herdr 的回读（最近 120 行、末尾 16 KB）最多是 `unattributed`，读失败不影响退出码；只有关联的 SYNC 行是 `attributed`。fixture：`conformance/v1/herdr/sync_readback.json`。
- **MSG-15** 同步答复记为 `SYNC`，不反向输入。补报沿用原答复 req。

## 未结请求 `[impl]`

- **MSG-16** 状态视图按台账推导（`send.go` `indexLedger` / `statusTasks`），计算 WAITING、BLOCKED、PAUSED、REPLIED、SUPERSEDED、CANCELLED。这个视图只是线索，请求是否结清由角色按协议裁决。每个 req 的**生效位置**按追加顺序确定：
  - “成功尝试”指 `SENT` 行，或**同步答复**行：`SYNC`、带 `status`、且 `responds_to` 指向的请求带 `reply=sync`。生效位置是（当前收件人下）**首次**成功尝试的起点：若该行在同一 req 中的上一行是同一收件人的 `UNKNOWN, note=in-flight`，起点是那条 in-flight 行；否则是该行本身。之后再次成功（如同步答复后来以同一 req 重放为 SENT，或 RESULT_REPLAY）不移动生效位置，因此答复不会被挪到新一轮恢复之后；
  - 同一 req 的某行收件人与上一行不同（转交给他人）时，生效位置清空，从该收件人的首次成功尝试重新确定；
  - 最终行为为 `SYNC` 的其他行（如只登记、不投递的控制行）：生效位置是它的登记行（首行），但它不是成功尝试，不会成为之后 SENT 的起点；
  - 其他最终状态：不生效。

  `replaces` 与 `cancels` 的值是逗号分隔的请求号列表，`replaces` 列表中的每个请求都适用。`cancels` 只列一个请求时照常适用；列多个时，只对收件人与该取消消息相同的请求生效，其余保持原状态。

  回报只有登记在原请求生效位置之后才计入（例外见 MSG-22：事后补记送达的请求或恢复控制从被拒的那次投递起算），因此重试旧报告不能把它的效果提前；而在 in-flight 期间收件方已登记的回报照常计入。`status` 输出中的 `open` 计数包含 NOT_SENT/UNKNOWN 的消息与 WAITING/BLOCKED/PAUSED 的请求；原请求已结清的提醒与恢复控制不计入（`--json` 标 `settled`），后台补投 MUST NOT 再投它。回报的 `handoff` 须等于请求的 `handoff`；请求未带 `handoff` 时不按版本过滤。fixture：`conformance/v1/common/ledger_status.json`。发送带 `resumes` 的控制时，若所指事件的最后一行是 `NOT_SENT`，MUST 拒绝；发送带 `resume_req` 的消费回报时，若所指控制的最后一行是 `NOT_SENT` 或 `SYNC`，MUST 拒绝。两者都不留文件、不写台账；事件为 `UNKNOWN` 时只警告并放行。

  本组回报（带 `status`）的 `responds_to` 指向本任务一条恢复控制（Owner 发出、无 `status`、带 `resumes`、无 `cancels`、`reply` 不是 `sync`）时，发送端 MUST 改关联到原请求或拒绝，不按普通回报落账；读不出台账同样拒绝。原请求取 `resumes` 所指停点（`BLOCKED` / `CONTEXT_READY`）的 `responds_to`，控制带 `execution_request` 时两者 MUST 一致。仅当回报由原收件人发给原发件人且控制也发给该收件人、`handoff` 相符（原请求未带时不限）、原请求为 WAITING 且当前已消费的恢复正是这条控制、三者都未被 `cancels` / `replaces` / `invalidates` 指向时改写：`responds_to` 改为原请求，`resume_req` 与 `resumes` 取该控制的值（显式给出不同值则拒绝）。控制末行为 `UNKNOWN` 时拒绝；为 hook 拦下的 `NOT_SENT` 且可证明用户已在收件人 pane 提交时，持尝试锁、按补记后的台账通过上述核对才补记 `SENT`；其他未送达一律拒绝。拒绝时不留文件、不写台账、不分配请求号。改写只发生在发送时，台账推导与 `--resend` 旧消息不变。

  回报用原请求号、而让当前停点（由推导中让原请求进入 `BLOCKED` / `PAUSED` 的那条回报确定）继续的控制末次提交为 `hook_blocked` 时：仅当恰有一条能证明用户已在收件人 pane 提交的控制，发送端持其尝试锁重读、按补记后的台账核对原请求为 WAITING 且正是这条控制，才补记 `SENT` 并补齐 `resume_req` 与 `resumes`；锁忙时拒绝。证明不了或有多条时不补记，回报照常登记并提醒可能不计入。

  C2 以 `replaces` 替换了已生效的 C1（同一原请求、停点、方向与版本，两条都已送达，C1 仍是当前恢复且仅因这次替换失效）时，回报填 C1 或 C2 都拒绝，拒绝文案 SHOULD 给出用原请求号并显式带 `resume_req=C1`、`resumes=<停点>` 回报的做法；放行条件不变。
- **MSG-17** 编组 pending（prompt/team_update/rename/handoff）与业务 req 分属两套状态；`handoff` 是 Owner 的首个任务交接（`up --handoff`），只发给 Owner，不作为业务 req。

## 只读探测与通知 `[impl]`

- **MSG-18** `attention` 判断“进行中”只读探测：尝试锁（`attempts/<编组>/<task>/<实例>.lock`）与后台等待者锁（`waiters/<键>.lock`）以只读方式打开、不带 `O_CREATE`（文件不存在即无人持有），`LOCK_SH|LOCK_NB` 取到立即释放；编组锁是目录锁，只看目录与持有者进程。探测不建文件、不阻塞。取等待者锁 MUST 容忍这一短暂共享持有（至少 200 毫秒），否则后台补投会误认为已有等待者而退出。依赖锁的事项（未送达、结果不明、pending、重绑计划、`candidate` 与 `resumable` 的重绑提示、任务目录缺失）MUST 先探测，锁空闲后重读状态或台账，仍成立才列出；重绑提示在 `team_rev` 已变化时不列；按 RB-9/RB-10 确证关闭的成员列为 `closed` 而不是重绑提示，成员全部关闭的编组不列 `closed`；收起的成员不列，停在 `stopping` / `waking` 超过 5 分钟列一项；`reopen` 会拒绝的成员不给 `reopen` 命令。一次采集内复用的宿主列举 MUST NOT 用来回答在它开始之后写过的编组状态。每个请求只有一个持锁的等待者，手动的 `--resend --wait-idle` 同样尝试取锁：取不到时自动派生的直接退出，手动的照常投递但 MUST NOT 再发“等待答复”通知。
- **MSG-19** 系统通知在台账提交且锁释放之后尽力发送，内容只含编组、成员、请求号与原因。通知的失败、超时与关闭 MUST NOT 改变退出码、投递结果或台账；通知状态不持久化。
- **MSG-20** `attention --notify` 沿用 MSG-18 的判断与只读探测，另外只写状态根下自己的 `attention-seen.json`（0600、原子替换）与 `attention-seen.lock`；它 MUST NOT 补投、恢复、重绑或向任何成员输入。只通知等用户审批的事项：`awaiting_user`，以及最后一次真正提交被 hook 拦下、确认尚未在收件人 pane 提交的消息（判断不了的不算）；成员已全部关闭的编组不通知，已有条目（含本轮不再列出的）保留且不计缺席，编组解散后照常删除。任务目录列不出来、收件箱台账或编组状态读取报错的编组本轮整组不通知；单个任务的台账读取报错只跳过该任务：其请求的事项不登记、不通知，已有条目保留且不计缺席，编组其余事项照常。本轮读不到的编组与任务记在 `attention-seen.json` 的 `unreadable`，`watch status` 列出最多 3 个与其余数量。首次看到至少 5 分钟后仍在才通知，满 24 小时仍在只再提醒一次。读不到（成员状态未知且 pane 关闭与否不明、没关的成员全都读不到、编组或其台账与任务目录读取报错）不算解决：条目保留、不通知；有编组却一个都读不到，或有归不到编组的读取错误时，不更新上次成功检查时间。状态里晚于当前时间的时刻按当前时间处理。可读状态下连续缺席满 30 分钟才删除条目。一次检查合成一条通知，内容只含编组、成员、类别与数量；先写状态再通知，通知失败退回未通知。读取状态超过总时限或期间收到停止信号时不写状态、不通知、非零退出，不残留自己启动的子进程。定时运行（`watch install`）默认不启用，只能由用户显式安装，通知已关闭时拒绝安装；卸载保留锁文件；更新安装失败时 MUST 放回旧 plist 并重新加载原已加载的任务，做不到时说明旧任务已停。

## 跨编组消息 `[impl]`

本节是可选扩展，不改变已冻结的旧字节与任何既有 fixture。

- **适用范围**：仅 Owner 与 Owner 之间，且两编组在同一仓库（`gitProject` 公共目录 key 相同），或持有下节的关联仓库授权；任一方取不到 key 即拒绝。Worker 与 Advisor MUST NOT 跨编组发送或回复。发件方身份 MUST 先于目标核验；不存在的目标与未授权的目标 MUST 给同一句拒绝。
- **限定键**：发件方台账的收件人记为 `<收件编组>:<成员键>`（如 `B:O1`）；消息头带 `from_team` 与 `to_team`，且二者不能经 `--set` 伪造。
- **收件箱**：收件编组的任务目录下有 `.inbox/`（以点开头，不被任务列表识别）。其中的 `ledger.jsonl` 保存入站行，`From` 为 `<发件编组>:<成员键>`，`To` 为本地成员键，`Req` 保持发件方原请求号，`File` 指向副本 `<发件编组>__<task>__<inst>.md`。入站行 MUST 以 (From, Req) 为键去重并取末行，不得只用裸 `Req`。
- **投递时序**：在收件人输入门内、Submit 之前，先写发件台账的 `UNKNOWN/in-flight` 行，再写收件箱的同内容在途行（首次写入副本）。收件箱写失败 MUST NOT Submit，发件台账记 `NOT_SENT`。Submit 之后，发件台账的终态行是投递结果的唯一权威；收件箱追加同一终态行，失败只告警，MUST NOT 因此重发。
- **回复准入**：回复方 MUST 在自己的收件箱中找到 `From=<对方编组>:O1`、`Req=responds_to`、`reply=async` 的入站请求（已送达或在途均可），否则拒绝。
- **重投**：跨编组消息只能由原发件人重投，不能改投（`--to`）或转交。
- **状态**：发件方的出站请求以收件箱中已送达的 `DONE`（结清）或 `BLOCKED` 回复推导；收件方对入站请求，若其任一任务台账中有收件方发给该发件方、`responds_to` 指向该请求的已送达行，则视为已回复。
- **收件箱坏行**：收件箱台账中非空而解析不了或缺 `req` 的行、以及存在但读不出的台账，`status` 与 `status --repo`（含已关闭的编组）MUST 提示跨编组请求的状态可能不准，写明坏行数与首个物理行号或读不出，MUST NOT 输出坏行原文；状态仍只按有效行推导。JSON 在 `inbox.ledger_problem` 给出，没有问题时省略。Worker 与 Advisor 调用的 `status --repo` 不带提示与该字段。
- **关联仓库授权（可选）**：默认没有。`project grant --team A --to-team B` 与 `project revoke`（参数相同）只在组外终端执行：调用 pane 是任一运行时任一编组的在册成员（含 Owner）、带宿主环境变量而认不出调用者或有编组读不了、stdin 或 stdout 不是终端时 MUST 拒绝（不得靠跳过坏的编组文件放行）；不带任何宿主环境变量的终端视为组外，不读编组文件。不提供免确认参数；授权与撤销在确认前都显示双方仓库、编组与 Owner。提示之后双方事实、关联标记或这一对编组的授权记录发生变化时 MUST NOT 写入，由用户重跑。前提是两仓直接关联且双向登记，两编组在同一运行时与状态目录；关联本身不授权，授权不沿关联链传递。授权只防误用，不防同账号程序改文件。
  - **记录**：每对编组一份，目录 0700、文件 0600，拒绝符号链接与宽权限文件，原子替换；`unlinks.json` 同样拒绝符号链接。记录两端的编组、仓库、会话为空或计数为负时按无法读取处理。绑定双方仓库 key、编组 ID、Owner 的任务名、引擎类型与会话号、授权时已有的重绑记录数和一个随机代次。同一会话经重绑接回仍有效；Owner 会话改变（含之后换回）、编组解散、仓库改变、`project unlink`（即使之后重新关联）使它失效，失效不可恢复。无法读取事实时按拒绝处理，但不作废记录。
  - **核验时点**：跨仓消息记发出时的代次。首发、回复、`--resend`、后台补投（每次唤醒收件人之前）、等待期间、输入门内、hook 补记和收件箱补写 MUST 核对“当前代次等于消息代次”；代次为空的同仓消息 MUST NOT 套用授权，跨仓消息 MUST NOT 退回同仓分支。仅会话漂移的发件人直接拒绝，不登记。输入门内的末次核验到提交 MUST 与撤销、unlink 互斥；撤销先完成则不新增副本与提交，已提交的保留事实。hook 补记、收件箱补写和首发分配请求号的重验与写入 MUST 在同一授权临界区内；首发此时发现已失效，按未授权的同一句拒绝，不留记录。为投递唤醒收起的收件人时，写下 waking 之前 MUST 在授权临界区内重验，失效则不唤醒；写下之后的撤销不再拦这次唤醒，但其后的投递照常拒绝。授权临界区只包含重验与随后的落账或提交，MUST NOT 在其中执行 git、宿主查询或等待别的锁与收件人状态；必要的提交是锁内不查询宿主的唯一例外，且有时限（30 秒，到点结束宿主子进程，结果记 `UNKNOWN`，不自动重发），撤销与 unlink 等锁超过 3 秒时说明正在等一条消息提交完；需要同时持有时，编组锁在前、授权锁在后。终态行回写收件箱只打开已有目录。
  - **投递内容**：收件人拿到的 `file=` 是收件编组收件箱里的正文副本；入站行不带发件方身份。
  - **撤销后的未结消息**：两个方向上未送达或未答复的跨仓消息显示为 `REVOKED`（不再需要答复），MUST NOT 冒充 `DONE`/`BLOCKED`，不计入 `open`、提醒与严格验收缺口。
  - **可见范围**：当前终端属于别的编组时，视图 MUST NOT 显示跨仓消息的对端与标题：任务清单与消息数只按可见的行统计，只含跨仓消息的任务不列出。终端带宿主环境变量、确认不是本组成员、又有编组读不出时，按别的编组处理，并提示有内容未显示；不带宿主环境变量的终端照常显示。`status --repo --peers` 只向本组 Owner 与组外用户列出已授权的对端编组 ID、Owner 和是否可用，不读对方任务、终端或台账。
- **同仓发现**：`status --repo` 列出同仓、未 down 的编组；单个状态文件损坏只报告该项，不中断其余编组。它 MUST 只读：不投递、不输入、不写状态目录与任务目录。
  - 调用方 pane 能按冻结身份确认为某编组的 Worker 或 Advisor 时，MUST NOT 显示下述进度（`--team` 不改变判断）；确认不了时照常显示。这是分工约定，不是安全边界。
  - 进度由任务台账推出：轮次与审查状态、未结请求及其状态与起点、组内最近一条带 `status` 的已送达消息（发给别组的答复不算）、需关注事项。未结请求的状态为 `WAITING`、`BLOCKED`、`PAUSED`、`SENDING`（发送尝试锁仍被持有）、`UNKNOWN`、`NOT_SENT`。算不准 MUST 写未知（JSON `null`），MUST NOT 推断任务已结束；不输出消息正文、命令与坏行原文。
  - 台账缺失、读不出或含不可用行的任务 MUST 仍列出并指明任务名，不影响其他任务与编组；这样的台账读到零条未结请求时 MUST 记为未知，MUST NOT 称没有未结请求或审查已通过。
  - 仅当全部成员 pane 都有关闭证据时编组才算关闭；文本可略去并给出数量，JSON 仍返回。
