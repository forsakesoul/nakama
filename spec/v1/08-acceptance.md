# 08 验收索引与证据 `[impl]`

本章定义 `nakama accept`：只读地把 Owner 交接包里的验收索引与各回报里的证据对齐，逐项报告结果与证据有效性。它不做裁决：输出从不包含 ACCEPTED，末行固定为「最终裁决由 Owner 作出」（无索引时的例外见 ACC-20）。回报的发送与台账语义见 `04-messaging.md`（MSG-4、MSG-5、MSG-16），本章只引用，不复制。

## 快照 `[impl]`

- **ACC-1** 快照是对代码状态的指纹，由 `nakama snapshot` 与 `takeSnapshot` 计算（`snapshot.go`）：
  - `patch_sha256`：`git diff --no-color --no-ext-diff --no-textconv --binary --full-index <base> -- <paths>` 输出（全树时无路径）的 sha256，覆盖 staged 与 unstaged 改动；
  - `untracked`：范围内每个未跟踪、未忽略的文件的 `path` 与 `sha256`，按路径排序；普通文件按内容，符号链接按目标字符串，其他类型报错；
  - `repo`、`base`（解析后的完整 SHA）、`head`、`paths`（字符串数组或 `"*"`）随快照一并输出。路径列表去重后恰为 `["*"]` 时就是全树，写作 `"*"`；`*` 与其他路径混写时原样交给 git，`paths` 保持数组。
- **ACC-2** 快照只读：使用真实 index 的临时副本，不写文件、不改真实 index。快照用到的 git 命令一律关闭 `core.fsmonitor` 与 hook（在子模块里起的 git 子进程同样生效）。clean 等内容过滤器决定 diff 的内容，仍按仓库配置运行。限制：仓库含子模块时，git 在子模块里查看改动时可能刷新子模块自己的 index。
- **ACC-2a** 还原快照：证据的 `untracked` 非空、与当前快照不一致时，在 index 副本里移出证据 `untracked` 中现已被跟踪的文件后按同一 scope 再算一次。只移出 `git ls-files --stage` 在范围内以完全相同的名字列出、没有冲突、index 与工作树都是普通文件的路径；真实 index 不存在时不做。整个过程不写共享 index（fsmonitor 与 hook 见 ACC-2）；真实 index 与工作树的字节和 mtime 不变，split index 的共享文件内容不变，但 Git 读取时可能更新它的 mtime。限制：`untracked` 只记路径与内容，因此证据之后只改了权限、或证据里的符号链接换成内容等于其目标字符串的普通文件，无法区分；只 `git add`、尚未提交的同内容文件也算未变。
- **ACC-3** 快照完整性：`repo`、`base`、`head`、`patch_sha256` 为非空字符串；`paths` 为 `"*"` 或非空字符串数组；`untracked` 为数组，且每条含非空 `path` 与 `sha256`。任一不符（包括字段为 `null` 或缺失）→ unknown（快照不完整）。读入快照时，去重后恰为 `["*"]` 的 `paths` 按 `"*"` 处理。

## 块格式 `[impl]`

两种块都是围栏代码块，围栏必须独占一行，内容为 JSON Lines（每行一个对象，空行跳过，未知字段忽略）。

- **ACC-4** 索引块（写在交接包正文中，围栏标记 `nakama-acceptance`）。每行：
  `{"id":"<项>","required":true|false,"via":"local|ci|browser|manual|review","scope":{"repo":"<工作树根绝对路径>","base":"<rev>","paths":["<路径>",…]|"*"},"ref":"<交接条款>"}`
  - `id`、`required`、`via`、`scope.repo`、`scope.base`、`scope.paths` 必填；`paths` 为非空字符串数组或字符串 `"*"`。`scope.paths` 按集合比较，重复路径不影响结果。去重后恰为 `["*"]` 的数组等于 `"*"`；混写的数组只与同样的数组相等。
  - `reviewer` 与 `waiver`（`waiver_reason` 必须非空）仅 `via=review` 可带：`reviewer` 取 `advisor|owner`，缺省 `advisor`；`waiver` 取 `A|B|no-code`。其他 via 带这些字段、取值非法或带 `waiver` 缺 `waiver_reason` 均为索引行错误。旧任务不带这些字段，解析结果不变。
  - 任一行无法解析、缺必填、取值非法、`id` 重复，或块未闭合（到正文末尾没有结束 ```）：该行或该块记为错误，逐条输出 `<消息文件>:<行号> <原因>`，整个索引标为「不完整」。其余可读项照常判定。
- **ACC-5** 证据块（写在回报正文中，围栏标记 `nakama-evidence`）。每行：
  `{"id":"<项>","result":"pass|fail|not_run|blocked","check":"<命令或入口>","env":"local|ci:<run>|browser[:x]|manual[:x]|review[:x]","artifact":"<路径>","artifact_sha256":"<hex>","snapshot":<快照 JSON 原样>}`
  - `id`、`result`、`env` 必填且取值合法，否则该行记为错误且不计入；`via` 为 `env` 冒号前的部分；`local` 不带冒号。
  - `send` 在分配请求号之前另做两项预检。（a）组内带 `status` 的回报里，独立成行、不在任何代码围栏（```` ``` ```` 或 `~~~`，按字符与长度配对，未闭合则到正文末尾）内、且能解析为合法证据行的 JSON 对象 → 拒绝发送。跨编组消息不检查。（b）声明引用的请求号只按本任务台账每个请求号的末行核对：声明消息的 `handoff` 须是真实执行交接（`change` 以外的声明，其收件人须与声明收件人相同）；`target` 须是发给声明收件人的真实执行交接；`evidence` 须是一个请求号（`ruling` 也只能填请求号，不能填路径或列表），`external` 的须是带 `status` 的回报。交接内联的 `change`：`handoff` 在台账中时须是真实执行交接，不在时只接受自绑定（`target` 省略或等于 `handoff`，前缀为本任务与发件人）；显式 `target` 不得是已有请求号。未送达、已失效等以后会变的条件不在发送时拒绝。台账读取失败单独报错。
  - 同一正文可有多个证据块，按出现顺序合并。
  - `artifact` 为相对路径时相对于所属索引项的 `scope.repo` 解析。
- **投递前拦截**（附注，不改判定）：`nakama send` 在写台账前按上列规则预检证据块，并额外要求 `snapshot` 为完整快照对象、`local`/`review` 行带快照、`result=pass` 行的 `check` 非空；索引块与声明块按 accept 的解析规则预检。索引块里有 `result` 且没有 `scope` 的行视为误放的证据行：每块只报一条改放 `nakama-evidence` 围栏，不再按索引行解析，整块都是证据行时也不报块级错误；不是 Owner→Worker 的消息带索引块（跨组发送同样）以方向错误拒绝。另拒绝三类落账后难以改正的写法：（c）索引块整条消息没有任何有效项；（d）请求号分配后、写文件前核对内联 `change`：显式 `target`，以及台账里不存在的 `handoff`（自绑定写法），都须等于实际请求号（序号冲突重试时每次重新核对），省略 `target` 即指本交接；（e）Owner 发给 Worker 的消息带 `backfills` 时，须是带有效索引项的真实执行交接，且把它当作已送达的最后一行后每个目标都按 ACC-30 可补录。不合规则整条拒绝且不落账；`accept` 的判定不变。`nakama evidence` 生成的行必然通过该预检。执行交接正文没有索引块时只在 stderr 提醒送达后如何补录，不拒绝、不记拒绝记录。新发的 Owner→Advisor 审查请求另做提醒：本任务有带有效索引项的真实执行交接时，`reviews` 中不在台账或是 Worker 回报的编号、以及全部编号都不是可用执行交接（含索引已被取代的旧交接）时，SHOULD 在 stderr 提示一行；不拒绝、不记拒绝记录，不检查是否列全，`--resend` 不提示。
- **ACC-6** 体积：回报正文受 MSG-3a 的 64 KiB 上限约束。整树快照若因大量未跟踪文件塞不进回报，该回报不能发出，对应项显示为「缺证据」；实现不得截断快照，也不得把截断后的快照当作有效证据。

## 索引归属 `[impl]`

- **ACC-7** 台账行先过归属校验，保留文件内原始行号：`req` 非空，必须是 `<本任务 task_id>/<实例>-<序号>`，实例段满足 `msgIDRe`，实例与 `From` 一致，且 `From`、`To` 满足 `memberKeyRe`。不满足的行不参与任何核对，并输出 `<台账文件>:<行号> <原因>`（空 req、req 不属于本任务、req 实例段不合法、req 实例与发送者不符、发送者或收件人不是成员键）。合法行照常交给 `indexLedger`。索引来源的收件人先按 `memberKeyRe` 校验再取角色，故 `To=Wrong` 不会被当作 Worker。例外：本组 Owner 发出的跨编组行（`to` 为 `<编组>:<Owner 键>`，且字段 `to_team` 等于该编组）是合法行，但在 `indexLedger` 之前剔除，不参与任何核对。其他带冒号的收件人仍是坏行。
- **ACC-8** 索引来源只认 Owner→**Worker** 的合格交接：同任务、`From` 为 Owner、`To` 为 Worker、带 `handoff` 字段、`reply=async`，且按台账生效送达（最终 `delivery=SENT`）。Owner→Advisor 的消息即使带 `handoff` 与索引块，也不提供索引；若带块，输出「不是 Owner→Worker 交接，索引块不生效」。预热请求、审查请求与控制消息（无 `handoff`）同样不提供索引。
- **ACC-9** 按收件人分组。对每个收件人，按生效送达顺序取最后一条**带索引块**的合格交接作为当前索引来源，整块生效。不带块的合格交接继承此前最近的带块来源（可以没有）。
- **ACC-10** 每条合格交接 Q 的「生效索引来源」是 Q 自身（若带块）或此前最近的带块来源。证据属于当前索引，当且仅当其请求的生效索引来源等于当前索引来源。换块后，旧块下的证据转入历史（原因：旧索引），不凭同 `id` 复活。
- **ACC-11** 正文路径由任务目录与请求号派生（`<任务目录>/<task_id>/<实例>-<序号>.md`），不信任台账中的 `File` 字段。合格来源的正文无法读取时，该收件人输出 unknown 并引用请求号，不能显示为「未启用」。

## 证据归属 `[impl]`

- **ACC-12** 回报 R 只有满足以下全部条件才参与归属：已生效送达（delivered）、带 `status`、`responds_to=Q`、R 答复 Q（方向、版本、同步规则与 `send.go` `answers(q,false)` 的严格规则一致）、R 的生效行不早于 Q 的生效行。不满足时按 `answers` 的同一规则给出原因（回报方向不符、版本不符、回报早于请求生效、回报未送达、请求不存在）；例如 Q 带 `handoff` 而 R 漏写时报「版本不符」，不报「回报未送达」。并按下文 ACC-17 归入对应位置。
- **ACC-13** 执行证据（worker）：Q 是 Owner 发给收件人 X 的合格交接（ACC-8），Q 属于 X 的当前索引，且 `R.From == X`。`env` 为 `review` 的行在 worker 回报中不合格，原因「review 只接受 Advisor」；该判定先于与索引项 `via` 的比较，故 Worker 的 review 证据填 local 项时也报此原因，而不是「via 不符」。`review` 项因此保持缺证据。`manual` 项由执行 Worker 以 `env=manual[:x]` 自填，正常结果为 external；有效性中的 artifact 失配或不可读、所附快照不完整或错误、缺 check 等 stale/unknown 仍优先于 external。
- **ACC-14** 审查证据（advisor）：只能填 `via=review` 的项，且只走 reviews 分支。Q 是 Owner 发给 Advisor 的请求，且带 `reviews=<req>[,<req>…]`，其中至少一个 req 是某 Worker 的合格交接，并属于该 Worker 的当前索引。没有 `reviews` → 原因「审查未引用执行请求」；引用不存在或不合格的请求 → 原因「审查引用的执行请求不存在或不合格」。Advisor 回报只能填 `review` 项。
- **ACC-15** 没有 Advisor 的编组中，`review` 项保持缺证据，由 Owner 裁决。独立审查要求只能由 Advisor 满足；Worker 自审不计入。
- **ACC-16** 同一请求的重发（resend / RESULT_REPLAY）不抬高旧结果：按请求的首次登记顺序去重。转交（`via`）不改变 `From`，不赋予转交者身份。
- **ACC-17** 选取当前证据，按顺序分流，每条候选都记原因：
  1. 不合格来源（上述原因）、`via` 不符（「via 不符」）、旧索引（「旧索引」）→ 入历史；
  2. `requestLive` 为假（R 或 Q 已被取消、替代或失效）→ 入历史，显示有效性 stale 及原因（「已有替代/取消记录（可能尚未送达），待核对」）；
  3. 只在剩余合格候选中取首次登记顺序最后一条为当前证据，其余入历史（「被较新证据取代」）；
  4. 无候选 → 结果「缺证据」，有效性留空，必需项计入 X。

  拒绝证据按回报所引用的请求定位组，不要求回报者等于该请求的收件人：回报 R 答复的 Q 的收件人（Advisor 回报则按 `reviews` 引用的交接的收件人）若有可展示的索引，则进该组历史（例如 W2 错答发给 W1 的交接，进 W1 组并报「回报方向不符」）；否则（含 W2 这种无索引收件人，或请求/审查引用不存在）进全任务「未归属证据」段，每条保留证据 id、回报请求号与拒绝原因。先算归属或拒绝原因，再附标记：证据 id 不在该组当前索引中时标「未索引」，同时保留原因（旧交接的 id 被新索引删除时原因为「旧索引」）；id 不在任何有效索引中的未归属证据附「未索引」。同一拒绝证据只输出一次：`reviews` 引用多个组且在每组都被拒绝时，在全局段列一次，按收件人排序逐组给出各自的拒绝原因与有效性（例如「W1: via 不符; W2: 已有替代/取消记录（可能尚未送达），待核对，有效性 stale」），结果与组序无关；只要某一组采纳，就按该组判定，不在其余组重复记录。
- **ACC-18** `id` 不在当前索引中的证据列为「未索引」，不计入。

## 有效性 `[impl]`

按顺序判定，先命中先定。对已选出的当前证据执行：

1. `artifact` 非空：`artifact_sha256` 缺失 → unknown；路径不是普通文件（`os.Lstat` 判定，符号链接不算）或不可读 → unknown；内容 sha256 不符 → stale。
2. 快照检查（`local`、`review` 必做；`ci`、`browser`、`manual` 仅当带快照时进行）：
   - 快照缺失，或快照不完整（ACC-3）→ unknown；
   - `snapshot.repo` 与 `scope.repo` 不是同一目录（`os.SameFile`；任一 Stat 失败 → unknown）→ stale；
   - `snapshot.base` 与 `scope.base` 在该仓库解析出的完整 SHA 不同 → stale；
   - `snapshot.paths` 与 `scope.paths` 不等（集合比较，`"*"` 只等于 `"*"`）→ unknown；
   - 以 `scope` 重算快照，出错 → unknown；`patch_sha256` 与 `untracked` 全等 → 通过。不等且证据 `untracked` 非空时算还原快照（ACC-2a）：出错 → unknown；两项全等 → 通过；其余 stale（代码已变）。
3. `pass` 且 `check` 为空 → unknown（缺 check）。放在第 1、2 步之后：已命中的 stale 或 unknown 不被覆盖。
4. `ci`、`browser`、`manual` → external；若快照检查通过，附注「代码未变」，仍是 external。
5. `local`、`review` 通过第 1 至 3 步 → match。

- **ACC-19** 核对期间：判定前，把当前索引中全部不同的 `(repo, base, paths)` 各取一次快照，判定只用这份结果（`paths` 按排序去重后的集合作为键）。判定后，对每个键**逐一**再取一次（用过的还原快照也在内），不在首个失败或首个差异处返回。累计：任一读取失败（首轮或次轮），或身份不同（解析后的 `base`、`paths` 集合、`patch_sha256`、`untracked`；`head` 不比较，提交不改变内容）。有累计时，所有快照相关项改为 unknown，N 记 0，首行输出「核对期间代码变化」，并逐条列出原因：首轮失败的键保留其错误原因，身份不同的键列出不同的项。只有读取失败时首行与各项说明改写「代码目录或基线无法读取」，两类都有时两类都写明。

## 输出 `[impl]`

- **ACC-20** 无索引（所有合格来源都没有索引块，或台账为空或不可读）时，输出且只输出「本任务未启用验收索引」一行。这是唯一的例外：末行固定规则对它不适用。
- **ACC-21** 按收件人分组。每组先列索引来源请求号与是否「不完整」，然后每项一行：`id`、必需或可选、结果（pass、fail、not_run、blocked 或「缺证据」）、有效性、当前证据请求号、原因（有则附）；再列历史（每条含 id、证据请求号、有效性或 `-`、原因）与未索引；索引错误行带 `file:line`。
- **ACC-22** 每组汇总：`必需 M；已记录且快照匹配 N/M；外部证据 K 项需人工核对；必需项缺证据 X`。N 为必需项中结果为 pass 且有效性为 match 的数量；索引不完整时附「（索引不完整）」。
- **ACC-23** 全任务的「未归属证据」段与「错误行」段（台账归属错误、证据块错误、正文无法读取）各输出一次。末行固定为「最终裁决由 Owner 作出」（ACC-20 的例外除外）。任何情况下都不输出 ACCEPTED。
- **ACC-24** 退出码：成功生成视图（包括 fail、blocked、unknown、不完整）为 0；参数错误或编组、任务寻址失败为非零。
- **ACC-25** 只读：不写台账与任务目录，不执行索引中的 check，不投递，不改 index。同一任务目录重复运行结果一致。

## 声明与要求谱系 `[impl]`

本节只定义 `requirementGaps`（#137）的判定；它不改变普通 `nakama accept` 的输出与退出码。严格判定（`--strict`）见 ACC-37。

- **ACC-26** 声明块（围栏标记 `nakama-declaration`）每行为 JSON 对象，`kind`、`handoff`、`id`、`reason` 必填，`reason` 与依据类字段按去空白后判空。`kind` 取 `self_review|waiver|external|ruling|change`：`self_review` 的 `result` 为 `pass|fail` 且须带可解码的 `snapshot`；`waiver` 的 `result` 为 `pass` 且须带快照；`external` 的 `result` 为 `pass` 且须带 `evidence`；`ruling` 只记录；`change` 须带 `auth` 与 `target`（交接内联时可省略，缺省为所在交接）。解析失败或字段不合法为声明错误，计入 `declaration_malformed` 缺口；所在消息已被取消、替代或失效时不计（声明本就不生效）。
- **ACC-27** 两种来源通道：（a）声明消息，同任务台账中已送达（`SENT`）、`From` 为 Owner、`To` 为 Worker、无 `handoff`、无 `reply`、无 `status` 的消息；（b）合格交接（ACC-8）正文内联，仅接受 `change`。其余位置的声明块忽略，并记为「声明位置无效」错误行（不计缺口，普通输出不显示）。声明消息不计入 open，不产生 WAITING。
- **ACC-28** 每条声明在 view 中标记 `valid`、`history` 或 `invalid`（附原因），只有 `valid` 参与判定：
  - 例外：`change` 的 `handoff` 可以是另一组的交接，条件是 `target` 按 ACC-31 接手了该组，且来源不晚于被接手的交接 Q。声明发给 `target` 的收件人；
  - 收件人必须是有合格交接的 Worker 组；`handoff` 必须是该组的合格交接，且不是控制消息；
  - 声明消息、`handoff`、`target`、`evidence` 均须存活（`cancels`/`replaces`/`invalidates` 不命中，正文引用的 req 亦查 dead）；
  - 例外：`change` 的 `handoff` 自身可以已被 `cancels`/`replaces`/`invalidates` 命中，因为失效的交接仍是要求来源（ACC-31），否则换版后的变更无从获准。只豁免该交接自身：它的 `execution_request`、`resumes` 或 `responds_to` 指向的请求失效时仍为 `invalid`。`target` 不豁免：`target` 被取代后，须另发声明绑定新的 `target`；
  - `external` 的 `evidence` 须是已送达回报，且其生效行早于声明；
  - 非 `change` 的声明，若 `handoff` 不在当前真实执行谱系（不是该组最后一个带块的真实执行交接的生效来源），标记 `history`，原因「旧索引」，不报错、不生效；
  - `change` 绑定早期来源，不受当前谱系限制。
  `self_review`、`waiver`、`external`、`ruling` 的有效性只做分类；证据有效性判定属于 #138。
- **ACC-29** 真实执行交接是 ACC-8 合格交接中不带 `execution_request` 与 `resumes` 字段的消息。每条真实执行交接逐一检查：正文不可读 → `body_unreadable`；无块且未被补录 → `handoff_without_block`；块内无有效项且未被补录 → `empty_block`；索引有错误行 → `index_incomplete`。有块但既无有效项也无错误行的交接，在严格判定中视同无块：可被补录，不作索引来源，不参与要求谱系（不能抹掉已有要求），也不触发接手；它仍算作有索引块，不另报 `no_index`。普通 `accept` 不变。
- **ACC-30** 补录：同组、之后生效、带块的真实执行交接，头字段 `backfills=<req>[,<req>…]` 可补录同组更早的无块真实执行交接。补录目标须是无块（含 ACC-29 视同无块）、可读的执行交接，补录方须至少有一个有效项，且目标满足其一：同组更早；或属于另一组 A，而补录方按 ACC-31 接手了 A，目标生效不晚于被接手的交接 Q。不满足的目标记 `backfill_invalid`，但以下两种情况不报（它本来就不起作用，真正无块的交接仍报 `handoff_without_block`）：该交接之后同组已有可读且至少一个有效项的真实执行交接；或该目标已被别处有效补录。接手补录时，补录方所在组的 `replaces` 须覆盖 Q（A 当时的最后一个真实执行交接）。各组的补录先全部汇总，再报告缺口。`send` 在发送时按同一规则预检（ACC-5 附注 e）。补录只解除 `handoff_without_block`，不追认旧回报的 pass（ACC-10 仍成立）。
- **ACC-31** 要求谱系只跟踪必需项，按 id 逐项比较 P（当前要求）与 H（本交接的同 id 项）。以下为**变更**：H 中该项缺失或非必需；`via` 不同；`scope.repo` 或 `scope.base` 不同；路径集合未覆盖 P 的路径；新增或改变 `waiver` 档别；`reviewer` 由 `advisor` 改为 `owner`（任何编组）。变更须有绑定 `(handoff=P 的来源交接, id, target=H)` 的 `valid` 的 `change` 声明；一条获准的声明批准该项在 H 上的**整套新要求**，包括 `reviewer` 的改变。每条声明只对其绑定的那一次变更生效。
  - 获准：要求更新为 H 的要求（被删除则移出谱系）；
  - 未获准：要求保留 P，并把该项记为**待决**，记录首次未获准的交接；之后仍不同于原要求的交接，待决继续保留，不重复报告；
  - 未获准版本新增的要求也要保留：H 中该项必需，且 `via`、`scope.repo` 与 P 相同时，当前要求更新为合并项 J，来源仍是 P 的来源。J 的路径为两者并集（任一为 `"*"` 则为 `"*"`）；任一方 `reviewer=advisor` 则为 `advisor`；`waiver` 两者相同才保留；`scope.base` 不同时沿用 P 的 base，其余照样合并。H 缺失、非必需，或 `via`、`scope.repo` 不同时只保留 P。之后的恢复、获准与接手比较都用 J，一条绑定 `(P 的来源, id, target)` 的声明批准 target 上的整套新要求。因此恢复须不弱于 J：只回到 P 而缺少新增部分时待决仍在，去掉新增部分须有声明。ACC-32 记入的要求同样参与合并；
  - 本组比较未获准时，此前“只差接手组接受”的记录作废，缺口代码与请求号不变；
  - 之后某交接恢复为与原要求同等或更强（该项须为必需），移除待决，并把要求更新为该交接的要求；
  - 所有真实执行交接处理完后，输出仍在待决中的项，每项按首次进入待决的原因报告 `undeclared_change` 或 `reviewer_owner_unauthorized`（ACC-32），`Req` 为首次未获准的交接；之后的变更不转换 code。
  - **接手**：所有组的真实执行交接按生效顺序统一处理。对 B 组的可读带块真实执行交接 h，若 B 在 h 生效时或之前有可读带块的真实执行交接 N，其 `replaces` 含另一组 A 的真实执行交接 Q，Q 早于 N 生效，且 Q 是 h 生效前 A 的最后一个真实执行交接，则 h 接手 A。h 先按上述规则比较本组，再对 A 的每个必需要求 P 比较：h 仍要求该项（同 id 项必需）时，该项须已被 B 的谱系接受，且不弱于 P 或有绑定 `(P 的来源, id, h)` 的 `valid` `change` 声明（有声明时 h 中 `reviewer=owner` 的同 id 项不再要求自绑定声明）；h 不再要求该项时，须有该声明。满足则 P 离开 A；声明只批准变更，不代替接受；否则 P 留在 A 并待决（首次待决记 `undeclared_change`，`Req` 为 h）。要求只能以这两种方式离开原组。离开的项按当时 A 的索引来源交接与 id 记录；严格判定把它视为非必需，普通报告不变。
  - 只取消而没有接手、或索引来源已失效时，要求保留并继续报缺口。换了 `scope.repo` 路径或 `base` 的改派也是变更，须在新交接内联 `change`（`handoff` 为原交接）。
  - 补救提示须给出当前要绑定的来源与目标：`handoff` 为要求来源，`target` 为该组当前的索引来源（最后一个带块的真实执行交接）。该绑定按 ACC-28 会判为无效时，不得提示它：`target` 已失效而来源可绑定时，提示发带完整索引的新交接恢复、或在该新交接内联声明；来源不可绑定时只提示恢复。
  - 再发一次也不改变结果的声明同样不得提示：来源即 `target`（ACC-32 首次 `owner` 的自绑定除外），或该 `(来源, id, target)` 已在获准声明中；这时只提示发新交接。接手组自己的同 id 要求与本组要求的 `via`、`scope.repo` 或 `scope.base` 不同时，没有交接能同时满足两边，只提示向接手组发声明。
  - 恢复提示须写明照抄来源交接仍不够的条件：当前要求 `reviewer=advisor` 时写明；来源交接带 `waiver` 而当前要求不带时写明不带 `waiver`。
  - 要求含后续交接新增的部分时，恢复提示须点名这些交接；当前交接已不弱于来源交接的要求、只差新增部分时，说明须指出是哪些交接新增的要求被去掉。
  - 接手组已停用时不得提示向它发消息或等它处理待决：原组在册时按本组自己的分支提示；原组也已停用时提示由在册的其他 Worker 接手，`replaces` 与须重写的声明取两组并集。
  - 组的 Worker 已停用、而提示本要给它发消息时，改为提示由在册的其他 Worker 接手：`replaces` 列该组最后一个真实执行交接和仍未结的执行交接；`target` 在这些交接上的 valid `change` 声明会随之失效，须在新交接内联重写（原 `handoff`、`id`，省略 `target`）；声明来源属于另一组、且该组仍可被接手时，其最后一个执行交接一并列入。要求类缺口另写明来源交接与上述照抄仍不够的条件。发给在册接手组的提示不变。
  - 逐条照提示处理，要求类缺口须在有限步内全部消除。
  不同项的待决互相独立。
- **ACC-32** `reviewer=owner` 的首次出现：必需 review 项首次以 `owner` 出现（没有既有要求），且编组曾有 Advisor（在册，或已停用实例中有 advisor）时，须有绑定 `(handoff=X, id, target=X)` 的 `valid` 的 `change` 声明，X 为该交接。否则该项视为要求 `reviewer=advisor`（来源 X，其余字段同 X）而 X 弱化了它，按 ACC-31 记为待决，code 为 `reviewer_owner_unauthorized`：之后恢复为同等或更强（如改回 `advisor`）即消除；删除或改为非必需不消除，须有绑定 `(handoff=X, id, target=当前版)` 的声明；之后仍为 `owner` 且只带自绑定 `(Y, id, Y)` 不消除，因为来源仍是 X；改回 `advisor` 但换了基线或缩小范围仍待决。连续几版未声明的 `owner` 只报一条。编组从未有 Advisor 时首次 `owner` 合法。已有 `advisor` 要求改为 `owner` 不属于首次出现，适用 ACC-31 的变更规则。移除 Advisor 不自动改变任何要求。
- **ACC-33** 合并审查一致性：取各组的真实执行的索引来源（ACC-29 的最后一个带块的真实执行交接，不受控制消息影响）。同一 `scope.repo` 下，若两个及以上 Worker 组含必需 review 项，则须共享至少一个必需 review id，该 id 在各组的 `repo`、`base`、`paths` 完全一致，且 `paths` 为 `"*"` 或覆盖这些组在该 repo 下全部索引项路径的并集；否则 `merged_review_scope`（`Group` 为 repo）。按 ACC-31 已移出某组的项在本条及 ACC-37 中视为非必需。
- **ACC-34** 无索引：存在真实执行交接，但所有组的真实执行来源都没有索引块，记 `no_index`。台账存在但读取失败记 `ledger_unreadable`；台账不存在视为空任务，不记缺口。
- **ACC-35** 控制消息（带 `execution_request` 或 `resumes`）携带索引块记 `control_block`（fail-closed）。普通 ACC-9 输出不变；严格判定（`no_index`、谱系、`merged_review_scope`）只使用真实执行交接的来源，控制块不能抹掉这些缺口。
- **ACC-36** 缺口代码（稳定英文标识）：`ledger_unreadable`、`no_index`、`control_block`、`handoff_without_block`、`empty_block`、`index_incomplete`、`body_unreadable`、`backfill_invalid`、`undeclared_change`、`reviewer_owner_unauthorized`、`merged_review_scope`、`declaration_malformed`。缺口是只读判定结果，不构成 ACCEPTED，也不替代 Owner 的裁决。

## 严格判定 `--strict` `[impl]`

- **ACC-37** `nakama accept --team <id> --task <task_id> --strict` 只读，ACC-24 不变：先输出完整普通报告（末行不变），再输出严格段。严格段以 `严格检查：满足` 或 `严格检查：未满足（N 项）` 开头，随后逐条 `[<code>] <组> <req> <id>：<说明>；补救：<建议>`，并输出信息行（如 `Owner 自审（非独立审查）`）。满足退出 0，有缺口退出非 0；任何情况不输出 ACCEPTED。判定规则：
  1. 全部 `requirementGaps`（ACC-26..36）；
  2. 存在无法核对的记录（`v.errs` 非空）→ `record_errors`（fail-closed）；
  3. ACC-19 判定期间代码变化或读取失败 → `moved_during_check`，快照相关项不放行；读取失败时说明与补救写读取失败（不写成代码变化），缺口代码与退出码不变；
  4. 台账可读且无缺口、无真实执行交接 → 严格通过，信息行注明「无执行交接」；台账不可读或只有坏行时不输出通过断言；
  5. 对每个 Worker 组当前真实执行交接（execCur）中的必需项：`waiver` 项需 valid 的 `waiver` 声明且快照匹配，否则 `waiver_unconfirmed`；local 与 Advisor 审查项以有效性为 match 的候选判定，任一非 pass 结论 → `effective_failure`（与到达顺序无关，较晚的 pass 不覆盖），否则需至少一条 match 的 pass，否则 `no_valid_pass`；审查项的 pass 还须来自 `reviews` 覆盖全部相关执行请求的审查，不能拼接局部 pass，否则 `merged_review_partial`；Owner 审查项先完整执行 Advisor 判定：得到 `effective_failure` 直接透传（带失败 req），不再尝试自审；否则，编组当前在册有 Advisor 时 → `owner_self_review_with_advisor`；仅有已停用 Advisor（或从未有）时，可用 valid 且快照匹配的 `self_review`（fail → `effective_failure`，pass 计入信息行）；ci/browser/manual 项须当前候选为 external 有效 pass 且有绑定其回报 req 的 valid `external` 声明，否则 `external_unconfirmed` 或 `no_valid_pass`，所有 external 候选中的非 pass 结论 → `effective_failure`；
  6. 当前谱系中的执行交接，以及引用其 `reviews` 的 Owner→Advisor 审查请求，`replyState` 为 WAITING/PAUSED/BLOCKED → `request_open`；已被替代、取消或失效（cancels/replaces/invalidates）的请求不计；
  7. 已答复（REPLIED）、未失效的审查请求，若其答复没有为所引用组真实执行中的任一必需 review 项归属候选 → `review_no_valid_answer`。“归属”只看候选是否来自该请求的答复，不看快照是否放行（快照放行由规则 5 的 advisorCheck 负责）；可选项与已失效旧候选不计；
  8. 每个缺口附补救建议。建议须照做有效（`send` 收得下、该缺口随之消除），不得引导到真实失败被抹掉或必需要求无声消失，命令与字段不加反引号。按情形：
     - `effective_failure` 按失败证据来源给出并点名请求号。Worker 回报且其请求已结：对同一请求重新回报并带 `replaces=<全部失败回报>`，写明原回报整份失效、须重报其中全部项，并点名经 `resumes` 指向这些失败回报的恢复后回报（它们一并失效，其中的项也须全部重报；`replaces` 仍只写失败回报）；或发带完整索引的新交接。其请求未结（WAITING/PAUSED/BLOCKED）：只提示先恢复并结清，或发新交接，不得提 `replaces=<失败回报>`（会让请求停住，之后的失败也可能不计）。Advisor 回报：新审查请求带 `replaces=<原审查请求>`，`reviews` 列全原请求仍现行的执行请求与本项相关的执行请求，并写明原审查答复整份失效、其中全部 review 项都要重新给结论。`self_review`：重发声明并带 `replaces=<原声明消息>`，同一消息的其他声明一并重发。
     - `review_no_valid_answer`：原 Advisor 在册时先提示对该请求补答，再提新审查请求带 `replaces=<该请求>`；已停用时只提后者。审查请求的 `request_open` 在收件 Advisor 已停用时同样提示 `replaces`。需要派审查而编组没有在册 Advisor 时，先提示加入一位，不建议改成 `owner`。`reviewer=owner`、Worker 在册且编组没有在册 Advisor 时，`no_valid_pass` 提示由 Owner 发 `self_review` 声明。
     - 已停用的 Worker：按 ACC-31 提示接手；有未补录的无块交接时带 `backfills`。只需 Advisor 即可补的缺口保持原提示。停用组的 `backfill_invalid`，目标仍是无块执行交接时靠新交接补录，否则属永久类。
     - 永久类（旧台账写坏的历史记录：`control_block`、`index_incomplete`、只有错误行的 `empty_block`、坏行造成的 `record_errors`）：如实说明无法用新消息消除，由 Owner 核对并记录，不提示删除任务目录。`body_unreadable` 只能恢复原正文文件。
     - `declaration_malformed`：普通声明消息改正后重发全部声明并带 `replaces=<该消息>`。原收件人已停用时：该组没有执行交接就发给其他在册 Worker；有执行交接则按接手提示，`replaces` 并入该消息，其中 valid 的 `change` 在新交接内联重写，其余 valid 声明在接手后按新交接重新声明；写在交接内联里时发带完整索引的新交接并带 `replaces=<该交接>`，原来内联的有效声明一并重写。
  9. 缺口本应由某条声明消除、但该声明没有起作用时（`external_unconfirmed`、`waiver_unconfirmed`、`reviewer=owner` 项的 `no_valid_pass` 与 `owner_self_review_with_advisor`、`undeclared_change`、`reviewer_owner_unauthorized`），说明后附最后一条此类声明的请求号与原因（无效、旧索引、快照不匹配、绑定的不是当前候选回报）。
  10. 发生接手时输出信息行，列出移出的组、项与接手的交接。
  严格判定只读，不改台账与任务目录，不执行 check，不投递。未跟踪且被忽略的文件不在指纹内；内容一致时 HEAD 变化不单独判失效（沿用 ACC-19 不比较 head）；把取证时未跟踪的新文件原样提交，按 ACC-2a 仍算一致。
  即时 `report` 与历史小结（ACC-38 第 7 条）另给 `strict.snapshot_gaps_only`，与缺口判定无关，不放宽通过条件。仅当全部成立才为 `true`，任何一条不能证明即为 `false`：缺口非空且代码只含 `no_valid_pass`、`moved_during_check`；ACC-19 的累计原因只有读取失败、没有身份不同；各 Worker 组 strictSource 的每个必需项（local、Advisor 审查、`reviewer=owner` 审查、waiver、ci/browser/manual）都有最新候选且为 `pass`、`check` 非空（waiver 与 `self_review` 声明不能代替候选），并且每个非 pass 候选都须首轮已核对仓库、base、paths 且判定为代码已变；没有发给该组、针对该项、状态为 valid 的 `result=fail` 的 `self_review` 声明（不看快照是否匹配与先后，被替代、失效、旧索引的不算）；有非 pass 候选时，它与最新 pass 的快照都须能解码，且快照身份不同（只比 base、规范化 paths、patch、untracked，不比仓库路径与 head）；两份的 `untracked` 路径集合不同、patch 也不同、且共有路径内容都相同时，可能只是文件转成了已跟踪，不算证明不同。有缺口的项只能是 local 项或 `reviewer=advisor` 且无 waiver 的 review 项，且这两类项至少一个；这两类项的最新 pass 还须首轮判定为 match，或只因代码已变（仓库、base、paths 已核对相符），或因目标目录读取失败（此时证据 `repo` 与 `scope.repo` 字面全等、paths 相符、证据 base 是完整 SHA 且 `scope.base` 是它的前缀、至少 7 位），review 项的 `reviews` 覆盖全部相关执行请求。

## 清理复用严格判定 `[impl]`

- **ACC-38** `nakama clean` 删除任务目录前，对每个选中任务重新执行 ACC-37 的严格判定（`evalAccept(..., true).strictGaps`），不复用先前结果，也不跨任务复用。
  1. 判定前记录台账字节的 sha256（缺失记为 `missing`）。两种模式都在删除前再比一次台账（普通模式先经成员空闲复核，再比较；`--force` 跳过空闲复核），变化则保留，报「检查期间台账变化」。末次比较到删除之间仍可能有写入，此为非原子限制。
  2. 有缺口且无 `--force`：逐条输出缺口，保留该任务，退出非零，继续下一任务。
  3. 有缺口且 `--force`：先逐条 WARN 输出缺口，再删除；输出注明「强制删除不代表验收通过」。`--force` 同时跳过已有的成员空闲检查。
  4. 无 `--force` 时删除前再调用一次成员空闲检查，不使用编组级缓存结果。
  5. 旧任务例外（只豁免无索引）：台账可读、无错误行，缺口代码全部属于 `no_index`、`handoff_without_block`，所有真实执行交接都无索引块，且编组规则快照可读且不含 `--strict`（旧编组：无快照且 `rules_sha256` 为空，或 `owner` 规则不含 `--strict`）时，仅输出 WARN 并按原行为清理。快照损坏、台账坏行、新编组漏索引一律保留。
  6. 编组锁失败、状态读取失败或成员忙碌时，逐任务输出「未清理」，不把 `t == nil` 当作允许删除。
  7. 删除前向状态根的 `history.jsonl` 追加一行历史小结。顺序固定为：判定 → 生成小结 → 成员空闲复核 → 末次台账比较 → 单次追加并落盘 → 删除。小结用本次判定结果（豁免前的真实缺口），不重跑判定；有缺口时同时记同一次判定的 `strict.snapshot_gaps_only`（`true`、`false` 都写，判定规则同 ACC-37），无缺口时不写。小结另带可省略的 `time_breakdown`（台账时段内各类秒数与成员键，不含正文、标题与路径）；算不出时省略，不影响清理，`schema` 不变。`report --history --repo` 只列当前目录所在仓库的记录，取不到仓库标识时结果为空。`report --history` 把未豁免且 `strict.satisfied` 为 `true` 的行按有无送达过的执行交接归为 `passed` 或 `no_handoff`，与是否带 `--force` 无关（旧行按 `satisfied` 判，不按缺口数；唯一的执行交接没有送达时记 `no_delivered_handoff: true`）。其余用 `--force` 清理、有执行交接、未豁免且该值为 `true` 的任务归为 `passed_then_changed`（最近证据都通过，但与清理时的代码对不上或目录已不在）；该类不保证这些证据针对同一份代码，也不代表之后的改动已审查，JSON 汇总另给 `passed_then_changed` 计数，`passed` 不含它，“总金额 ÷ 通过数”的除数是两者之和；没有该字段的旧行仍归 `forced`，不推断、不改写。小结另记归属标记 `ownership`：本任务里发出或收到过消息的成员键；有别的任务时段重叠时，没有整段归本任务的成员实际计入的 `[起,止)` 时间段；没读到用量的成员无论是否重叠都记空列表（什么都没计入）；无法拆分的任务名与历史是否读不出。之后计算重叠任务的用量时先扣除这些时间段，小结与任务目录同时存在时以小结为准；`report --history` 只在一对重叠行有一方没有该标记、把对方列为无法拆分或清理时历史读不出（含有坏行）时标记重复，该标记不进输出。读别的任务台账或历史出错不使清理失败。生成或写入失败：保留该任务目录、报错并继续下一个；`--force` 时告警后照删。台账缺失、为空或只剩空白时不写小结；其中消息正文还在的（台账丢失）没有 `--force` 时保留目录、写明原因与 `--force` 出路、继续下一个并退出非零，带 `--force` 时告警后删除；没有任何消息正文的空任务照常删除。目录删除成功后，若状态根的 `rejections.jsonl` 已存在且是普通文件，追加一行清理标记（见 `profiles/herdr.md`）；写失败只告警，不改变退出码。
  8. 结果逐任务输出（已删除 / 已强制删除 / 保留 / 未清理）；任何保留或失败退出非零。收集阶段的编组状态读取失败、任务目录读取失败（非不存在）计入失败：即使其余任务成功或零行，也不得以「没有可清理的任务目录」退出 0；显式 `--task` 指定的任务不存在，报「任务目录不存在」并退出非零（包括唯一任务已删后再次点名）。目录不真实或删除失败时逐项输出「未清理 <编组>/<任务>：<原因>」。
  9. `down` 不改删除行为，仍只尝试删除空目录。

  清理检查不替代授权：程序不拦截聊天或外部 Git 命令，不授予提交、推送、部署或删除权限。

## 用量汇总 `[impl]`

- **ACC-39** `nakama usage` 只读：不写状态、台账、任务目录与成员记录，除缓存的单价外不取任何数据，输出与错误不含消息正文。每个编组当前任务的交接次数、token、费用 MUST 与同一任务的即时 `report` 一致（同一时段、归属与计价）。
  - 用量读取范围与台账时段分开：任务有未结请求时延到快照时刻（从未送达的 NOT_SENT 不算未结）；已送达未结的收件人延到快照时刻，其他成员只到台账末行之后最早开始的任务起点（取全部台账与历史小结，没有则到快照时刻）；已结清任务的台账时段含该时刻时，这段延长 MUST 让给台账时段覆盖它的任务；进行中的任务之间 MUST 按最近一次收发判定。本任务或重叠任务台账有坏行时 MUST NOT 延长，并标下限。带未结请求清理的任务，清理前开始的任务 MUST NOT 接收其收件人之后的用量（该成员在别处又有收发的除外）。时段、对话窗口、轮次划分与严格判定 MUST NOT 因此改变；清理写入的历史小结 MUST 只含台账时段。
  - 没有任务的编组给从建组起的累计并标明口径；已清理任务以历史小结为准，会话记录里被小结认领的时段 MUST 剔除；会话号取自台账、当前身份与状态根的 `member-sessions.jsonl`，小结记了用量而找不到会话、或小结时段内读不到任何记录的成员 MUST 标下限；例外：加回的小结彼此重叠、可能重复计算时，该成员与编组合计 MUST NOT 标下限，原因记 `summary_overlap`，同时缺会话记录的另记 `missing_records`。
  - agy 会话库 MUST 经 `sqlite3` 只读打开、在一个读事务内取数；锁忙、超时、截断或非零退出 MUST 丢弃整批。
  - 读不到的数值 MUST 为 `null` 而不是 0；部分读到、有未计价模型或不支持的引擎时 MUST 标为下限并给稳定原因码。
  - 对话次数只计真人发给编组成员的消息，时段从同编组上一任务台账末行之后（没有则从建组）起；按记录的结构字段与消息开头排除工具结果、子代理、客户端注入、Nakama 投递与控制提示，MUST NOT 按正文中出现的词排除。
  - 今天合计取本地零点起全部编组（含已解散）成员会话，先按文件去重、再按消息 id 合并，MUST NOT 由各任务小计相加。

## 不做的事

状态视图摘要、适用阶段字段、日志解析、`--request` 过滤、导出快照 patch 的开关，以及恢复控制链（`resume_req`）的核验。证据归属只看请求方向与版本，不重放状态机。

fixture：`conformance/v1/common/acceptance.json` 固定块解析（合法与非法的索引行、证据行）、via 与结果判定的反例，以及经实际归属与选取路径运行的场景（错 req 同 id、via 不符、替代导致的 stale），由 `conformance_test.go` 的 `TestConformanceAcceptance` 与 `TestConformanceAcceptanceScenarios` 驱动。
