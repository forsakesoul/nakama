# Nakama 参考文档

[English](reference.md) | 简体中文

首次建组先看 [README](../README.zh-CN.md)，日常操作看[使用指南](guide.zh-CN.md)。已经在用 Nakama，可以按手头的问题查。

| 你想做什么 | 从这里开始 |
| --- | --- |
| 选模型或切换网关 | [选择引擎](#选择引擎) · [多套 Claude Code 环境](#配置多套-claude-code-环境) · [压缩阈值](#调整上下文压缩阈值) |
| 给团队交代任务 | [项目背景和关联仓库](#项目上下文与跨仓关联) · [命令与交接](#用法) · [增减成员](#中途增减与替换角色) |
| 排查成员没有回复的原因 | [成员间消息](#成员间消息) · [处理结果不明的投递](#处理结果不明的投递) · [状态与安全](#状态与安全) |
| 检查交付结果 | [代码快照](#代码快照) · [验收视图](#验收视图) · [清理任务记录](#任务目录与清理) · [解散编组](#解散编组) |
| 重启后继续工作 | [Herdr](#电脑或-herdr-重启后恢复编组) · [Rex](#在-rex-上运行) · [Orca 的限制](#在-orca-上运行首版) |

## 引擎选择界面与 `up`

1. 在项目所在的 pane 按 `prefix+u`（Rex 里运行 `nakama_pick`），在浮窗里进入建组。依次选 Owner 引擎、Worker 引擎和人数、Advisor 引擎和人数。填 `none` 就跳过 Advisor。回车接受默认值，也可以输入 `engine_map` 别名或完整的 `<launcher>/<model>[:effort]`。
2. 核对摘要后确认建组。确认前按 `Ctrl-C` 可以取消，不会改动任何 pane。
3. 等各成员启动，再按 `prefix+i` 初始化。用 `herdr plugin action invoke status --plugin forsakesoul.nakama` 查看状态，或用 `herdr plugin log list --plugin forsakesoul.nakama` 查看日志。

**如何给已有成员换模型？** 成员启动后不能直接改引擎。要给 Worker 或 Advisor 换模型，请在[管理菜单](#中途增减与替换角色)里替换该成员。Owner 不能替换，要换模型需要新建编组。

**为什么打开了管理菜单？** 在已有编组的锚点或成员 pane 里，从面板按 `m` 会打开该组的管理菜单。选择界面只负责新建，不能恢复未建完的编组。确认时如果已有编组或半组占用了该 pane，Nakama 会停止建组。建组过程中收到中断信号时，Nakama 会先保存正在执行的操作结果，再以非零状态退出。

**什么时候会提示解散遗留编组？** Herdr 可能把已关闭工作区的 pane ID 分配给新 pane。Nakama 先核对当前 pane 的终端标识，确认它与旧记录不同。如果当前 pane 对应旧组的成员，还必须确认它是没有 Agent 运行的空闲 shell。锚点上有 Agent 不影响判断。

旧组记录里的其他 pane 也要逐个核对。每个 pane 都要符合下面三种情况中的一种。

- pane 已关闭。
- 选择界面的浮层复用了这个 pane ID，且终端标识已变。
- 终端标识已变，当前是没有 Agent 运行的空闲 shell，且工作目录与旧锚点的目录不同。

成员只是切换了目录，不会触发解散提示。重启后，只要原成员的 pane 还在，也不会被判为遗留编组。任何一项无法核实，Nakama 都会保留管理菜单。只有你确认解散后，Nakama 才会归档旧编组，进入新建流程。

**什么时候用 `up`？** 要按 `default_profile` 批量建组、从命令行指定 `--owner`、`--worker`、`--advisor` 或继续未建完的编组时，用 `up`。在 shell 里运行 `herdr plugin action invoke up/init/pick` 不会传入调用者的 pane，Herdr 会使用界面上当前聚焦的 pane。建议用快捷键，或先确认焦点在目标 pane。

## 依赖

- macOS
- Go 工具链（构建二进制用，go.mod 声明 1.24）、`git`
- 不引入 Ruby / YAML / jq（共享协议与角色提示词为 `prompts/<lang>/*.md`）

## 目录

```
herdr-plugin.toml       manifest（actions: up / init / status / rebind / version / update / pick；pane: picker；add / drop / swap / clean 经管理菜单或命令行使用）
cmd/nakama/      实现（package main：config / engine / state / lock / identity / prompts / team …）
bin/nakama       构建产物（不入库，见下）
prompts/{en,zh}/      各语言的 protocol.md + owner.md / worker.md / advisor.md
config.example.json     配置示例（不含任何个人 provider / 凭据）
cmd/nakama/*_test.go  go test（测试二进制自身充当假 herdr，记录 argv 为 JSON 行）
tests/fixtures/         真实 Herdr 0.9.3 输出（脱敏）
```

## 构建、安装 / 链接（本仓库不自带安装动作）

清单的 `[[build]]` 只在 `herdr plugin install` 时执行；`herdr plugin link` 只注册、**不构建**（Herdr 0.9.3 `plugin.rs`）。本地 link 前须先手动运行同一条构建命令：

```sh
go build -trimpath -o bin/nakama ./cmd/nakama
herdr plugin link /path/to/nakama
herdr plugin action list --plugin forsakesoul.nakama
```

`up` / `init` 需要 pane 上下文（`contexts = ["pane"]`），`status` 为全局只读。

维护者：发版时在 PR 中修改 `herdr-plugin.toml` 的 `version`。PR 合并到 `main` 后，`.github/workflows/release.yml` 会自动创建 `v<version>` 的 release 并上传安装包，无需手动打 tag。

## 配置

Herdr 通过 `$HERDR_PLUGIN_CONFIG_DIR` 指定配置目录。没有设置时，Nakama 使用 `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`。

首次配置时，把 [config.example.json](../config.example.json) 复制到这个目录，命名为 `config.local.json`。已有配置可以直接编辑。如果没有 `config.local.json`，Nakama 会读取同目录的 `config.json`。

- **语言**：CLI 输出与 agent 提示词按 `NAKAMA_LANG=en|zh` 选择，未设置时依次看 `LC_ALL` / `LC_MESSAGES` / `LANG`（`zh*`），否则为英文。该变量由插件进程读取，需设置在启动 Herdr 的环境里。Rex 下请写在 `~/.zshenv` 或 `~/.zprofile`：Rex 用登录 shell 启动命令，不读 `~/.zshrc`。写进 shell 启动文件时必须用 `export NAKAMA_LANG=zh`；只赋值不会传给子进程。新组保存 `up` 时所选语言的模板。还没有快照的旧组仍需使用原语言。
- 参数优先级：CLI > `default_profile` > 内置中立默认（缺配置则报错，不内置个人 provider）。
- **`panel`**：[编组面板](#编组面板)的图标与动画。`panel.icons` 为 `voyage`（默认）、`animals` 或 `none`，`panel.motion` 为 `on`（默认）或 `off`；认不出的值用默认值并提示一次，打开面板时读一次。
- **`notify`**：`default_profile.notify`（布尔值，默认 `true`）控制[系统通知](#系统通知)。
- **`presets`**：见[用命名模板建组](#用命名模板建组)。
- **`auto_init`**：`default_profile.auto_init: true` 时，`up`（新建编组）与 `add` / `swap` 在启动成功后先释放自己的锁，再接着执行 `init`。默认关闭：分两步是为了让你在任何 prompt 发出前先核对各 pane 的模型和权限。用 `up` 恢复的半组不会自动初始化。

### 选择引擎

建组时可以输入 `<launcher>/<model>[:effort]`，也可以填 `default_profile.engine_map` 里的别名。先看一下本地配置，示例里的 `cc` 已经指定了模型和推理强度。`cc`、`ccenv` 引擎在成员 pane 里运行名为 `cc` 的命令，需要你先把它指到 Claude Code（例如 `alias cc=claude`），否则运行的是系统的 C 编译器。`up`、`pick`、`add`、`swap` 在创建任何东西之前，用你的交互 `$SHELL`（zsh、bash、fish；宿主给 pane 配了别的 shell 时查不到那一个）查 `cc` 指向什么（不执行它），登录和非登录两种 shell 都是系统编译器或没有这个命令时才停下；只启动 `ccenv` 成员时只提示，因为 env 文件可能改过 `PATH`。别名、函数、包装脚本和其他路径放行。查询失败、超过 5 秒或是别的 shell 时只提示一次，照常继续。查询时没有终端，只在有终端时才定义的别名看不到。确认成员窗口里 `cc` 能启动 Claude Code 时，在终端里设 `NAKAMA_CC_CHECK=off` 跳过检查。`rebind`、`wake`、`reopen` 不做这项检查。

| 使用场景 | 怎么填 |
| --- | --- |
| 沿用本机 Claude Code 的默认设置 | 没有定义同名别名时填 `cc`。填 `cc/<model>` 只指定模型，推理强度由 Claude 决定，也可以显式指定。 |
| 按角色选模型 | 参考[Claude 日常编组](#claude-日常编组)，给各角色填同一个别名 `claude`。 |
| 使用 Codex 或 Pi | 省略推理强度时默认用 `medium`。Pi 还需要在本机设置 `default_profile.pi_provider`，缺少时 `up` 会在分屏前停止。请勿提交个人配置。 |
| 启动 Claude Code 前需要加载环境变量 | 只给对应的成员选用[单独的环境](#配置多套-claude-code-环境)。 |

**使用 Google Antigravity CLI。** 运行 `agy models` 查看模型 ID，按需要的档位填写 `agy/<model>`。必须指定模型。Nakama 不传 `--effort`，也不接受 `agy/<model>:<effort>` 或 `agy/<model>[1M]`。

和 `cc`、`pi` 一样，Nakama 用 `pane run` 启动 agy，方便给 Worker 设置环境变量，初始化时再改名并绑定。启动参数包含 `--dangerously-skip-permissions`，状态栏会显示 `auto`。首次进入新目录时，Herdr 会显示 `blocked`。请在对应 pane 里检查信任提示，Nakama 会在启动时限内等待你确认。

### 配置多套 Claude Code 环境

如果所有成员都沿用本机的 Claude Code 配置，跳过这一节。只接一个网关时，照[使用指南的示例](guide.zh-CN.md#让部分成员使用公司的模型网关可选)填写 `default_profile.cc_env_file`，把 `gw` 对应的 `ccenv/<model>` 换成实际模型即可。

如果 Worker 和 Advisor 要连不同的网关，可以为两份环境文件分别取名。把下面的字段合并到本机的 `config.local.json`，保留已有的其他设置。路径和 `<model>` 都要换成实际值。

```json
{
  "default_profile": {
    "cc_env_files": {
      "work": "/Users/yourname/.config/claude/work.env",
      "lab": "/Users/yourname/.config/claude/lab.env"
    },
    "engine_map": {
      "office": "ccenv.work/<model>",
      "test": "ccenv.lab/<model>"
    }
  }
}
```

建组时给 Worker 填 `office`，给 Advisor 填 `test`。`ccenv.work/<model>` 中的 `work` 对应 `default_profile.cc_env_files.work`，`lab` 同理。两种写法都必须指定模型，不能追加 `:effort`。

**只加载你信任的文件。** Nakama 在对应的 pane 里用 `source` 执行文件，再运行 `cc --model <model>`。环境文件可以执行 shell 命令。文件路径会出现在启动命令里，请勿在路径里放密钥。Nakama 不会把文件内容拼进命令、状态、提示词或日志。

- 建组前，`up` 只检查配置是否存在、路径是否指向可读的普通文件（`-f` 和 `-r`），不读取内容或打印值。缺少对应配置或路径指向目录时，创建 pane 前就会报错。
- 加载文件失败时（包括 `return` 非零），启动命令保留非零退出状态，不会继续启动 `cc`。

### 项目上下文与跨仓关联

在开始任务的仓库里执行下面的命令。只登记当前仓库就用 `nakama project init .`，还要关联旁边的 `portal` 仓库就用下面的写法。普通终端需要先指定 Herdr 的配置目录。如果 `PATH` 里没有 `nakama`，可以用首次提示中的绝对路径。

```sh
export HERDR_PLUGIN_CONFIG_DIR="$(herdr plugin config-dir forsakesoul.nakama)"
nakama project init . ../portal
```

如果 `context_file` 用了相对路径，Nakama 会从所在 Git 工作树的根目录查找。项目不在 Git 里时，从建组目录查找。尚未登记项目的编组仍会在 `init` 和 `rules` 时校验源文件和协议摘要。

命令输出各仓可编辑的 `projects/<标识>/context.md` 的绝对路径和双向关联表 `projects/relations.json`。标识来自本地 Git 公共目录，同一仓库的 worktree 共享约束，独立克隆分别登记。再次登记保留人工补充的正文和已有关系，并更新所传仓库的工作树路径。既有的 `projects.<仓名>.context_file` 也会加载。

新建的 `context.md` 含「长期约定」「已否决方案」两个空节，供确认后的跨任务约定与已否决方案使用；已有文件不会被改写。确认后的条目由用户，或另获写权限的执行者，在编组外编辑该绝对路径应用；新建编组生效。

首次在尚未登记的 Git 仓库建组时，选择界面和 `up` 会显示生成命令，可以先退出登记，也可直接建组。默认只加载入口仓。跨仓任务在选择界面确认列出的关联仓，或用 `nakama up --related` 加载直接关联的仓库。入口仓使用当前 worktree，关联仓使用登记的 worktree。

在角色 pane 运行 `nakama rules --team <id>` 可核对工作树、规则来源和正文。已登记的项目在建组时将选定的上下文写入状态目录 `project-contexts/` 下的组专属文件（0600），随编组记录保留。修改或删除全局上下文、重新登记仓库，只影响之后新建的组。各目标工作树内另外引用的 `AGENTS.md` 仍按项目规则读取。

已有 `projects` 配置的仓库可一次执行 `nakama project init . ../portal` 登记关联，原有 `context_file` 会一并加载。要解除这两个仓库的关联，运行 `nakama project unlink . ../portal`。对端已经删除时可用登记时显示的工作树路径。该命令只移除这一对仓库的双向关联，保留各自手写的上下文和其他关联。

`--related` 只在新建编组时选择范围；已有组继续使用原快照。索引损坏时，单仓模式会提示原因并读取本仓已有的上下文，跨仓模式会拒绝加载有问题的关系。若整个 `relations.json` 已无法解析，先将损坏文件移到其他路径保留，再从备份恢复或按需要重新登记。关联仓库不授予写入、提交、推送或部署权限。

### 给从非 Git 目录启动的编组补绑仓库

编组归属哪个仓库，看它的启动目录。启动目录不在 Git 仓库里、实际却在某个仓库里干活的编组，可以补绑一棵工作树。成员、会话、任务台账和证据都不动。

```sh
nakama project bind --team <ID> --worktree <路径>
```

- 由你本人在不属于任何编组的终端里运行，规则与 `project grant` 相同。它先列出归属变化，再问 `[y/N]`。
- 只有启动目录确认不在 Git 里的编组能绑。换成同一仓库的另一棵工作树再运行一次即可更新（原来那棵删掉后用得上）；换别的仓库会拒绝；不支持解绑。
- 绑定后，同一仓库的编组可以和它双向互发消息、不用授权，也能看到它的任务名和进度。不授予任何跨仓权限。
- 本组还有未撤销的授权时不能绑定，先 `project revoke`，避免旧授权重新生效。
- 绑定的工作树没了或核验不了时，发送、授权和 `status --repo` 都拒绝；不退回启动目录，也不作废授权。
- `rebind` 对锚点目录的要求不变；仓库的项目规则不会自动加入本组，请让 Owner 自己读它的 `AGENTS.md`。
- `report --history --repo` 看的是运行命令时所在的仓库，要在那个仓库里运行；它只列绑定后清理的任务，看全部用 `--team`。绑定的工作树已删时再清理任务，历史小结不归到该仓库，想保留就先换绑再清理。
- 仓库目录搬了位置算另一个仓库，换绑会被拒绝，只能新建编组。旧版本看不到绑定；旧版本替绑过的组发跨仓消息时，会让那份授权失效。

### 授权关联仓库跨组同步

两个关联仓库里的编组，只有在你给这一对编组授权之后，Owner 才能互发消息。登记关联、加载对方上下文都不算授权，授权也不沿关联链传递。

```sh
nakama project init . ../server          # 两个仓库须直接关联
nakama project grant --team <A> --to-team <B>
nakama project revoke --team <A> --to-team <B>
```

- 在不属于任何编组的终端里由你本人运行。成员 pane（包括 Owner）、认不出的终端、管道输入都会拒绝，没有 `--yes`。命令先显示双方仓库、编组和 Owner，再问一次 `[y/N]`；回答之前事实有变就不写，重跑即可。
- 提示无法确认当前终端时（例如某个编组文件损坏），换到 Herdr、Rex 之外的普通终端运行同一条命令。
- 两个编组须在同一运行时和状态目录，两个 Owner 都已初始化并有会话号。
- 授权只防误用：同一账号下的程序仍可直接改文件。
- 用 `rebind` 接回同一会话后授权仍有效。Owner 换了会话、编组解散、仓库解除关联（之后重新关联也一样）或撤销后永久失效。
- 授权后两边 Owner 像同仓一样用 `send --to-team`，收件方拿到的是自己收件箱里的正文副本。`nakama status --repo --peers --team <id>` 列出已授权的对端：编组、Owner、是否可用。

### 编组短编号

每个编组有一个从 1 开始的短编号，本机的 Herdr、Rex、Orca 编组共用一套。编号随编组记录固定不变，解散或清理掉的编组，号不给别的组用。`status`（含 `--repo`、`--peers`）显示“12 号”，`--json` 新增 `number` 字段。接受编组 ID 的地方都能写编号：`--team 12`、`--to-team 12`、`project grant`/`revoke`、`rebind --team 12`、`reopen 12`。编号只用来指明是哪个组，不带任何权限，跨仓仍需你先授权。台账、消息和授权文件记的仍是长编号。`send --to-team` 之后多一行回显编号和项目，同一仓库时再带对方当前任务。

编号在 `up` 建组时分配，已有的组也在这时补上：在册的组按状态最近改动的在前，解散的排后面；这个顺序只影响第一次补号。编号表是状态目录下的 `team-numbers.json`。表由 Nakama 自己写；读不出、版本不认识、不是普通文件，或格式、内容不符合校验要求（只改排版也算）时拒绝，也不会重建：用编号的命令停下，长编号照常可用。面板读取编号表，在后台给还没有号的编组补号，不挡首屏；表变了就重读，读不出或被删时不再显示旧号。面板里按 `/` 输入纯数字，编号完全相同的编组排最前并选中，原有的文字匹配照旧。编号只在本机有效；删掉这张表或用旧备份覆盖它之后，不保证号不重复使用。
- 撤销后，没答复或没送到的消息显示为 `REVOKED`：不用再答复，也不再计入未结。旧授权下发出的消息不会在新授权下投递。
- 认不出当前终端属于哪个编组时（某个编组文件读不出），`status` 不显示跨仓内容并给出提示。做过跨仓授权（含已撤销）的编组，读不出台账的任务对别的编组只显示“有任务记录读不出来”，不带任务名。
- 在 Git 工作树之外建的编组不能直接授权：先用 `project bind` [给它补绑仓库](#给从非-git-目录启动的编组补绑仓库)，也可以在工作树里 `nakama up --cwd "$PWD"` 新建编组。

### 调整上下文压缩阈值

通常可以沿用默认值。要调整时，在 `default_profile.compact_pct` 中只填要改的项。数值表示占有效上下文窗口的百分比，必须是 1–90 的整数。

| 角色 | 设置项 | 默认值 |
| --- | --- | --- |
| Owner | `owner` | 35% |
| Advisor | `advisor` | 30% |
| Codex Advisor | `advisor_codex` | 45% |
| Worker | `worker` | 40% |
| Codex Worker | `worker_codex` | 60% |
| Owner 和 Advisor 的原生自动压缩 | `fallback` | 50% |

#### 修改后什么时候生效

`status` 每次都会重读配置，`OVER` 判断随即更新，无需重新建组。对已设置原生自动压缩的 Owner 和 Advisor，`OVER` 阈值最高为启动时实际注入的 `fallback` 减 1，避免引擎先于 long-task 压缩。Worker 的原生阈值在启动时注入，只对之后启动的 Worker 生效。

#### 原生自动压缩与配置校验

Owner 和 Advisor 通常会在适合暂停时通过 long-task 整理上下文。如果一直在对话，错过了整理时机，引擎会在达到 `fallback` 时自动压缩。这个值也只对新启动的成员生效。

派单后只剩等待回报时也是整理时机，Owner 可能在这时压缩；请等它恢复后再回复。压缩在提交任何输入之前中止时，更新后的 long-task 记录 blocked 并自动释放压缩锁；其他情况锁会保留，需按 long-task 的提示人工清理。

`fallback` 必须高于 `owner`、`advisor` 和显式指定的 `advisor_codex`。如果 `compact_pct` 不是对象、含有未知键、数值超出 1–90、不是整数或阈值关系不合法，`up` 会报错，`status` 会采用默认值。

#### 升级时要检查什么

- 旧配置如果只设了 `fallback`，且值不超过 35，可以把它调到 35 以上。想沿用原来的 Owner 阈值，可以加上 `"owner": 20`，并确认其他阈值也低于 `fallback`，否则 `up` 会报错。
- Codex Advisor 不再跟随全局 `advisor`。要沿用旧值，请设置 `advisor_codex`。省略时，默认值最高取实际 `fallback` 减 1。
- 全局 `advisor_codex` 会先与全局 `fallback` 单独校验。如果只想提高某个 Codex 模型的阈值，在对应引擎条目里同时设置 `advisor` 和 `fallback`。

#### 只调整某个引擎

在 `default_profile.compact_pct_by_engine` 中按完整引擎名的前缀设置。例如，`{"codex/": {"worker": 45}, "cc/haiku": {"owner": 20, "fallback": 70}}` 会把 Codex Worker 的阈值设为 45%，并单独调整 Haiku 的 Owner 阈值和原生自动压缩比例。

- 前缀不能为空，可以写 `cc/haiku`、`codex/gpt-6-luna` 或 `agy/gemini-4-`。如果有多项匹配，只使用最长的那一项。没有填写的字段依次取 `compact_pct` 和默认值。
- 每项只接受 `owner`、`worker`、`advisor`、`fallback`，值为 1–90 的整数。Codex 条目也用 `worker` 和 `advisor`。省略 `worker` 时沿用 `compact_pct.worker_codex`，填写 `advisor` 会同时设置 `advisor_codex`。
- Owner 和 Advisor 各自按自己的引擎确定 `fallback`。合并后的值仍须高于实际的 `owner` 和 `advisor`。配置无效时，`up` 报错，`status` 忽略这项配置。

#### 指定模型窗口

在 `default_profile.model_windows` 中用模型名前缀作键，值为正整数，单位是 token。Nakama 按记录中的实际模型或配置模型取最长匹配。会话上报的窗口和引擎的 `[1M]` 后缀优先于这项设置，这项设置优先于内置表。Codex 启动时的 `model_auto_compact_token_limit` 也会随之调整。配置无效时，`up` 报错，`status` 忽略这项配置。

JSON 不支持注释。要记录选择这些值的原因，可以在 `default_profile` 中另加 `"_compact_pct_note": "…"`，放在 `compact_pct` 对象外。

#### 默认值的依据

`advisor_codex` 只用于 Codex 引擎的 Advisor，其余 Advisor 用 `advisor`。#44 实测：gpt-6.3-astra（窗口 258k）的 Advisor 在 30% 下压缩间隔中位 16 分钟。`worker_codex` 只用于 Codex 引擎的 Worker，其余 Worker 用 `worker`：Codex 压缩后基线约占窗口 15%（Claude 约 2%），同样按 40% 时 Codex Worker 每 5–8 分钟就压缩一次（#44 实测）。Owner 的缺省原为 20%，#44 实测 Claude Owner 很少在 20% 整理、多由 50% 兜底压缩，因此改为 35%。

### Claude 日常编组

参考 [Claude 模型选择指南](https://claude.dev/blog/which-claude-model-should-you-build-with/)（2026-11-09），结合本项目 Owner / Worker / Advisor 分工：Owner 与 Advisor 用 Opus / medium 负责设计裁决和审查，日常 Worker 按本项目偏好用 Haiku / medium。指南对明确范围的编码推荐 Sonnet；这里以 Haiku 为日常起点，必须保留完整验证，复杂任务在建组前评估 Sonnet / Opus。

将 `config.example.json` 中的 `default_profile.engine_map.claude` 合入上述 Herdr 插件配置后，在目标 pane 按 `prefix+u`，在浮窗里为 Owner / Worker / Advisor 分别填 `claude`，确认摘要后建组；启动核对完成再按 `prefix+i` 初始化。通过插件选择界面使用，保持配置与状态目录一致。

输入 `claude` 即可为该角色使用此预设，启动后核对实际模型与 effort。无需独立审查时在 Advisor 栏填 `none`。需要更强的执行模型时，可在 Worker 栏填 `cc/sonnet:medium` 或 `cc/opus:medium`。网关和 Pi 的模型可用性按实际 provider 核对。

失败验证、模型升级及调整授权遵循[共享协议中的 Claude 规则](../prompts/zh/protocol.md)。在册实例的引擎保持冻结；需要调整时，在安全停点交接后替换该角色实例（见「中途增减与替换角色」），或按协议在新 pane 建组。

### 压缩后恢复规则

上下文压缩后，规则原文不再留在上下文里，只剩摘要。Nakama 启动或恢复 `cc`、`ccenv` 成员时，在命令里附加 `--settings`，其中只有一个 `SessionStart`（`compact|resume`）hook。收起的 Owner 恢复时，它只输出离开时长、期间当前分支的新增提交数和规则命令；其他恢复不输出。每次压缩后它运行只读的 `nakama compact-hint --team <id>`：

- Worker 直接收到恢复内容：本次压缩时间、`worker-recovery` 章节原文和本组状态，不用自己再运行命令。加上状态超过 8,000 字节时，先缩减为发件人或收件人是该 Worker 的条目并注明；仍放不下，或状态 5 秒内没读到时，只省去状态，给出状态命令。
- Owner、Advisor，以及规则快照里没有该章节的旧编组，收到提醒：带本次压缩时间，要求重跑 `rules` 和 `status`。提醒不保证被照做。

文字语言跟随编组冻结的规则。在册成员的规则读不出时（快照损坏等），给出同样的提醒，语言跟随环境，运行 `rules` 会看到具体报错。调用方不在册、编组已解散或编组状态读不出时不输出任何内容。

- 只覆盖 Claude Code 成员。Codex、agy、Pi、Qoder 未覆盖。
- 升级前已经在运行的成员没有这个 hook，重启或 `reopen` 之后才有。
- 你的 `cc` 包装脚本或别名如果自己带了 `--settings`，两个参数只有后一个生效。请把脚本里的那些设置移到 Claude Code 的 `settings.json`。

**长规则分段。** Claude Code 会把超过约 30,000 字节的命令输出存成文件，只显示开头。`cc`、`ccenv` 成员的完整规则超过 24,000 字节时，`rules` 分段输出：不带 `--part` 是第 1 段，每段首尾各有一行提示，给出段号、全文校验码和读下一段的命令。每条命令只读一段；校验码与上一段不同说明内容变了，从第 1 段重读。`--part` 不能与 `--section`、`--initial` 同用；超出段数时整条拒绝。其他引擎仍整份输出。

### 升级与规则恢复

新组将 `protocol.md`、`owner.md`、`worker.md`、`advisor.md` 保存到状态目录的 `rule-snapshots/<team-id>.json`。初始化、`rules`、`rules --section` 和成员变更都读取本组校验过的快照。升级后的模板用于之后创建的组。

旧组遇到协议漂移时，找到建组时的可信源码或安装备份，选取含上述四个文件的原语言目录。使用与原组一致的插件状态目录执行下方命令（报错会打印实际命令前缀）。Nakama 核对原协议的完整 SHA-256，只为指定组保存快照。旧记录没有角色模板摘要，四个文件都须来自可信的原版本。已有完整快照的组还须匹配整包摘要。命令可重复执行，恢复后各成员重读原来的 `rules` 即可。

```sh
nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/zh
```

## 用法

如果没有把 `nakama` 加入 `PATH`，请把下面的 `nakama` 换成实际路径，例如发布包解压目录下的 `bin/nakama`。

```sh
nakama project init [REPO ...]
nakama project unlink REPO PEER
nakama project grant --team <A> --to-team <B>
nakama project revoke --team <A> --to-team <B>
nakama project bind --team <ID> --worktree <DIR>
nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--roles ow|oaw|…] [--preset NAME] [--handoff FILE|-] [--pane P] [--cwd C]
nakama init --team <id> [--pane P] [--cwd C]
nakama status [--team <id>] [--repo] [--json]
nakama attention [--json | --notify]
nakama watch install [--yes] | uninstall | status   # macOS：定时运行 attention --notify，默认不安装
nakama rebind --team <id> [--preflight | --discard-pending] [--confirm-session <成员键|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <成员键>]...
nakama rebind --all [--preflight] [--yes]   # 仅 Rex：Rex 重启后逐组接回
nakama add --team <id> [--role worker|advisor] [--engine E]
nakama drop --team <id> [--role worker|advisor] [--instance N]
nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]
nakama reopen <编组 id|角色名> [--member <成员键>]... [--all] [--yes]
nakama rest --team <id> [--member <成员键>]...   # 仅 Rex 上的 Claude：收起空闲成员
nakama wake --team <id> [--member <成员键>]...   # 在原 pane 恢复收起的成员
nakama accept --team <id> --task <task_id> [--strict]
nakama report --team <id> --task <task_id> [--findings] [--json]
nakama report --history [--team <id>] [--repo] [--json]
nakama usage [--json]
nakama evidence --id <id> --result pass|fail|blocked|not_run --check <说明> --env <env> [--repo <路径> --base <rev> (--paths p1,p2 | --all)] [--artifact <路径>]   # 只读：输出一行 nakama-evidence 块用的证据 JSON，并自检
nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]
nakama send --team <id> --task <task_id> --to <成员键> --title <标题> --file <正文文件> [--status DONE|BLOCKED|CONTEXT_READY] [--responds-to <req>] [--reply sync|async] [--set key=value]... [--no-deliver] [--from <成员键>]
nakama send --team <id> --resend <req> [--to <成员键>] [--from <成员键>]
nakama send --team <id> --task <task_id> --to-team <编组> --title <标题> --file <正文文件> [--reply async]
nakama send --team <id> --task <task_id> --to-team <编组> --responds-to <req> --status DONE|BLOCKED --title <标题> --file <正文文件>
nakama rules --team <id> [--from <成员键>] [--section <章节>[,<章节>] | --initial | --part N]   # 只读重读本角色规则（压缩或会话恢复后）；--section 只取所列按需章节，--part 读分段输出的第 N 段
nakama restore-rules --team <id> --from <old-prompts-language-dir>
nakama down --team <id> [--yes]
nakama resolve --team <id> --delivered | --not-delivered
nakama version [--check]
nakama update [--check] [--yes]
```

### 建组时把第一个任务交给 Owner

已经把需求写在 `task.md` 里，可以用 `nakama up --roles ow --handoff ./task.md` 创建一个 Owner 和一个 Worker。需要独立审查时，再加一个 Advisor。

- **`up --roles <字母组合>`**：恰好一个 `o`，至少一个 `w`，任意个 `a`（各不超过 4），顺序不限（`ow`、`oaw`、`oww`、`oaaw`）。不能与 `--workers` / `--advisors` 同用；含 `a` 时不能用 `--advisor none`；不含 `a` 时不能用 `--advisor <引擎>`。含 `a` 但没有可用的 Advisor 引擎时，`up` 在创建任何 pane 之前失败。同类多个实例共用一个引擎，要用不同引擎请用 `nakama add --engine`。在交互终端中，`up --roles` 会询问命令行未指定引擎的每个角色（回车取配置默认值）；stdin 不是终端（如 Agent 的 shell 工具、`--handoff -`）时不询问，沿用配置默认值，`== Team: owner=… ==` 行会显示实际采用的引擎。
- **`status` 交接行**：标记等待投递时显示 `交接：待投`；凭据存在后显示 `交接：已投`；投递结果不明（UNKNOWN）时优先显示 `交接：结果不明（UNKNOWN）` 并给出 `resolve` 提示。只看不到标记不能判定已投。
- **`down` / `clean` 不删除 `handoffs/`**（快照是私有任务正文）：不再需要时手动删除 `$HERDR_PLUGIN_STATE_DIR/handoffs/<编组>.*`。用同一 id 新建编组时会先清掉旧的交接文件。
- **`up --handoff <文件|->`**：把首个任务交给 Owner。内容在创建任何东西之前读取（最多 256 KiB，按字节原样保存）；空内容、不可读或超限都会零副作用失败。带 `--handoff` 建组时即使 `auto_init` 为 false 也会自动初始化。READY 之后，插件给 Owner 发送一条简短的 `[HANDOFF]` 消息，指向状态目录中的私有快照（`handoffs/<编组>.md`，权限 0600），并附 sha256 与字节数；正文本身不会出现在命令行或其他成员的上下文中，Worker 与 Advisor 不会收到。之后经 `nakama init --team <id>` 重试时读取的是快照，而不是原文件。Owner 忙时最多等待 90 秒，标记保留、命令非零退出，之后由 `init --team <id>` 再投。投递结果不明时记为 UNKNOWN：先到 Owner 的 pane 核对，已收到则执行 `nakama resolve --team <id> --delivered`，未收到则执行 `--not-delivered`（下次 `init` 会重新发送）。
- 对已有编组或半组的 pane，`--roles` 与 `--handoff` 零副作用拒绝；续建半组请用不带新参数的 `up`。
- **Agent 中调用**：`up` 与 `init` 连续执行可能超过前台工具的超时。请放到后台运行（Claude Code 用 Bash 的 `run_in_background`，或设置足够长的 timeout），之后看退出码与 `nakama status`。不要重跑带任务正文的 `up`；按提示执行 `init --team` 或 `resolve`。

```sh
nakama up --roles oaw --advisor cc --handoff ./task.md
printf '%s\n' '任务正文' | nakama up --roles ow --handoff -
```

### 用命名模板建组

`nakama up --preset <名称>` 按模板决定人数和引擎。内置模板只定人数，引擎取配置默认值：

| 名称 | 角色 |
| --- | --- |
| `solo` | 1 Owner + 1 Worker（`ow`） |
| `review` | 再加 1 Advisor（`oaw`） |
| `team` | 1 Owner + 2 Worker + 2 Advisor（`owwaa`） |

在 `default_profile.presets` 里自定义，同名时覆盖内置模板。`roles` 写法同 `--roles`，引擎可省略，可以用 `engine_map` 别名：

```json
"presets": { "pair": { "roles": "oaw", "advisor": "cc" } }
```

- 引擎优先级：`--owner` / `--worker` / `--advisor` > 模板 > `default_profile`。
- `--preset` 不能与 `--roles`、`--workers`、`--advisors` 同用。含 `a` 的模板不能用 `--advisor none`，不含 `a` 的模板不能用 `--advisor <引擎>`。
- 未知键、非字符串值、给模板里没有的角色写引擎、引擎无法解析，都在创建任何 pane 之前失败。模板不存在时列出可用名称。
- 已有编组或半组的 pane 拒绝 `--preset`；续建半组用不带新参数的 `up`。
- 配置了自定义模板时，选择界面先列出模板，直接回车则照旧逐项选择。

### 版本、命名和启动检查

- **`version` / `update`**：`version` 输出插件根目录 `herdr-plugin.toml` 里的 `version`，不联网；首行后面的日期是程序内嵌的提交时间（UTC），读不到时不显示；加 `--check` 才查询最新发布。`update` 先向 Herdr 查询安装方式：从 GitHub 安装的执行 `herdr plugin update`；源码检出（插件根有 `.git`）拒绝并给出应执行的命令；link 的发布包则下载本机架构的安装包，按该发布的 `SHA256SUMS` 校验（只保证完整性，不是签名），解到插件根旁边后逐项换入，不属于安装包的文件保留。非交互环境需要 `--yes`；共享协议有变化时会提示；只升级、不降级。二进制带 VCS 信息时，`version` 还会输出第二行 `binary <构建提交前 12 位>`（构建时有未提交改动会注明）；任何子命令发现该提交与源码树 `HEAD` 不一致时都在 stderr 告警（`pick` 的 overlay 内则与其余输出一起显示），给出两个短 rev、插件目录与重建命令 `go build -trimpath -o bin/nakama ./cmd/nakama`，并提醒 Agent 不要自行重建、只告知用户。不兼容变更升 minor 版本（1.0 起升 major）：`update`、`version --check` 或过期告警发现跨越这类版本（如 `0.0.x → 0.1.0`）时，会在 stderr 另给一行告警并附目标版本的发布说明链接；`update` 在请求确认或拒绝源码检出之前就给出。过期告警比对所用的二进制版本号取自其构建提交里的清单。告警不改变退出码，也不阻断任何命令。两者也都是插件 action（`version`、`update`）。
- 新组命名：`<项目短名 ≤8>_<12hex>`，未匹配时使用 `task_`；后缀由纳秒时间戳与 6 字节密码学随机数混合，经 SHA-256 取前 6 字节生成，保持外部工具可识别的固定格式。角色名 `<prefix>_design/_execute/_advisor`，全名 ≤32；已有组继续沿用原名。
- 锚点 pane/cwd 取自注入上下文（`HERDR_PLUGIN_CONTEXT_JSON` / `HERDR_PANE_ID`），并用 `herdr pane get/current` 只读核对；**不以插件根 `$PWD` 当项目目录**，无法确定则拒绝。
- 所有 Herdr 调用走 `HERDR_BIN_PATH`（缺省 `herdr`），argv 逐参数，不 eval、不拼 shell。
- `split` 一律显式 `--pane/--cwd/--no-focus`。
- split 出新 pane 后（`up`、`add`、`swap`），用 `pane rename` 把它的标签设为成员键（O1、A1…、W1…）。标签只作显示：Nakama 不读它，也与投递所用的 agent 名字无关。只在 split 时设一次，之后手动改的标签会保留。设置失败只给警告，编组照常进行。
- 角色启动后若停在授权/信任对话框，`up` 会等待你在该 pane 完成授权；每个角色的一次取证只有一个等待上限 `NAKAMA_START_WAIT_SECONDS`（缺省 600 秒），等待期间不发送任何输入。
- `init` 的锚点可以是任一编组角色 pane：焦点在角色 pane 时按 pane 找所属编组，并先核验调用者仍是该组的对应角色实例（只读，任何 prompt/rename 前拒绝）；同时命中多个编组时报错，须用 `--team` 指定。`up` 仍只按锚点 pane 判断已有编组；`pick` 在锚点或角色 pane 上都会进入该编组的管理菜单。 已有成员 pane 不能作为新组的锚点。

## 编组面板

交互终端（stdin、stdout 都是 TTY）里不带参数运行 `nakama` 打开面板；任一不是 TTY 时照旧打印用法。仅 macOS。按键见[指南](guide.zh-CN.md#编组面板)。

- **列表**：先只读状态文件和台账，再在后台查实时状态，同时最多 2 组；Rex 单组超过 15 秒按读不到处理。分组依据与 `attention`、`status` 相同：只有等你审批的事项归“需要你”：成员停在等你选择或授权的对话框（`awaiting_user`，读屏确认过的；认不出对话框的引擎在宿主报 blocked 且屏幕上没有输入框时写“可能在等你授权”）。其余事项（消息被对方的 hook 拦下、未送达、结果未知、受阻、停滞、未确认的操作、需要重绑、任务目录缺失、收起或恢复未完成、成员已关闭）不改分组，编组留在“进行中”或“空闲”，状态列用平常颜色写明是什么情况、到哪里处理（写最要紧的一项，多项时带 `+N`；回车仍跳到能处理的成员）。有成员在工作或请求在等回报归“进行中”（收件成员的 pane 已关的请求不算）。补投者重发就能解决的未送达消息不单独算进行中：有成员在工作时写“等 <成员> 补投”；没人工作时归“空闲”，写“有消息没送到，到 <成员> 处理”（多条带条数），不通知、不算做完了。只要提示里写着“到 <成员> 处理”，回车就跳到同一个成员（有更要紧的事项时以它为准）；成员状态未知、受阻正在复查或身份未核实时归状态未知，提示照样带上去处。只要还有这类要去某个成员那里处理的消息，详情顶部写“留意”和去处，不写“现在不用你管”。成员已对某条请求写过本轮有效的最终回报（`DONE` 或 `BLOCKED`，不论是否送达；作废的、恢复前那轮的、回给别组的不算；没送到的回报所回请求已被取消或替换、不会再送的也不算，早先送到过的照算），或回过严格更晚送达给他的请求（同任务同一秒按台账行序，跨任务同一秒或缺时间不推断先后），这条在他没工作时不再算手上的活：不显示耗时，不据此归“进行中”或判停滞；进度回报不算。待办、“做完了”和台账状态不受影响；没送到的回报仍按上面提示补投。收件人忙、后台补投进程还在（持有等待锁）的消息写“等 <成员> 空下来后自动送达”。
- **状态结论**：分组依次是需要你、做完了、停住、进行中、空闲等。缓存行、首屏和读不全的编组不会出现“做完了”“停住”。
  - **做完了**：某个业务请求由未结转为已回复且回报已送达，并且所有任务都没有待办、宿主确认全员（含 Owner）空闲、距结清满 1 分钟且不到 24 小时、还没看过。取消、被替代、授权撤销、跨组请求的结清不算；别组发来还没回、没对账的请求算待办。任一台账或收件箱有坏行、读不出时不下“做完了”“停住”的结论，也不归并旧请求。从面板打开该编组并确认跳过去之后记为看过（面板目录的 `seen.json`），只认按下回车时看到的那次完成，记录写进文件后才生效；首次使用时，此前的完成都算看过。
  - **停住**：带着已送达、未回报请求的成员此刻全部空闲且停滞（从这条请求送达或恢复起算），且没有成员在工作。有成员状态或身份不明时不下结论。
  - **旧的未结**：同一成员之后又收到送达的执行交接时，它更早的未结执行请求（等回报、暂停、受阻）不再占状态、不算待办，也不算在做或停住；受阻的请求在非当前任务里同样如此。带 `execution_request` 的补充和催办跟着执行交接走；审查、询问等请求不受此限。恢复过的请求按恢复送达的时间重新排先后。发给某成员却没送达（`NOT_SENT`、`UNKNOWN`）的消息，在该成员之后收到新的执行交接时同样处理；后台还在等着补投的，以及被 hook 拦下、要你放行或核对的，不归旧，照常提示并算待办。发给本组 Owner 却没送到（`NOT_SENT`）的最终回报，在同一成员对更晚送达给他的请求的最终回报已经送到 Owner 之后，连同它回的那条请求一起归旧；没有这样的回报、结果不明、被 hook 拦下、正在补投和跨编组的照常提示并算待办。当前任务在归旧之后再挑。详情里只写条数“另有 N 条旧的未结”。除停滞提示见下外，`attention`、`status` 和通知不变。
  - **未结的轮次**：同一 Worker 后面已有送达的轮次时，前面没回报的轮次标“未结”（台账有 `replaces` 指向它时标“已由后一轮接替”），用时算到下一轮送达为止。`report` 与 `usage --json` 不变。
  - 详情另有一行写各成员在做什么（最近送达、未回报的请求标题和距今多久）；任务列是当前任务第一条执行交接的标题。空闲和做完了按最近一次完成时间排序。
- **结论行**：数的是搜索范围内、筛选之前的编组，数量为零的类别不写，放不下时先去掉今天的用量，再去掉空闲和已关闭。点一类只看该类，与搜索取交集；搜索下面回车遇到空列表不做任何事。状态读不到的组记作“未知 N”。某组从别的状态变成“做完了”时放一次彩带；只比较两次实时读到的分组，缓存行、读取中和读不到都不算。
- **列与行**：编号、状态色块、项目、任务、用时、费用；状态列只给单行的项。需要你、停住、进行中占两行，第二行放不下全部成员时保留最近开始的几段，末尾写“另有 N 人”。任务名至少留 20 列：依次收状态列、去掉费用、去掉用时、收项目名。“号”是[编组短编号](#编组短编号)，只在列出的编组里有号时出现，放不下时最先让位。任务标题、任务 ID 和数字来自同一个任务：有未答复请求的任务优先；同类里取最近一次发出新请求的（按请求首次登记的时间，补投、回报和状态更新不算）。用量在后台读取，同时只有一次，记录变化后才算，最快一分钟一次；`≥` 是下界，`—` 是读不到（下界为 0 时也写它）；不足一分钟写 `<1m`。没有任务的编组显示 Rex 的 session 名。
- **两栏**：终端 150 列及以上时列表在左、选中编组的详情在右，最宽 200 列；更窄时详情在列表下方。右栏高度不够时先压轮次再压成员，旧的未结并到第一句后面。进到成员后末尾是编组 ID 与验收项数量。第一句只在分组不需要处理、没有成员受阻、没有要去成员那里处理的未送达消息、状态和身份都读得到（收起和已关闭的成员不算）且记录读全时写“现在不用你管”。成员色块按 `status` 的同一套判定：收起或恢复没做完、身份未核实或状态读不到的成员显示为未知，不写“等你”；会话变过（candidate）的成员开着对话框时照 `attention` 写“等你”。宿主报受阻而没认出对话框的已绑定成员，空闲组在状态列、进行中的组在第二行开头写“W1 受阻”，分组不变；屏幕已回到输入框或正在复查时不写（Orca 读不了这一点，照写）。成员现状还没确认（待核对、会话没接上、受阻正在复查、名册里有但还没采到）时，面板不说它在工作、做完了或不用管，首句写“读不到 … 的状态”。
- **色块与动画**：两栏的状态色块颜色和图标一致。进行中和停住的编组在海面上各一条船，正文不足 12 行时不画海面。图标与海面用同一个定时器；失焦、停表、`panel.motion` 为 `off` 或 `NO_COLOR` 时停在第一帧。
- **详情**：显示光标所在编组的合计、每一轮和成员，数据与 `report` 的 `timing` 同一份。成员行在状态前标引擎（Claude、Codex、agy、Pi、Qoder，认不出的写法留空）：单独成表时够 51 格才标，并排时终端够 100 列才标。移动光标、`t` 和滚动只读内存，不起子进程、不查宿主、不读盘（例外：光标停到只有上次结果的已关闭编组时，在后台补读一次它的实时状态，按键不等它）；全部轮次与成员视图互斥，只属于按 `t` 时的编组，换编组、编组消失、折叠或按 `/` 时退出；`→` 进到成员时在后台算验收项数量，按键和画面不等它，同一编组 60 秒内反复进出不重算；编组有变化时旧数字先留着，距上次满 60 秒且还在成员视图里才重算。记录文件读不成时面板一分钟后再算，内容没变最多连续 5 次，之后等它下次变化。进行中的用时是计算时的值加上流逝的时间，本地台账里没有未结请求就停表；内容没变不重画。高度只随窗口变化，数据刷新时光标、搜索和滚动位置不变。
- **常驻**：跳转后面板保留，光标、所在成员和搜索不变；`Esc` 依次取消搜索、筛选、全部轮次、成员、提示；没有可取消的内容时第一下提示，1.5 秒内第二下退出。间隔不到 60ms 的两下算一次，第二下之后 200ms 内又来 `Esc` 视为按住、整串忽略（系统连发间隔超过 200ms 时认不出）。确认框、改名、选客户端和动作执行中不适用；`q`、`Ctrl-C` 按一下就退出。`m` 用最近一次入口的 pane、目录和客户端，按下时重新核对，从不以面板自己的 pane 作锚点。
- **鼠标**：面板开 `1000`、`1006`、`1004`（按下松开、SGR 坐标、焦点），不开移动上报；退出、挂起和让出终端时逐项关掉。只认不带修饰键的左键和滚轮；认出的鼠标序列超时或坏掉时整段丢弃（到结束字符为止；停止输入一秒或按 `Esc` 恢复，`Ctrl-C` 照常生效），不会变成 `Esc` 或文字；超时停在 `ESC [` 的两个字节同样丢掉。失焦清掉按下状态，得到焦点、进入、恢复、外部命令返回和经入口换来源后的 500 毫秒内鼠标不算数；宿主在点窗口聚焦时如果不先发焦点事件，那一下可能生效。面板被强杀后终端若仍在上报鼠标，运行 `reset`。
- **动作**：执行前重读该组，状态与画面不一致时只刷新、不执行。`s`、`r`、`a` 分别运行 `rest`、`wake`、`down`（`r` 的重绑见下），`m` 进入 `pick` 的建组或管理菜单。
- **导航之外的按键**：`n` 给 Owner 所在的标签页改名（Rex 的 window、Herdr 的 tab；Rex 上最多 128 字符），不改 agent 名字（输入框里 Ctrl-U 清空、Ctrl-W 删一个词，搜索框也可用 Ctrl-U 清空）；`s`、`r` 仅 Rex。窄于 45 列时只显示一行提示。
- **回车**：上次读到目标成员仍在、身份一致且没有待处理事项时，不等整组重新采集，固定按键时的成员、pane 和身份，切客户端前和移焦点前各读一次状态文件与宿主核对，跳过去后再补采整组；需要恢复、唤醒、接回或重绑的仍先完整复核。有重绑计划或未确认操作时不恢复也不跳转；收起的目标先 `wake`（只唤醒它）；目标 pane 关闭或身份不符时给出命令。Orca 编组只给出手工切换的命令。跳转前后两次核对目标仍是该成员。
- **确认**：单键 `y` 的确认框画出后 0.7 秒内忽略 `y`。
- **常驻面板**：面板进程持有 `panel/<哈希>/live.lock`，按状态根、运行时、宿主 server 区分；`record.json` 记启动代号、容器和 pane。切过去之前核对 pane 仍在记录的容器里。面板开始退出时在 `exit.json` 记下本代启动代号，`live.lock` 到收尾做完才放；这期间再按快捷键会等它退完（最多 20 秒）再打开新面板，等不到就提示稍后再按，不会切到正在退出的面板。这 20 秒只算等旧面板和别的入口，新面板启动、你选设备的时间不算。`exit.json` 读不出时直接提示关掉旧面板，并给出这个文件的路径。面板不在而记录的 pane 是空闲 shell 时在原处重启，否则新建；上次新建结果不明或面板未就绪时不再建。`ready.json` 还记面板启动时的版本和程序文件（大小、修改时间）；进来时与现在的不同（含没有这两项的旧记录），照常切过去，同时在 stderr 和系统通知里提醒“面板还是旧版本，按 q 关掉再打开”（旧面板画不出这句话，`notify` 关掉时只有 stderr），不会替你关面板。Rex 上用 `q`、`Esc` 或 `Ctrl-C` 退出时，记录的 session 就是面板所在的、且只剩面板这个 pane，退出时一并清掉；打开面板时发现记录的 session 里一个 pane 都没有，先清掉再新建。只按记录的 session id 操作，列举不完整时不动。面板已经就绪时，快捷键动作走热路径 `nakama open-panel --host <host_id>`：照常同步记下来源，不起任何 `rex` 进程，位置由动作在 Rex 进程内核对后立即切换；任何一项对不上（面板不在、正在退出、位置变了、旧版二进制）都退回完整的 `open-panel`。`nakama open-panel`（Rex 动作使用）只保证面板存在并打印目标；面板已在运行时不读来源目录，由面板事后补，补到之前按 `m` 会让你稍等。在面板 pane 里按快捷键时不改写来源，而是返回这个客户端上次离开的 pane（按客户端记在 `sources.json`）；来源缺失、是面板自己或已关闭时留在面板。
- **刷新**：没有事情发生时不起子进程。每 5 秒只对状态文件、台账和 Claude/Codex 成员的记录文件做 stat；记录文件路径查到后记住，找不到的一分钟后再找（动作前的复核仍做完整查找）。Pi、agy 的记录（含 `-wal`）和 Claude 子代理记录也做 stat，它们变化或新出现时只让用量过期，不询问宿主。状态文件变了才完整采集那一组；换了成员、重开或重绑的，旧 pane 上读到的结果作废。Rex 上面板订阅 `rex events`，成员状态、pane 增删和移动随事件更新，不轮询；读取期间成员又有变化时，那份结果不用，重新查。任务和待办在后台只用本地文件重算，同一组每秒最多一次；记录文件变了同一组最多 30 秒一次；补投锁、压缩锁变化时重算；停滞提示可能到点的组每分钟重算，其余每 5 分钟。进出 blocked、blocked 期间状态记录变了、换了进程或状态记录消失时只复查那一个成员（读绑定、状态和屏幕）；等授权的成员另外每 2 分钟复查一次。订阅生效前最多等 5 秒，不先采集；生效后、断开重连或丢过事件后逐组整份重读，同时最多 2 组。订阅只有收到过事件才算生效：订阅后面板自己查一次，3 秒内没有事件就放弃，按 1 到 60 秒退避重连，期间定时查询。生效后某次成功查询结束 3 秒仍一行事件都没收到，就重连并重建一次。状态记录超过 64 条的成员不再逐条跟踪，它的事件改为复查这个成员，至少隔 5 秒一次。事件引出的列举只问 Rex。订阅有效时 pane 布局只重列事件指到的 session（移动、重连和丢事件时整份列）。没有按键时画面最多每半秒重画一次。订阅之外每组每 15 分钟核对一次（各组错开），会话号这类不发事件的变化靠它发现，没有 2 秒保证。订阅断开期间和 Herdr 编组只能询问：记录文件变了、正在工作或等你的成员，同一组两次询问至少隔 1 分钟，切回面板也一样，先显示已有结果；含其他引擎的编组每分钟问一次成员状态，只有 Claude、Codex 且文件没动的编组每 15 分钟完整采集一次。执行动作前的核对不受这个间隔限制。宿主列表按运行时分别限频：Rex 订阅断开时与 Herdr 一样 5 分钟一次，与同时段的采集共用；Herdr 两次列举至少隔 60 秒，切回面板也一样；成员状态问不到时马上补列一次，之后至少隔 60 秒；已关闭的编组只随列表和状态文件变化更新。从入口切进面板、或 15 秒没按键后按第一个键时补查到期的内容。用量只在有变化时算，最快一分钟一次；算失败时按 1、2、4、8、15 分钟的间隔重试，回到面板后从头计。读取失败的编组也按 1、2、4、8、15 分钟的间隔重做完整采集，成功或回到面板后从头计；宿主断开期间不逐组重试；画面上全是读不到的行时仍补列宿主，两次至少隔 60 秒。首批采集同时最多 2 组，上次在工作或等你的排在前面。刷新只读。上次结果缓存在 `panel/cache.json`，只用于显示。
- **面板内重绑（仅 Rex）**：回车的目标成员是 candidate 或 resumable 时，或按 `r` 且编组没有收起的成员、有成员或锚点待接回时，对这一组做与 `rebind --all` 相同的扫描、清单和锁内复核，读到 `y` 加回车后执行；归属冲突仍对照全部编组。需要单组确认或有未完成计划时只给原因和命令。只有执行完成且未被中断才算成功。
- **面板里一次接回（仅 Rex）**：有编组因重启待接回时，顶部写“重启后有 N 组等待接回，按 R 查看”。N 只按面板已有的实时状态算，收起、全部关闭、读取失败和只有上次结果的编组不计；锚点只是换了目录的编组看不出来，可能比清单少。按 `R` 让出终端，执行与 `rebind --all` 同一份扫描、清单和逐组复核，问一次，输入 `y` 加回车后执行；确认前取消、终端断开或中断时不向任何终端输入、不改记录。执行中中断时不再开始后面的编组，已完成的结果保留，未确认的那组需要核对。
- **接回已关闭的编组**：全部成员 pane 确证关闭时先确认。原锚点仍是 bound 时沿用它接回全部成员；锚点也已关闭时新建容器作锚点：Rex 上建 session，Herdr 上在当前会话建 workspace。确认后锚点状态变了就不执行。锚点是 candidate、unverified 或读不到时拒绝。接回失败且编组还没记下新锚点时，只在容器里仍只有那个空闲 shell 时关闭它；编组状态读不回时，容器和记录都保留。
- **接回中断**：状态目录的 `reopen/<编组>.session` 按行记录建出对象的名字和 pane，Herdr 上另有 workspace 和 terminal（只有名字的 0.2.27 记录仍可读）。它可能还在、或读不到时不再新建。
- **Herdr**：编组状态不记录它开在哪个 Herdr 会话，查不到时显示“当前会话中找不到”（和已关闭的排在一组），不称已关闭。跳转按成员的 agent 名切焦点，同一 Herdr 会话的所有客户端共享焦点。
- **上报问题**：`b` 让出终端运行 `nakama bug`；搜索和改名输入时它是普通字符。
- **切哪个客户端（Rex）**：面板回车取按键时面板 pane 的 owner（正在操作的设备）；快捷键切触发它的客户端；命令行 `nakama` 取调用 pane 的 owner。owner 缺失、不是应用或已断开时，只有一个已连接的应用就直接用，多个就列出来选，只对这次有效、不记住；非交互终端给出文字提示和原因。
- **顺序与失败（Rex）**：先对该客户端执行 `session.select`（需要手机或远端电脑打开 Remote Control），被拒绝、超时或断开就停下，不重试（超时的请求之后仍可能执行）；错误含 `code=refused` 时改为提示打开 Remote Control；成功后再 `session.focus_block`。只有本机本用户的 macOS 应用会被带到前台。
- **限制**：
  - 同一 session 的当前窗口和焦点由 Rex 的所有客户端共享。Rex for iOS 一次只显示一个 pane 且不跟随 server 焦点，会切到目标窗口，可能需要手动滑到目标 pane。
  - 含 pi 成员的 Herdr 编组不能从面板接回到新 workspace：无法证明 pi 的会话已经结束。
  - Herdr 上新 workspace 的 pane ID 撞上别的编组记录过的编号时拒绝接回，编组状态不变，仍空的 workspace 会关掉。
  - 新建 Herdr workspace 中断、还没记下 ID 时，面板会一直拒绝；在 Herdr 里核对同名 workspace 后，删除提示中给出的记录文件。
  - 认不出新 workspace 里是空闲 shell（常见 shell 且参数只有 `-l`、`-i` 或没有）时保留它，不关闭。

## 脚本读取与待处理事项

### `status --repo`：看同仓各编组的进度

`nakama status --repo` 列出同仓、未 down 的编组，不向任何成员投递或输入，也不写任何文件（不记 Rex 接回提示标记）。

**谁能看到进度**：调用 pane 能确认是某个编组的 Worker 或 Advisor 时（按 pane 和冻结身份，不看 `--team`），只显示每组原有的一行摘要，stderr 说明进度只给 Owner 看，JSON 新字段为 `null`。Owner 和用户自己的终端照常显示。这是分工约定，不是安全边界：任务目录对同一系统用户本来就可读。

**文本格式**：每个编组先是原有的 `repo team=…` 行，其下缩进：

```
  任务 <任务 ID>：第 1 次返工；审查累计未过 1 次，当前待审
    <req>：等 W1 回报，已 12 分钟
    最近回报：A1「审查：…」
  需关注：blocked W1 <req>，已 25 分钟
```

- 任务目录里的任务全部列出，不推断是否结束；审查已通过且没有未结请求的排在末尾并照实写明。
- 轮次与审查的来源与状态行相同；旧规则、缺正文、没有执行交接或有歧义时写“轮次与审查未知”。
- 未结请求逐条列出状态和时长：等谁回报；谁暂停或受阻、等请求方处理；正在发送（发送方仍持有该请求的发送锁）；投递结果待核对；请求待补投；跨编组请求写明对方编组。已取消、已替代、已答复的不列。恢复后的时长从恢复控制起算。
- “最近回报”是按送达顺序的最后一条组内带 `--status` 的消息（发给别组的答复不算），只给发送者和标题。
- “需关注”与 `attention` 的判断相同，只给类别、原因、成员、请求号和时长。
- 有成员正在干活的编组排在前面，其余按任务目录的最近改动倒序。
- 全部成员 pane 都确认已关闭的编组不逐个列出，末尾给数量。空闲 shell 可接回、查询失败、没有关闭证据都不算关闭。

**读不到时**：台账缺失、为空、读不出或有用不了的行（坏 JSON、归属错误），任务仍列一行并写明原因，轮次与审查为未知，读到的未结请求照列，一条都没读到时不说“无未结请求”（JSON `open` 为 `null`），不输出坏行原文；任务目录读不出按编组报错。已关闭的编组里有这类错误也会写出。其他编组照常列出，退出码不变。

**JSON**：`--repo --json` 返回全部同仓编组（含已关闭的），在 `status --json` 的结构上填写：

- 编组：`closed`（全部成员已关闭为 `true`，任一成员确认还开着为 `false`，其余 `null`）、`attention[]{kind,reason,member,req,since}`。
- `tasks[]`：`progress{rework,reviews_failed,review,open[]{req,member,state,since},last_report{req,from,title,at}}`。`review` 为 `not_started`/`pending`/`failed`/`blocked`/`passed`；`state` 为 `WAITING`/`BLOCKED`/`PAUSED`/`SENDING`/`UNKNOWN`/`NOT_SENT`；跨编组请求的 `member` 为 `<编组>:O1`。
- 台账读不到的任务也在 `tasks[]` 里（没有可读请求时 `messages`、`open` 为 0），并在 `errors[]` 记 `task_ledger`，`message` 为任务名；任务目录读不出记 `task_dir`。
- 不知道或未检查的一律为 `null`。

### `status --json`

`nakama status --json [--team <id>] [--repo]` 在任何情况下（包括参数错误、`NAKAMA_RUNTIME` 无效、编组同名或状态损坏）都向 stdout 输出恰好一个 JSON 对象，警告和错误仍写 stderr，退出码与文本模式相同。

```
{"schema":1,"teams":[…],"errors":[{"code","runtime","team_id","message"}]}
```

- `errors[].code`：`bad_argument`、`bad_runtime`、`team_not_found`、`team_ambiguous`、`team_invalid`、`runtime_list`、`host`、`repo_base`，以及 `task_ledger`、`task_dir`（`status --repo` 与 `attention --json`）。`message` 是给人看的文字，随语言变化。
- 编组：`team_id`、`runtime`（`herdr`/`orca`/`rex`）、`phase`、`team_rev`、`cwd`、`anchor{pane,binding}`、`handoff`（`none`/`pending`/`delivered`/`unknown`）、`members[]`、`retired[]{key,name,pane,engine,op}`、`task_dir{path,state,files,bytes}`（`state`：`ok`/`missing`/`not_dir`/`none`）、`tasks[]`、`inbox`、`unread_tasks[]`（台账读不出的任务，`"."` 指任务目录本身；没有时省略）、`pending{step,role,delivery}`（`step` 含 `reopen`）或 `null`、`rebind_pending`，以及 `closed`、`attention`（只在 `--repo` 时填写，否则 `null`，见上节）。
- 成员：`key`、`role`、`name`、`pane`、`engine`、`inited`、`stale`、`status`、`binding`、`team_update_pending`、`context{used,window,percent,threshold,over,reason}`、`idle_minutes`、`cold`、`compacting`（`none`/`active`/`stuck`/`unreadable`）、`native_compactions_seen`（引擎是 Codex 或 agy 且读到了记录时才有值，否则为 `null`；计的是当前轮内、已读取的那部分记录里的压缩次数）、`auto_compact{state,reason}`（Worker 为 `null`）、`launch_drift[]`、`stalled{req,minutes}` 或 `null`、`pane_closed`（`true`/`false`，读不到或未检查为 `null`；判定与 `reopen` 相同）、`rest{at,phase,op_id,head,phase_at,resume_pct}`（只在收起时出现，此时 `status` 为 `unknown`、`binding` 为 `unverified`）。
- `tasks[]`：`task_id`、`messages`、`open`、`items[]{req,from,to,title,state}`、`progress`（只在 `--repo` 时填写），`state` 为 `NOT_SENT`、`UNKNOWN`、`WAITING`、`BLOCKED`、`PAUSED`。同一请求可能既列出投递状态又列出答复状态，与文本输出一致。
- `inbox`（收件箱不存在时为 `null`）：`inbound`、`open[]{req,from,to}`、`unreconciled[]{req,from,to}`；收件箱台账有用不了的行时另有 `ledger_problem{bad_lines,first_line}`，读不出时为 `ledger_problem{unreadable:true}`，没有问题时字段不出现（`--repo` 由 Worker 或 Advisor 调用时也不出现）。
- 不知道的数值为 `null`，不用 `-1` 或 `0` 代替。枚举值不随语言变化。不输出 session id、terminal id 和消息正文。`--repo` 返回同样结构的编组对象，只筛选同仓编组；上节的进度字段只在这里填写。

兼容约定：以后可能增加字段；删除字段或改变字段含义时 `schema` 递增。

### `attention`

`nakama attention [--json]` 只读汇总所有运行环境、所有编组里需要人处理的事项；没有时明确说明。`--json` 输出 `{"schema":1,"items":[…],"errors":[…]}`，规则与 `status --json` 相同。每项含 `runtime`、`team_id`、`kind`、`reason`、`member`、`req`、`since`、`command`（要运行的命令或查看位置）。同一编组 ID 在两个运行环境里都存在时，建议的 `nakama` 命令带 `NAKAMA_RUNTIME=<运行环境>` 前缀。状态目录读不出时按错误报告（`status --json` 同样），不会说成没有事项。

| `kind` | 含义 |
| --- | --- |
| `awaiting_user` | 成员（含 Owner）停在等待你答复的对话框；`reason` 为 `host_blocked` 表示宿主报告该成员 blocked、但没读到对话框（不发即时通知）。对话框只在宿主报 blocked 时认（Herdr 上权限确认和提问都报 blocked，面板与 `attention` 用同一规则），之后留在屏幕上的旧对话框不算；只有 Codex、Pi、agy（认不出它们的对话框）且屏幕读到了而没有输入框时，才算“可能在等你授权”（Orca 不算），进“需要你”并由定时检查通知。binding 为 `unverified` 的成员这两种都不列 |
| `blocked` | BLOCKED 回报尚未处理 |
| `undelivered` | 消息确认未送达，且没有后台等待者在补投 |
| `unknown_delivery` | 投递结果不明 |
| `stalled` | 空闲成员带着未结请求 |
| `closed` | 成员的 pane 已关闭：`command` 是 `reopen <编组> --member <成员键>`。全部成员都关闭的编组是旧账，不再列出。已关闭的成员不再列为 `rebind_needed`。`reopen` 会拒绝该成员时 `command` 是 `status --team <编组>`：`reason` 为 `no_session`（未初始化或没有记录会话）的只能替换（`swap` / `drop`），是 Owner 则重建编组。rebind 计划未完成时不逐个列已关闭的成员（由 `plan_unfinished` 给出） |
| `rest_unfinished` | 收起或恢复停在中间阶段超过 5 分钟：`reason` 为 `stopping`（命令是 `rest`）或 `waking`（命令是 `wake`） |
| `rebind_needed` | `reason`：`candidate`、`resumable`、`stale`、`plan_unfinished`；`member` 为 `anchor` 时指锚点。仍在线的 stale 成员要先关闭其 pane 再运行 `reopen`。恢复或 `reopen` 未确认期间不列 `candidate` / `resumable` |
| `pending_side_effect` | 有未确认的副作用；`reason` 为 `reopen` 时命令就是那次 `reopen` |
| `task_dir_missing` | 任务目录丢失或不是真实目录 |

正在发送的消息、有等待者（`--resend --wait-idle`，自动派生或手动运行）的 NOT_SENT、命令仍在运行时的 pending 与重绑计划不列出；这几类在查完锁之后会重读，刚做完的事不会再列出。Rex 上 `status` 与 `attention` 每次运行只列举一次 session 与 block。

### 系统通知

即时通知只有一种：收件人在等你答复对话框、消息投不进去时弹一次（含后台补投和 `[TEAM_UPDATE]` 重试在等待中遇到的情况）。BLOCKED 回报、补投放弃或结果不明、发件人会话号与记录不符都不弹，在[编组面板](#编组面板)和 `nakama attention` 里查看。每个请求只认一个等待者：自动派生的发现有手动 `--resend --wait-idle` 在等就静默退出；手动的发现另有等待者时照常投递，只是不发这条通知。内容只有编组、成员、请求号和原因，不含消息标题与正文。Herdr 编组用 `herdr notification show`，Rex、Orca 在 macOS 上用系统通知。跨仓授权的消息发件方不发这条通知（通知可能晚于撤销才发出），对方编组的面板和 `attention` 照常显示等审批。

Rex 编组（macOS）里，你正看着那个成员时不弹：最前面的应用是本机 Rex，它正显示成员所在的本地会话，成员的 pane 在当前窗口里、没被别的 pane 盖住；这个 Rex 一共只有一个普通窗口（最小化和隐藏的也算，宽高不足 100 的工具条不算），它在屏上，前面没有别的应用的窗口（不论大小，只看普通层级）；查询前后显示的是同一个会话；屏幕没锁、显示器没休眠，键盘鼠标在 2 分钟内动过。手机等其他客户端连着不影响判断：手机常连着，按它否决等于没有这项功能，所以人在别处看手机、而本机 2 分钟内刚有过输入时不会弹。即时通知和定时检查都适用；定时检查跳过的事项不消耗提醒次数。开着多个 Rex 窗口或设置窗口时分不清眼前是哪个，照常弹。任何一项读不到、对不上，或整批查询超过 300 毫秒，都照常弹。查询当前会话用 Apple 事件，只在已有“自动化”授权时发，不会为此弹授权框：从 Rex 里运行的命令不需要另外授权，`watch install` 装的定时任务由 launchd 启动，没有授权时照常弹。Herdr、Orca 编组不做这项判断。

默认开启；设 `default_profile.notify: false` 或环境变量 `NAKAMA_NO_NOTIFY=1` 关闭。通知失败或超时（3 秒）不影响退出码、投递结果和台账。

#### 定时检查（macOS）

`nakama attention --notify` 检查一次：把新出现的等你审批的事项（`awaiting_user`）按编组合成一条系统通知，内容只有编组、成员、类别和数量；没有新事项时无输出。它只写自己的检查状态（状态目录下的 `attention-seen.json`），不补投、不恢复、不向任何成员输入。一件事首次看到至少 5 分钟后仍在才通知，24 小时后仍在只再提醒一次；解决后连续 30 分钟看不到，再出现才算新事项。读不到状态不算解决：某个任务的台账读取出错时只跳过该任务（它的事项不登记、不通知、已记录的保留），编组其余任务照常；任务目录列不出来、收件箱台账或编组状态读取出错时该编组本轮不通知。成员全部关闭的编组不通知，已记录的事项（包括这期间不再列出的）保留到编组解散，重新打开后不算新事项。读取状态最多 2 分钟，写检查状态与发通知在其后；超时或读取期间收到停止信号时结束它启动的命令，不写状态、不通知；手动运行且用管道接其他命令时，超时或收到停止信号会连同一组命令一起结束；在脚本里运行时按 Ctrl-C 可能停不下它，最多再跑 2 分钟。通知设为关闭（`notify=false` 或 `NAKAMA_NO_NOTIFY=1`）时什么也不做。

`nakama watch install` 让 launchd 每 10 分钟运行一次上面的命令。它先说明写哪个文件并要求确认（非交互用 `--yes`），写入 `~/Library/LaunchAgents/com.forsakesoul.nakama.watch.plist`，其中只带定位状态、配置、会话记录和宿主命令所需的环境变量。`nakama watch status` 显示是否已加载和上次成功检查的时间（所有编组都读不到时不更新），最近一次检查有读不到的编组或任务时多一行列出（最多 3 个，其余给数量）；更新安装失败时放回旧配置并重新加载旧任务，加载不回来会写明旧任务已停；`nakama watch uninstall` 卸下任务并删除 plist 与检查状态，保留锁文件 `attention-seen.lock`（只能在没有检查运行时删）。通知已关闭（`notify=false` 或 `NAKAMA_NO_NOTIFY=1`）时 `install` 拒绝安装。默认不安装。

定时检查的已知限制：Owner 输入框里残留字符、又没有人给它发消息时看不出来；两次检查之间连续两次询问可能只通知一次；Worker 在等自己的后台命令时可能误报停滞；睡眠期间不检查；项目放在“文稿”“桌面”等受保护目录时可能读不到；Orca 成员关闭后，发给它的未送达不会提醒；只要有一个编组读得到就算检查成功；编组状态目录列不出来这类归不到编组的错误，不在读不到清单里，也不更新上次成功检查时间；通知是否弹出取决于系统通知权限。

已知限制：除了上面的定时检查，Nakama 没有常驻进程，只在自己运行时通知；对话框只能识别 Claude Code 的，Orca 上不识别（宿主报告 blocked 的成员在 `attention` 里按 `host_blocked` 列出，不发即时通知；认不出对话框的引擎屏幕上又没有输入框时，定时检查会通知）；非 Claude 收件人被对话框拒绝、而该请求已有更早的等待者时不发通知。

## 任务小结

```sh
nakama report --team <id> --task <task_id> [--findings] [--json]
nakama report --history [--team <id>] [--repo] [--json]
```

只读汇总一个任务，Owner 交付时附上，并在交付回复正文写出轮次、返工原因、审查次数与金额。它不写状态、台账、任务目录和会话记录，只要能出报告就退出 0（即使部分数据缺失或严格验收有缺口）。命令要求编组仍在册，`down` 之后的编组无法出小结。

| 项目 | 含义 |
|---|---|
| 时段 | 台账首行到末行；还有请求在等待、阻塞或暂停时注明。时段本身不含最后一行之后的时间；任务还有未结请求时用量算到现在（见下“进行中的任务”） |
| 用时 | 总耗时从任务第一条记录到最后一条，包含等用户回复的时间，任务还有未结请求时算到现在；小结总是写这一行，没有时间数据写“不可用”。“有成员在做”是至少一个 Worker 或 Advisor 在处理请求的时间，同时做的只算一次 |
| 耗时拆分 | 把总耗时的每一刻归到一类，六类相加等于总耗时：执行、修复、审查、Owner 停下后等到用户发言、等其他成员、其他；重叠时按这个顺序取一类。见下“耗时拆分” |
| 每轮与条数 | 每轮从交接送达算到回报结清；设计与讨论是第一轮送达之前。“你”是用户亲自发的消息，“组内”是成员之间实际送达的消息（按请求号计，补投、从未送达和跨组消息不算）。轮次可以同时进行，各轮用时相加可能大于总耗时；时间图每轮一行，另有审查一行。读不到写 `—` 或 `≥` |
| 交接轮次 | Owner 发给 Worker 的执行交接（带 `handoff`，不含恢复控制和取消请求），逐条给出状态与执行时长，以及这一轮的 token 和金额（见下“每轮花费”） |
| 请求与 BLOCKED | 需要答复的消息（不含恢复控制和确证没送出的）按最终状态计数；BLOCKED 按实际发生的停点计数 |
| 执行 / 暂停 | 执行：请求或恢复指令送达到对应回报登记，分段相加。暂停：BLOCKED / CONTEXT_READY 回报到恢复指令送达。没有结束的段不计时，列为未闭合；被替代、取消的请求不计时 |
| 投递 | 发给该成员的消息从登记到送达的次数、合计与最长等待；确证未送达（NOT_SENT）和结果不明（UNKNOWN）分开计数 |
| 审查 | Owner 带 `reviews` 发给 Advisor 的请求。结论取 DONE 回报里的证据块：有 fail 即 fail，否则有 blocked 即 blocked，全部 pass 才是 pass；其他 DONE 回报（没有可用证据，或有 `not_run`）为 unrecorded；等待、阻塞、暂停中的审查为 pending；被替代或取消的为 withdrawn |
| token | 时段内的输入（不含缓存）、缓存读、缓存写、输出。按时间归属，同一会话在时段内的其他工作也计入；同一编组时段重叠的任务之间会拆分（见下）。按成员给合计，另按轮次分开 |
| 金额 | 按公开单价折算的美元估算，成员与任务各一个合计，另按轮次分开，见下；任务合计行同时给出 token 总数 |
| 严格验收 | 与 `accept --strict` 同一判定，按当前代码计算缺口数与各代码数量。缺口只来自当前代码与证据快照不同或代码目录读不到、而各必需项最近一次证据都是通过时（只有 waiver 或 self_review 声明不算证据；有仍可能适用的未通过证据或有效的 self_review 失败声明，或任何一点无法证明时不显示），缺口行后另有一句说明，`--json` 的 `strict.snapshot_gaps_only` 为 `true`（否则 `false`；历史小结在清理时的判定有缺口时记同一项）。它不代表之后的改动已审查 |

时间戳精度为 1 秒。token 目前支持 Claude Code（含子代理记录，按消息去重）、Pi、agy 和 Codex（优先用逐请求记录；记录里没有时按累计值求差，这时只把金额标为下限）。Codex 有缓存写时，`input` 不再把缓存写重复计入，数值比旧版本小。Pi 除助手回复外还计独立的 usage 记录、工具结果与压缩、分支小结的用量；分叉会话复制的旧记录只计一次，认不出模型的部分没有单价。agy 从 `~/.gemini/antigravity-cli/conversations/` 的会话库读已完成步骤的用量，需要系统的 `/usr/bin/sqlite3`，已退出、不再带 `-wal`/`-shm` 的库按不可变文件读，不在 agy 目录里建文件，读的过程中库有变化就丢弃；库正忙、读取超过 2 秒或输出不完整时整批丢弃并写明原因；模型名去掉 `-h`、`-medium` 等档位后缀后匹配单价。Qoder 等其他引擎、Orca 编组、没有会话或找不到记录时写明原因；只缺一部分时给出下限。跨编组请求只计数，不计时长。会话取自台账，已停用成员也能统计。

`--json` 输出一个对象，`"schema":1`，时长单位为秒，无法得知的值是 `null`，枚举不随语言变化。`errors` 的每一项有 `code`，并按情况带 `message`（给人看的文字，随语言变化）和 `detail`（引用：台账或证据的 `文件:行号`、请求号、成员键）；与 `status --json` 相同的失败用同一代码（`bad_argument`、`bad_runtime`、`team_not_found`、`team_ambiguous`、`team_invalid`、`host`）。参数、编组或任务错误时仍输出一个带 `errors` 的对象并以非零退出。以后可能新增字段；删除字段或改变含义时 `schema` 才会变化。

### 进行中的任务

任务里还有未结请求（从未送达的 NOT_SENT 除外）时，用量算到生成报告的时刻，报告写明截止时间，`--json` 另给 `usage_until`；`period`、轮次划分和严格判定不变。还欠回报的收件人算到现在；其他成员算到本任务台账末行之后最早开始的那个任务的起点，后面没有任务就算到现在，本任务有了新记录这个点随之后移。某个已结清任务的台账时段覆盖到的时间，延出去的部分让给它；都在进行时按最近一次收发判定。所以重叠的任务结清时，还没有新记录的进行中任务仍可能下降一次。本任务或重叠任务的台账有坏行时不延长，用量标为下限（`bad_ledger_line`）。`clean --force` 清理仍有未结请求的任务时，历史小结只记到台账末行，并记下还欠回报的收件人：清理前已开始的任务不接收他们之后的用量，除非他们又在那个任务里收发过。

### 并行做的任务

同一编组有别的任务与本任务时段重叠时，成员的每次请求只计入一个任务：

1. 已清理任务在历史小结里记下已经计入的时间段，先扣掉。
2. 任务对某个成员的时段是台账时段，进行中的任务按上一节延长。
3. 时段含这次请求、且成员在其中收发过消息的任务里，归成员在此之前最近一次收发所在的任务（之前没有就归之后最早的）。同一秒取开始较晚的任务，再按任务名。
4. 成员在这些任务里都没收发过消息时，归开始最早的任务；只在别的任务里收发过时，不计入本任务。

Owner 同时推进多个任务时，这是按最近一次收发做的估算。同一会话里与编组任务无关的工作仍计入。报告写明与哪些任务做了拆分。台账读不出或有坏行、已清理任务只有旧版本写下的小结、或 `history.jsonl` 读不出、有无法解析的行时无法拆分，报告写明与哪个任务重叠、可能重复计算。`--json` 另有可省略的 `attribution` 对象（`split_with`、`unsplit_with`、`history_unreadable`）。没有重叠任务时输出不变；例外是 `history.jsonl` 有无法解析的行时，即使没有重叠任务也会多一行提示和 `attribution` 字段。

大于 0 但不足 1 美分的金额写 `<$0.01`，只是下限时写 `>$0.00`。

### 每轮花费

`report` 把同一份用量按时间分到三类，各段相加等于成员合计与任务合计：

- **设计**：第一次执行交接送达之前。没有执行交接时全部在这里（文本不单列）。
- **每一轮**：从该执行交接首次送达起，到下一次执行交接首次送达为止；最后一轮到时段末尾。审查、验收和这段时间里的其他工作都算在这一轮。重发、恢复、取消和未送达的交接不另起一轮。时间只精确到秒，同一秒送达多次时算到最后一次；时钟回拨的一轮不会早于它前一轮开始。
- **无法归属**：新交接送达时，发给其他 Worker 的执行交接还没结清（已回复、被替代或已取消才算结清，BLOCKED 和暂停不算）。这段时间里各 Worker 的用量归它自己那条交接，Owner、Advisor 等其他成员的归这里，直到下一次交接送达再判断。同一条消息里用 `replaces` 换掉旧交接不算同时执行。某次交接的送达时间读不出时，它前后分不开的那一段也记在这里，受影响的数字标为下限。

同一条消息记在多行或多个文件里时按最早时间归属，只算一次。金额逐请求计价；分段舍入到微美元，尾差归最后一个有金额的段。某段只有无单价的用量时金额不可用，混有有价用量时给已知部分并标下限。缺会话记录、记录有坏行或 Codex 按累计值推算的成员，不知道缺的部分属于哪一段，因此在每一段列出并标下限；缺数据写原因，不写 0。

### 金额

金额是按公开单价折算的估算，不是账单；订阅用户实际支付的金额与它无关。单价有三个来源：`token_prices`（自定义）、从 [models.dev](https://models.dev) 取到的公开价，以及内置表（截至 2026-12-26，来自 [Anthropic](https://platform.claude.com/docs/en/about-claude/pricing) 与 [OpenAI](https://developers.openai.com/api/docs/pricing) 的 Standard 价目）。经 `ccenv` 等方式换了渠道时，这些只是公开参考价，不代表实际账单。

**什么时候联网**：只在 `up`（含选择界面建组）新建编组成功保存后，在后台请求一次固定地址 `https://models.dev/api.json`，不带模型名、配置、版本或本机信息（沿用系统代理环境变量，带上次的 ETag）。命令放掉锁后最多等到启动满 10 秒，中断立即结束；任何失败都保留旧缓存，不改变 `up` 的输出和退出码。`report`、`clean` 只读缓存，从不联网。`default_profile.price_fetch: false` 关闭获取。缓存是状态目录的 `model-prices.json`。

**按会话记录里的实际模型名依次匹配**：`token_prices`（原名，最长前缀）→ `price_models` 指定的条目 → 原厂条目（先用原名，再去掉日期与方括号后缀）→ 内置表。原厂按模型家族认：`claude-`→anthropic，`gpt-` 与 o 系列→openai，`gemini-`→google，`deepseek-`→deepseek，`qwen`→alibaba，`grok-`→xai，`kimi-`→moonshotai，`glm-`→zai，`minimax`→minimax，mistral 系列→mistral；认不出的家族不取，也不看其他服务商。其他服务商的模型用 `price_models` 指定：

```json
{ "default_profile": { "price_models": { "my-model": "openrouter/vendor/my-model" } } }
```

值按第一个 `/` 分成服务商和模型 id；指定的条目取不到、或缺了请求用到的价格时记为“无单价”，不换别的来源。缓存里没有指定条目时，要等下次新建编组取价后才生效。

取到的 `cache_write` 按 5 分钟档计；只有原厂 Claude 条目按输入价两倍推出 1 小时档；只支持不分档或一个按上下文长度的分档。金额行写明实际用到的来源和日期。同一成员的同一模型里只要有一次请求缺价，这个模型整体不计价。

- 按请求选价格档再累加：Claude Haiku 5.5 提示超过 100,000 token、Codex 各型号输入超过 272,000 token 时走高档。Claude 的缓存写分 5 分钟与 1 小时两档；Codex 缓存写按 30 分钟档。
- 除 `token_prices` 按前缀外都是精确匹配（容许 `-YYYYMMDD` 日期后缀和 `[1m]` 这类方括号后缀）。没有单价的模型列为“无单价”，不套用相近型号的价格，金额标为下限（`≥`）。
- 记录显示快速模式、仅美国推理、批量、priority 等非标准费率时，仍按标准价计，标“估算不准”。
- 认不出、不在内的：合同价、订阅、云平台、区域处理、后台请求折扣、Codex 的 12 小时缓存写与子代理。Codex 没有上报缓存写时按普通输入计，可能偏低。
- 在配置里覆盖或补充单价：键是模型名前缀（最长匹配，优先于其他来源），单位是美元/百万 token，五项缺一不可，不支持分档。

```json
{ "default_profile": { "token_prices": {
  "my-model": { "input": 1, "cache_read": 0.1, "cache_write_5m": 1.25, "cache_write_1h": 2, "output": 5 }
} } }
```

`--json` 在原有字段之外给出：成员的 `cost_usd`、`cost_reasons`（代码数组）、`cost_lower_bound`、`models`、`unpriced_models`；任务的 `cost_usd`、`cost_lower_bound`、`prices_as_of`（内置表日期）、`custom_prices`（实际用到 `token_prices` 时为 `true`）；用到内置表以外的单价时另有 `price_sources`（`builtin`、`custom`、`models.dev`）和 `models_dev_date`。算不出的金额是 `null`。每轮数据在 `handoffs.items[].usage`、`handoffs.design` 和 `handoffs.unattributed`，结构为 `{tokens, cost_usd, cost_lower_bound, members:[{key, tokens, tokens_reason, cost_usd, cost_lower_bound}]}`；没有则为 `null`（未送达或送达时间读不出的交接也是 `null`）。成员的 `cost_lower_bound` 在以下任一情况为 `true`：用量只是下限（见上）、Codex 按累计事件推算（`cost_reasons` 含 `no_request_records`）、有模型没有单价。任务的 `cost_lower_bound` 在任一参与判断的成员为 `true`、或其用量整个读不到时为 `true`；本任务台账里没收发过消息、又没有用量的成员（多为停用实例）不参与判断。Codex 会话里没有对应逐请求记录的累计增量（例如前半段由旧版本写下）按推算计入，原因码同为 `no_request_records`。会话记录有无法解析的行时，金额标为下限，原因码 `transcript_bad_lines`。文本输出里记录中找不到模型名的显示为“未知型号”。

另有可省略的 `timing`（`started_at`、`total_seconds`、`busy_seconds`、`as_of`、`running`、`working`、`design`、`rounds[]`、`unattributed`、`you`、`team`；每段有 `n`、`req`、`title`、`to`、`running`、`seconds`、`you`、`team`、`tokens`、`cost_usd`、`lower_bound`、`started_at`，条数为 `{n, lower_bound, reason}`），成员另有 `busy_seconds`。`usage --json` 的当前任务带同样的 `timing`，成员另有 `active_seconds` 和 `running`。

配置文件不是合法 JSON，或 `token_prices`、`price_models` 不合法时，`report` 失败并指出是哪项配置；不带 `--force` 的 `clean` 保留任务目录。

### 历史小结

`clean` 删除任务目录前，向状态目录的 `history.jsonl` 追加一行小结：时段、交接与后续执行交接数、请求与审查计数、证据结果计数、严格判定与缺口代码、各成员的 token 与金额，以及可省略的 `handoff_usage`（设计、无法归属、每轮的请求号、收件成员和与上面相同的数字与原因码）。每行另记本任务里收发过消息的成员、没拿到整段时段的成员实际计入的时间段（没读到用量的成员无论任务是否重叠都记空列表）、无法拆分的任务名、带未结请求清理时还欠回报的收件人及其最后一次收发时间，以及是否一条执行交接都没送达。每行存的是：运行时、编组 ID、任务名（由 Owner 自取，可能带业务名）、上述时间与计数、成员键、角色与引擎名、用量与金额、nakama 版本、规则指纹和单价日期（用到内置表以外的单价时另记来源与 models.dev 日期）；不存标题、交接版本号、正文、路径、会话 id、证据 id 和错误原文。证据计数只算已送达的回报（同步答复照旧）。台账为空或缺失的任务不写。

台账删掉后，换下成员的会话号就查不到了。所以 `clean` 删除任务目录前，以及 `swap`、`drop`、`rebind` 移出成员前，会把相关成员的会话号追加到状态目录根的 `member-sessions.jsonl`：运行时、编组 ID、成员键、引擎种类和会话号，不含标题、正文和路径。它只留在本机（权限 0600），只用来算编组累计，不进报告、`--json` 输出和问题上报。写不进时 `clean` 保留任务目录（加 `--force` 也一样），其他命令只告警。

`report --history` 加 `--repo` 只列当前目录所在仓库的记录；当前目录取不到仓库标识时结果为空，不会退回全部。旧版本写下的行没有拆分，照常列出。

`report --history` 不需要宿主运行，列出每个任务的结束时间、是否通过、轮次、审查失败次数和金额，有每轮数据的任务在下面逐轮列出金额（旧记录没有，照旧显示），末尾给出总金额与“总金额 ÷ 通过数”；有任务缺金额或只是下限时，这两个数写 `≥`。通过指严格验收满足、未豁免，且有送达过的执行交接，带不带 `--force` 都一样。合并、变基或删掉工作树之后清理，证据对不上，只能加 `--force`；这时小结记下缺口只来自代码变化或目录读不到、各必需项最近一次证据都是通过（`strict.snapshot_gaps_only`），列为“最近证据都通过，但与清理时的代码对不上或目录已不在”，`--json` 单独计数为 `passed_then_changed`（`passed` 不含它），“总金额 ÷ 通过数”把两类都算作通过并写明其中几个是后一种。它不保证这些证据针对同一份代码，也不代表之后的改动已审查。升级前写下的、有缺口的强制清理行没有这一项，仍算强制清理。其他任务单列，金额照样计入总数。金额用清理时存下的值，不按新价重算。同一编组时段重叠的任务按上面的规则拆分用量；只有拆不开的一对（含旧版本写下的行）才在列表中标记并在总额旁注明。`down` 之后编组无法再清理，要保留小结请先运行 `clean`。

### 耗时拆分

总耗时沿用上面“用时”的口径。判定只用台账和会话记录里的时间与结构字段，`report` 与写历史时才计算，面板不计算。

- **在干活**：请求在途，并且该成员会话的一轮还没结束，或它起的后台命令还没结束。读不到轮次的引擎（agy、pi、Qoder）按请求在途估算，并列出成员。后台命令没有结束记录的时段归“其他”。会话记录缺失或有坏行的成员，其在途时段归“其他”，并列出成员。
- **执行与修复**：Worker 在干活算执行。只有证据表明是返工才算修复：该 Worker 上一份执行交接之后、这一份之前，出现过指向它的审查 fail，或它自己的 fail / BLOCKED，并且派这一份时仍未解决：同一成员之后对同一份交接给过 pass 即清掉它此前的 fail（另一位的 pass 不算），BLOCKED 在该 Worker 对同一请求 DONE 后清掉。审查 fail 尚未通过时，Owner 发给同一 Worker 的补充消息从送达起也算修复，直到同一审查者对这份交接给出 pass；新交接带 `replaces` 时，被替代那份上没解决的 fail 同样算。

  修复只按台账里的证据算，是估计值。可能偏少：自动代码审查、CI 或用户提出的问题（除非有成员把 fail 写进证据行），审查回报没附证据行，一次 fail 分两份交接修时的第二份，补充消息指向较早的交接，接手交接没送达又换了新版。可能偏多：换另一位 Advisor 复核通过（原 fail 不清），补充送达时原功能还没做完，合并终审的 fail 指向两个 Worker 而只修一个、复审的 `reviews` 又只列修复交接（列全原来几份就不会）；没写 `execution_request` 的普通请求也归该 Worker 最近一份交接，那份算修复时它也算。
- **审查**：Advisor 在干活且没有 Worker 在干活。执行、修复期间同时有审查的秒数，以及执行期间同时有别人在修复的秒数另列，不参与相加（同一刻只记进执行）。
- **Owner 停下后等到用户发言**：没有成员在干活，Owner 的一轮正常结束，这段空档由用户发言结束；另计 AskUserQuestion、ExitPlanMode 从提问到答复。空档由 Nakama 消息、后台通知或定时任务结束，Owner 有没结束的后台命令，Owner 引擎读不到轮次或记录有缺失时，归“其他”。它不表示用户拖了多久。
- **等其他成员**：没有成员在干活，且有消息已登记、后来才送达，或有 BLOCKED、PAUSED 请求在等恢复。
- **其他**：以上之外。能证明 Owner 在处理的部分另列。

`--json` 的 `time_breakdown` 字段：`total_seconds`、`execution_seconds`、`repair_seconds`、`review_seconds`、`waiting_user_seconds`、`waiting_member_seconds`、`other_seconds`，从属数字 `execution_with_review_seconds`、`repair_with_review_seconds`、`execution_with_repair_seconds`、`other_owner_seconds`，以及可省略的 `estimated_members`、`unreadable_members`。

### 问题清单

`report --team <id> --task <task_id> --findings` 只列本任务登记过的事实，供 Owner 交付前写改进建议；程序不下结论、不归因。它只输出清单，不输出小结，只读台账、回报正文和拒绝记录，不读会话记录、不对仓库取快照。跨编组行不计。除“被 `send` 拒绝”只有成员、种类和次数外，每条带请求号：

- **未通过的结果**：任一成员已送达回报与声明消息（如 Owner 自审）里的 fail / blocked 证据行；同项此前通过过的，附最近一次通过的请求号与快照是否相同。已回复但没附证据行的审查单列为“未记录结果”。
- **受阻**：BLOCKED 与 CONTEXT_READY 回报。
- **后续执行交接**：每个 Worker 首个执行交接之后的（不含已替代、已取消、从未送达的）。上一个执行交接之后出现过 fail / blocked 证据或 BLOCKED 回报的逐条列出并写明之前最近一次，其余只给数量；这里计本 Worker、Advisor 与 Owner 的回报，其他 Worker 的不算（历史小结的 `followups_after_failure` 同一口径）。
- **执行交接送达到首次送审**：每份已送达的执行交接到首次审查请求送达的时长、其间没有任何在途审查的时长，审查请求在 DONE 之后才送达的另给 DONE 到送达的时长。审查请求指 Owner 带 `reviews` 发给 Advisor 的请求，设计咨询不算。从未送审的：已 DONE 的算到台账末行，其余只写“尚未送审”。
- **迟到与没送到的补充消息**：Owner 发给有在途执行交接的 Worker、本身不是执行交接的消息，首次登记到送达满 10 分钟的列时长；一直没送到的单列，不给时长。被 hook 拦下的附 `hook_blocked`。
- **同一请求多次回报**、**同一项同一快照先 fail 后 pass**。
- **被 `send` 拒绝**：同一成员、同一种类达到 2 次；同名任务以最后一条成功写入的清理标记为界，之前的拒绝不计；0.2.16 及更早的清理没有标记，之后复用同一编组和任务名时，旧拒绝仍可能计入。

**裁决**单列有效的 `ruling` 声明：声明消息的请求号、验收项和理由（`--json` 字段 `rulings`），不算问题，文本和 JSON 都给全部。有效与否沿用 `accept` 的判定：已取消、被替代、无效的不列；同一 Worker 换了带新索引的执行交接后，旧交接上的 `ruling`（`accept` 记为历史）仍列出。内容相同的重复声明只列一次。

发给 Advisor 的请求没写 `reviews`、已回复且所有答复都没附证据行时，另列请求号与答复号。程序分不清是漏填还是设计核对（后者属正常），不算问题；`--json` 字段为 `advisor_answers_without_reviews`。

Owner `self_review` 声明里的 `result` 与证据行同样计入。“同项”指同一 Worker 组内的同一 id；Advisor 的结论归到其审查请求 `reviews` 所引交接的组（不含 `/` 的短号按本任务解析）。有消息正文而没有台账的任务注明清单不完整（`ledger_missing`）。

除“裁决”外，文本每类最多 10 条，`--json`（自带 `schema`）给出全部。仍有未结请求、或有记录读取失败时会注明清单不完整。

`send` 因正文结构化块不合规（`evidence`、`acceptance`、`declaration`）、`backfills` 不成立或内联声明请求号不符（`self_ref`）而拒绝时，在状态目录根的 `rejections.jsonl` 追加一行：时间、运行时、编组、任务、收发成员键、种类和版本，不含标题、正文、路径与报错原文。`clean` 删除任务目录成功后，若该文件已存在，追加一行清理标记（`"cleaned":true`），之前的拒绝不再计给同名任务。文件权限 0600，只供本机查看；写不进不影响 `send`。跨编组发送不记。

历史小结另记后续执行交接数（`followup_handoffs`）及其中之前有未通过结果的数量、多次回报与重跑转通过的数量、各种类被拒次数（`send_rejections`；拒绝记录读取失败时为 `null`，区别于没有记录的 `{}`），以及仓库标识 `repo`（Git 公共目录路径的散列，同仓 worktree 一致，非 Git 目录为 `null`）和 `time_breakdown`（见“耗时拆分”，算不出时省略）。

## 用量统计

`nakama usage [--json]` 只读汇总全部在册编组当前任务（有未答复请求的那个；否则最近一次新请求发出时间最晚的那个，补投、回报和状态更新不算；没有任务的编组给编组累计）的交接次数、对话次数、token 和费用，再给一个“今天合计”。不做严格判定，不写任何状态或成员记录，也不联网取价。

- 交接、token、费用与同一任务的 `report --json` 一致：同一套时段、归属和单价。
- **对话次数**是真人发给编组任一成员的消息数，从同编组上一个任务台账的末行算起（没有上一个任务则从建组起），所以提需求那句也算；任务结束后、下一个任务开始前的话仍算当前任务。工具结果、子代理、客户端的命令与通知、Nakama 的投递和初始化提示、长任务恢复提示都不算。只支持 Claude Code 和 Codex；其他引擎的成员给原因，不记 0。
- **编组累计**用于没有任务的编组：从建组到现在全部成员（含换过的）的用量，交接与对话同样累计；已清理任务以历史小结为准，不与会话记录重复计；时段重叠且至少一条由旧版本写下的小结改从记录算，记录读不到才沿用（`summary_overlap`，可能重复）。小结里有用量、却查不到会话或在小结时段内读不到任何记录的成员标下限（`no_session`）；例外是加回的小结彼此重叠、可能重复计算时，该成员和编组合计都不标下限，原因记 `summary_overlap`，同时缺会话记录的另记 `missing_records`。没用过显示 0，读不到才显示 `—`。
- **今天合计**是本机零点起全部编组成员会话的用量（含已解散的编组、停用实例的旧会话和不属于任何任务的闲聊），按文件去重、按消息 id 合并，不等于各任务相加。
- 读不到的值是 `null`（表格里显示 `—`），不是 0；只读到一部分、有未计价模型或不支持的引擎时是下限（表格里加 `≥`），`reason` 给出原因码。

`--json` 的顶层是 `schema: 1`、`as_of`、`today` 和 `teams[]`（`input`、`scope`（`task` 为当前任务用量，`team` 为编组累计）、`handoffs`、`talks`、`tokens`、`cost_usd`、`lower_bound`、`reason`、`members[]`）。

## 中途增减与替换角色

初始化后，在锚点或任一成员的 pane 按 `prefix+u`（Rex：`nakama_pick`），或在编组面板里按 `m`，可以打开 `nakama：管理编组 <id>`。输入无效时会提示并重新询问，任何提示处都可按 Ctrl-C 取消。菜单里的错误会保留到你按回车，包括 Herdr 返回的错误。

| 操作 | Worker | Advisor |
| --- | --- | --- |
| 添加 | `n` | `a` |
| 移除 | `r` | `x` |
| 替换 | `w` | `v` |

同一角色有多人时，在菜单里填成员编号（如 `W2`）。用 `nakama add / drop / swap --team <id>` 时，`swap` 和 `drop` 用数字指定实例（如 `--instance 2`）。按提示选择引擎并确认。按 `i` 可以继续建组、初始化或补发待投的 `[TEAM_UPDATE]`。按 `c` 清理任务目录。

每组有 1 个 Owner、1–4 个 Worker 和 0–4 个 Advisor。Owner 不能替换，最后一个 Worker 不能移除。默认有 1 个 Worker，选了 Advisor 引擎且没有填 `none` 时默认有 1 个 Advisor。人数限制只看当前成员，实例编号可以超过 4。新 pane 只在锚点所在的标签页打开，无法核实时操作停止。

- **重绑与解散**：同一个菜单里，`b`（重绑）只在锚点或某个成员看起来是重绑候选（重启后，或运行期 session 变化后）、或有未完成的重绑计划时显示；`d`（解散）始终显示。见“电脑或 Herdr 重启后恢复编组”和“解散编组”。
- **锚点 pane 已关闭**：建组后锚点只是查组入口与 split 起点。锚点 pane 被关闭后（`pane get` 报 `pane_not_found`），只要至少一名、且每名已初始化成员的身份仍与记录一致，`add` / `swap` / `drop` / `init` 照常执行，并提示一次锚点已关闭；Worker 没有前序同类成员时改从 Owner 向下 split。`status` 的锚点 `binding=closed`，管理菜单一进入就提示。有成员身份变化（例如 Herdr 重启后）时拒绝并提示先 `rebind --preflight`；锚点 pane 存在但 terminal 或身份不一致时仍按原样拒绝。

### 新成员什么时候能开始工作

- **两步完成**：`add` / `swap` 只创建 pane 并启动新实例；核对新实例的模型与授权后按 `prefix+i`，`init` 初始化新角色，再向其余在册角色各投递一次 `[TEAM_UPDATE]`（最新映射加该角色的新分工规则）。`drop` 没有新实例，直接投递。
- **只通知空闲角色**：`[TEAM_UPDATE]` 只投给身份核验通过且 idle/done 的角色；忙碌或被对话框阻塞的角色保留待通知标记（`status` 显示 `team_update=pending`），空闲后重按 `prefix+i`。这类延后只是警告：`drop` 与 `init` 仍以 0 退出，并提示重跑 `init`；真失败（身份漂移、投递结果不明）才非零退出。待投的 `[TEAM_UPDATE]` 不拖住 phase：成员全部初始化即为 `initialized`，但交接要等待待投的更新投出后再投递。 `init` 或 `drop` 只因对端忙而延后、且待投成员的引擎空闲可靠时，会后台派生 `init --wait-idle 30m`：锁外等这些成员空闲（他们压缩、在忙或等你答复的时间不计入，从开始等起最晚 24 小时停手），再走正常 init（身份核验与门禁不变）。投递前对方又忙起来时，放开编组锁接着等，期限不变，已投到的成员不重投。没有排队记录的重试（Herdr 上即如此），派出之后编组有变动（`add`、`drop`、`swap` 或任何重绑）时不发送任何输入，提示重跑 `init`。Rex 上有排队记录的重试，同一批、只换了终端的重绑之后仍会接着送；UNKNOWN、未初始化、stale 或超时即退出，不重试。在 Rex 上，上一批的等待者还在时编组又有变动，会为新一批另派一个，等前一个退出后接着等。引擎不可靠或等待超时，仍需手动重按 `prefix+i`。
- **旧实例**：被替换或移除的实例记入状态的 `retired`，其 pane 不关闭、不改名、不再收到插件输入。替换 Worker 前请确认旧 Worker 已停止写入，之后自行处理该 pane。
- **实例号不复用**：新实例为 `W2`、`A2`…，任务名为 `<prefix>_execute2`、`<prefix>_advisor2`…；首个实例沿用原名。
- **前置条件**：编组处于 `initialized`；或 `launched` 且全部成员已初始化、冻结了身份、未 stale，或尚无成员初始化（建组后、从未 init 的组可直接 `add` / `swap`；部分初始化的组不行）。`drop` 另接受成员未稳定的 `launched` 组，用于移除初始化失败的新成员、没有未确认副作用和未完成的 rebind，且 `protocol.md` 与上下文文件的 hash 未变。
- **中断恢复**：变更中途失败时编组停在 `phase=changing`，`init` 会拒绝；核对后重跑同一命令或 `up` 补齐。

## 任务目录与清理

Herdr 编组的任务目录是 `<项目目录>/.nakama/<编组ID>/`。Rex 和 Orca 分别用 `.nakama-rex` 和 `.nakama-orca`。Nakama 会把路径写进编组状态和各角色的初始化提示词。`.nakama/.gitignore` 的内容为 `*`，默认不会在 `git status` 和 diff 中看到这些记录。

- **用途**：成员之间的每条消息在这里各是一个文件。`nakama send` 首次使用时创建 `<task_id>/` 子目录，把每条消息写成 `<成员键>-<序号>.md`（如 `O1-000.md`、`W1-003.md`），开头是消息头和关联字段，其后是完整正文；另有 `ledger.jsonl` 记录每一次投递尝试；新版本写入的投递行带 `wait_ms`（投递前等待收件人状态的毫秒数，不含 prompt 本身）；升级前的历史行没有该字段。消息文件写入后不再修改。中途加入或替换的角色从这里读取最新交接。见“成员间消息”和[共享协议](../prompts/zh/protocol.md)。
- **目录丢失**：记录的任务目录被删除后，`status` 显示 `task_dir=<路径> missing`（路径存在但不是真实目录则为 `not_dir`）并 WARN，`send` 报错说明台账与正文无法恢复。路径缺失时 `init` 会重建空目录（含 `.gitignore`），之后用新的 `task_id` 继续，旧 req 不可补读；被符号链接或文件占位时只报告、不动它。任何活跃编组的任务目录都不要直接 `rm`，只用 `clean`。

### 清理前要确认什么

任务完成后，Owner 会告诉你记录放在哪里，只有得到明确授权才会清理。请先确认所有请求都已处理完，插件无法替 Owner 判断。核对和删除分两步执行，最后一次比对台账后写入的内容可能来不及检查。

1. 在管理菜单按 `c`，或运行 `nakama clean`，查看各任务目录的文件数、大小和最后修改时间。
2. 输入编号并确认，任一编号无效时整行重输。也可以用 `--team <id> --task <task_id>` 指定任务，或用 `--all` 选择全部。非交互环境还要加 `--yes`。
3. 删除前，`clean` 会按 `accept --strict` 的规则逐项核对（ACC-38）。有缺口的任务会保留，命令列出原因并以非零状态退出。升级后只加 `--yes` 的脚本也可能失败。先运行 `accept --strict`，补齐交接记录或安排缺少的审查，再重新清理。台账丢失（不存在、为空或只剩空白）而消息正文还在的任务同样保留，先恢复台账，确需删除加 `--force`；一次删除中途失败、只剩正文时也是如此。

**历史小结。** 删除前 `clean` 先写一行小结（见“历史小结”）。小结生成或写入失败时保留该任务目录、继续处理下一个；加 `--force` 时告警后照删。

**哪些情况会阻止删除？** 只要 Worker 或 Advisor（含已停用的实例）仍在工作、处于阻塞状态或无法查到状态，默认就不会删除。清理只涉及编组状态中记录的任务目录的直接子目录，不跟随符号链接。

**仅在接受删除未验证工作的风险时使用 `--force`。** 它会先列出缺口，再跳过成员空闲检查并删除记录。强制删除不代表验收通过，仍需确认、加锁并检查目录安全。

**旧任务有一条例外。** 以下条件全部满足时，即使没加 `--force`，也会在输出 WARN 后实际删除该任务。

- 旧编组没有规则快照且 `RulesSHA256` 为空，或已校验快照里的 Owner 规则不含 `--strict`。
- 所有实际执行的交接都没有索引块。
- 台账可读且没有坏行。
- 缺口仅有 `no_index` 或 `handoff_without_block`。

新编组、快照不可读或台账有坏行时都不适用。更早创建、没有任务目录的编组仍直接在消息里传递正文。

## 成员间消息

各角色用 `nakama send` 投递业务消息，不再手写 `herdr agent prompt`；完整命令行（已填好状态目录和编组 ID）写在每个角色的初始化 prompt 里。

- **一次发送做什么**：分配请求号 `<task_id>/<成员键>-<序号>`：取本成员在任务目录文件与台账里用过的最大序号加一（没送达的、台账坏行里认得出的也算），正文被删掉后不会复用原号；台账或任务目录读取失败、或序号已到上限时拒绝发送。然后写入消息文件，核验收件人的冻结身份，再投递一条只含消息头、关联字段和 `file=<路径>` 的 prompt。`--reply sync` 最多等待 120 秒，然后输出收件人最近的回复。
- **大小限制**：正文超过 16KB 提示改传路径；超过 64KB 拒绝发送，消息头（标题与全部 `--set` 合计）超过 2KB 也拒绝，二者都在分配请求号前检查，不留消息文件和台账。`--reply sync` 的回读只保留最后 16KB，并给出完整读取的命令。

### 恢复中断的请求

- **恢复守卫**：恢复控制（带 `resumes`、不带 `status`）所指的暂停/阻塞事件仍为 `NOT_SENT` 时拒绝，且在分配请求号前检查，不留消息文件和台账：先结束本轮，收到该事件的通知后再发恢复。事件为 `UNKNOWN` 时只警告，先用 `herdr agent read`（Rex、Orca 编组用提示里给出的命令）核实是否已送达，然后放行。
- **恢复字段自动补齐**：恢复控制已消费后，回报若漏带 `resume_req` 与 `resumes`，`send` 按台账补齐；显式填成其他值则拒绝，不写消息。原请求未处于等待恢复、或无已消费的恢复控制时不补、不报错。
- **回报填成恢复控制号**：`--responds-to` 指向恢复控制时，若它正是原请求当前已消费的恢复，`send` 自动改为原请求号、补齐 `resume_req` 与 `resumes`，并输出一行说明；控制已过期或未确认送达、原请求已结清或被取消、版本或方向不符时拒绝，写明原请求号，不写消息。不接受某条恢复时，发不带 `--status` 的普通消息。
- **恢复控制被 hook 拦下后回报原请求号**：你在收件人 pane 按回车送达了那条恢复控制时，`send` 先补记它，回报才计入。证明不了已送达、或能证明的不止一条时不补记，回报照常登记并提醒先核对那条恢复消息。这样登记的回报没有恢复字段，之后 `--resend` 它会被拒绝，请重新发一条回报。用 `replaces` 换掉已生效的恢复控制后，回报填两个控制号都会被拒，提示里给出改用原请求号的写法。

### 收件人忙或消息没送达

- **收件人不可用时**：只有 idle/done 的收件人会收到输入。working 时最多等待 60 秒一次；仍在 working、blocked、unknown 或身份漂移时不发送任何输入，命令输出 `delivery=NOT_SENT` 并以非零退出。消息和请求号保留在磁盘上，之后用 `--resend <req>` 投递同一条消息，或在后台运行 `--resend <req> --wait-idle <时长>`（1s–60m；收件人等待用户答复即 `awaiting_user` 的时间不消耗时长，累计上限 24 小时）：它在锁外等收件人空闲（收件人处于 long-task 压缩窗口时轮询压缩锁），只补投最后结果仍为 `NOT_SENT` 的消息，已送达即退出，结果不明则停下。后台补投只认首次发送时冻结在台账里的收件人与发件人身份，并在提交前确认该请求及其关联的执行请求未被取消、替代或失效（取消还没送达也算；替代没送达时旧请求本身不再投递，它的补充照常投递；替代成链时末端送达后更早的都作废；人工 `--resend` 没送达或结果不明的消息与 `status` 用同一判断，补投输入前再查一次，仍需要时另发一条新消息；结果不明的作废消息，确认没送达后运行一次 `--resend`，只记为 `NOT_SENT`、不投递，之后不再列入“需要你”、也不挡自动收起；跨编组的消息同时收掉收件编组收件箱里的在途记录，收件箱已记为送达、发件侧还是结果不明的，只把发件侧补记为 `SENT`，不投递，再运行也不重放；收件箱有坏行时两侧都不改，先处理坏行）；空闲状态不可靠的引擎（Pi、Qoder、agy）拒绝后台补投。同一请求号的首次发送、显式重投与后台补投经请求尝试锁串行（锁文件在插件状态目录），所以首次发送仍在等待时启动的后台补投不会重复投递。发件人自己仅会话 ID 漂移（pane、terminal、任务名都不变）时，新建消息仍登记为 `NOT_SENT`（`note=sender_identity_drift`，`sender` 记录观测身份），不投递并以非零退出；先运行 `rebind --team <id> --preflight` 并重绑，再在该 pane 里 `send --resend <req>`。重绑之前对这条消息的 `--resend` 与 `--wait-idle`（含转交）一律拒绝，只有一个例外：登记时上报的会话号确证没有任何 Codex 原生记录、且冻结会话恰有一条时，原发件人身份核验通过后可以核对正文，在自己的 pane 里 `send --resend <req>`（不转交、不 `--to` 改投、不后台补投；收件人忙就稍后再运行；不限上次结果，结果不明时先核对是否已送达）。只有 Herdr 编组会这样登记和通知：Rex、Orca 编组的发件人核验失败时直接报错退出，不登记。**Codex 会话号误报**：Codex 内部线程可能让 pane 上报一个没有任何记录的会话号。以下条件全部满足时，发件人按冻结会话放行并在 stderr 提示：Codex 成员且只有会话号不同；命令在该成员自己的 pane 中运行（只有 `--from` 不算）；`CODEX_THREAD_ID` 等于冻结会话；上报会话没有原生记录（归档与已压缩的也算记录），冻结会话恰有一条；记录目录都可读。任何一项无法核实都按漂移处理。 忙态且收件人引擎空闲可靠时，`send` 已自动在后台补投（`--resend <req> --wait-idle 30m`）；只有提示未派生时才需要手动补投。程序自己派出的补投（含 `[TEAM_UPDATE]` 重试），收件人压缩或在忙的时间也不消耗这 30 分钟：收件人一空下来按原编号送一次；从开始等起最晚 24 小时停手，一切耗时都算在内。手动给的时长就是时长（`awaiting_user` 除外）。Rex 上等待时的问询逐步放慢：前 2 秒每 250 毫秒，之后前台最多每秒一次、后台补投最多每 5 秒一次（程序自己派出的等过 30 分钟后放慢到每 20 秒一次，单个收件人空下来后仍在 30 秒内送出；`[TEAM_UPDATE]` 逐个等待投成员，全部见到空闲后才投）；收件人在压缩时只看本地锁；被草稿、对话框或 codex 尚在活动挡住时，每 15 秒只读一次屏，读到可以了再做完整核对。到了期限即使刚拿到输入锁也不再提交。
- **Rex 重启后接着送**：已经在后台等着补投的消息（含待投的 `[TEAM_UPDATE]`），在你接回编组后安排在后台继续，每次接回重新等 30 分钟（收件人压缩、在忙和等你答复的时间不计入）（别的编组同号请求占着等待锁时，续送进程在这段时间内接着等）；已经在等收件人、等满时长还没送到的，记录随即删掉，重跑 `rebind` 不会再送：按 `status` 提示人工 `--resend`（`[TEAM_UPDATE]` 运行 `nakama init --team <id>`）。到时会最后看一眼收件人：读不到、发现它刚空出来，或发现 Rex 重启过、只换了终端（或接回做到一半）时，记录保留，下次接回再续送。还没轮到等收件人就到时的（例如一直被同号请求或上一批 `[TEAM_UPDATE]` 的等待锁挡着），记录保留，下次接回还会续送。只接续同一条消息、同一个会话只换了终端的成员；换过会话（含换了又换回）、停用、结果不明、已取消或替代的不会自动送。`[TEAM_UPDATE]` 只补原来那一批，期间加人、换人或换批次就停。等到了成员空闲但编组正被别的操作占着时，记录保留，下次接回再送。排队起超过 24 小时不再自动送，下一次接回时列一次，之后消息在 `status` 里仍是 `NOT_SENT`，需要时人工补投；`[TEAM_UPDATE]` 则在待投成员那一行显示 `team_update=pending`，运行 `nakama init --team <id>` 补投。升级前已经排队的消息没有记录，同样要人工补投。你自己运行的 `--resend --wait-idle` 也不写记录：除非自动补投此前已经记下这条消息，否则重启后不会续送，要人工补投。
- **挂着后台命令**（仅 Rex 上的 Claude 收件人）：引擎停在提示符、后台 shell 还没结束时，Rex 仍报 working。会话登记 `sessions/<pid>.json` 的 `status` 恰为 `shell`，且进程、会话与在册身份一致、状态时刻不早于启动、之后没有新的 `promptedAt`、会话记录文件唯一时，`send`（首发、等待与后台补投）按可投递处理；确认框、草稿与压缩照旧拦下，任何一项读不到或对不上都按忙。等待中每 2 秒以内读一次会话登记，不增加宿主问询。这种提交只认会话记录里的本条消息：粘贴前再核一次仍是 `shell`，取不到记录基准就不输入（`record_unavailable`），除被 hook 拦下后的补按外不补按回车；见到本条记 `SENT`，见到被 hook 拒绝记 `hook_blocked`，否则结果不明。同步请求在记录确认后等本轮结束。`status` 与面板对这样的成员写“后台命令还在跑”，面板知道手上是哪件事时前面带任务（`--json` 多一个 `background`），状态值仍是 `working`，不会被自动收起。初始化、`[TEAM_UPDATE]` 与交接提示不放开。
- **被 hook 拦下**：`cc`、`ccenv` 收件人的 `UserPromptSubmit` hook 可能在开始处理后才拒绝输入。发送成功后 Nakama 会读收件人的会话记录确认，最多等 30 秒；见到拒绝就记 `delivery=NOT_SENT`（`hook_blocked`），不会自动补投。同编组 Rex 上的 `cc`、`ccenv` 收件人，如果被拒的原文仍折叠成一个 `[Pasted text #N +K lines]` 留在输入框里，发送进程会等 10 秒再按一次回车，只按一次，不清空、不重新粘贴。只在发送原有的时限内做，且编组、双方成员、请求和输入框都没变；同步请求与跨编组消息不补按。这个时限是固定的，读屏慢或输入框正忙都不顺延。不管按没按，结论都按收件人记录定：已经接收记 `SENT`；混进了别的输入或记录读不全记 `UNKNOWN`；其余保持 `hook_blocked`。按过之后只有看到新的一次拒绝才记 `hook_blocked`，看不到结论记 `UNKNOWN`。读屏到回车之间仍有极小的窗口。被拦下的消息不进“需要你”，也不发系统通知。Claude 会把被拒的原文放回输入框：到收件人 pane 查看原因，处理后在那里按回车即可送达；或先清空输入框（Ctrl-U），再在发件人 pane 用 `--resend <req>` 补投。按回车送达的，`--resend` 只做登记、不会重复投递，收件人回报时也会自动登记。超过 30 秒才出现的拒绝不改台账，只在 `status` 与 `attention` 里提示；请求已被替代、取消或回报过就不再提示。正在补投时也不提示。发送时读不到记录仍按 `SENT` 处理；Codex 等其他引擎和 Orca 编组不做这项核对。被拦过的消息，之后要看收件人记录里有没有那次提交；记录读不到或读不全（打不开、超长行、末行没写完）就是“判断不了”：面板写“核对是否收到消息”，后台补投停下，人工 `--resend` 不投递，只把它记成 `UNKNOWN`（`hook_unverified`）并给出读屏命令。先到收件人 pane 核对：原文还在输入框里就按回车，或先清空；确认未送达，再执行一次 `--resend` 才投递。这次若又没投成或中途中断，下次仍要先核对；记录恢复可读后照记录判断，确定没提交过的请求只按未送达列一次。记录读不到时，收件人本人（身份核实过）发来回报也算送达证据：先把请求记为 `SENT`（`reply_confirmed`），再登记回报。回报当时没送出、之后由本人 `--resend` 补投的也一样；转交或改投的回报不算。
- **投递门**：每次向角色提交输入（业务消息、初始化、`[TEAM_UPDATE]`）前，先取得该角色身份的输入锁 `${XDG_STATE_HOME:-~/.local/state}/long-task/compactions/input/<摘要>.lock`（flock），在锁内重验身份、状态与 long-task 的压缩锁后再提交；long-task 在同一把锁内创建压缩锁，所以“开始压缩”与“提交输入”不会交错。收件人处于压缩窗口时输出 `NOT_SENT`，原因 `compacting`；压缩状态不可读时原因 `compaction_state_unreadable`；锁被长时间占用时原因 `input_busy`。收件人上下文读数 ≥90% 且没有已生效的原生自动压缩时，新请求以 `context_full` 不投递；回报与恢复、取消等控制消息照常投递。Claude Code 收件人对话转入后台作业时，这里的读数与投递的输入都针对作业会话（输入实际写入作业 transcript）。 Claude Code 收件人停在等待用户答复的对话框（提问、权限确认、文件夹信任）时返回 `awaiting_user`，不发送任何输入，也不代答。草稿、视口未回到底部或无法识别编辑器时返回 `input_draft_or_unknown`。处理草稿并回到底部后可重试。当调用者所在的 pane 就是投递目标（例如在 Worker 自己的 pane 里前台运行 `init`），该 pane 在 nakama 运行期间不会空闲，投递会被拒；此时报错还会提示改在其他 pane 运行 `nakama init --team <id>`，或在后台运行：`herdr agent wait <角色> --until idle --until done && nakama init --team <id>`。Herdr 0.9.5 分开执行读屏与提交，同时键入仍有竞态。
- **投递状态**：`SENT`；`NOT_SENT`；`UNKNOWN`（prompt 命令失败且无法证明输入是否送达，重投前先用 `herdr agent read`（Rex、Orca 编组用提示里给出的命令）核对）；`SYNC`（`--no-deliver`：只记录、不反向投递的同步答复；回复异步请求时带它会被拒绝）。prompt 发出前先记为 `UNKNOWN`，所以进程被杀不会把一条可能已送达的消息留成未发送。
- **通用转交**：由作者以外的成员执行 `--resend <req> --to <成员>`，消息原样转交，消息头多出 `relayed_by`。Worker → Advisor → Owner 的代收不再作为策略使用。

### 核对发件人和未结请求

- **发件人**：pane 等于 `HERDR_PANE_ID` 的成员。只有拿不到该变量时才需要 `--from`；两者都有时必须一致。
- **`status`**：对每个有台账的任务输出消息数和未结项：还没有 `DONE` 答复的请求（`WAITING`、`BLOCKED`、`PAUSED`），以及最后一次投递为 `NOT_SENT` 或 `UNKNOWN` 的消息。原请求已经结清的提醒或恢复控制不计入：该行写“原请求已结清，无需补投”（`--json` 里是 `settled`），后台补投也不再投它。没送达的进度消息（带 `responds_to`、状态不是 `DONE`/`BLOCKED`），早于其请求最终回报（`BLOCKED` 能恢复，不算）登记的，或请求已取消、替代的，同样按结清处理；最终回报之后发的更正、追问，以及没送达的终态回报本身，仍要补投。这个视图由台账推导；请求是否结清仍由各角色按协议裁决。未送达消息之后附一行提示，给出可补投的成员和 `--resend` 命令。`NOT_SENT` 与 `UNKNOWN` 的提示都先要求确认原 `send` 已结束并重跑 `status`；`UNKNOWN` 仍为 `UNKNOWN` 时再用 `herdr agent read`（Rex、Orca 编组用提示里给出的命令）核对。收件人未初始化时提示先完成 `init` 并重跑 `status`；身份待核对（stale 或缺失）时交 Owner 核对。补投者或收件人已不在册时不给命令。收件人绑定为 `candidate`（`status` 里的 `binding=`）的 `WAITING` 请求，在该行下面也会挂一条提示：其回报会被发送端拒绝；这条提示不计入 `open`，指向 `rebind --team <id> --preflight`。回报的 `handoff` 等于请求的 `handoff` 才算答复；请求没带 `handoff` 时不按版本过滤。提示只作建议，不会自动补投。
- **跨编组消息（Owner ↔ Owner）**：Owner 可用 `--to-team <编组>` 与同仓其他编组、或[你授权过的关联仓库](#授权关联仓库跨组同步)编组的 Owner 做信息同步（同仓指同一 git 公共目录；取不到仓库标识的一律拒绝），且收件编组的 Owner 须已 init 并有冻结身份。消息不授予任何写入、审批或部署权限，Worker 与 Advisor 不能使用。请求带 `--reply async`；回复带 `--responds-to <req>` 与 `--status DONE|BLOCKED`，且仅当回复方收件箱里有对应的入站 async 请求时才接受。发件方台账记收件人为 `<编组>:O1`；收件编组任务目录下的 `.inbox/` 保存入站行（`From=<编组>:O1`）与正文副本，按 (From, Req) 取末行。投递、`--resend` 与 `--wait-idle` 与编组内消息规则相同，但跨编组消息只能由原发件人自己的 pane 重投（拒绝 `--from`、`--to` 与其他发件人）。收件编组不再同仓、或等待期间收件人身份变化，都不投递。只有请求附带回复指引。已送达的 `BLOCKED` 回复使请求显示为 `BLOCKED`；之后收到 `DONE` 才结清。写入顺序如下：在途行在提交前写入收件箱，若该写入失败则不提交，发件方记 `NOT_SENT`。终态行在提交之后写入；发件终态行是权威，收件箱终态行写不进去时只输出告警。补记按回车送达的消息时顺序相同；之后原发件人再运行 `--resend`，发现发件方已记 `SENT`（`pane_submitted`）而收件箱没跟上，只补写收件箱，不会重复投递。收件箱终态行写不进去时的告警会说明这一点。反过来，发件方仍是 hook 拦下的 `NOT_SENT`、收件箱停在在途，且证明不了用户提交过时，`--resend` 不投递并非零退出，需到收件人 pane 人工核对。收件箱末行仍是在途的条目，`status` 以 `UNRECONCILED <from> <req>` 单列，不计入 `open`。发件方的 `status` 在收到已送达的 `DONE` 回复之前把请求显示为 `WAITING`（已送达的 `BLOCKED` 显示为 `BLOCKED`），只有 `DONE` 才结清；收件方的 `status` 输出 `inbox: inbound=<n> open=<m>`。`status --repo [--team <编组>]` 列出同仓的全部编组（每编组一行）；状态文件损坏时只在 stderr 报告该项，不中断列表。收件箱台账里有解析不了或缺 `req` 的行、或台账读不出时，`status` 在 `inbox:` 行之后、`status --repo` 在该编组下（已关闭的编组也写）提示跨编组请求的状态可能不准，写明坏行数和首个行号（读不出时只写读不出），不输出原文；请求状态仍只按有效行推导。Worker 与 Advisor 看到的 `status --repo` 不带这个提示。
- **不取锁**：`send` 只读编组状态，不取 team 锁。请求号用排他的硬链接分配，所以被中断的 `send` 不会留下卡住整个编组的遗留锁。
- **没有任务目录时**（`.nakama` 路径是符号链接）：`send` 拒绝执行，各角色按协议回落到正文内联。
- **focus（关注点，试行）**：`send --set focus=<值>` 可为请求附加领域关注点（如 `security`、`ui-a11y`），只由 Owner 设置，不改变角色、写入范围或授权。正文须有「关注点」节：整份请求合计 3–5 个具体术语，每项含可验证行为、阈值（有则写）与验收，不用“更好用”等感觉词。写法借鉴 [product-words](https://github.com/sorrycc/product-words)（CC-BY-4.0），此处仅致谢，未复制其词表。试行期间按真实任务的使用反馈调整措辞或机制。

- **正文块预检**：消息写入台账前，`send` 按 `accept` 的规则校验正文中的 `nakama-evidence`、`nakama-acceptance`、`nakama-declaration` 块，并额外要求 `env` 为 `local` 或 `review` 的证据行带完整 `snapshot` 对象、`result=pass` 的行 `check` 非空、控制消息（带 `resumes` 或 `execution_request`）不得携带索引块。格式错误时逐条给出原因（块类型、文件:行、原因）：不投递、不建任务目录、不写台账行。`--resend` 不再校验。另外两种情况也拒绝：带 `--status` 的回报里，有证据行独立成行且在所有代码围栏之外（它不会被登记；跨编组消息不检查）；声明的 `handoff`、`target`、`evidence` 不是本任务台账里合适的请求号（`handoff` 填交接的请求号，如 `op/O1-022`，不是版本号；`evidence` 只能填一个请求号）。新发的执行交接正文没有 `nakama-acceptance` 块时照常发送，`send` 在 stderr 提醒一行：该交接送达后不补录索引，`accept --strict` 会报 `handoff_without_block`。提醒给出请求号和补录办法（等它送达后，在发给同一 Worker 的下一次交接里附索引块并加 `--set backfills=<请求号>`，没有后续交接时单独补一次；改派给其他 Worker 时按 `accept --strict` 的提示补录）。新发的审查请求另有一项提醒：任务里有带索引项的执行交接，而 `reviews` 里某个编号归不上审查证据（填成回报号、台账里没有，或整个 `reviews` 没有一个可用，索引已被取代的旧交接不算可用）时，stderr 提示一行，写明该改填什么。只提醒：投递、台账、退出码不变，不检查是否列全，`--resend` 不提醒。
- **停滞提示**：`status` 对空闲且有未结请求（已送达）的 Worker 或 Advisor 行追加 `stalled=<N>m`，并在 stderr 输出一行 WARN。空闲判定要求引擎的 idle 可靠，且不在压缩窗口内。起点取转录修改时间与请求送达时间（或已消费的恢复控制）中较晚者，因此刚派发的请求不会误报。成员已对某条请求或更晚送达给他的请求写过最终回报（不论是否送达）时，这条不再用来判停滞，面板、`status`、`attention` 同一口径；作废的回报不算。回报已写好但还没送到时（`NOT_SENT`），`status` 在该消息下写明谁对哪条请求的回报在等谁、对方现在什么情况（上次因为在等答复没投进去的照此写明）：后台补投进程还在就写“后台会自动补投”，不给命令；已停或失败才给回报人运行的 `--resend` 命令，两种情况都不要重新派活。结果不明和被 hook 拦下的照原提示。请求恢复之后，恢复前没送到的旧回报在 `status` 里写明不用补投，不给命令，`attention` 不再列它。不会自动投递；可补发 `CONTEXT_RESUME` 或询问进度。

## 代码快照

`nakama snapshot --repo <路径> --base <rev> (--paths p1,p2 | --all)` 输出一行 JSON。只读：不写任何文件；`git` 在 index 的临时副本上运行（保留修改时间），因为 `git diff` 可能刷新并回写真实 index，副本用后删除。`--repo` 必须是 Git 工作树根目录；`--paths`（逗号分隔，相对根目录）与 `--all` 必须二选一。`--paths '*'` 与 `--all` 含义相同；`*` 与其他路径混写时原样交给 Git。

`nakama evidence --id <id> --result pass|fail|blocked|not_run --check <说明> --env <env> [--repo <路径> --base <rev> (--paths p1,p2 | --all)] [--artifact <路径>]` 输出一行 `nakama-evidence` 块用的证据 JSON。只读：`local`、`review` 行（以及给了 `--repo` 的行）的快照与 `snapshot` 同源计算；`--artifact` 记录文件的 sha256（相对路径相对当前目录解析）。`ci` 须写明 run，即 `ci:<run>`。输出前按 `send` 的规则自检，可直接贴进块中。

- `repo`：realpath 绝对路径；`base`、`head`：`<rev>` 与 `HEAD` 的完整 SHA；`paths`：传入的列表，`--all` 时为 `"*"`。
- `patch_sha256`：`git diff --binary --full-index <base> -- <paths>`（`--all` 不带 pathspec）stdout 的 sha256，流式计算，覆盖相对 `base` 的 staged 与 unstaged 改动。默认 Git 配置下结果与 `git diff --binary --full-index <base> -- <paths>` 逐字节一致；命令额外固定 `--no-color --no-ext-diff --no-textconv`，使 color、外部 diff 与 textconv 配置不影响结果。LFS 这类 clean filter 仍会执行。
- `untracked`：所有 untracked 文件（按路径排序）及其 sha256：普通文件取内容，符号链接取 `readlink` 目标字符串（不跟随），其他类型报错。
- 被 `.gitignore` 忽略的文件（含 `.nakama/` 任务目录）不计入。任一 `git` 调用失败、`base` 无法解析或 `--repo` 不是工作树时以非零退出。

取证之后把当时未跟踪的新文件原样提交，证据仍算匹配：`accept` 在 index 副本里把这些文件移出后再比一次，不改真实 index 和工作树。其他任何内容变化仍是过期。快照不记文件权限和类型，只改权限、或把符号链接换成内容等于其目标的普通文件，这一步识别不出来；只 `git add` 未提交的同内容文件也算未变。

它只是证明两个时间点之间“代码未变”的指纹，不代表验收结论。

## 验收视图

运行 `nakama accept --team <id> --task <task_id>` 查看验收结果。这条命令只读。要判断交付前还有没有缺口，加上 `--strict`。

| 模式 | 输出与退出码 |
| --- | --- |
| 普通 | 没有索引时只输出“本任务未启用验收索引”。有索引时逐组列出结果和汇总，以“最终裁决由 Owner 作出”收尾。只要生成报告就返回 0，即使有失败、阻塞、未知结果或索引不完整。 |
| `--strict` | 在普通报告后追加严格检查结果。没有缺口才返回 0，否则返回非零并逐项给出补救建议。 |

Nakama 把交接包中的 `nakama-acceptance` 和已送达回报里的 `nakama-evidence` 逐项对应。每项分别列出结果（`pass`、`fail`、`not_run`、`blocked` 或缺少证据）和有效性（`match`、`stale`、`unknown` 或 `external`）。报告不会输出 ACCEPTED。`effective_failure`、`no_valid_pass`、`request_open`、`waiver_unconfirmed` 等缺口代码见 `spec/v1/08-acceptance.md` 的 ACC-37。


### 验收清单和证据怎么对应

- 索引行（交接包中的 JSON Lines）：`{"id":"gate","required":true,"via":"local|ci|browser|manual|review","scope":{"repo":"<工作树根绝对路径>","base":"<rev>","paths":["cmd/nakama"]|"*"},"ref":"<条款>"}`。行格式错误、`id` 重复或块未闭合会以 `file:line` 报告并使索引标为不完整；其余可读项照常判定。
- 证据行（回报中的 JSON Lines）：`{"id":"gate","result":"pass","check":"go test ./...","env":"local","artifact":"<路径>","artifact_sha256":"<hex>","snapshot":<nakama snapshot 原样输出>}`。`env` 为 `local`、`ci:<run>`、`browser[:x]`、`manual[:x]` 或 `review[:x]`，`via` 为冒号前的部分。本地证据不能填补 browser 项。
- 只有针对 Owner→Worker 合格交接（异步、带 `handoff`、已送达）的回报才计入；发给 Advisor 的交接即使带索引块也不生效；预热请求与无 `handoff` 的请求不提供索引，也不能填入。编组中没有 Advisor 时，review 项在普通报告中保持缺证据，由 Owner 裁决。普通报告只列出缺证据，不改变退出码；加 `--strict` 才把这些缺口追加为失败项，并允许合格的 reviewer=owner 自审满足相应项（见 ACC-37）。Advisor 证据只填 `via=review` 的项，且审查请求须用 `--set reviews=<req>` 指明所审执行。换块后，旧块下的证据转入历史。
- `local` 与 `review` 项只有在当前代码仍与记录快照一致（同一仓库、base、范围、`patch_sha256` 与 untracked 哈希）时才为 `match`；`ci`、`browser`、`manual` 项为 `external`，快照仍一致时附注“代码未变”。视图计算期间代码发生变化，所有快照相关项改为 `unknown`；代码目录或基线读不到时同样处理，说明写「代码目录或基线无法读取」，补救是恢复目录、检查权限与基线后重新核对（缺口代码仍为 `moved_during_check`）。
- 正文超过 64 KiB 消息上限的回报无法发出，因此其证据缺失（显示为缺证据），实现不会截断快照。

该命令不写台账与任务目录，不执行 `check` 命令，也不投递消息。同一任务目录重复运行结果一致。规则见 `spec/v1/08-acceptance.md`。
索引块可选带 `reviewer`（`advisor|owner`，仅 `review` 项，缺省 `advisor`）与 `waiver`（`A|B|no-code`，仅 `review` 项，且须带非空白的 `waiver_reason`）。交接正文可带内联的 `nakama-declaration` 块，只接受 `change`；声明消息是 Owner 发给 Worker、不带 `handoff`/`reply`/`status` 的普通消息。`accept` 的输出与退出码不变；要求谱系缺口（如无索引块、未声明的必需项变更 `undeclared_change`）由 `accept --strict` 报告；规则见 `spec/v1/08-acceptance.md` 的 ACC-26 起条款。对无块的旧执行交接补录，用 `--set backfills=<旧 req>` 发新交接。改派给另一个 Worker 时，发给它的新交接也可以补录原 Worker 的无块交接：同时带 `--set replaces=<原请求>` 与 `--set backfills=<原请求>`，`replaces` 须包含原 Worker 的最后一个交接；补录不追认旧 pass。未获准的变更里新增的要求同样保留：只把原项改回去不够，去掉新增部分须有 `change` 声明。台账只追加，所以 `send` 会拒绝事后难以改正的写法：没有任何有效项的索引块；内联 `change` 里手写的请求号与本交接实际分到的不一致（省略 `target` 即指本交接）；不成立的 `backfills`（没有写在带有效索引的交接上，或目标不能被补录）。

把工作改派给另一个 Worker 时，发给它的新交接带 `--set replaces=<原请求>`，索引覆盖原有必需项，之后 `accept --strict` 改向新 Worker 要这些项。漏掉或改弱的项仍留在原 Worker 名下（`undeclared_change`），直到有 `change` 声明（发给新 Worker，或在新交接内联）批准；换仓库路径或 base 也算变更。只取消、没有接手时要求保留。`replaces` 与 `cancels` 接受逗号分隔的多个请求；`cancels` 列了多个时，只对与取消消息同一收件人的请求生效。发给其他编组的消息不参与核对。某条声明没有起作用时，它本应消除的缺口会附上它的请求号和原因。

返工的执行交接带 `--set rework=<第几次返工>`（审查未过或验收未过后的修复；同一批发给多个 Worker 写同一个数；补录、补证、新需求不带）。只接受当前次数或下一次，其他值拒绝发送。Owner 发出执行交接或带 `reviews` 的审查请求后，`send` 在结果后附一行状态行；答复这两类请求的 `DONE`/`BLOCKED` 回报投给 Owner 时，提示里也带同样一行。状态行由台账推出（首次实施或第几次返工、审查未过次数、当前审查状态），只留“本轮、下一步、需要你”给 Owner 填。同时有多个审查、缺审查证据、有自审声明、审查未过后又有没标 `rework` 的交接且台账无法确认那次未过已处理完等算不准的情况不给，由 Owner 手写。处理完指：该交接之前，被审 Worker 已收到返工交接，未过之后的每个返工交接都已复审出通过或未过（未过的同样要先处理完），且没过的审查项（同一仓库的同一项）在之后发起的审查里通过。同一审查项里漏修的部分，复审没发现时台账也看不出来。台账分不出“验收不过但漏标 `rework`”和“追加新需求”，已处理完时一律按追加需求计，返工次数不增加。规则快照里没有 `--set rework=` 的旧编组也不给。

**返工上限**是写给 Owner 的规则，`send` 不拦截。次数按同一验收项（或同一根因）分别计。第 3 次返工后仍未过，Owner 停止派修，向你列出问题、每次改动和未过原因，建议换 Worker 或换更强的模型；第 5 次后仍未过，逐条给出裁决建议，由你决定。你事先说过遇到问题继续修完的，Owner 不停下来问，但照样在这两个节点列给你。

缺口后面的「补救」照做可消除该缺口，之后可能还有下一步；重跑 `accept --strict`，按新提示继续。几种常见情形：

- 先回报失败、修复后再回报通过，较晚的通过不会覆盖失败。请求已结时，对同一请求重新回报并带 `--set replaces=<失败回报>`；原回报整份失效，里面的全部项都要重报；恢复停点之后的回报也随之失效，其中的项一并重报。请求还停在等待、暂停或阻塞时，先恢复并结清它，这时不要带 `replaces`。失败来自审查时，发新审查请求并带 `replaces=<原审查请求>`，原答复里的全部 review 项都要重新给结论；也可以直接给 Worker 发带完整索引的新交接。
- 审查请求答复了但没有证据：让原 Advisor 对该请求补一份带 review 证据的答复，或发带 `replaces=<该请求>` 的新审查请求。
- Worker 已停用：让另一个 Worker 接手，按提示里的 `replaces`、`backfills` 发新交接，索引包含原 Worker 和接手者的全部必需项；提示要求重写的 `change` 声明内联写进新交接。

旧版本写坏的历史记录没有消息能消除，提示会如实说明，由 Owner 核对。

## 解散编组

`nakama down --team <id>`（或管理菜单的 `d`）把编组的状态文件移到 `$HERDR_PLUGIN_STATE_DIR/archive/<id>.json`。此后锚点 pane 可以重新建组，`init` / `send` / `rebind` / `status` 都不再看到旧编组。

- 不关闭、不改名任何 pane，也不向任何成员发送输入；解散后命令列出需要你处理的成员 pane：确证已关的不列，5 秒内查不出的（以及无法核实的 Orca pane）标为状态未知。查询失败不影响解散。
- 空的任务目录会被删除；有消息的任务目录保留，并输出其路径。
- 执行前要求确认，非交互环境需要 `--yes`。`--team` 必填，不按 pane 推断。
- 状态文件已无法通过校验时同样可用，否则这种情况会一直占住锚点。

## 处理结果不明的投递

如果 `init` 或 `[TEAM_UPDATE]` 返回 `agent_prompt_stalled` 等结果不明的状态，编组会暂停，不会自动重发。Claude 成员的会话记录已经显示接收了这条输入的，不算结果不明，直接按已送达收尾；前提是它还是同一个会话：提交后换了会话或身份读不到，按结果不明处理。提交后才首次上报的会话，无论是否收尾都固定为该成员的身份，之后换了按漂移报告。结果不明时不显示 `READY`。先到对应 pane 核对消息，再按 `status` 的提示操作。

**被 hook 拦下。** Claude 成员的 `UserPromptSubmit` hook 可能在宿主报告提交成功之后拒绝初始化或 `[TEAM_UPDATE]`，所以 Nakama 对它们同样核对成员的会话记录，补按一次回车的条件与普通消息相同。没有 hook 时记录里立刻就有这条输入；hook 较慢时，`[TEAM_UPDATE]` 会等它给出结论（最多 30 秒）。被拒后成员记为未初始化（或更新仍待投递），`init` 非零退出且不显示 `READY`。正文还留在那个 pane 的输入框里：处理原因后，在那里按回车再重跑 `init`（记录证明已收到，不会重发），或按 Ctrl-U 清空后重跑 `init` 重新发送。会话记录读不到或读不全时按结果不明处理。读完记录后、提交前再核一次空输入框和成员身份，停止信号最后查，变了就不发送。凭记录认定已经收到之前，同样先核身份和停止。提交前判断不了此前收没收过（记录读不出、末行不完整或匹配到多份）时不发送，`init` 非零退出，请到那个 pane 核对。找不到记录时，只有成员还是原来那个、已经停下且读到输入框确实为空，才算送达。

- **确认已收到**，运行 `nakama resolve --team <id> --delivered`。Nakama 会重新核验身份，把成员记为已初始化，或把更新记为已送达。
- **确认没收到**，运行 `nakama resolve --team <id> --not-delivered` 清除标记，下次 `init` 会重新发送。
- **还不能确定**，先保留当前状态，避免重复发送。


- 只处理 `prompt`、`team_update`、`rename` 三种步骤。`split` 或启动的不明结果涉及 pane 与进程归属，不做猜测：用 `down` 解散后重建。
- 记录 session 为空的角色现在上报了 session 时，`--not-delivered` 会被拒绝：Codex 与 agy 收到首条输入才创建 session，这就是 prompt 已送达的证据。
- 启动后取证失败不需要 `resolve`：取证是只读的，下一次 `up` / `init` 会直接重试，`up` 随后启动尚未启动的成员。

## 状态与安全

- 状态：`$HERDR_PLUGIN_STATE_DIR/teams/<safe-id>.json`（缺省：若 `${XDG_STATE_HOME:-$HOME/.local/state}/herdr/plugins/forsakesoul.nakama` 目录已存在则用它，否则 `${XDG_STATE_HOME:-$HOME/.local/state}/nakama`）；目录 0700、文件 0600、同目录临时文件 + `os.Rename` 原子替换；只解析 JSON，绝不执行；缺必需字段/null 一律视为非法，不用 Go 零值冒充有效。
- 锁：`mkdir` 锁（不用 flock：进程退出自动释放会破坏「遗留锁不自动接管」）；锁序固定 anchor → team，首次建组在发布可发现状态前即持 team 锁并持有到事务结束，已有组的所有写操作用同一把 team 锁；**遗留锁不自动接管**，报错提示人工核对；锁内重读状态与 pending 再决策；只释放本进程取得的完整路径。
- 实例身份：每个角色启动/核验成功后持久化 `terminal|pane|kind|session`；`init`/重入/`rename`/`prompt` 前用 `agent get` 复核，pane/身份字段缺失或漂移 → 拒绝；身份比较只有一个实现，完整比较 terminal/pane/kind/session（session 空与非空之间的变化同样算漂移）。手动启动器（`cc`/`ccenv`/`pi`）`rename` 前确认 pane 当前实例与启动观测一致，不 `rename` 后来占用者；`rename` 后再用同一基准（启动观测或已冻结 identity）核一次完整指纹，通过才冻结并允许 prompt（`rename` 本身无法撤回，漂移时已发生的 1 次 `rename` 会保留）。
- 副作用顺序：每个 `split`/`pane run`/`rename`/`prompt` 前写 `pending`，返回后更新；`split` 成功即落盘 pane。重入先核验；`UNKNOWN` 停止不重发。仅“启动前 `agent_pane_busy`”可有界重试。

### 启动时遇到授权提示

- 仅 `agent_prompt_stalled` 的初始化标“已投递未确认”，`status` 引导人工 `get/read`（成员的会话记录已显示接收的除外）；`timeout` 视为已送达（对端仍在处理），继续后续角色。
- 启动取证时，每次观测（含首次）若为 `blocked`（授权/信任对话框）或 `unknown`，都在同一个等待预算内重新观察，直到离开这两种状态才冻结；`start` 返回 `agent_not_ready`（名字已保留）同样进入这一等待。预算为单次取证的 `NAKAMA_START_WAIT_SECONDS`（缺省 600 秒），中途 `unknown`/`blocked` 切换不重置；超时按启动失败处理并说明是授权等待超时。等待期间只观察、不发送输入；每个角色只提示一次。cc/ccenv/pi 在等待期间不计入 `NAKAMA_START_POLL_TRIES` 的 session 轮询窗口。
- `init` 的 `prompt` 返回 `agent_blocked` 时输入未发出，清除 pending 并以非零退出，处理对话框后重按 `prefix+i`（或 `init`）即可；这不是 UNKNOWN。
- 手动启动器（cc/ccenv/pi）的 session 由 SessionStart hook 在进程被识别后才上报：启动观测会在同一有界轮询（`NAKAMA_START_POLL_TRIES`）内等 session 出现再落盘，避免首次冻结把空→非空判为漂移；始终未上报则按空记录。
- 冻结时 session 为空的角色（codex 与 agy 首次 prompt 后才上报 session）：`init` 重入复核时允许把观测到的非空 session 单向补全进 identity（terminal/pane/kind 必须完全相同），补全后再变化即漂移。该例外只适用于已 inited 且未 stale 的重入角色；已 stale 的角色不会被自动清除，需人工处理（重新 up 新组）。已知上限：补全前被同终端、同 kind 的新实例替换无法区分。

### 中断和重试

- 收到 SIGHUP/SIGINT/SIGTERM 后，已通过派发检查点的那一个 Herdr 操作会完成并落盘，之后不再开始新的副作用；命令以非零退出，锁由正常退出路径释放；SIGKILL 不可处理，遗留锁按「不自动接管」fail-closed，需人工核对后删除。
- `up` 重入只在 `starting`（会产生新写操作）路径核对 protocol/context hash；launched/initialized 路径不新增 Herdr 写操作，hash 由 `init` 核对。
- 不关闭、不改名用户既有 pane；不接管运行中的旧组。
- 问题反馈：命令带 `ERROR` 行失败、且输出到终端时（包括 pick 结果页，在“按回车关闭”之前），Nakama 打印一行“可运行 nakama bug 上报”。成员会话、hook 和 `--json` 输出不出现。
- **本地日志**：命令往状态目录的 `logs/`（各运行时共用 Herdr 状态根）追加一行 JSON：时间、版本、运行时、pid、子命令和参数名（不记参数值）、用时、退出码、`ERROR`/`WARN` 原文。原文只保留固定文案模板和数字、时长、布尔以及编组、任务、请求、成员编号；文件类错误记类别和家目录换成 `~` 的路径；其余字符串和认不出的错误只记类型。路径、任务名和请求号写在标记里（`⟦p:…⟧`、`⟦t:…⟧`、`⟦r:…⟧`），上报时整段替换。标题、正文、对话和宿主输出从不写入。面板在事情发生时就写一行：跳转、收起、恢复、接回、归档、改名失败，读某个编组开始失败，宿主断开与恢复，每组的接回结果，以及每十分钟一次的 CPU 时间、内存和宿主调用次数。成功的只读命令（`status`、不带 `--notify` 的 `attention`、`rules`、`report`、`usage`、`accept`、`snapshot`、`evidence`、`version`、`help`、`compact-hint`、`rebind --preflight`、`watch status`）不记。panic 只记函数名和文件:行号。文件权限 0600、目录 0700，按 UTC 日期和大小分片，保留 7 天、总量不超过 10 MB；清理发生在写入或读取时。写日志失败不影响命令的输出和退出码。被 SIGKILL 时没有记录。
- **`nakama bug [--show]`** 用版本与构建、系统、宿主及其版本和日志里最近的失败拼出 issue 内容，没有报错时也能用。编组、任务、仓库的名称换成代号（`team-1`、`task-1/O1-001`、`repo-1`），请求号里的任务名也一样。仓库内的路径写成 `repo-1/<path>`，其余路径（含相对路径）写成 `<path>`。可能含凭据、由旧格式写下或认不准的行整行丢掉；宿主输出里只取版本号。先打印全文；只有 stdin、stdout 都是终端时才问一次 `[y/N]`，回答 `y` 才在浏览器打开预填好的新建 issue 页面（`open` / `xdg-open`，不经 shell），由你点提交。链接控制在约 2000 字节，超出时按整行删掉较旧的日志，脱敏全文另存到状态目录的 `bug-*.md`（0600），是否附上由你决定。打不开浏览器时打印链接。`--show` 只显示。Nakama 不上传任何内容。

## 重开已关闭的角色

角色的 pane（或整组 pane）关掉后，在**建组的那台机器**上凭编组 id 或角色名找回，并续接原会话：

```sh
nakama reopen <编组 id>                      # 只读：列出每个成员的引擎、目录、状态和应运行的命令
nakama reopen <编组 id> --member W1          # 重开一个成员，可重复给出
nakama reopen <编组 id> --all                # 重开全部在册成员
```

`<id>` 只做精确匹配：编组 id，或记录过的角色名（如 `task_x_design`，含已停用的）。先查各运行时的在册编组，没有再查归档；命中多条时列出并退出。编组记录只在建组机器上，本命令不做跨机器同步。

结果分两种，输出里会写明是哪一种：

- **回到编组**：在册成员在记录的 tab 里得到一个新 pane，续接原会话，之后照常收发消息。只有观测到原会话后才算完成，stale 也在这时清除。其他成员不受影响；重开后按提示运行 `init --team` 投递 TEAM_UPDATE（仍有成员关闭时先重开完，否则 `init` 会把它标为 stale）。此前未送达的消息不会自动重发。在线但标记 stale 的成员保持原样、不能接收消息：关闭它的 pane 后再跑 `reopen`。`<角色名> --all` 仍指整组。
- **只打开历史对话**：已停用成员和已解散（归档）的编组，在当前 pane 旁开一个窗口续接会话。它不属于编组，不能在组内收发消息，编组状态文件不改动。定位不到当前 pane 时打印命令由你运行。

以下情况拒绝，且不写状态、不开 pane：

- pane 仍在。同一 tab 内换了终端的情况用 `rebind`；Herdr 复用了 pane ID 时，要终端与记录不符，并且 workspace/tab/cwd 也不符，或该终端已记在同一 pane 的另一个成员名下，才算关闭。宿主读不到时不当作关闭。
- 会话仍在运行，或无法证明已结束。pi 没有可查的证据，确认没有其他进程打开该会话后加 `--yes`。已停用或已归档的 pi 成员，如果记录的 pane 里仍报告着这段会话，按会话在运行处理，加 `--yes` 也不放行。
- 没有记录会话、找不到对话记录（qoder 无从查验，只给提示）、工作目录不存在、引擎前置不满足。
- Orca 编组：Orca 无法确证终端已关闭，暂不支持。

整组 pane 都关掉时，先在同一宿主里新开一个不属于任何编组、cwd 为编组工作目录的 pane，在里面运行 `reopen`；该 pane 成为新锚点。只要锚点或某个成员还在，锚点保持原记录。

恢复命令只运行一次。未确认时（例如停在授权对话框、观测到别的会话、codex/agy 还没上报会话）保留 pending：重跑同一命令只对账；按提示在该 pane 处理，或关掉该 pane 再重跑。`resolve` 和 `rebind` 不处理这个 pending。

## 收起与恢复（Rex 上的 Claude）

编组可以长期留着。`rest` 让空闲成员的引擎进程退出，pane 和对话保留；之后在原 pane 恢复同一段对话。只支持 Rex 上的 `cc`、`ccenv` 成员。默认只手动收起，自动收起见下面单独一节。

```sh
nakama rest --team <id> [--member W1]   # 省略 --member 时处理全部可收起成员，Owner 最后
nakama wake --team <id> [--member W1]   # 省略 --member 时恢复全部收起成员
```

恢复有三种方式：在那个 pane 按回车、运行 `wake`、给它发消息。发消息时 `send` 先落盘请求号与 `NOT_SENT`，恢复成功后照常投递；恢复失败则保持 `NOT_SENT`，原因码 `wake_failed`，处理后 `--resend`。`--no-deliver` 不唤醒。

以下情况不收起，逐项说明原因：成员不在 idle/done、输入框非空或停在对话框、身份不一致或 stale、处于压缩窗口、编组 phase 不是 `initialized`、有未确认的副作用或重绑计划或待投的 `[TEAM_UPDATE]`、编组还有未结请求或未送达的消息（含跨编组收件箱）、任何台账读不出，以及还有后台工作（后台命令、异步子代理、Monitor、Workflow、定时任务、唤醒），或判断不了。读不准一律不收起。任一成员没收起时命令非零，已收起的保留。

手动收起还要核对三项：引擎进程的启动参数读得到且与记录一致（模型、effort、原生压缩比例；同一参数出现两次按读不出）；会话记录和工作目录还在、收起后接得回来；Shikigami 没有正在收起或拉起这段会话（读 `${OCS_HOME:-~/.ocs}/lark/`，状态读不懂同样拒绝）。上一代进程建的持久定时任务也算后台工作。拿到编组锁后、动手前再查一次成员仍空闲、输入框仍空。

恢复命令接在 `rest-wait ... && { ...; }` 里，pane 的 shell 是 fish 4 之前的版本时不能运行，不要对这样的 pane 使用收起。

收起分两步：先输入 `/exit` 并确证进程退出，再在空闲 shell 里运行一行 `nakama rest-wait ... && { <恢复命令>; }`。超时时保持“收起中”，不强杀进程，重跑 `rest` 只对账：已退出就继续；过了 60 秒引擎仍空闲则撤回。等待命令是否已运行无法确认时不再输入，按提示在那个 pane 手工运行。一次收起的恢复命令固定用同一个原生压缩比例，收起期间改的 `compact_pct` 到下次启动才生效。`/exit` 弹出对话框时不替你选择。

`status` 在成员行显示“已收起 <时长>”，`attention` 不列已收起的成员；停在收起中或恢复中超过 5 分钟才列为 `rest_unfinished`。`rebind`、`rebind --all` 和重启提示跳过收起成员；在册成员全部收起时 `attention` 也不提示重绑锚点。重绑计划记下因收起而跳过的成员，计划未完成时唤醒它们不影响继续执行。Rex 重启后唤醒成员时，单独的 shell 锚点若也换了终端，会一起采用。停在收起中而引擎仍在运行时，到那个 pane 手工 `/exit`，再运行 `rest`。`init` 和 `[TEAM_UPDATE]` 不向它投递，先 `wake`。`drop`、`swap`、`down` 可以直接用。

**Rex 重启后回车没有反应**：等待进程随 Rex 一起退出了，pane 里只剩 shell。运行 `nakama wake`（或给它发消息），Nakama 在原 pane 重新运行一次恢复命令；block 换了新的终端进程时自动记录新身份，不需要 `rebind`。pane 已经关掉时用 `reopen`。

收起成员所在的编组状态写为 schema 8，全部恢复后写回 7。旧版本的 Nakama 打开含收起成员的编组会拒绝。

### 自动收起

默认关闭，只支持 macOS 上的 Rex。

```
nakama rest auto on|off|status [--owner 24h|never]
```

Worker、Advisor 空闲满 1 小时收起；Owner 默认满 24 小时，`--owner never` 不收 Owner。由常驻面板每分钟检查一次，面板没开就不收；一次只收一个，没收成的成员 1 小时内不再试。空闲时间从开着的面板第一次看到成员 `idle` 或 `done` 算起，状态一变就清零，重开面板后重新计。检查在后台进行，不挡按键和绘制。

开关关着且从没问过时，有成员空闲够久，面板在底部加两行提示：按 `z` 打开，按 `x` 不再提示。提示写明代价，不抢其他按键；两行完整画出后 `z`、`x` 才生效。不是父进程启动的成员，每次打开面板各提醒一次。

打开后，新启动、唤醒、重开、重绑出来的 `cc/<模型>:<effort>` 成员由一个 Nakama 父进程启动（每个成员多占一个常驻进程）。引擎在自己的进程组里占着终端；收起时 `rest` 命令或面板给引擎发一次 SIGTERM，引擎退出后父进程仍在前台等待，pane 不会退回 shell，这期间的输入和粘贴被丢弃。单独按一次回车恢复原会话，面板、`wake`、`send` 也能恢复；Ctrl-C 放弃等待、交还 shell。

代价和限制：

- 重启 Rex 后这些成员不会自动拉起，要运行 `rebind --all`，或在面板按 `R` 接回。
- 已经在运行的成员不受影响，只提醒；手动收起再唤醒一次后才支持。
- 只有 `cc/<模型>:<effort>` 支持，且展开后的程序必须是 `claude`。裸 `cc`、`ccenv`、带 `[1m]` 的只提醒。模型名按会话记录原样比对，不认别名：写 `cc/haiku:low` 的成员不会被自动收起，开关打开时 `status` 和面板会注明原因。bash 下，别名里引用了含空格的变量（如 `PATH=…:$PATH`）时按原方式启动。
- 展开后的启动命令只在父进程内存里，不写状态和日志；`ps` 能看到。
- 父进程抢不回终端时停在原地重试，不交还 shell。一直抢不回时只能关掉 pane 或强杀父进程。

另外这些情况不自动收起：该 pane 是所在窗口的焦点；连着非桌面设备；Shikigami 的自动收起开着；本进程启动后用过 `/model`、`/effort`、`/config`，或回复记录、屏幕显示的模型与 effort 同启动参数不一致。任何一项缺失、类型不对或读不出都按“不知道”，不收。用快捷键切换 effort 后还没有新回复时，可能查不出。

动手前最后一次检查和引擎真正退出之间有空档：焦点约几十毫秒，忙闲和输入框约 0.1–0.5 秒。空档里开始的工作或打的字拦不住。

## 电脑或 Herdr 重启后恢复编组

重启后，`status` 里可能还能看到成员，`init` 和 `prompt` 却无法继续。这时先核对原会话，再重新绑定。

Herdr 通常保留 `pane_id` 和引擎类型，但包括锚点在内的 `terminal_id` 都会变化。任务名可能被清空，或被 Bridge 改成 `<项目 slug>-<terminal 摘要>`。Claude 通常会保留原会话，Codex 和 agy 要收到第一条提示后才会创建会话。

### 核对预检结果并恢复

1. 先只读预检（零写入）：`nakama rebind --team <id> --preflight`。它逐角色、逐锚点输出 `terminal 旧 → 新`、session 与任务名的差异。
2. 按输出补充确认参数后执行：`nakama rebind --team <id> [--confirm-session <成员键|anchor>=<session>]...`；仅当预检列出时才加 `--confirm-anchor <新 terminal>`（无 identity 的 shell 锚点）。成员键形如 O1、W1、W2、A1…（例如 `--confirm-session W2=<session>` 确认第二个 Worker 的 session）。
   - `--confirm-session` 只用于两种情况：记录 session 为空的补全（例如 codex、agy 首次 prompt 前冻结的，含重启后 terminal 与名称同时变化的情形）；或原 terminal 不变且任务名仍为原角色名时的 session 漂移（确认前须与引擎的前台会话 ID 核对）。带 identity 的锚点替换已记录的非空 session 时，另需原 terminal 不变。值必须等于本次观测到的非空 session。
   - Codex 原生压缩会保留会话 ID。对同一 terminal 上的会话漂移，预检查询候选和冻结 ID 的本地原生记录，并在一个采样间隔内检查冻结文件是否增长。若采样时没有增长，可将显示的最后修改时间与首次发现漂移的时间对照。对于 Codex 和 Claude，只要能定位冻结记录，而候选没有可核实的唯一记录，即使冻结记录暂时没有增长，手动确认和中断后的重试也会被拒绝。请在对应引擎使用的记录目录核对前台会话。核实前台会话确实使用冻结 ID 后，可按预检提示在同一 Herdr 实例纠正上报。用 `herdr pane get <pane>` 核对 `agent_session.value`，再运行预检。Herdr 0.9.5 支持 `--session-start-source resume`；纠正命令同时传入新的纳秒序号，以匹配集成钩子的上报顺序。省略来源或序号时，命令可能返回成功但没有更新记录。会话号纠正后，`status` 回读该成员为 `bound` 就不需要为它重绑；锚点 cwd 不一致只影响重绑。
   - `--confirm-anchor` 只用于没有 identity 的 shell 锚点，值必须等于本次观测到的新 terminal。
   - 锚点 pane 已关闭时，预检不核对锚点、锚点记录保持不变，只重绑成员；此时给出 `--confirm-anchor` 或 `--confirm-session anchor=…` 会因未使用而拒绝。
   - 已记录的非空 session 被不同的非空值替换时，若 terminal 或任务名也变化，证据不足，即使给出确认值也拒绝：请用 `swap` / `up` 重建该成员。记录为空的补全不受此限。
   - `--retire <成员键>`（可重复）用于已无法找回的 Worker/Advisor（pane 已关闭，或会话已换）：同一次重绑中把它移入 `retired`（与 `drop` 相同，pane 保留、不关闭），不观测它，其余成员照常重绑。不能停用 Owner，停用后至少保留一个 Worker。提交后 `team_rev` 只加一，在册成员待收 `[TEAM_UPDATE]`，运行 `init` 投递。重启后锚点 terminal 已变，`drop` 会因锚点不一致而拒绝，所以停用并入 `rebind`。
3. 无需重绑（身份与名称都已一致）时输出 `无需重绑` 且不写状态；重复执行是完整 no-op，不增加 `team_rev`，也不增加审计。

**重绑后的启动参数。** 被 Herdr 或重连重启过的成员，进程不一定带着 Nakama 启动它时的参数：`--model` 或原生自动压缩的覆盖值可能已经丢失。重绑会读取各成员的进程（`herdr pane process-info` 取 agent 的 argv，`ps` 取它的环境变量）。提交时，`native_compact_pct` 记为进程实际带的比例，没有或读不到时记 0。Rex 下由 Nakama 自己接回的成员，保留接回时注入的比例。模型或覆盖值缺失时，预检逐个成员给出警告（不阻断重绑，也不改动进程），并打印用原参数接回原会话的命令（`pi`、`ccenv` 带私有配置，只提示按原参数接回）。之后 `status` 在该成员行标出 `model_mismatch(<实际>)` 和/或 `native_compact=not_injected`。

**从管理菜单重绑。** 编组看起来是重绑候选（重启后，或运行期成员 session 变化后）时，菜单显示 `b`。它输出同样的预检结果，列出需要显式确认的值，确认后正是用这些值执行 `rebind`；`rebind` 会重新观测，值不再一致就拒绝。

**拒绝条件（全部零 rename、零状态写入）。** 编组既不是 `initialized` 也不是 `launched`（如 `changing`）、存在 pending、任一角色 stale 或未初始化；pane 不可读；
pane 的 workspace/tab/cwd 与记录不一致；kind 变化；观测 session 为空，或已记录的非空 session 被不同的非空值替换且 terminal 或任务名也变化；任务名既不是空也不是 Bridge 精确自动名（可能是他人占用）；
目标任务名被其它 pane 占用；确认值与观测不一致或指向不需要确认的字段。拒绝时只输出候选差异，不把它写成新 identity；若失败的是 Worker/Advisor，另提示可加 `--retire <成员键>`（只提示，不自动停用）。编组存在未完成的重绑计划时 `init` 也会拒绝：先重跑 `rebind` 对账，或用 `rebind --discard-pending` 放弃。

**语义是接纳，不是证明。** 同 pane + 同 kind + 非空 session 只说明用户显式接纳“同一对话在新 terminal 恢复”，不证明同一进程或凭据。
CLI 无法证明 Herdr server 命名空间；锚点证据是 `pane get` 的 workspace/tab/cwd 连续性与 pane id。

**执行与中断。** 预检通过后先把完整计划（旧/新身份、待改名步骤）落盘为 `rebind_pending`，再逐角色：改名前重读 → `agent rename` → 按 pane 与任务名两向复核，
每步结果落盘。全部复核通过后才一次性提交当前 identity、锚点 terminal（以及 `pane_terminal`），`team_rev` 加一，清除 pending，并追加审计记录。审计（`rebinds`）记录操作 id、时间、结果（`committed` 或 `discarded`）、确认方式、逐步的旧/新完整 identity（含 session 的确认前后值）、锚点的旧/新 terminal；锚点有 identity 时另记其旧/新完整 identity。不记录输出片段。
`launch_identity` 保留为启动历史，不再用于当前校验。中途失败、信号或未知结果时保留 pending 与已完成的步骤，非零退出，**不做盲回滚**。
执行前与提交前都会对整组重新复核：稳定组条件、每个计划角色的 pane 上下文（workspace/tab/cwd）与完整身份、锚点的上下文与身份（锚点未变化时同样复核）。已完成的步骤也会复核，它们只是不重发改名。任何执行或恢复开始前，当前观测都必须等于计划的新身份；仍为旧身份时停止（需重新预检或等待），零新增 rename，不把已改名的部分结果当成功。任何漂移都在新增 rename 之前停止，计划与当前 identity 保留。持久化计划若与编组记录跨字段不一致（步骤缺失或重复、角色不存在、旧身份不同、未经确认的 session 变化等），视为损坏：拒绝执行与提交，不补默认值。

### 只恢复了部分成员怎么办？

1. `herdr agent get <pane>` 与 `herdr agent get <name>` 核对每个角色的 pane、terminal、kind、session 与任务名。
2. 若对账可以继续，直接重新执行 `rebind --team <id>` 并带上原确认参数（只能回显计划中已确认的值，不同则拒绝）。
3. 若身份已不再对应计划（例如又发生了一次重启），用 `rebind --team <id> --discard-pending` 放弃计划，身份记录不变；已完成的改名保留在 Herdr 中。随后重新 `--preflight` 再执行。
   放弃是安全的，因为计划在提交前不改变任何当前 identity；再次预检会基于当前观测重新判断。

**与 Bridge 的竞争。** Herdr 的 rename 没有比较并交换语义，读取与改名之间无法从数学上排除 Bridge 的自动命名。
检测到漂移时停止，计划保留；插件不追逐、不修改 Bridge。成功不代表名称永久不变，之后的 `init` / `prompt` 仍按严格规则检查。

**状态兼容。** 已登记项目的新组在 schema 5 的 `context.file` 中引用自己的快照，使用 schema 5 的 CLI 可以继续读取同一状态目录。已有编组不会因登记项目或创建其他组而迁移；原有 schema 1–4 沿用保存时升级到 5 的行为。曾运行本功能预览版的 schema 6 编组仍按原路径和摘要校验，并保留其格式。

**不会自动发生。** `init` 与 `up` 不执行重绑；`init` 在检测到“仅 terminal、名称或 session 变化的候选”时只提示 `可能需要显式 rebind --team <id>`，
不标 stale、不写状态。`status` 只读，按记录 pane 观测，输出 `binding=bound|candidate|resumable|unverified`（锚点另有 `closed`：pane 已关闭），并区分生命周期 `status` 与绑定是否有效。`bound` 还要求当前任务名等于记录的角色名；名称为他人名或为空时至多 `unverified`。`candidate` 只是候选（同 pane 与 kind，terminal、名称或 session 已变；运行期 session 漂移也属于候选），不保证 `rebind` 能通过预检，需先 `--preflight` 核对。`resumable` 仅见于 Rex：冻结会话存在，block 上没有 agent 且为空闲 shell。预检把此类成员列为“将接回”而非报错；`init` 只提示、从不标 stale。

## 在 Rex 上运行

在 Rex 里也可以建组、交接任务和恢复会话。首次使用请看 [Rex 安装说明](guide.zh-CN.md#在-rex-中运行)或 [iPhone 操作指南](rex-ios.zh-CN.md)。下面列出与 Herdr 不同的地方，运行时规范见 `spec/v1/profiles/rex.md`。

- **选择：** `NAKAMA_RUNTIME=rex`，或 Rex 上下文：`REX_BLOCK` 必须与 `rex whoami` 读回的 block 一致，否则拒绝（`rex_context_missing`、`rex_unreachable`、`rex_context_mismatch`）。在 Herdr pane 里继承来的 `REX_BLOCK` 属于外层 Rex 终端，不予理会，以 Herdr 为准。同时存在其他上下文（如 Rex 与 Orca）时按 `dual_context` 拒绝。Nakama 调用 `rex` 时总带 `--autostart=false`，依次取 `NAKAMA_REX_BIN`、`REX_BIN_DIR/rex`、`PATH`、Rex for Mac 的安装位置，从不启动 server。
- **寻址与身份：** 成员以 block ID 寻址，Rex 重启后不变。`terminal_id` 为 `pid:<block 顶层进程>`，重启后变化。Rex 没有 agent 名字：block 标签设为成员键（O1、A1…、W1…）只作显示，身份比对不看名字。状态取自 block 的程序状态（OSC 7501）；`error` 按 `idle`，启动对话框阻塞按 `blocked`。
- **会话：** Rex 不报告会话，Nakama 从上报状态的进程反查，只接受唯一候选：Claude Code 的 `sessions/<pid>.json`、Codex 打开着的 rollout 文件（Codex 成员以 `--no-daemon` 启动）、agy 的 `brain/<id>` 目录、Qoder 的会话分段、Pi 自己上报的恢复命令。
- **发送：** 正文以一次粘贴输入后回车；观察到本轮开始（`working`，或更新的 `done`/`blocked`）才算送达。回车被吞时最多补按两次，否则结果不明，按不明投递处理。`blocked` 的成员不输入。挂着后台命令的 Claude 成员见前面“挂着后台命令”。
- **重绑：** Rex server 重启后 block 保留 ID 与标签，但里面是 shell。`rebind` 先为每个已 init、block 为空闲 shell、且未被本次 `--retire` 停用的成员，用引擎的恢复命令和冻结的会话重新启动，等 agent 与启动对话框就绪后照常重绑（同一 pane、同一会话、新终端）。已在运行程序的 block 不动。预检对 resumable 成员只读放行，不观测 agent。锚点从不自动接回：有冻结身份的锚点回到空闲 shell 时预检拒绝并给出手动恢复提示；锚点已关闭而存在 resumable 成员时预检也拒绝。锚点仍需 `--confirm-anchor`。
- **自动压缩：** 与 Herdr 相同的闸门，另要求 long-task 的 `contract` 在 `hosts` 中列出 `rex`（否则 `long_task_no_host`）。锁键为 D0，long-task 的 Rex 宿主按同样的身份算出。
- **入口：** `rex/nakama.lua` 定义 `nakama_pick`、`nakama_panel`、`nakama_up`、`nakama_init`、`nakama_status`、`nakama_rebind` 六个 action，由 `~/.config/rex/init.lua` 用 `dofile` 引入；Nakama 不改写该文件。`nakama_panel` 运行 `open-panel`：记下焦点 block（目录由面板事后读），确保[常驻面板](#编组面板)在运行并打印它的位置，再切换触发动作的 App。在终端里用 `rex do` 触发时，切换正在显示焦点 block 的 App；没有 App 显示它时，提示面板在会话 `Nakama` 里。`nakama_pick` 在浮层终端运行 `pick`：焦点 block 所属编组的管理菜单，不属于任何编组时进入建组。其余 action 在焦点 block 的目录打开浮层终端，以该 block 为锚点。动作由 Rex for iOS 触发，或锚点 block 归它所有时，还会请它翻到目标（`session.select`）；经 `rex do` 触发时需要手机打开 Remote Control，被拒绝时只给出提示。`nakama_rebind` 运行 `pick --rebind`：对焦点 block 所属编组进入重绑（先预检，再 `[y/N]` 确认），从不新建或解散编组；`pick --rebind` 只在 Rex 中接受。`nakama_pick` 与 `nakama_rebind` 在命令结束后关闭浮层（pick 的退出路径都先等待回车，结果已可读）；其余 action 在 nakama 退出后保留终端，便于读取输出。在 `dofile` 前设置 `NAKAMA_BIN` 可指定二进制（默认为 `rex/` 同级的 `bin/nakama`）。
- **session 名：** Nakama 不改 Rex 的 session 名。Rex 若开启了 session 命名（`rex skill setup --session-naming`），agent 会在会话开始和压缩恢复后自己改名，可能盖掉你起的名字。要保住名字，请关闭这个开关：`rex skill setup --session-naming=false`。建组成功时，若所用引擎开启了命名，Nakama 在 stderr 提醒一次这条命令，不替你修改。试过在编组规则里要求成员不改名，模型对照未达标，没有保留。
- **存放位置：** 状态在 `<状态根>/runtimes/rex/`（schema 7，有收起成员时为 8，`runtime = "rex"`），任务目录在 `<cwd>/.nakama-rex/<team_id>/`。`status` 与 `clean --all` 列出 Rex 编组，行带 `runtime=rex`。

### Rex 重启后

Rex 重启后 block 和标签还在，block 里的程序要重新启动。各引擎的默认行为：

| 引擎 | Rex 重启后 |
| --- | --- |
| Claude Code（`cc`、`ccenv`） | Rex 内置规则自动运行 `claude --resume <会话>` |
| Codex、agy | 默认留下 shell；开启下面的自动恢复规则后由 Rex 自动启动 |
| Pi、Qoder | 沿用 Rex 现有行为，本版本未改动 |

Rex 自己启动的进程（含 Claude Code 内置规则）不一定带着 Nakama 启动时注入的环境变量，例如压缩阈值覆盖是否仍生效是未知的，Rex 上 `status` 也测不出来。

自动恢复只是重新启动程序，不会重绑编组。之后用 `rebind` 接回仍是 shell 的成员并更新终端记录。

**批量接回（仅 Rex）。** `nakama rebind --all` 先只读列出当前 Rex 上需要恢复的每个编组：目录、要接回的成员（block 与会话）、锚点的 terminal 旧 → 新；不能批量处理的编组写明原因和单组命令。回答一次 `y` 后逐组执行（每组开始时写“第 i/N 组”），默认 `N`；不在终端里运行时必须带 `--yes`，否则只列出。已接回编组里还在等待的消息，回答 `y`、带 `--yes` 或没有可问的编组时才重新安排投递；取消或拒绝时不安排。`--preflight` 只列出。列不出 Rex 的 session 或 block 时报错并以非零退出，不输入任何内容。`--all` 不能与 `--team`、`--confirm-session`、`--confirm-anchor`、`--retire`、`--discard-pending` 同时使用。

**接回之后。** 这次接回的成员手上已送达、还没回报的请求会列出来（请求号和标题），它们可能停在半途；Nakama 不补发，由你决定是否催一下。别的编组看不到的跨组请求也不会列给它。两个地方同时在接回时，还停在确认清单上的那一处发现已经接完，会写“已经接回，不用再选；按回车返回”，这时输入什么都只当返回，不再执行接回；两处都按了 `y`，后到的一处等前一处做完再重新核对。

除了清单里写明的锚点 terminal 变化，任何需要额外确认的编组都不处理：需要 `--confirm-session`、缺少冻结会话、有 stale 成员、有未决操作（含 `rex_resume`）或未完成的重绑计划、需要 `--retire`、同一 block 记在多个编组里、读不到或无法判断，以及空闲 shell 上还有一条 Rex 会自动执行的恢复记录（它可能正在恢复）。每组执行前在锁内重新观测，和列出时有任何不同就整组跳过、不输入任何内容。某组失败不影响其他组，也不重发；结尾分列已恢复、未确认、已跳过、未执行，再逐组写出没接回的编组（含不能批量处理的）的原因和下一步。列出之后状态有变化、已无需恢复或重新筛选不再符合条件的记为已跳过，退出码仍为 0；锁被占用、编组记录读不出或没能执行的记为未执行并给出原因，有未确认或未执行时以非零退出。成员全部关闭、只有锚点变化的编组不算待接回，不列出也不计入提示。检查和输入之间宿主不提供原子保证，这个很短的窗口与单组 `rebind` 相同。

**接不回时的提示。** Codex 成员的恢复命令运行后没认到会话，且该 block 当前屏幕是“This conversation is open in another app”的提示页时，提示改为：在那个应用里关掉这个对话，回到这个 block 按 `r`，再重绑这一组。屏幕只用于匹配，不输出、不记录；Nakama 不代按键、不新开分支对话，`rex_resume` 保留且不重发。锚点或成员 pane 的当前目录与记录不同仍然拒绝，提示写出两个目录；锚点还给出 `cd` 命令和随后的重绑命令。例外：Rex 上单独的 shell 锚点（不是任何在册编组成员的 pane）换过目录也能接回，条件是它空着，或正在运行的就是这次的 nakama 命令。workspace 或 tab 变化是另一条提示。

**提示。** Rex 重启后第一次在终端里打开 pick 菜单或运行 `status` 时，如果有待接回的编组，stderr 会提示一行数量和 `nakama rebind --all`。同一次 Rex 运行只提示一次。`--json`、重定向、后台运行和成员发消息时不提示；Rex 几秒内没有响应时跳过提示。

**自动恢复 Codex 和 agy（默认关闭）。** 在 `~/.config/rex/init.lua` 里，在 `dofile` 之前写 `NAKAMA_AUTO_RESUME = true`，会注册 `nakama-codex` 和 `nakama-agy` 两条规则，与 Rex 内置规则并存。开启前请注意：

- 规则按命令行匹配，不区分是不是编组成员：你自己敲的 `codex resume <id>` 和 `agy --conversation <id>` 在重启后同样会被自动启动，并带上原来的参数，包括 `--dangerously-bypass-approvals-and-sandbox`、`--dangerously-skip-permissions` 这类跳过权限的开关。
- 恢复的是启动命令行里的那个会话。如果启动后在会话里切换过（`/new`、`/resume`），不保证回到最新的会话。
- 刚建组、还没有恢复过的成员命令行里没有会话 ID，这两条规则覆盖不到，重启后用 `nakama rebind --all` 接回。
- 按 Rex 的说明，这类规则恢复出的进程不带环境变量，agy 的压缩阈值覆盖因此可能不再生效（未实测）。

## 在 Orca 上运行（首版）

第一次在 Orca 里建组，先看[安装和初始化步骤](guide.zh-CN.md#在-orca-中运行预览)。如果同时使用多个终端，Nakama 会按下面的规则为每条命令选择运行环境。

- **`NAKAMA_RUNTIME=herdr|orca|rex`** 显式指定。带 `--team <id>` 的命令只在所选运行时中查找编组；未设置时用持有该编组的状态目录，同一个 id 两边都有时拒绝并要求设置该变量。新建编组（`up`）无法从上下文推断宿主时，也用它选择。
- **双上下文拒绝。** 同时存在 Herdr 上下文（`HERDR_PLUGIN_CONTEXT_JSON` / `HERDR_PANE_ID`）与 Orca 上下文（`ORCA_TERMINAL_HANDLE`）时，按 pane 定位编组的命令会停下并要求设置 `NAKAMA_RUNTIME`；上下文存在但读回核验失败同样拒绝，不会回退到另一个宿主。完全没有上下文时仍按 Herdr，与以前一致。
- **首版支持范围：** `codex` 与 `cc`/`ccenv`（claude）成员，其余引擎在任何 split 之前拒绝。没有自动压缩（`status` 显示 `auto_compact=disabled(orca_unsupported)` 与 `ctx=unknown(orca_unsupported)`）；没有 `rebind`（Orca 重启后 handle 与终端实例都会变化，请 `down` 后新建）；没有自动中断：规则让 Owner 请用户手动中断。半组恢复会被拒绝，因为 Orca 无法证明 pane 空闲。
- **init 就绪与状态：** `up` 输出 Orca 专用的 NEXT 提示：各角色 agent 出现在 `orca agent list` 后再运行 `init`。`agentStatus` 只把 Orca 的 `working`、`done`（claude 与 codex 实测仅见这两种，PR #69 O-4）映射为 `working` / `done`；其余取值以及 orphaned、未连接的终端仍为 `unknown`。
- **存放位置：** 状态在 `<状态根>/runtimes/orca/`（schema 7），任务目录在 `<cwd>/.nakama-orca/<team_id>/`；Herdr 状态与 `<cwd>/.nakama/` 不受影响，同一个 id 的 Herdr 编组与 Orca 编组不会互相覆盖。`status` 与 `clean --all` 同时列出两边，Orca 行带 `runtime=orca`。
- **寻址：** 成员用已核实的 Orca 终端 handle 寻址，而不是名字。成员通过向新终端键入引擎命令来启动，`init` 时直接绑定，不改名。Orca 的规则由同一套模板渲染，`protocol.md` 中的 4 处 Herdr 命令换成对应的 `orca terminal send`；规则快照与哈希针对渲染后的文本。

## 协议来源

`prompts/<lang>/{protocol,owner,worker,advisor}.md` 是共享协议与角色正文的唯一权威源，建组时保存到本组快照；`protocol_version` 为所选语言 `protocol.md` 的 sha256。中文为原文，英文为译文，须保持相同的 `<!-- … -->` 标记（由测试检查）。下游如需复用这些模板，应从本目录同步并自行校验来源版本。手动 Skill 的授权写在项目上下文文件或需求里，协议本身不预置任何 Skill 名单。

`protocol.md` 中 `<!-- role:owner,worker -->` 与 `<!-- /role -->` 之间的行只发给列出的角色，其余内容所有角色都会收到。`protocol_version` 仍是整份文件的 sha256。`<!-- section:<key> -->` 与 `<!-- /section -->` 之间的是按需章节：`rules` 默认输出不含它们，`rules --section <key>` 只输出所列章节；初始化 prompt 只含本角色核心规则与章节索引，编组有多个 Worker 或多个 Advisor 时另含 `multi` 章节，其余章节在初始化后按需读取；章节标记行从不输出。

架构任务在已安装 `architecture` Skill（用户自定义，插件不提供）时按当前角色读取，未安装则按原交接契约继续并注明缺口。插件不自动安装 Skill、不改变角色分工或派生团队。模板变更不会刷新已有角色上下文；未完成初始化的旧组仍受原协议 hash 漂移检查保护，不清除状态绕过。

用户主动要求任一角色压缩时，使用已安装 [`long-task`](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) Skill（用户自定义的压缩 Skill，插件不内置）的自动压缩分支；本插件只保留与既有职责、暂停/恢复授权及请求状态的衔接规则。后台控制只针对调用者自己的会话，未安装或控制面不支持时保留恢复信息并报告缺口。 Owner 与 Advisor 在 `auto_compact=enabled` 时于阈值处按协议自行整理；否则只报告“已到阈值、未压缩”及手动 /compact 入口。

`status` 在每个角色行末输出上下文读数，如 `ctx=412k/1M(41%)`。读数只来自该角色冻结 session 对应的原生记录（Claude Code 的 transcript、Codex 的 rollout、Pi 的会话文件、agy 的 transcript），不按最新文件猜；Claude Code 对话转入后台作业时（冻结的交互记录带 `parkedJobId`，且恰有一个 `kind=bg`、`jobId` 相同的记录）改读该作业的会话，证据不唯一、或有记录读不到或解析失败时仍读冻结 session；用量含该轮输出（Codex 取 `total_tokens`，Pi 与其原生算法一致，agy 取 `input_tokens + cache_read_tokens + output_tokens`）。窗口依次取会话自报值（Codex）、引擎写法的 `[1M]` 后缀、`default_profile.model_windows`（最长前缀）、本机实测表（优先按记录中的实际模型，缺失时按配置模型），都没有时只显示用量（`/?`）。压缩边界之后尚无新用量、记录无法唯一定位时输出 `ctx=unknown(<原因>)`；观测到的身份与冻结身份不一致（换了会话、终端或名称）时输出 `ctx=unknown(identity_drift)`，不展示旧会话读数。到本角色阈值时标 `OVER`（阈值见下方配置项 `compact_pct`）；在 Owner 或 Advisor 自己的 pane 内运行时，本角色到阈值还会在 stderr 另输出一行 `WARN`，用 grep 过滤 stdout 也看得到。Worker 启动时注入原生自动压缩阈值（Worker 阈值）：Claude Code 用 `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE`，Codex 用按窗口折算的 `model_auto_compact_token_limit`（窗口未知或折算不足 6 万时不注入），agy 用 `AGY_CLI_AUTO_COMPACT_OVERRIDE=40%`；Pi、Qoder 不注入。Owner 与 Advisor 在支持的引擎上以同样方式（同样的跳过条件）注入兜底比例 `compact_pct.fallback`（缺省 50%），平时由协议在 `OVER` 且到达安全停点时经 long-task 自动压缩。实际注入的比例记在该实例的 `native_compact_pct`：投递时只对有该记录的实例豁免 90% 的 `context_full` 保护，旧记录、未注入或重绑后的实例仍受保护。Owner、Advisor 行末的 `auto_compact=enabled` 表示条件齐备（引擎可读用量、long-task 支持该引擎、空闲状态可靠，且已安装的 long-task 的 `compact.py contract` 报告 `input_lock≥1` 并在 `agents` 中包含该引擎），否则输出 `auto_compact=disabled(<原因>)`；long-task 是可选的，没装时原因为 `long_task_missing`，版本太旧（不支持输入锁）时为 `long_task_outdated`，不支持该引擎时为 `long_task_no_engine`（旧版 contract 不带 `agents` 字段时视为仅支持 `claude/codex/pi`），其余功能不受影响。Claude Code 对话已转入后台作业时输出 `auto_compact=disabled(claude_bg_job)`：long-task 只能解析 pane 进程的会话，判定在展开 long-task 候选之前即结束，不再查询 long-task。判定按成员所用引擎实际加载 Skill 的位置（用户级、项目级、插件与引擎配置声明的目录）递归展开候选集（跟随符号链接，目录名为 `long-task` 或 `SKILL.md` 声明 `name: long-task` 的都算），并在该行下方以 `long_task=` 列出：每一份可信安装都须满足上述条件（取交集），某份目录在但脚本不可读时为 `long_task_unreadable`，`contract` 以退出码 2 结束时按不认识该子命令的旧版处理（`long_task_outdated`），超时、其他错误或输出不是 JSON 时为 `long_task_contract_failed`，`agents` 为 `null` 等非数组值时为 `long_task_no_engine`；项目目录（启动目录及其上级，有 Git 仓库时到仓库根为止；Claude Code 另含启动目录下各子目录的 `.claude/skills`，Codex 另含项目配置层的 `.codex/skills`）、插件或引擎配置声明的目录中只要存在 long-task 副本，或用户级入口实际指向项目或插件里的文件，即使与用户级安装逐字节相同，也判为 `long_task_untrusted_copy`（列表中标 `(untrusted)`），且从不执行这份副本；来源存在但无法查询，或引擎配置里有 Nakama 不解析的 Skill 来源（如 agy 的 `skills.json`、Codex 配置中的 `project_root_markers` 或可能停用 long-task 的 `[[skills.config]]`），以及 `SKILL.md` 的 `name` 无法确定时，为 `long_task_coverage_unproven`（标 `(unproven)`）；只有在本角色自己的 pane 里运行且该行 `binding=bound` 时才判定，在其他终端看到的行只作展示，为 `other_terminal`，也不探测查看者自己的安装；本角色终端同时带有 Orca 上下文时为 `dual_context`。角色处于压缩窗口时行末标 `compacting`，超过 10 分钟仍未结束标 `compaction-stuck`（不自动删锁，需人工核对）。这时 `status` 在成员列表后给一次处理步骤、确切的锁路径和锁的 mtime，发给它的未送达消息不再提示 `--resend`（补投只会得到 `compacting`），结果不明的仍先读屏核对。锁路径按身份复用，历次请求写的是同一路径，所以先在 long-task 的 `compactions/*/request.json` 里找 `lock` 相同、`created_at` 最新的一份。下面全部成立才用 `rmdir`（不用 `rm -r`）删：它的 `state.json` 是 `phase=blocked` 且 `lock_released=false`；没有 `compact.py run` 进程指向 `lock` 相同的请求；同一会话在它的 `created_at` 之后有新增的原生压缩记录且仍是这个会话；锁的 mtime 不晚于它的 `created_at`。删后后台还在等的会自动送达，没有后台在补投的才 `--resend`。仍在压缩或控制器还在就等；换了会话按身份漂移处理，不删锁、不补投；其余情况归属不明，不删锁，告诉用户。超时本身不是删锁的理由。可信安装为显式目录 `NAKAMA_LONG_TASK_DIR`，以及按引擎的用户级目录：Claude Code 为 `~/.claude/skills`（随 `CLAUDE_CONFIG_DIR`，含 `synced/` 与企业托管目录），Codex 为 `~/.codex/skills`（随 `CODEX_HOME`，含 `.system/`）、`~/.agents/skills` 与 `/etc/codex/skills`，agy 为 `~/.gemini/config/skills` 与 `~/.agents/skills`，各取其中的 `long-task`。Git 根为 HOME（如 dotfiles 仓库）或用户级安装链接进当前仓库（如在 long-task 自己的仓库里开编组）时，用户级安装也算项目内副本，这类仓库里自动压缩不可用。会话中手动 `/add-dir` 或 `--add-dir`、`--plugin-dir` 等启动参数引入的来源不在保证范围内（Nakama 启动成员时不传这类参数），详见 `spec/v1/profiles/herdr.md`。

从其他终端（含 Rex 的 `nakama_status` 浮层）查看时，角色行显示 `auto_compact=disabled(other_terminal)`：这只说明本次 status 不在该角色自己的终端运行，不代表该角色关闭了自动压缩；以角色自己 pane 中的 status 为准。

`status` 还会在上下文读数之后追加 `idle=<N>m`：冻结的原生记录（读数所用的同一份文件）距上次修改的分钟数（只读文件元数据，不写入）。仅在角色状态为 `idle` 或 `done` 时显示；没有该记录（Qoder、Orca，或记录读不到、不唯一）、处于 `identity_drift`、角色在压缩窗口内时都不显示。N 超过该引擎的提示缓存 TTL（Claude、Codex、agy、Pi 均为 60 分钟；Claude 与 Codex 在 #73 本机实测，agy 与 Pi 没有实测；写死在代码里）且上下文达到 10% 以上时，再追加 `cold`。mtime 只是近似；`cold` 只表示缓存可能已过期，不代表需要立即压缩，也不会触发任何动作。

各引擎能力（本机 2026-12-05 核实；功能只按此表启用）：

| 引擎 | 读用量 | 原生阈值 | long-task | 空闲可靠 | Owner 可发 `/compact` |
|---|---|---|---|---|---|
| cc / ccenv | ✅ | ✅（实测触发） | ✅ | ✅ | ✅ |
| codex | ✅ | ✅（0.172.0 实测触发） | ✅ | ✅ | ✅ |
| pi | ✅ | ❌（只能全局或项目级设置） | ✅ | 未核实 | ✅ |
| agy | ✅ | ✅（`AGY_CLI_AUTO_COMPACT_OVERRIDE`，实测触发） | ✅ | ✅ | ✅ |
| qoder | ❌ | ❌ | ❌ | ❌ | ❌ |

## 测试

```sh
gofmt -l .
go vet ./...
tools/test.sh
go build -trimpath -o bin/nakama ./cmd/nakama
```

夹具 `tests/fixtures/agent_get.json` / `pane_get_shell.json` 取自真实 Herdr 0.9.3 输出（脱敏）：普通 shell pane 也有 `terminal_id`，`agent get` 的 `agent` 字段即 kind、`agent_session.value` 即 session。

`plugin_context_invoke.json` 取自真实 `plugin.action.invoke` 回包里的 `context`（源码确认与注入的 `HERDR_PLUGIN_CONTEXT_JSON` 同值；样本来源是 invoke 回包，非子进程环境）：其中 `tab_label` / `focused_pane_agent` 来自 UI 当前活跃 tab 的逐字段覆盖，与显式传入的 tab/pane 不一致，程序只用 `focused_pane_id`。`agent_start.json` 取自真实 `up` 的 action log 里 native `agent start` 的 stdout（脱敏），仅留作样本，不被解析。

## 已知限制

- 二进制身份只存在于在 Git 检出内用 `go build` 构建的二进制里；`-buildvcs=false`、`go run` 或在 Git 之外构建的没有 VCS 信息，`version` 不打印第二行。release 包在 Git 检出内构建，会打印第二行；但过期告警只与本身是 Git 检出（有 `.git`）的插件根比对，release 安装不会告警。该检查只比对已提交的修订：构建之后未提交的改动不会被发现（脏树构建的二进制在 `version` 第二行有注明）。
- Herdr server 命名空间无法由 CLI 直接证明；锚点证据以 `pane get` 的 `terminal_id` 连续性（init/已有组时比对）代替，本文档如实记录该边界。
- `rebind` 的改名与 Bridge 自动命名之间存在无法消除的竞争窗口（见「电脑或 Herdr 重启后恢复编组」）；漂移时停止并保留计划。
- `rebind` 的 Herdr 调用只经假 herdr harness 验证；真实 Herdr 0.9.3 上 `agent rename` 的返回与 `plugin action invoke` 传参方式未在本版本采样。
- `send` 与 `down` 已在真实 Herdr 0.9.5 上用 Claude Code、Codex、Pi、Qoder 成员端到端跑过：每种引擎都收到交接、完成任务并自己执行 `send` 回报；另外覆盖了收件人忙碌时的有界等待及随后的 `NOT_SENT`、`--resend`、用 `--no-deliver` 答复的同步请求，以及 30 个并发发送。未在真实 Herdr 上取样的有：菜单内重绑，以及 `auto_init` 紧接启动后的时序。
- 插件对成员状态的全部了解都来自 Herdr 的状态识别。Qoder CLI 1.1.89 匹配不到 Herdr 识别清单里的任何规则，始终被报告为 `idle`：正在工作的 Qoder 照样会收到 prompt，`--reply sync` 或 `init` 可能在 prompt 已送达的情况下以 `agent_prompt_stalled` 结束（用 `resolve` 处理）。Codex 出现过一轮进行中被短暂报成空闲的情况，所以 `send` 要求连续两次观测到空闲才投递，这只能缩小窗口，不能消除。
- 被 Herdr 报成空闲的启动对话框会吞掉输入。pane 屏幕上出现 `enter … · esc …` 形式的对话框页脚时 `init` 会拒绝（在 Codex 上见过目录信任、钩子审查等三种）；这是对屏幕文字的匹配，其他对话框抓不到，Qoder 的目录信任对话框就没有可区分的页脚。另外见过仍在启动的 Codex 接收了初始化 prompt 却没有回复。
- agy 1.5.25 已在 Herdr 0.9.5 上完成 transcript 读数校准（`gemini-4-*` 窗口 `1,048,576`，读数与 `/context` 偏差在 ±2% 内）、Worker 原生阈值实测（`AGY_CLI_AUTO_COMPACT_OVERRIDE=40%` 实测触发 `CHECKPOINT`，压缩后基线约 1.9%–2.5%，沿用 `worker` 阈值无需新增 `worker_agy`）、Owner `/compact` + `worker-recovery` 续作、空闲状态四场景、`--resend --wait-idle` 后台补投，以及 Owner `OVER` 时经 `long-task` 自动压缩与恢复（含压缩窗口内 `compacting` 拒投及解锁后后台补投）验证。两个发件人并发竞争时，agy 后到的消息会进入本轮之后的排队队列而非被吞掉，这比 cc 更安全，但 nakama 仍维持原有投递规则。rebind 与含 `cc/haiku` 的 `tests/live-recovery` 整套回归尚未在本轮运行。
- `send` 先查收件人状态再投递；两个发件人同时看到同一收件人空闲时都会投递，第二条 prompt 到达时收件人已在 working。Herdr 没有“比较后发送”的语义，接收方仍依赖协议里“同一 req 只推进一次”的规则。
- 手动启动器（pi/cc/ccenv）首次冻结要求「split 时记录的 terminal_id == 首次 agent get 的 terminal_id」+「kind 等于期望种类」+「实例未被他人具名」；任一不满足即 UNKNOWN 停止。唯一名称兼容项是外部 Bridge 的精确自动名（项目目录 slug + terminal_id 的 SHA-256 前 4 位）：完整启动指纹仍一致时允许替换为角色名；其他名字、缺少启动指纹或指纹漂移仍拒绝。时间戳用于区分创建批次，这项兼容用于避免自动命名阻断 init。
- 半组补建只在 pane 占用状态为 `idle`（确证 `agent_not_found`）时启动；`occupied` 与 `unknown`（get 失败/对象不完整）都在启动前非零终止。
- `agent start` 的返回体结构未采样，不依赖其取证；native 身份一律用有界 `agent get`。

## 暂不支持

popup / TUI、`startup` / `events`、替换 Owner、`sync`、接管旧组、CI。
