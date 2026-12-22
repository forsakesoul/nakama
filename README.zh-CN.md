# Nakama

[English](README.md) | 简体中文

Nakama 让多个 AI 编程助手在同一个项目里分工协作。你把需求告诉 Owner，它负责设计方案、拆分任务和验收。1–4 个 Worker 分头实现。如果需要独立审查，还可以加 1–4 个 Advisor。

你可以在 Herdr、Rex 或 Orca 里使用 Nakama。它们提供终端和运行环境，Nakama 负责建组、分配角色和传递消息。

| 运行环境 | 能做什么 |
| --- | --- |
| [Herdr](https://herdr.dev) | [安装原生插件](#安装)后，用快捷键建组、初始化和增减成员。电脑或 Herdr 重启后，可以恢复原编组。 |
| [Rex](https://www.superlogical.com/rex) | 支持同样的完整流程，可以用命令面板或命令行操作。见[在 Rex 中运行](#在-rex-中运行)。 |
| [Orca](https://orca.dev) | 目前是预览版，只支持 Codex 和 Claude Code。重启后需要重新建组。见[在 Orca 中运行（预览）](#在-orca-中运行预览)。 |

https://github.com/user-attachments/assets/544a21dd-4909-4f8d-86e6-9d06c26cc2ed

▶ 121 秒使用演示 · [English version](https://github.com/user-attachments/assets/bc844c03-a698-421f-832f-380a46a49d62) · [项目主页](https://forsakesoul.github.io/nakama/)

## 一张图看懂 Nakama

![一个编组有 1 个 Owner、1–4 个 Worker 和 0–4 个 Advisor。选好人数后就能建组、初始化和查看状态，工作中可以增减或替换成员，重启后可以重新绑定编组。](docs/media/nakama-overview-zh.png)

在 Herdr 里，所有成员都在同一个标签页工作，每人用一个独立的窗格（pane）。角色提示词和协作协议约定了各自的职责。Owner 给每个 Worker 划定修改范围，各自只改自己负责的部分，范围互不重叠。

## 安装

Herdr 插件需要 macOS 和 Herdr 0.9.3 或更高版本。先选一种方式安装插件，再配置快捷键。使用 [Rex](#在-rex-中运行) 或 [Orca](#在-orca-中运行预览) 可以跳过这一节。

### 用 Go 在本机编译

安装命令会按插件清单在本机编译，需要 Go 1.24 或更高版本。

```sh
herdr plugin install forsakesoul/nakama
```

如果你在本地开发 Nakama，在源码目录执行 `go build -trimpath -o bin/nakama ./cmd/nakama`，然后执行 `herdr plugin link "$PWD" --enabled`。每次 `git pull` 后都要重新编译。

### 不装 Go：用发布包

从 v0.0.3 起，发布包里有编译好的程序。下面的命令会按 Mac 的处理器架构下载并解压最新版。要固定版本，把 `latest/download` 换成对应的版本路径，例如 `download/v0.0.3`。

```sh
arch="$(uname -m | sed 's/x86_64/amd64/')"
dir="$HOME/.local/share/herdr-nakama"
mkdir -p "$dir" && curl -fsSL "https://github.com/forsakesoul/nakama/releases/latest/download/nakama-darwin-$arch.tar.gz" | tar -xz -C "$dir" --strip-components=1
```

Herdr 用户接着在同一终端里执行下面的命令，关联刚解压的目录。

```sh
herdr plugin link "$dir" --enabled
```

### 配置 Herdr 插件和快捷键

两种安装方式共用一份本地配置。下面的命令只在 `config.local.json` 和 `config.json` 都不存在时创建 `config.local.json`，文件权限为 `0600`。建组前，先在[配置](#配置)里选好本机能用的模型。

```sh
cfg="$(herdr plugin config-dir forsakesoul.nakama)/config.local.json"
[ -e "$cfg" ] || [ -e "${cfg%/*}/config.json" ] || (umask 077 && mkdir -p "${cfg%/*}" && curl -fsSL https://raw.githubusercontent.com/forsakesoul/nakama/main/config.example.json -o "$cfg.tmp" && mv "$cfg.tmp" "$cfg")
```

把下面的快捷键追加到 `~/.config/herdr/config.toml`。

```toml
[[keys.command]]
key = "prefix+u"
type = "plugin_action"
command = "forsakesoul.nakama.pick"
description = "nakama: 选择引擎并以当前 pane 为锚点建组"

[[keys.command]]
key = "prefix+i"
type = "plugin_action"
command = "forsakesoul.nakama.init"
description = "nakama: init（初始化当前 anchor 的编组）"
```

保存后重新加载配置，让快捷键生效。

```sh
herdr server reload-config
```

## 快速上手

1. **建组。** 在 Herdr 的一个 pane 里进入项目目录，按 `prefix+u`。依次选择各角色的引擎和 Worker、Advisor 的人数。按回车接受默认值，不需要 Advisor 就选 `none`。
2. **初始化。** 插件会为每个成员打开一个 pane 并启动对应的 Agent。等所有 Agent 启动完成，处理完授权提示，再按 `prefix+i`。每个成员都会收到自己的角色说明和协作规则。
3. **交代任务。** 在 Owner 的 pane 里说清需求和验收条件。Owner 把任务分给 Worker，收到结果后验收，需要时请 Advisor 审查。

pane 标签上会显示成员编号，例如 `O1`、`W1`、`A1`。替换成员时用这个编号指定人选。要查看编组状态，执行 `herdr plugin action invoke status --plugin forsakesoul.nakama`。

### 把已有会话里的任务交给团队

让当前 Agent 把任务整理到 `./task.md`，再运行 `nakama up --roles ow --handoff ./task.md`。Nakama 会建组、初始化，并把这份任务交给 Owner。需要 Advisor 时，把 `ow` 换成 `oaw`，并配置 Advisor 引擎。详见 [`up --roles` 与 `up --handoff`](docs/reference.zh-CN.md#用法)。

## 中途增减成员

在编组内任一 pane 按 `prefix+u` 就能打开管理菜单。同一角色有多名成员时，移除或替换前需要输入成员编号，例如 `W2`。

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

## 重启后恢复

电脑或 Herdr 重启后，pane 的终端标识会变。要继续用原来的编组，在任一成员的 pane 里按 `prefix+u`，选 `b`。核对预检列出的变化，确认后 Nakama 会按预检结果重新绑定，保留各成员原来的对话。

也可以用命令行。先运行第一条命令，再按预检提示补全第二条命令的确认参数。

```sh
nakama rebind --team <id> --preflight      # 只读预检，列出新旧差异
nakama rebind --team <id> --confirm-anchor <新锚点 terminal>
```

如果某个 Worker 或 Advisor 的 pane 已关闭，或里面已经换了会话，预检会停止并提示你加上 `--retire <成员键>`。确认不再恢复该成员后，加上这个参数重新绑定。Nakama 会停用该成员，保留它的 pane，并重新绑定其他成员。之后可以用 `add` 补人。

其他无法恢复的情况和部分成员恢复失败时的处理方式，见[参考文档](docs/reference.zh-CN.md)。

## 在 Rex 中运行

[Rex](https://www.superlogical.com/rex) 支持全部五种引擎。建组、初始化、收发消息、增减成员、自动压缩和重启后恢复都可以在 Rex 里完成。

### 配置命令面板

1. Rex 没有插件管理器。下载并解压[发布包](#不装-go用发布包)，或在源码目录运行 `go build -trimpath -o bin/nakama ./cmd/nakama`。Nakama 不会自动启动 Rex server。
2. 在 `~/.config/rex/init.lua` 中加入 `dofile("/path/to/nakama/rex/nakama.lua")`，把路径换成实际位置，再执行 `rex config reload`。
3. 在 Rex 中选中项目所在的 block，打开命令面板，选择 *Nakama: pick engines and create a team*。面板里还有 *up*、*init*、*status* 和 *rebind*。这些操作都以当前 block 为锚点，在它的工作目录打开浮动终端。

要给建组操作绑定快捷键，可以用 `rex.bind("shift+cmd+t", "nakama_pick")`。

也可以在 Rex 终端里进入项目目录，执行 `nakama up …`。每个成员会在单独的分屏里启动，标签为 O1、A1、W1 等。等各 Agent 向 Rex 上报状态后，再执行 `nakama init --team <id>`。

**自动压缩**需要 [long-task](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) 的 `contract` 在 `hosts` 中列出 `rex`。旧版不支持 Rex 时，`status` 会显示 `auto_compact=disabled(long_task_no_host)`。Nakama 启动 Codex 时会加上 `--no-daemon`，方便定位会话。

### Rex 重启后怎么恢复

Rex 会保留 block 和标签，但每个 block 里只剩下 shell。此时 `nakama status` 会显示 `binding=resumable`。

1. 在编组的任一 block 里打开命令面板，选择 `Nakama: rebind`，也可以选 `Nakama: pick` 后按 `b`。
2. 只读预检会列出可以按已保存的会话标识恢复的成员。输入 `y` 恢复会话并重新绑定编组，输入 `n` 退出，不做改动。

用命令行恢复时，先执行 `nakama rebind --team <id> --preflight`，再按提示给 `nakama rebind --team <id>` 加上确认参数。锚点是 shell 时，需要 `--confirm-anchor`。如果锚点原来运行的是 Agent，需要你手动恢复这个 Agent。

Nakama 会按引擎调用 `claude --resume`、`codex resume`、`pi --session`、`agy --conversation` 或 `qodercli --resume`，让成员继续原来的会话。

**数据位置。** 编组状态放在状态目录下的 `runtimes/rex/`，任务记录放在 `.nakama-rex/<team id>/`，与 Herdr、Orca 编组隔离。如果多个运行环境里有同名编组，把 `NAKAMA_RUNTIME` 设为 `herdr`、`orca` 或 `rex`，指定要操作的编组。在 Rex 终端里启动 Herdr 时，Nakama 默认使用 Herdr。

在 iPhone 上建组或继续操作已有编组，见 [Rex 手机端使用指南](docs/rex-ios.zh-CN.md)。更多设置见[在 Rex 上运行](docs/reference.zh-CN.md#在-rex-上运行)。

## 在 Orca 中运行（预览）

Orca 预览版只支持 Codex 和 Claude Code。建组和初始化都用命令行完成。

https://github.com/user-attachments/assets/f6404f73-84cd-421e-a3b9-58ffbfe51fd3

Orca 接入演示 · 55 秒，普通话旁白，中文字幕

1. 下载并解压[发布包](#不装-go用发布包)，或在源码目录运行 `go build ./cmd/nakama`。Orca 不使用 Herdr 的插件和快捷键。
2. 在 Orca 终端里进入项目目录，把 `nakama up --owner <cc/模型> --worker <codex/模型:effort>` 中的引擎和模型换成你能用的值再执行。部分账号无法使用 Orca 默认的 Codex 模型，所以必须指定 Codex 模型。
3. 等成员出现在 Orca 里，再运行 `nakama init --team <id>`。

Orca 暂不支持自动压缩，`status` 会显示 `auto_compact=disabled(orca_unsupported)`。需要中断成员时请手动操作。Orca 也不支持 `rebind`，重启后要先运行 `nakama down`，再重新建组。

**数据位置。** 编组状态放在状态目录下的 `runtimes/orca/`，任务记录放在项目里的 `.nakama-orca/<team id>/`，两者都与 Herdr 编组隔离，同名的 Herdr 编组和 Orca 编组不会互相覆盖。

**同时使用 Herdr 与 Orca。** 在 Orca 终端里又启动了 Herdr，或 Herdr 与 Orca 各有一个同名编组时，用 `NAKAMA_RUNTIME=herdr` 或 `NAKAMA_RUNTIME=orca` 指定宿主。

哪些情况下无法建组，见[在 Orca 上运行（首版）](docs/reference.zh-CN.md#在-orca-上运行首版)。

## 任务记录

Herdr 编组把交接包、回报和审查结论保存在项目的 `.nakama/<编组ID>/` 目录里，默认不纳入 Git。Rex 和 Orca 分别使用 `.nakama-rex/<team id>/` 和 `.nakama-orca/<team id>/`。

**查看消息。** 成员用 `nakama send` 互发消息。Nakama 会给消息编号，把正文保存在任务目录里，并在台账里记录是否送达。运行 `nakama status` 可以看到哪些请求还没收到答复、哪些消息没送达。

**验收。** 交付前，Owner 必须运行并通过 `nakama accept --team <id> --task <task_id> --strict`。这条命令会对照交接包里的验收清单，逐项核对成员提交的证据。证据只对取证时的代码有效。如果相关代码后来又改了，或缺少必要的审查，命令会列出还缺什么、怎么补。

**清理。** 任务完成后，记录会保留。你明确同意后，Owner 才会清理。你也可以在管理菜单里按 `c`，或自行运行 `nakama clean`。

删除前，`clean` 会重新核对验收清单，保留有缺口的任务。旧编组中符合清理条件的无索引任务是例外，Nakama 会先警告再删除。其他有缺口的任务必须加 `--force` 才能删除，强制删除不代表验收通过。详见[任务目录与清理](docs/reference.zh-CN.md#任务目录与清理)。

## 配置

Herdr 会通过 `$HERDR_PLUGIN_CONFIG_DIR` 指定配置目录。未设置时，Nakama 使用 `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`。

如果安装时还没生成配置，可以把 [config.example.json](config.example.json) 复制到配置目录，命名为 `config.local.json`。在这里填写角色默认值、模型别名、provider 和路径。没有 `config.local.json` 时，Nakama 会读取同目录下已有的 `config.json`。

- **选择引擎。** 建组时可以直接填 `cc/haiku`，也可以用 `engine_map` 里的别名。示例配置里的 `claude` 会按角色选择模型。如果用 Pi，先填好 `default_profile.pi_provider`。完整写法见[引擎配置](docs/reference.zh-CN.md#选择引擎)。
- **提供项目背景。** 在 `projects` 里为仓库设置编组名前缀和项目背景文件。初始化时，成员会收到项目背景。首次建组时，Nakama 会提示你用 `nakama project init` 生成上下文、登记关联仓库。要解除两个仓库的关联，运行 `nakama project unlink`。详见[项目上下文与跨仓关联](docs/reference.zh-CN.md#项目上下文与跨仓关联)。
- **自动初始化。** 默认关闭，方便你先核对各 pane 的模型和权限。设置 `default_profile.auto_init: true` 后，建组、添加或替换成员都会自动初始化。执行 `up` 时只要带上 `--handoff`，这一次就会自动初始化。
- **压缩上下文。** 如果希望 Owner 或 Advisor 达到阈值后自行调用引擎的原生压缩功能，请在项目上下文文件或需求里明确授权。否则，它们只会报告阈值并提示你手动执行 `/compact`。
- **切换语言。** 界面和提示词默认跟随系统语言。要指定中文或英文，请在启动 Herdr 的环境里设置 `NAKAMA_LANG=zh` 或 `NAKAMA_LANG=en`。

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

如果不同成员要用不同的网关，见[配置多套 Claude Code 环境](docs/reference.zh-CN.md#配置多套-claude-code-环境)。

## 命令

如果没有把 `nakama` 加入 `PATH`，请把下面的 `nakama` 换成实际路径，例如发布包解压目录下的 `bin/nakama`。

```sh
nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--roles ow|oaw|…] [--handoff FILE|-] [--pane P] [--cwd C]
nakama init --team <id> [--pane P] [--cwd C]
nakama status [--team <id>] [--repo]
nakama rebind --team <id> [--preflight | --discard-pending] [--confirm-session <成员键|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <成员键>]...
nakama add --team <id> [--role worker|advisor] [--engine E]
nakama drop --team <id> [--role worker|advisor] [--instance N]
nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]
nakama accept --team <id> --task <task_id> [--strict]
nakama evidence --id <id> --result pass|fail|blocked|not_run --check <说明> --env <env> [--repo <路径> --base <rev> (--paths p1,p2 | --all)] [--artifact <路径>]   # 只读：输出一行 nakama-evidence 块用的证据 JSON，并自检
nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]
nakama send --team <id> --task <task_id> --to <成员键> --title <标题> --file <正文文件> [...]
nakama rules --team <id> [--from <成员键>] [--section <章节>[,<章节>] | --initial]   # 只读重读本角色规则（压缩或会话恢复后）；--section 只取所列按需章节
nakama down --team <id> [--yes]
nakama resolve --team <id> --delivered | --not-delivered
nakama version [--check]
nakama update [--check] [--yes]
```

## 升级

运行 `herdr plugin action invoke version --plugin forsakesoul.nakama` 查看当前版本和最新版本。如果还在用 0.0.44 或更早版本，先看[从 herdr-nakama 迁移](#从-herdr-nakama-迁移)。

在 Herdr 中执行 `update` 操作，或在插件目录运行 `bin/nakama update`。具体怎么更新，取决于当初的安装方式。

| 安装方式 | 更新过程 |
| --- | --- |
| 从 GitHub 安装 | Nakama 调用 `herdr plugin update` 更新插件。 |
| 关联发布包 | Nakama 下载新包，按 `SHA256SUMS` 校验后原地替换。也可以重新执行[发布包安装命令](#不装-go用发布包)。 |
| 关联本地源码 | Nakama 只提示更新，不改源码。每次 `git pull` 后都要重新编译。在此之前，每次运行 `nakama` 都会在标准错误输出中提示程序版本落后于源码。 |

升级后执行 `herdr server reload-config`。在 0.x 阶段，不兼容的改动会提升次版本号，例如 `0.0.x → 0.1.0`。如果升级或版本提示里出现了发布说明链接，请先读完再继续使用已有编组。

用 0.0.16 创建的编组保存了共享协议和三个角色的模板，升级后会沿用原规则。更早的编组如果提示协议有变化，请从建组时使用的可信版本恢复规则。以中文编组为例，运行 `nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/zh`，再让受影响的成员在各自的 pane 里重读 `rules`。

## 从 herdr-nakama 迁移

仓库已迁到 [forsakesoul/nakama](https://github.com/forsakesoul/nakama)。原仓库和项目主页都会自动跳转。插件 ID `forsakesoul.nakama`、`nakama` 命令、`NAKAMA_*` 环境变量、配置、状态目录、任务目录、编组 ID 和快捷键都没变。正在运行的编组可以继续用，无需迁移或回滚。

**0.0.44 及更早版本需要手动升级一次。** 这些版本的 `nakama update` 和 `version --check` 无法跟随仓库改名后的跳转。

- 从 GitHub 安装的，执行 `herdr plugin update forsakesoul.nakama`。
- 用发布包安装的，重新执行[下载命令](#不装-go用发布包)，或运行 `NAKAMA_RELEASE_BASE_URL=https://github.com/forsakesoul/nakama nakama update --yes`。
- 用本地源码的，可以先执行 `git remote set-url origin https://github.com/forsakesoul/nakama.git` 更新仓库地址，再执行 `git pull` 并重新编译。

**从 0.1.0 起不再提供日语。** 日语环境下，命令行和提示词默认使用英文。可以用 `NAKAMA_LANG=zh` 或 `NAKAMA_LANG=en` 指定语言。

已有规则快照的编组继续沿用原规则。如果编组是在支持快照之前用日语提示词创建的，需要运行 `nakama restore-rules --team <id> --from <v0.0.44 发布包中的 prompts/ja>` 恢复规则，或重新建组。

## 反馈问题

在终端或选择菜单里遇到报错时，Nakama 会提供一个新建 GitHub Issue 的链接，预填版本、环境和本次报错日志。内容不会自动发送。请先检查，删掉不想公开的信息再提交。

## 为什么叫 Nakama

*Nakama*（仲間）是《海贼王》里路飞对船员的称呼，意思是伙伴。船上每个人都有自己的分工，也信得过其他人。Nakama 里的三个角色就借用了这个比喻。

- **Owner 像船长**，负责调研、确定方案、定下交接内容并验收结果。只有在没有其他任务进行时，Owner 才会直接改版本号、文档措辞这类小地方。
- **Worker 是船员**，负责其余代码改动。任务完成、遇到阻碍或上下文快用完时，Worker 会主动向 Owner 汇报。
- **Advisor 像航海士**，独立检查方案、审查代码改动。是否需要这个角色由你决定。

每位成员都有自己的 pane 和引擎。大家按事先确定的交接包分工，通过 NOTICE 沟通，只代表自己回复。电脑或 Herdr 重启后，`nakama rebind` 就像漫画里的“生命卡”，帮你找回原来的伙伴。

项目取名是为了向《海贼王》致敬。本项目与《海贼王》、尾田荣一郎、集英社及东映动画均无关联。

## 更多

- [参考文档](docs/reference.zh-CN.md)：完整配置、命令细则、状态与安全、重启恢复的全部规则、协议来源、测试与已知限制。
- [共享协议与角色提示词](prompts/zh/)：各角色实际收到的内容。
- [项目主页](https://forsakesoul.github.io/nakama/)
- 社区友链：[LINUX DO](https://linux.do/)

## 致谢

- [Herdr](https://herdr.dev)（[herdrdev/herdr](https://github.com/herdrdev/herdr)，Apache-2.0）：Nakama 通过 Herdr 的 CLI 管理 pane、启动 Agent 和修改标签。
- [Rex](https://www.superlogical.com/rex)：Nakama 通过 Rex 的 CLI 管理 block、查询程序状态和发送输入。
- [Orca](https://orca.dev)（[stablyai/orca](https://github.com/stablyai/orca)，MIT）：Nakama 通过 Orca 的 CLI 操作团队成员，目前处于预览阶段。
- [motion-use](https://github.com/leeguooooo/motion-use)（MIT）：用于编排和渲染使用演示视频，包括字幕、画面文字和旁白的检查。
- [Azure AI 语音](https://azure.microsoft.com/products/ai-services/ai-speech)：用于合成视频旁白。

## 许可证

[MIT](LICENSE)
