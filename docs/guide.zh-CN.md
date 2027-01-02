# Nakama 使用指南

[English](guide.md) | 简体中文

安装和第一次建组见 [README](../README.zh-CN.md)，全部命令和细则见[参考文档](reference.zh-CN.md)。

- 日常操作：[中途增减成员](#中途增减成员) · [重启后恢复](#重启后恢复) · [任务记录](#任务记录)
- 按运行环境：[在 Herdr 中运行](#在-herdr-中运行) · [在 Rex 中运行](#在-rex-中运行) · [在 Orca 中运行（预览）](#在-orca-中运行预览) · [在 iPhone 上操作](rex-ios.zh-CN.md)
- 设置与升级：[配置](#配置) · [公司模型网关](#让部分成员使用公司的模型网关可选) · [升级](#升级) · [从 herdr-nakama 迁移](#从-herdr-nakama-迁移)

## 中途增减成员

在编组内任一 pane 按 `prefix+u`（Rex 里运行 *Nakama: manage this team*），管理菜单就在浮窗里打开。在[编组面板](#编组面板)里按 `m` 是同一个菜单。同一角色有多名成员时，移除或替换前需要输入成员编号，例如 `W2`。

| 按键 | 作用 |
|---|---|
| `n` / `a` | 添加 Worker / Advisor |
| `r` / `x` | 移除 Worker / Advisor |
| `w` / `v` | 替换 Worker / Advisor（换引擎，或换掉没有进展的成员） |
| `c` | 清理任务记录 |
| `b` | 重启后重绑编组（仅在需要时显示） |
| `d` | 解散编组：状态归档，pane 保留 |

**替换 Worker 前，先确认原来的 Worker 已经停止写入**，避免新旧成员同时改同一处代码。移除或替换成员后，原来的 pane 会保留，你可以自行关闭。

新成员只会在当前标签页打开。等新成员启动后，再按一次 `prefix+i` 初始化，其他成员也会收到更新后的名单。编组至少保留 1 个 Worker，Worker 和 Advisor 各最多 4 个。Owner 不能替换。

## 重开关掉的角色

先看 `nakama attention`：它列出关掉的 pane 和其他需要你处理的事项，并给出要运行的命令。

关掉了某个角色的 pane，之后还想接着问它：在建组的那台机器上运行 `nakama reopen <编组 id>` 查看每个成员的状态，再用 `--member <成员键>`（或 `--all`）重开。在册成员回到编组，可以继续收发消息；已停用成员和已解散的编组只打开历史对话。整组 pane 都关了时，在项目目录新开一个 pane 再运行。细节见[参考文档](reference.zh-CN.md#重开已关闭的角色)。

## 重启后恢复

电脑或 Herdr 重启后，pane 的终端标识会变。要继续用原来的编组，在任一成员的 pane 里按 `prefix+u`，在管理菜单里选 `b`。核对预检列出的变化，确认后 Nakama 会按预检结果重新绑定，保留各成员原来的对话。

也可以用命令行。先运行第一条命令，再按预检提示补全第二条命令的确认参数。

```sh
nakama rebind --team <id> --preflight      # 只读预检，列出新旧差异
nakama rebind --team <id> --confirm-anchor <新锚点 terminal>
```

如果某个 Worker 或 Advisor 的 pane 已关闭，或里面已经换了会话，预检会停止并提示你加上 `--retire <成员键>`。确认不再恢复该成员后，加上这个参数重新绑定。Nakama 会停用该成员，保留它的 pane，并重新绑定其他成员。之后可以用 `add` 补人。

其他无法恢复的情况和部分成员恢复失败时的处理方式，见[参考文档](reference.zh-CN.md)。

## 在 Herdr 中运行

插件安装和快捷键配置见 [README 的“在 Herdr 中使用”](../README.zh-CN.md#在-herdr-中使用)。日常操作：

- `prefix+u`：当前 pane 没有编组时建组，在编组的 pane 里打开管理菜单。
- `prefix+i`：初始化当前锚点的编组。
- `prefix+m`：打开[编组面板](#编组面板)。
- `herdr plugin action invoke status --plugin forsakesoul.nakama` 查看编组状态；`herdr plugin log list --plugin forsakesoul.nakama` 查看各动作的输出。

## 在 Rex 中运行

[Rex](https://www.superlogical.com/rex) 支持全部五种引擎。建组、初始化、收发消息、增减成员、自动压缩和重启后恢复都可以在 Rex 里完成。

### 配置命令面板

安装、快捷键和配置文件见 [README 的“在 Rex 中使用”](../README.zh-CN.md#在-rex-中使用)。Rex 没有插件管理器，Nakama 不会自动启动 Rex server。

`rex/nakama.lua` 由 `~/.config/rex/init.lua` 引入后，命令面板里有 *Nakama: manage this team (create, add, replace, remove)*（`nakama_pick`）、*Nakama: open the team panel*（`nakama_panel`）、*up*、*init*、*status* 和 *rebind*。这些操作都以当前 block 为锚点：`nakama_panel` 切到常驻[编组面板](#编组面板)（没开才新建），其余操作在它的工作目录打开浮动终端；`nakama_pick` 在浮窗里显示当前编组的管理菜单，block 不属于任何编组时进入建组。

绑定快捷键的写法例如 `rex.bind("shift+cmd+u", "nakama_pick")`、`rex.bind("shift+cmd+i", "nakama_init")` 和 `rex.bind("shift+cmd+j", "nakama_panel")`。

也可以在 Rex 终端里进入项目目录，执行 `nakama up …`。每个成员会在单独的分屏里启动，标签为 O1、A1、W1 等。等各 Agent 向 Rex 上报状态后，再执行 `nakama init --team <id>`。

**自动压缩**需要 [long-task](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) 的 `contract` 在 `hosts` 中列出 `rex`。旧版不支持 Rex 时，在 Owner 或 Advisor 自己的 block 里运行 `status`，它那一行会显示 `auto_compact=disabled(long_task_no_host)`。Nakama 启动 Codex 时会加上 `--no-daemon`，方便定位会话。

### 编组面板

在任意终端运行不带参数的 `nakama`，在 Herdr 里按 `prefix+m`（`panel` 动作），或在 Rex 里运行 *Nakama: open the team panel*。

面板只开一个，一直留着：Rex 上在名为 Nakama 的 session 里，Herdr 上在名为 Nakama 的工作区里。已经开着时，这三种入口都切过去，不会再开一个。不在 Rex 或 Herdr 里运行（包括 Orca）时，面板就开在当前终端。启动结果不明或读不到宿主时，面板只说明情况，不再建第二个。

面板不依赖其他应用，列出本机所有编组（包括 Herdr 和 Orca 的），分为“需要你、做完了、停住、进行中、空闲、已收起、已关闭”；状态读不到的归在“未知”。“需要你”只放等你审批的编组（读屏确认过的选择或授权对话框，认不出对话框的引擎写“可能在等你授权”）；其他问题留在原来的分组，那一行写明怎么处理。

第一行是结论：几组等你、做完了、工作中、停住、状态读不到、空闲、已关闭各几组，数量为零的不写。点其中一类只看这一类，再点一次或按 `Esc` 取消；筛选和搜索同时生效。某一组刚做完时，这一行换成“几号做完了！”。右边是今天（本机零点起）全部编组的 token 和费用，放不下时先去掉。`≥` 表示没读全，实际更多；`—` 表示读不到。

每行依次是编号、状态色块、项目、任务、当前任务的用时和估算费用。需要你、停住、进行中的编组占两行，第二行写谁在做什么、多久了、要不要你到它的窗口处理；两行是同一项，方向键和点击都按一项走。其余状态一行。窗口窄时先去掉费用，再去掉用时。

终端有 150 列及以上时分两栏：左边列表，右边是选中编组的详情（先写要不要你管，再是成员、轮次、合计、旧的未结）；更窄时详情在列表下方。画面最宽用到 200 列。详情第一句只在记录读全、没有成员受阻时写“现在不用你管”；否则写明谁受阻、谁的状态读不到，或记录没读全。收起的成员不算。列表里也写受阻的成员（认不出它在等什么，所以不归“需要你”）：空闲组用它换掉时间，进行中的组写在第二行开头；屏幕已回到输入框的不写。

列表下方是光标所在编组的详情，移过去就有，不用按键展开：

- 合计：轮次、用时、你发的条数、成员之间送达的条数（“组内”）、token、费用。
- 每一轮：内容、执行者、用时、“你”和“组内”的条数（一根两段的条，不支持颜色时两段用不同字符）、token、费用；进行中的轮次带 `●`。最多列最近 4 项，更早的合成一行，按 `t` 看全部。归不到某一轮的单独一行。
- 成员：引擎、状态、在做什么、多久、你发给它几条、费用（窗口太窄时逐项省掉）。120 列时列在右侧；更窄时按 `→` 换成成员。手机宽度下“你”和“组内”写成 `4/0`。
- 没有任务的编组显示建组以来的轮次、你发的条数、token、费用和成员，没有“组内”和每轮表格。
- 窗口较矮时详情收成一行合计，列表优先；按 `t` 仍能看全部。

进行中的用时随时间走，任务没有未结请求时停住。

状态色块两栏用同一套颜色和图标；旁边有海面和小景，进行中和停住的编组各一条船。面板有焦点时图标和海面每拍换一帧，失焦、停表或 `NO_COLOR` 下固定不动。在配置文件里可以改：

```json
{ "panel": { "icons": "voyage", "motion": "on" } }
```

`icons` 取 `voyage`（默认，航海）、`animals`（动物）或 `none`（只写字，不画海面）；`motion` 取 `on`（默认）或 `off`。写了别的值时用默认值并提示一次。改完重开面板生效。

“关闭”的时间取编组状态和任务记录最后一次变化的时间。已关闭的编组默认只列最近 3 个，其余收成一行，选中后按回车或 `→` 展开，`←` 收回；搜索时查全部。

面板自己更新，不用按键。Rex 上成员状态变化几秒内出现；Herdr 上为了省电不是实时的，一般几十秒内出现。切回面板时几秒内就是新的。右上角写“刚刚更新”“30 秒前更新”这类时间、“上次结果”（刚打开、还没读到新状态）或“断开，N 秒前的状态”。光标跟着选中的编组和成员，刷新不移动它；确认框、改名、搜索和菜单打开时画面不变，关掉后再更新。选中的编组消失、光标换行后的 0.7 秒内，回车和 `s`、`r`、`a`、`n` 不起作用，免得按到刚换上来的行。

列表先按上次结果画出，实时状态随后补上。还没有编组时，按 `m` 建组。

| 按键 | 作用 |
| --- | --- |
| ↑↓ | 移动 |
| 回车 | 跳到在等你的成员，没有则跳到 Owner；要处理的窗口在另一个编组时不跳转，只写明是哪个编组的哪个窗口 |
| → ← | `→` 进到详情里的成员并显示编组 ID 与验收项数量，`←` 退回；进到成员后 ↑↓ 在成员间移动，回车、`s`、`r` 只作用于选中的成员 |
| `t` | 详情占满画面看全部轮次（会退出成员），↑↓ 滚动，再按一次回到列表 |
| `s` / `r` | 收起 / 恢复收起的成员，或重绑重启后的编组（仅 Rex） |
| `n` | 给 Owner 所在的 Rex 窗口或 Herdr 标签页改名 |
| `Esc` | 逐级取消：搜索、筛选、全部轮次、成员、提示；没有可取消的时按一下出现提示，1.5 秒内再按一下退出（按住不放不退出） |
| `a` | 归档编组（先确认，等同 `nakama down`） |
| `/` | 按项目名、任务标题、编组短编号或编组 id 搜索 |
| `m` | 最近一次进面板时所在 pane 的建组或管理菜单；那个 pane 已关闭或换了目录时拒绝 |
| `b` | 上报问题：先显示全文，输入 `y` 才打开浏览器（同 `nakama bug`） |
| `?` / `q` | 帮助 / 退出（`Ctrl-C` 也退出） |

底部两行只列当前选中行能用的键；窗口窄于 45 列时只留一行“回车 n ? q”。

**单击。** 带下划线的和底色块能点：点项目名等于选中它再按回车；点成员编号是选中这个成员并前往；点这一行别的地方只选中；点底部按键、右上角搜索和选中行末尾的“回车 打开”等于按那个键；滚轮等于 ↑↓。归档仍要按 `y`。确认框、改名和选设备时鼠标不起作用，搜索时只有行能点。面板刚打开、刚切回来或刚得到焦点的半秒里点击不算数。按下和松开要落在同一处，中间画面换了就不执行。不支持拖动和悬停；在面板里选中文字，多数终端要按住 `Shift` 拖。无颜色时底色块显示为方括号。

**会变的数值。** 进行中的编组和轮次、工作中的成员和顶部今天合计用亮色，轮次和成员状态前有绿点（编组状态是色块）；刚变的数值绿底闪约 1 秒（照常走表的用时不闪）；已结束的是灰色。

回车时，目标成员若已收起，只恢复它再跳转，其他成员等有消息时自动恢复。身份对不上、状态读不到或有未确认的操作时，面板只说明原因和下一条命令。详情里的成员状态会写明“重启后待接回”“进程已退出，可续接”或“身份未核实”。

**Rex 重启后直接在面板里重绑。** 目标成员待接回时按回车，面板列出将接回的成员和锚点终端的变化，输入 `y` 并回车后执行，成功后跳转。只有别的成员待接回时，回车照常跳转；这时按 `r` 重绑。编组里有收起的成员时，`r` 仍是唤醒。需要你自己判断的情况只给原因和单组命令。

顶部出现“重启后有 N 组等待接回”时按 `R`：列出可接回和需要单独处理的编组，确认一次后逐组接回，结尾写出没接回的原因和下一步。

**整组关掉后接回。** 成员的 pane 全部关闭时，回车先列出要接回的成员，按 `y` 才执行。锚点 pane 还是原来那个时沿用它；锚点也关掉了，Rex 编组会在原目录新建一个 session，Herdr 编组的提示见下。

单键 `y` 的确认框刚画出来的 0.7 秒内不接受 `y`；重绑的确认要输入 `y` 加回车。

**Herdr 编组**的记录里没有它开在哪个 Herdr 会话，面板只能看到当前会话：

- 跳转按成员的 agent 名和身份核对，一致才切换。结果不确定时只说明情况，不重试。Herdr 的焦点由整个会话共享，**连到同一会话的所有客户端会一起切过去**。
- 锚点和成员都查不到时，列表显示“当前会话中找不到”，不说它已关闭。回车先提示：若它在别的会话，请到那边打开。确认它确实已关闭、按 `y` 之后，面板才在当前会话新建工作区接回；成员的原会话还在运行时拒绝。
- 接回没成功时，新建的工作区只有在仍是空 shell 时才会自动关掉，否则保留并提示。

Orca 编组照样列出，回车时给出终端和手工切换命令。

**改名**（`n`）改的是 Owner 当前所在的 Rex 窗口或 Herdr 标签页，不动 agent 名字。输入框里预填现名，回车确认，`Esc` 取消；名字为空或没改不写入。打开输入框和确认时各核对一次 Owner 和标签页，期间有变化就取消。Rex 的名字最长 128 个字符。

**跳转后面板留着**，再按快捷键回来，光标、所在成员和搜索都还在。在面板里再按一次打开面板的快捷键，回到这台设备刚才离开的那个 pane；那个 pane 已关闭或没有记录时留在面板并说明原因。

**多台电脑。** 在哪台设备上操作，就只切哪台：回车切正在操作面板的那台，快捷键切按下它的那台，不用选。认不出是哪台且连着多个应用时列出来问一次，只对这次有效。要在某台电脑上从面板跳转，那台要在 Rex 的 设置 → 通用 里打开 Remote Control（只需一次）；只用快捷键进出面板不需要。同一个 session 的当前窗口和焦点由 Rex 共享：另一台电脑若正好停在同一个 session，也会看到窗口变化；其他 session 不受影响。

### Rex 重启后怎么恢复

Rex 会保留 block 和标签，但每个 block 里只剩下 shell。此时 `nakama status` 会显示 `binding=resumable`。

也可以直接在[编组面板](#编组面板)里选中编组按回车或 `r`。

1. 在编组的任一 block 里打开命令面板，选择 `Nakama: rebind`，也可以运行 *Nakama: manage this team*，再选 `b`。
2. 只读预检会列出可以按已保存的会话标识恢复的成员。输入 `y` 恢复会话并重新绑定编组，输入 `n` 退出，不做改动。

用命令行恢复时，先执行 `nakama rebind --team <id> --preflight`，再按提示给 `nakama rebind --team <id>` 加上确认参数。锚点是 shell 时，需要 `--confirm-anchor`。如果锚点原来运行的是 Agent，需要你手动恢复这个 Agent。

一次接回多个编组：运行 `nakama rebind --all`，先看清单再回答 `y`。需要额外确认的编组不会处理，清单里给出原因和单组命令。Codex 和 agy 默认不会随 Rex 自动启动；开启方法与影响见[参考文档](reference.zh-CN.md#rex-重启后)。

接回后，重启前在后台排队等着送的消息会自动继续送；已经送到但还没回报的请求会列出来，由你决定是否催一下。升级到 0.2.37 之前就在排队的消息不会自动续，需要人工 `--resend`。条件见[参考文档](reference.zh-CN.md#收件人忙或消息没送达)。

Nakama 会按引擎调用 `claude --resume`、`codex resume`、`pi --session`、`agy --conversation` 或 `qodercli --resume`，让成员继续原来的会话。

**session 名。** 如果开着 Rex 的 session 命名，成员可能改掉你起的名字；建组时会提示关闭命令 `rex skill setup --session-naming=false`。细节见[参考文档](reference.zh-CN.md#在-rex-上运行)。

**数据位置。** 编组状态放在状态目录下的 `runtimes/rex/`，任务记录放在 `.nakama-rex/<team id>/`，与 Herdr、Orca 编组隔离。如果多个运行环境里有同名编组，把 `NAKAMA_RUNTIME` 设为 `herdr`、`orca` 或 `rex`，指定要操作的编组。在 Rex 终端里启动 Herdr 时，Nakama 默认使用 Herdr。

在 iPhone 上建组或继续操作已有编组，见 [Rex 手机端使用指南](rex-ios.zh-CN.md)。更多设置见[在 Rex 上运行](reference.zh-CN.md#在-rex-上运行)。

## 在 Orca 中运行（预览）

Orca 预览版只支持 Codex 和 Claude Code。建组和初始化都用命令行完成。

https://github.com/user-attachments/assets/f6404f73-84cd-421e-a3b9-58ffbfe51fd3

Orca 接入演示 · 55 秒，普通话旁白，中文字幕

1. 按 [README 的“在 Orca 中使用”](../README.zh-CN.md#在-orca-中使用预览)安装。
2. 在 Orca 终端里进入项目目录，把 `nakama up --owner <cc/模型> --worker <codex/模型:effort>` 中的引擎和模型换成你能用的值再执行。部分账号无法使用 Orca 默认的 Codex 模型，所以必须指定 Codex 模型。
3. 等成员出现在 Orca 里，再运行 `nakama init --team <id>`。

Orca 暂不支持自动压缩，`status` 会显示 `auto_compact=disabled(orca_unsupported)`。需要中断成员时请手动操作。Orca 也不支持 `rebind`，重启后要先运行 `nakama down`，再重新建组。

**数据位置。** 编组状态放在状态目录下的 `runtimes/orca/`，任务记录放在项目里的 `.nakama-orca/<team id>/`，两者都与 Herdr 编组隔离，同名的 Herdr 编组和 Orca 编组不会互相覆盖。

**同时使用 Herdr 与 Orca。** 在 Orca 终端里又启动了 Herdr，或 Herdr 与 Orca 各有一个同名编组时，用 `NAKAMA_RUNTIME=herdr` 或 `NAKAMA_RUNTIME=orca` 指定宿主。

哪些情况下无法建组，见[在 Orca 上运行（首版）](reference.zh-CN.md#在-orca-上运行首版)。

## 任务记录

Herdr 编组把交接包、回报和审查结论保存在项目的 `.nakama/<编组ID>/` 目录里，默认不纳入 Git。Rex 和 Orca 分别使用 `.nakama-rex/<team id>/` 和 `.nakama-orca/<team id>/`。

**查看消息。** 成员用 `nakama send` 互发消息。Nakama 会给消息编号，把正文保存在任务目录里，并在台账里记录是否送达。运行 `nakama status` 可以看到哪些请求还没收到答复、哪些消息没送达。

**验收。** 交付前，Owner 必须运行并通过 `nakama accept --team <id> --task <task_id> --strict`。这条命令会对照交接包里的验收清单，逐项核对成员提交的证据。证据只对取证时的代码有效。如果相关代码后来又改了，或缺少必要的审查，命令会列出还缺什么、怎么补。

**清理。** 任务完成后，记录会保留。你明确同意后，Owner 才会清理。你也可以在管理菜单里按 `c`，或自行运行 `nakama clean`。

删除前，`clean` 会重新核对验收清单，保留有缺口的任务。旧编组中符合清理条件的无索引任务是例外，Nakama 会先警告再删除。其他有缺口的任务必须加 `--force` 才能删除，强制删除不代表验收通过。详见[任务目录与清理](reference.zh-CN.md#任务目录与清理)。

想知道一个任务返工了几轮、时间和 token 花在哪里，运行 `nakama report --team <id> --task <task_id>`。它只读台账与本机会话记录；Owner 交付时会附上这份小结。过程中 Owner 替你做过看得见的或不能反悔的选择时，还会在交付回复里另列“替你做的决定”（不在 report 的输出里）。金额是按公开单价折算的估算，不是账单。加 `--findings` 列出本任务没通过的结果、受阻、后续交接、反复被拒的发送和有效的裁决；`nakama report --history` 查看 `clean` 为之前任务存下的小结。各项含义见[参考文档](reference.zh-CN.md#任务小结)。

## 配置

Herdr 会通过 `$HERDR_PLUGIN_CONFIG_DIR` 指定配置目录。未设置时，Nakama 使用 `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`。

如果安装时还没生成配置，可以把 [config.example.json](../config.example.json) 复制到配置目录，命名为 `config.local.json`。在这里填写角色默认值、模型别名、provider 和路径。没有 `config.local.json` 时，Nakama 会读取同目录下已有的 `config.json`。

- **选择引擎。** 建组时可以直接填 `cc/haiku`，也可以用 `engine_map` 里的别名。完整语法是 `<launcher>/<model>[:effort]`。示例配置里的 `claude` 会按角色选择模型。如果用 Pi，先填好 `default_profile.pi_provider`。各引擎的写法见[引擎配置](reference.zh-CN.md#选择引擎)。
- **提供项目背景。** 在 `projects` 里为仓库设置编组名前缀和项目背景文件。初始化时，成员会收到项目背景。首次建组时，Nakama 会提示你用 `nakama project init` 生成上下文、登记关联仓库。要解除两个仓库的关联，运行 `nakama project unlink`。详见[项目上下文与跨仓关联](reference.zh-CN.md#项目上下文与跨仓关联)。
- 要让两个关联仓库的 Owner 互相同步接口和进度，在组外终端运行 `nakama project grant`。详见[授权关联仓库跨组同步](reference.zh-CN.md#授权关联仓库跨组同步)。
- **固定组合。** `nakama up --preset solo|review|team` 按内置模板建组，也可以在 `default_profile.presets` 里自定义。见[用命名模板建组](reference.zh-CN.md#用命名模板建组)。
- **知道何时需要你。** 不装定时检查时，只有消息因成员在等你答复对话框而送不进去时才弹系统通知，Rex 编组里你正看着那个成员时不弹（macOS，[判断条件](reference.zh-CN.md#系统通知)）；BLOCKED 回报和补投放弃在面板与 `attention` 里看；`nakama attention` 汇总所有编组的待处理事项。可选的 `nakama watch install` 会定时检查（macOS，默认不装）。见[脚本读取与待处理事项](reference.zh-CN.md#脚本读取与待处理事项)。
- **自动初始化。** 默认关闭，方便你先核对各 pane 的模型和权限。设置 `default_profile.auto_init: true` 后，建组、添加或替换成员都会自动初始化。执行 `up` 时只要带上 `--handoff`，这一次就会自动初始化。
- **压缩上下文。** Owner 和 Advisor 能否用 long-task 自行压缩，要在该成员自己的 pane 里运行 `nakama status`，看它那一行的 `auto_compact`。Worker 行没有这个字段。
  - `enabled`：到达阈值后，该成员会在安全停点自行压缩，不再另外请你授权。
  - `disabled(<原因>)`：该成员只报告已到阈值和原因，并提示你手动执行 `/compact`。
  - `disabled(other_terminal)`：你是在别的终端里查看的，不能据此判断，请到该成员的 pane 里再看。
  - 引擎自带的自动压缩与这个字段无关。启动时设好阈值的 Claude Code、Codex 和 agy，会在 Worker 到达阈值后压缩，Owner 和 Advisor 则只在错过上述整理时，才按更高的阈值兜底。窗口未知或折算后不足 6 万 token 时，Codex 不会设置这个阈值，所以不能保证触发。
- **切换语言。** 界面和提示词默认跟随系统语言。要指定中文或英文，请在启动 Herdr 的环境里设置 `NAKAMA_LANG=zh` 或 `NAKAMA_LANG=en`。用 Rex 时请写在 `~/.zshenv` 或 `~/.zprofile`：Rex 用登录 shell 启动命令，不读 `~/.zshrc`。写进 shell 启动文件时必须用 `export NAKAMA_LANG=zh`；只赋值不会传给子进程。

项目上下文与跨仓编组 · 49 秒，中文配音与字幕

https://github.com/user-attachments/assets/17e57c2f-5797-4bd9-993b-0c3ef1a781c2

### 让部分成员使用公司的模型网关（可选）

平时直接用 Claude Code 的话，建组时照常选模型就行。如果你平时要先加载一份环境变量文件才能连上公司网关，可以让 Nakama 在启动指定成员时帮你加载。

假设你只想让 Worker 走公司网关。在 `config.local.json` 的 `default_profile` 里修改下面两项，保留已有的其他配置。`cc_env_file` 请填本机可信环境文件的绝对路径。Nakama 不会把 `~` 展开为用户主目录。把 `<model>` 换成网关提供的模型名。

```json
{
  "default_profile": {
    "cc_env_file": "/Users/yourname/.config/claude/work.env",
    "engine_map": {
      "gw": "ccenv/<model>"
    }
  }
}
```

建组时，Worker 填 `gw`，Owner 和 Advisor 仍选原来的模型。`gw` 是示例配置里的别名，`ccenv` 表示先加载环境文件，再启动 Claude Code。密钥留在本机环境文件里。

如果不同成员要用不同的网关，见[配置多套 Claude Code 环境](reference.zh-CN.md#配置多套-claude-code-环境)。

## 升级

运行 `herdr plugin action invoke version --plugin forsakesoul.nakama` 查看当前版本和最新版本。如果还在用 0.0.44 或更早版本，先看[从 herdr-nakama 迁移](#从-herdr-nakama-迁移)。

在 Herdr 中执行 `update` 操作，或在插件目录运行 `bin/nakama update`。具体怎么更新，取决于当初的安装方式。

| 安装方式 | 更新过程 |
| --- | --- |
| 从 GitHub 安装 | Nakama 调用 `herdr plugin update` 更新插件。 |
| 关联发布包 | Nakama 下载新包，按 `SHA256SUMS` 校验后原地替换。也可以重新执行[发布包安装命令](../README.zh-CN.md#不装-go用发布包)。 |
| 关联本地源码 | Nakama 只提示更新，不改源码。每次 `git pull` 后都要重新编译。在此之前，每次运行 `nakama` 都会在标准错误输出中提示程序版本落后于源码。 |

升级后执行 `herdr server reload-config`。在 0.x 阶段，不兼容的改动会提升次版本号，例如 `0.0.x → 0.1.0`。如果升级或版本提示里出现了发布说明链接，请先读完再继续使用已有编组。

用 0.0.16 创建的编组保存了共享协议和三个角色的模板，升级后会沿用原规则。更早的编组如果提示协议有变化，请从建组时使用的可信版本恢复规则。以中文编组为例，运行 `nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/zh`，再让受影响的成员在各自的 pane 里重读 `rules`。

## 从 herdr-nakama 迁移

仓库已迁到 [forsakesoul/nakama](https://github.com/forsakesoul/nakama)。原仓库和项目主页都会自动跳转。插件 ID `forsakesoul.nakama`、`nakama` 命令、`NAKAMA_*` 环境变量、配置、状态目录、任务目录、编组 ID 和快捷键都没变。正在运行的编组可以继续用，无需迁移或回滚。

**0.0.44 及更早版本需要手动升级一次。** 这些版本的 `nakama update` 和 `version --check` 无法跟随仓库改名后的跳转。

- 从 GitHub 安装的，执行 `herdr plugin update forsakesoul.nakama`。
- 用发布包安装的，重新执行[下载命令](../README.zh-CN.md#不装-go用发布包)，或运行 `NAKAMA_RELEASE_BASE_URL=https://github.com/forsakesoul/nakama nakama update --yes`。
- 用本地源码的，可以先执行 `git remote set-url origin https://github.com/forsakesoul/nakama.git` 更新仓库地址，再执行 `git pull` 并重新编译。

**从 0.1.0 起不再提供日语。** 日语环境下，命令行和提示词默认使用英文。可以用 `NAKAMA_LANG=zh` 或 `NAKAMA_LANG=en` 指定语言。

已有规则快照的编组继续沿用原规则。如果编组是在支持快照之前用日语提示词创建的，需要运行 `nakama restore-rules --team <id> --from <v0.0.44 发布包中的 prompts/ja>` 恢复规则，或重新建组。
